// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

// cluster holds releases; its Fake answers helm list and helm get as helm 3 does.
type cluster struct {
	rows     []release
	values   string // helm get values -o json; "null" when none were given
	manifest string
	f        kube.Fake
}

func newCluster(rows ...release) *cluster {
	c := &cluster{rows: rows, values: `{"replicaCount":2}`,
		manifest: "---\n# Source: web/templates/svc.yaml\napiVersion: v1\nkind: Service\n---\nkind: Secret\nstringData:\n  password: s3cr3t"}
	c.f.Reply = func(argv []string) (cmdrun.Result, error) {
		res, err := c.reply(argv)
		if !c.f.Last.KeepEnds { // as cmdrun does
			res.Stdout = strings.TrimRight(res.Stdout, "\r\n")
		}
		return res, err
	}
	return c
}

func (c *cluster) reply(argv []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	for len(argv) > 1 && strings.HasPrefix(argv[1], "--kube-") { // the cluster flags kube adds first
		argv = append(argv[:1:1], argv[2:]...)
	}
	flag := func(name string) string {
		for _, a := range argv {
			if v, ok := strings.CutPrefix(a, "--"+name+"="); ok {
				return v
			}
		}
		return ""
	}
	switch argv[1] {
	case "list":
		re := regexp.MustCompile(flag("filter"))
		var want []string
		for _, a := range argv[2:] {
			if !strings.Contains(a, "=") {
				want = append(want, strings.TrimPrefix(a, "--"))
			}
		}
		if len(want) == 0 {
			want = []string{"deployed", "failed"}
		}
		out := []release{}
		for _, r := range c.rows {
			if r.Namespace == flag("namespace") && re.MatchString(r.Name) && (slices.Contains(want, "all") || slices.Contains(want, r.Status)) {
				out = append(out, r)
			}
		}
		b, _ := json.Marshal(out)
		return cmdrun.Result{Stdout: string(b)}, nil
	case "get":
		if flag("revision") != "3" {
			return fail("Error: release: not found")
		}
		switch argv[2] {
		case "values":
			if slices.Contains(argv, "--all") {
				return cmdrun.Result{Stdout: `{"image":"nginx","replicaCount":2}`}, nil
			}
			return cmdrun.Result{Stdout: c.values}, nil
		case "manifest":
			return cmdrun.Result{Stdout: c.manifest}, nil
		case "hooks":
			return cmdrun.Result{Stdout: "---\n# Source: web/templates/tests/test.yaml\napiVersion: v1\nkind: Pod\nenv: s3cr3t"}, nil
		case "notes":
			return cmdrun.Result{Stdout: "NOTES:\nVisit http://web s3cr3t"}, nil
		}
	}
	return fail("unknown command")
}

var web = release{Name: "web", Namespace: "apps", Revision: "3", Updated: "2026-12-26 10:00:00 +0000 UTC", Status: "deployed", Chart: "web-0.1.0", AppVersion: "1.16.0"}

var inputs = []string{"RELEASENAME", "RELEASENAMESPACE", "RELEASESTATE", "GETALLVALUES", "CONNECTION", "KUBECONFIG", "CONTEXT", "HOST", "APIKEY", "CACERT", "VALIDATECERTS"}

func try(t *testing.T, c *cluster, in map[string]string) (string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	err := run(c.f.Exec)
	return out.String(), err
}

func output(log, name string) string {
	for _, l := range strings.Split(log, "\n") {
		if v, ok := strings.CutPrefix(l, "##mz[task.setvariable variable="+name+";isOutput=true]"); ok {
			return strings.NewReplacer("%5D", "]", "%3B", ";", "%0A", "\n", "%0D", "\r", "%25", "%").Replace(v)
		}
	}
	return ""
}

