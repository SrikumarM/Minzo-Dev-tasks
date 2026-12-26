// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

// cluster is a fake API server with nodes; its Fake records the kubectl calls.
type cluster struct {
	nodes map[string][]taint
	rv    int
	f     kube.Fake
}

func newCluster(taints ...taint) *cluster {
	c := &cluster{nodes: map[string][]taint{"n1": taints}, rv: 7}
	c.f.Reply = c.reply
	return c
}

func (c *cluster) reply(argv []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("exit 1")
	}
	switch argv[1] {
	case "get":
		ts, ok := c.nodes[argv[3]]
		if !ok {
			return cmdrun.Result{}, nil
		}
		b, _ := json.Marshal(map[string]any{"kind": "Node", "metadata": map[string]any{"name": argv[3], "resourceVersion": strconv.Itoa(c.rv)},
			"spec": map[string]any{"taints": ts}})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "patch":
		var ops []struct {
			Op, Path string
			Value    json.RawMessage
		}
		if err := json.Unmarshal([]byte(strings.TrimPrefix(argv[5], "--patch=")), &ops); err != nil || len(ops) != 2 {
			return fail("bad patch")
		}
		if string(ops[0].Value) != strconv.Quote(strconv.Itoa(c.rv)) {
			return fail("the test operation failed")
		}
		var ts []taint
		json.Unmarshal(ops[1].Value, &ts)
		c.nodes[argv[3]] = ts
		c.rv++
		return cmdrun.Result{}, nil
	}
	return fail("unknown")
}

func try(t *testing.T, c *cluster, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range []string{"NAME", "TAINTS", "STATE", "REPLACE", "CONNECTION", "KUBECONFIG", "CONTEXT", "HOST", "APIKEY",
		"CACERT", "CLIENTCERT", "CLIENTKEY", "VALIDATECERTS", "PROXY", "NOPROXY", "IMPERSONATEUSER", "IMPERSONATEGROUPS"} {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, c.f.Exec)
	return r, out.String(), err
}

func TestRun(t *testing.T) {
	gpu := taint{Key: "dedicated", Value: "gpu", Effect: "NoSchedule"}
	old := taint{Key: "example.com/maint", Effect: "NoExecute", TimeAdded: "2026-12-01T00:00:00Z"}
	tests := []struct {
		name      string
		have      []taint
		in        map[string]string
		checkOnly bool
		patches   int
		after     string
	}{
		{"add to none", nil, map[string]string{"TAINTS": "dedicated=gpu:NoSchedule"}, false, 1, "dedicated=gpu:NoSchedule"},
		{"add keeps others", []taint{old}, map[string]string{"TAINTS": "dedicated=gpu:noschedule"}, false, 1, "example.com/maint:NoExecute|dedicated=gpu:NoSchedule"},
		{"present already", []taint{gpu, old}, map[string]string{"TAINTS": "dedicated=gpu:NoSchedule\nexample.com/maint:NoExecute"}, false, 0, "dedicated=gpu:NoSchedule|example.com/maint:NoExecute"},
		{"same key, other effect is another taint", []taint{gpu}, map[string]string{"TAINTS": "dedicated=gpu:NoExecute"}, false, 1, "dedicated=gpu:NoSchedule|dedicated=gpu:NoExecute"},
		{"replace a value", []taint{gpu, old}, map[string]string{"TAINTS": "dedicated=cpu:NoSchedule", "REPLACE": "true"}, false, 1, "dedicated=cpu:NoSchedule|example.com/maint:NoExecute"},
		{"add, checkOnly", nil, map[string]string{"TAINTS": "dedicated=gpu:NoSchedule"}, true, 0, ""},
		{"remove by key", []taint{gpu, {Key: "dedicated", Effect: "NoExecute"}, old}, map[string]string{"TAINTS": "dedicated", "STATE": "absent"}, false, 1, "example.com/maint:NoExecute"},
		{"remove by key and effect", []taint{gpu, {Key: "dedicated", Effect: "NoExecute"}}, map[string]string{"TAINTS": "dedicated:NoExecute", "STATE": "absent"}, false, 1, "dedicated=gpu:NoSchedule"},
		{"remove: value must match", []taint{gpu}, map[string]string{"TAINTS": "dedicated=cpu:NoSchedule", "STATE": "absent"}, false, 0, "dedicated=gpu:NoSchedule"},
		{"remove all", []taint{gpu}, map[string]string{"TAINTS": "dedicated=gpu:NoSchedule", "STATE": "absent"}, false, 1, ""},
		{"absent already", []taint{old}, map[string]string{"TAINTS": "dedicated", "STATE": "absent"}, false, 0, "example.com/maint:NoExecute"},
		{"remove, checkOnly", []taint{gpu}, map[string]string{"TAINTS": "dedicated", "STATE": "absent"}, true, 0, "dedicated=gpu:NoSchedule"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(tc.have...)
			tc.in["NAME"] = "n1"
			r, log, err := try(t, c, tc.in, tc.checkOnly)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, x := range c.nodes["n1"] {
				got = append(got, x.String())
			}
			if len(c.f.Changes) != tc.patches || r.Changed != (tc.patches > 0 || tc.checkOnly) || strings.Join(got, "|") != tc.after {
				t.Errorf("changes %q changed %v taints %q, want %d patches and %q\n%s", c.f.Changes, r.Changed, got, tc.patches, tc.after, log)
			}
			if tc.checkOnly && !strings.Contains(log, "Would taints of node n1") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			if tc.name == "add keeps others" && c.nodes["n1"][0].TimeAdded == "" {
				t.Error("an existing taint lost its timeAdded")
			}
			if !tc.checkOnly {
				c.f.Changes = nil
				if r, _, err := try(t, c, tc.in, false); err != nil || r.Changed || len(c.f.Changes) != 0 {
					t.Errorf("second run: %v changed %v %q", err, r.Changed, c.f.Changes)
				}
			}
		})
	}
}

func TestOutputAndErrors(t *testing.T) {
	c := newCluster()
	_, log, err := try(t, c, map[string]string{"NAME": "n1", "TAINTS": "a=b:NoSchedule"}, false)
	if err != nil || !strings.Contains(log, `variable=taints;isOutput=true][{"key":"a","value":"b","effect":"NoSchedule"}%5D`) {
		t.Errorf("output: %v\n%s", err, log)
	}
	_, log, _ = try(t, c, map[string]string{"NAME": "n1", "TAINTS": "a", "STATE": "absent"}, false)
	if !strings.Contains(log, "variable=taints;isOutput=true][%5D\n") {
		t.Errorf("empty output:\n%s", log)
	}
	// replace false refuses another value and patches nothing.
	c = newCluster(taint{Key: "a", Value: "b", Effect: "NoSchedule"})
	if _, _, err := try(t, c, map[string]string{"NAME": "n1", "TAINTS": "x=y:NoSchedule\na=c:NoSchedule"}, false); err == nil ||
		!strings.Contains(err.Error(), "set replace to true") || len(c.f.Changes) != 0 {
		t.Errorf("replace false: %v %q", err, c.f.Changes)
	}
	if _, _, err := try(t, c, map[string]string{"NAME": "n9", "TAINTS": "a=b:NoSchedule"}, false); err == nil || !strings.Contains(err.Error(), "node n9 was not found") {
		t.Errorf("missing node: %v", err)
	}
	// The node changed between the read and the patch: the test operation fails the step.
	c = newCluster()
	get := c.reply
	c.f.Reply = func(argv []string) (cmdrun.Result, error) {
		res, err := get(argv)
		if argv[1] == "get" {
			c.rv++
		}
		return res, err
	}
	if _, _, err := try(t, c, map[string]string{"NAME": "n1", "TAINTS": "a=b:NoSchedule"}, false); err == nil || !strings.Contains(err.Error(), "test operation failed") {
		t.Errorf("race: %v", err)
	}
	c.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "kubectl", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, c, map[string]string{"NAME": "n1", "TAINTS": "a=b:NoSchedule"}, false); err == nil || !strings.Contains(err.Error(), "kubectl is not on PATH") {
		t.Errorf("no kubectl: %v", err)
	}
}