func TestRun(t *testing.T) {
	failed := release{Name: "web", Namespace: "apps", Revision: "3", Status: "failed", Chart: "web-0.1.0"}
	old := release{Name: "web", Namespace: "apps", Revision: "3", Status: "uninstalled", Chart: "web-0.1.0"}
	other := release{Name: "web2", Namespace: "apps", Revision: "1", Status: "deployed"}
	tests := []struct {
		name   string
		rows   []release
		in     map[string]string
		exists string
		status string
		values string
	}{
		{"deployed", []release{web, other}, nil, "true", "deployed", `{"replicaCount":2}`},
		{"all values", []release{web}, map[string]string{"GETALLVALUES": "true"}, "true", "deployed", `{"image":"nginx","replicaCount":2}`},
		{"failed by default", []release{failed}, nil, "true", "failed", `{"replicaCount":2}`},
		{"missing", []release{other}, nil, "false", "", ""},
		{"other namespace", []release{{Name: "web", Namespace: "prod", Revision: "3", Status: "deployed"}}, nil, "false", "", ""},
		{"uninstalled hidden by default", []release{old}, nil, "false", "", ""},
		{"uninstalled asked for", []release{old}, map[string]string{"RELEASESTATE": "Uninstalled, superseded"}, "true", "uninstalled", `{"replicaCount":2}`},
		{"all states", []release{old}, map[string]string{"RELEASESTATE": "all"}, "true", "uninstalled", `{"replicaCount":2}`},
		{"state filter excludes", []release{web}, map[string]string{"RELEASESTATE": "failed\npending"}, "false", "", ""},
		{"newest of several revisions", []release{{Name: "web", Namespace: "apps", Revision: "3", Status: "superseded", Chart: "web-0.1.0"},
			{Name: "web", Namespace: "apps", Revision: "2", Status: "superseded"}}, map[string]string{"RELEASESTATE": "superseded"}, "true", "superseded", `{"replicaCount":2}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(tc.rows...)
			in := map[string]string{"RELEASENAME": "web", "RELEASENAMESPACE": "apps"}
			for k, v := range tc.in {
				in[k] = v
			}
			log, err := try(t, c, in)
			if err != nil {
				t.Fatal(err)
			}
			if output(log, "exists") != tc.exists || output(log, "status") != tc.status {
				t.Fatalf("exists %q status %q\n%s", output(log, "exists"), output(log, "status"), log)
			}
			b, err := os.ReadFile(output(log, "resultFile"))
			if err != nil {
				t.Fatalf("resultFile %v", err)
			}
			if tc.exists == "false" {
				if output(log, "json") != "null" || string(b) != "null" {
					t.Errorf("json %q file %s", output(log, "json"), b)
				}
				return
			}
			// Values, notes, manifest and hooks may hold secrets: only the file has them, no output or log line.
			for _, secret := range []string{"replicaCount", "s3cr3t"} {
				if strings.Contains(log, secret) {
					t.Errorf("%s in the outputs or log:\n%s", secret, log)
				}
			}
			var row map[string]any
			json.Unmarshal([]byte(output(log, "json")), &row)
			if row["chart"] != "web-0.1.0" || row["revision"] != "3" || row["status"] != tc.status || len(row) != 7 {
				t.Errorf("json %s", output(log, "json"))
			}
			var st map[string]any
			json.Unmarshal(b, &st)
			v, _ := json.Marshal(st["values"])
			if string(v) != tc.values || st["notes"] != "Visit http://web s3cr3t" || !strings.Contains(st["manifest"].(string), "kind: Service") ||
				!strings.Contains(st["hooks"].(string), "kind: Pod") || st["chart"] != "web-0.1.0" || st["revision"] != "3" || output(log, "revision") != "3" {
				t.Errorf("resultFile %s", b)
			}
			if fi, err := os.Stat(output(log, "resultFile")); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
				t.Errorf("resultFile mode %v %v", fi.Mode(), err)
			}
		})
	}
}

// TestCutAtLineBreak: output cut at cmdrun's 1 MiB right after a line break is still reported as cut.
func TestCutAtLineBreak(t *testing.T) {
	for _, tc := range []struct{ manifest, want string }{
		{strings.Repeat(strings.Repeat("a", 1023)+"\n", 1024), strings.Repeat(strings.Repeat("a", 1023)+"\n", 1024)[:1<<20-1]},
		{"x\r\n", "x"},
	} {
		c := newCluster(web)
		c.manifest = tc.manifest
		log, err := try(t, c, map[string]string{"RELEASENAME": "web", "RELEASENAMESPACE": "apps"})
		if err != nil {
			t.Fatal(err)
		}
		if cut := len(tc.manifest) >= 1<<20; cut != strings.Contains(log, "type=warning]helm get manifest printed 1 MiB or more") {
			t.Errorf("%d bytes: warning %v\n%.300s", len(tc.manifest), !cut, log)
		}
		b, _ := os.ReadFile(output(log, "resultFile"))
		var st map[string]any
		json.Unmarshal(b, &st)
		if st["manifest"] != tc.want {
			t.Errorf("%d bytes: manifest %.40q", len(tc.manifest), st["manifest"])
		}
	}
}

func TestNullValuesAndFlags(t *testing.T) {
	c := newCluster(web)
	c.values = "null"
	log, err := try(t, c, map[string]string{"RELEASENAME": "web", "RELEASENAMESPACE": "apps", "CONTEXT": "kind-mz"})
	if b, _ := os.ReadFile(output(log, "resultFile")); err != nil || !strings.Contains(string(b), `"values":{}`) {
		t.Errorf("null values: %v %s", err, b)
	}
	want := "helm --kube-context=kind-mz list --namespace=apps --filter=^web$ --output=json"
	if c.f.Calls[0] != want || c.f.Calls[1] != "helm --kube-context=kind-mz get values web --namespace=apps --revision=3 --output=json" {
		t.Errorf("calls %q", c.f.Calls)
	}
	// Values cut at 1 MiB are not JSON: null, not the {} of a release given no values.
	c = newCluster(web)
	c.values = `{"big":"` + strings.Repeat("x", 1<<20-8)
	log, err = try(t, c, map[string]string{"RELEASENAME": "web", "RELEASENAMESPACE": "apps"})
	if b, _ := os.ReadFile(output(log, "resultFile")); err != nil || !strings.Contains(string(b), `"values":null`) || !strings.Contains(log, "values are left out") {
		t.Errorf("cut values: %v %.200s\n%.300s", err, b, log)
	}
	// A dot in the name is a literal dot in helm's filter.
	c = newCluster(release{Name: "webxapp", Namespace: "apps", Revision: "3", Status: "deployed"})
	log, err = try(t, c, map[string]string{"RELEASENAME": "web.app", "RELEASENAMESPACE": "apps"})
	if err != nil || output(log, "exists") != "false" || !strings.Contains(c.f.Calls[0], `--filter=^web\.app$`) {
		t.Errorf("dot: %v %q %q", err, output(log, "exists"), c.f.Calls)
	}
}

func TestErrors(t *testing.T) {
	c := newCluster(web)
	c.f.Reply = func(argv []string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: "Error: Kubernetes cluster unreachable"}, errors.New("exit 1")
	}
	if _, err := try(t, c, map[string]string{"RELEASENAME": "web", "RELEASENAMESPACE": "apps"}); err == nil || !strings.Contains(err.Error(), "cluster unreachable") {
		t.Errorf("unreachable: %v", err)
	}
	c.f.Reply = func(argv []string) (cmdrun.Result, error) { return cmdrun.Result{Stdout: "oops"}, nil }
	if _, err := try(t, c, map[string]string{"RELEASENAME": "web", "RELEASENAMESPACE": "apps"}); err == nil || !strings.Contains(err.Error(), "no JSON") {
		t.Errorf("bad JSON: %v", err)
	}
	c = newCluster(web)
	get := c.reply
	c.f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[1] == "get" && argv[2] == "manifest" {
			return cmdrun.Result{RC: 1, Stderr: "Error: forbidden"}, errors.New("exit 1")
		}
		return get(argv)
	}
	if _, err := try(t, c, map[string]string{"RELEASENAME": "web", "RELEASENAMESPACE": "apps"}); err == nil || !strings.Contains(err.Error(), "helm get manifest: Error: forbidden") {
		t.Errorf("get fails: %v", err)
	}
	c.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "helm", Err: exec.ErrNotFound}
	}
	if _, err := try(t, c, map[string]string{"RELEASENAME": "web", "RELEASENAMESPACE": "apps"}); err == nil || !strings.Contains(err.Error(), "helm is not on PATH") {
		t.Errorf("no helm: %v", err)
	}
}
