// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/yamlite"
)

var inputs = []string{"PATH", "DEST", "CURRENTCONTEXT", "PREFERENCES", "CLUSTERS", "USERS", "CONTEXTS"}

func try(t *testing.T, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r)
	return r, out.String(), err
}

// twice runs a real run, then checks a second one changes nothing.
func twice(t *testing.T, in map[string]string) string {
	t.Helper()
	r, log, err := try(t, in, false)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Changed {
		t.Fatalf("first run changed nothing:\n%s", log)
	}
	if r, log2, err := try(t, in, false); err != nil || r.Changed {
		t.Fatalf("second run: %v changed %v\n%s", err, r.Changed, log2)
	}
	return log
}

func read(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	v, err := yamlite.Parse(data)
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func checkMode(t *testing.T, path string) {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("%s mode %v, want 0600", path, fi.Mode().Perm())
	}
}

const (
	clusters = "- name: k3s\n  cluster:\n    server: https://127.0.0.1:6443\n    certificate-authority-data: Q0E=\n"
	users    = "- name: admin\n  user:\n    token: s3cret-token\n"
	contexts = "- name: k3s\n  context: {cluster: k3s, user: admin, namespace: web}\n"
	// existing is a kubeconfig as kubectl writes it, with a field this task does not know.
	existing = `apiVersion: v1
clusters:
- cluster:
    certificate-authority-data: T0xE
    server: https://10.0.0.1:6443
    extensions:
    - name: client.authentication.k8s.io/exec
      extension: {audience: x}
  name: prod
contexts:
- context:
    cluster: prod
    user: ops
  name: prod
current-context: prod
kind: Config
preferences: {}
users:
- name: ops
  user:
    client-certificate-data: Q0VSVA==
    client-key-data: S0VZ
`
)

func TestCreate(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "sub", "config")
	in := map[string]string{"PATH": p, "CLUSTERS": clusters, "USERS": users, "CONTEXTS": contexts, "CURRENTCONTEXT": "k3s"}
	// checkOnly writes nothing.
	r, log, err := try(t, in, true)
	if err != nil || !r.Changed || !strings.Contains(log, "Would create "+p+": add cluster k3s, add user admin, add context k3s, set the current context to k3s") {
		t.Fatalf("checkOnly: %v %v\n%s", err, r.Changed, log)
	}
	if _, err := os.Stat(filepath.Dir(p)); err == nil {
		t.Fatal("checkOnly made the folder")
	}
	log = twice(t, in)
	checkMode(t, p)
	if fi, _ := os.Stat(filepath.Dir(p)); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Errorf("folder mode %v", fi.Mode().Perm())
	}
	cfg := read(t, p)
	if cfg["kind"] != "Config" || cfg["apiVersion"] != "v1" || cfg["current-context"] != "k3s" ||
		dig(cfg["users"].([]any)[0], "user", "token") != "s3cret-token" || dig(cfg["contexts"].([]any)[0], "context", "namespace") != "web" {
		t.Errorf("content %v", cfg)
	}
	if !strings.Contains(log, "variable=dest;isOutput=true]"+p+"\n") || !strings.Contains(log, "variable=currentContext;isOutput=true]k3s\n") {
		t.Errorf("outputs:\n%s", log)
	}
	// The token is masked first and in no other line.
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "s3cret-token") && l != "##mz[task.setsecret]s3cret-token" {
			t.Errorf("token in the log: %s", l)
		}
	}
}

func TestMergeBehaviors(t *testing.T) {
	tests := []struct {
		name string
		in   map[string]string
		what string
		test func(t *testing.T, cfg map[string]any)
	}{
		{"merge keeps other keys", map[string]string{"CLUSTERS": "- name: prod\n  cluster: {server: 'https://10.0.0.2:6443'}"}, "change cluster prod",
			func(t *testing.T, cfg map[string]any) {
				c := cfg["clusters"].([]any)[0]
				if dig(c, "cluster", "server") != "https://10.0.0.2:6443" || dig(c, "cluster", "certificate-authority-data") != "T0xE" || dig(c, "cluster", "extensions") == nil {
					t.Errorf("merged %v", c)
				}
			}},
		{"merge a token", map[string]string{"USERS": "- name: ops\n  behavior: merge\n  user: {token: abc}"}, "change user ops",
			func(t *testing.T, cfg map[string]any) {
				u := cfg["users"].([]any)[0]
				if dig(u, "user", "token") != "abc" || dig(u, "user", "client-key-data") != "S0VZ" {
					t.Errorf("merged %v", u)
				}
			}},
		{"replace", map[string]string{"CLUSTERS": "- name: prod\n  behavior: replace\n  cluster: {server: 'https://10.0.0.2:6443', insecure-skip-tls-verify: true}"}, "change cluster prod",
			func(t *testing.T, cfg map[string]any) {
				c := dig(cfg["clusters"].([]any)[0], "cluster").(map[string]any)
				if len(c) != 2 || c["insecure-skip-tls-verify"] != true {
					t.Errorf("replaced %v", c)
				}
			}},
		{"keep adds a missing one", map[string]string{"CLUSTERS": "- name: prod\n  behavior: keep\n  cluster: {server: 'https://x:1'}\n- name: dev\n  behavior: keep\n  cluster: {server: 'https://dev:6443'}"}, "add cluster dev",
			func(t *testing.T, cfg map[string]any) {
				l := cfg["clusters"].([]any)
				if len(l) != 2 || dig(l[0], "cluster", "server") != "https://10.0.0.1:6443" {
					t.Errorf("kept %v", l)
				}
			}},
		{"remove", map[string]string{"USERS": "- name: ops\n  behavior: remove\n- name: nobody\n  behavior: remove", "CONTEXTS": "- {name: prod, behavior: remove}"}, "remove user ops, remove context prod, clear the current context, as context prod is removed",
			func(t *testing.T, cfg map[string]any) {
				if len(cfg["users"].([]any)) != 0 || len(cfg["contexts"].([]any)) != 0 || len(cfg["clusters"].([]any)) != 1 || cfg["current-context"] != "" {
					t.Errorf("removed %v", cfg)
				}
			}},
		{"preferences and context", map[string]string{"PREFERENCES": "{colors: true, ratio: 1.0}", "CONTEXTS": "- name: two\n  context: {cluster: prod, user: ops}", "CURRENTCONTEXT": "two"},
			"add context two, set the preferences, set the current context to two",
			func(t *testing.T, cfg map[string]any) {
				if cfg["current-context"] != "two" || dig(cfg, "preferences", "colors") != true {
					t.Errorf("prefs %v", cfg)
				}
			}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "config")
			if err := os.WriteFile(p, []byte(existing), 0o600); err != nil {
				t.Fatal(err)
			}
			tc.in["PATH"] = p
			log := twice(t, tc.in)
			if !strings.Contains(log, "Changing: update "+p+": "+tc.what+"\n") {
				t.Errorf("log:\n%s", log)
			}
			cfg := read(t, p)
			if cfg["kind"] != "Config" {
				t.Errorf("kind lost: %v", cfg)
			}
			tc.test(t, cfg)
			checkMode(t, p)
		})
	}
}

// TestRemoveCurrentContext: removing the context that is current clears current-context, unless currentContext is given.
func TestRemoveCurrentContext(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	two := strings.Replace(existing, "contexts:\n", "contexts:\n- context: {cluster: prod, user: ops}\n  name: two\n", 1)
	for _, tc := range []struct{ name, contexts, current, what, want string }{
		{"another", "- {name: two, behavior: remove}", "", "remove context two", "prod"},
		{"the current one", "- name: prod\n  behavior: remove", "", "remove context prod, clear the current context, as context prod is removed", ""},
		{"with currentContext", "- {name: prod, behavior: remove}", "two", "remove context prod, set the current context to two", "two"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(p, []byte(two), 0o600); err != nil {
				t.Fatal(err)
			}
			log := twice(t, map[string]string{"PATH": p, "CONTEXTS": tc.contexts, "CURRENTCONTEXT": tc.current})
			if !strings.Contains(log, "Changing: update "+p+": "+tc.what+"\n") || !strings.Contains(log, "variable=currentContext;isOutput=true]"+tc.want+"\n") {
				t.Errorf("log:\n%s", log)
			}
			if cc := read(t, p)["current-context"]; cc != tc.want {
				t.Errorf("current-context %q, want %q", cc, tc.want)
			}
		})
	}
	// currentContext naming the removed context fails, and the file is left as it is.
	os.WriteFile(p, []byte(two), 0o600)
	if _, _, err := try(t, map[string]string{"PATH": p, "CONTEXTS": "- {name: prod, behavior: remove}", "CURRENTCONTEXT": "prod"}, false); err == nil || !strings.Contains(err.Error(), "names no context") {
		t.Errorf("currentContext of a removed context: %v", err)
	}
	if data, _ := os.ReadFile(p); string(data) != two {
		t.Error("the file was rewritten")
	}
}

func TestNoChange(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte(existing), 0o600)
	// The same content as given: the YAML file is not rewritten.
	for _, in := range []map[string]string{
		{"PATH": p},
		{"PATH": p, "CLUSTERS": "- name: prod\n  cluster: {server: 'https://10.0.0.1:6443'}", "CURRENTCONTEXT": "prod"},
		{"PATH": p, "USERS": "- {name: nobody, behavior: remove}\n- name: ops\n  behavior: keep\n  user: {token: x}", "PREFERENCES": "{}"},
	} {
		if r, log, err := try(t, in, false); err != nil || r.Changed {
			t.Errorf("%v: %v changed %v\n%s", in, err, r.Changed, log)
		}
	}
	if data, _ := os.ReadFile(p); string(data) != existing {
		t.Error("the file was rewritten")
	}
}

func TestDest(t *testing.T) {
	dir := t.TempDir()
	p, d := filepath.Join(dir, "config"), filepath.Join(dir, "copy", "config")
	os.WriteFile(p, []byte(existing), 0o600)
	in := map[string]string{"PATH": p, "DEST": d, "CLUSTERS": "- name: dev\n  cluster: {server: 'https://dev:6443'}"}
	log := twice(t, in)
	if !strings.Contains(log, "Changing: create "+d+": add cluster dev") {
		t.Errorf("log:\n%s", log)
	}
	if data, _ := os.ReadFile(p); string(data) != existing {
		t.Error("path was changed")
	}
	if l := read(t, d)["clusters"].([]any); len(l) != 2 {
		t.Errorf("dest clusters %v", l)
	}
	checkMode(t, d)
	// dest holding other content is brought in line with path plus the inputs.
	os.WriteFile(d, []byte("apiVersion: v1\nkind: Config\n"), 0o600)
	if r, _, err := try(t, in, false); err != nil || !r.Changed || len(read(t, d)["clusters"].([]any)) != 2 {
		t.Errorf("dest refresh: %v", err)
	}
}

func TestLooseMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes do not apply on Windows")
	}
	p := filepath.Join(t.TempDir(), "config")
	os.WriteFile(p, []byte(existing), 0o644)
	os.Chmod(p, 0o644)
	r, log, err := try(t, map[string]string{"PATH": p}, true)
	if err != nil || !r.Changed || !strings.Contains(log, "Would update "+p+": make it readable by its owner only") {
		t.Fatalf("checkOnly: %v\n%s", err, log)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o644 {
		t.Error("checkOnly changed the mode")
	}
	twice(t, map[string]string{"PATH": p})
	checkMode(t, p)
	if data, _ := os.ReadFile(p); string(data) != existing {
		t.Error("a mode change rewrote the content")
	}
}

// A file at path or dest that another user made (an empty one planted in /tmp) is never read or written:
// written, it would keep its owner, who could then read the credentials.
func TestForeignOwner(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() != 0 {
		t.Skip("needs root on Linux to give a file another owner")
	}
	dir := t.TempDir()
	planted, mine := filepath.Join(dir, "planted"), filepath.Join(dir, "mine")
	os.WriteFile(planted, nil, 0o666)
	os.Chmod(planted, 0o666)
	if err := os.Chown(planted, 12345, 12345); err != nil {
		t.Fatal(err)
	}
	for _, in := range []map[string]string{{"PATH": planted, "USERS": users}, {"PATH": mine, "DEST": planted, "USERS": users}} {
		for _, checkOnly := range []bool{true, false} {
			r, _, err := try(t, in, checkOnly)
			if err == nil || !strings.Contains(err.Error(), "belongs to uid 12345, not to the agent's user") || r.Changed {
				t.Errorf("%v checkOnly %v: %v changed %v", in, checkOnly, err, r.Changed)
			}
		}
	}
	if data, _ := os.ReadFile(planted); len(data) != 0 {
		t.Errorf("the planted file got the credentials: %q", data)
	}
	if _, err := os.Stat(mine); !os.IsNotExist(err) {
		t.Errorf("path was made: %v", err)
	}
}

func TestHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	twice(t, map[string]string{"PATH": "~/.kube/config", "CLUSTERS": clusters})
	checkMode(t, filepath.Join(home, ".kube", "config"))
}

func TestBadFile(t *testing.T) {
	dir := t.TempDir()
	for _, body := range []string{"a: &x 1\nb: *x\n", "- a\n- b\n", "clusters: 5\n"} {
		p := filepath.Join(dir, "config")
		os.WriteFile(p, []byte(body), 0o600)
		if _, _, err := try(t, map[string]string{"PATH": p, "CLUSTERS": clusters}, false); err == nil || !strings.Contains(err.Error(), "left as it is") {
			t.Errorf("%q: %v", body, err)
		}
		if data, _ := os.ReadFile(p); string(data) != body {
			t.Errorf("%q was changed", body)
		}
	}
}

// TestPlainHTTPLogin: a context this step touches that sends a token or password over plain http is refused,
// except to this machine; one the step does not touch is left as it is.
func TestPlainHTTPLogin(t *testing.T) {
	httpCluster := strings.Replace(clusters, "https://127.0.0.1:6443", "http://10.0.0.1:8080", 1)
	pwUser := "- name: admin\n  user:\n    username: u\n    password: pw-s3cret\n"
	for _, in := range []map[string]string{
		{"CLUSTERS": httpCluster, "USERS": users, "CONTEXTS": contexts},
		{"CLUSTERS": httpCluster, "USERS": pwUser, "CONTEXTS": contexts},
	} {
		in["PATH"] = filepath.Join(t.TempDir(), "config")
		if _, _, err := try(t, in, false); err == nil || !strings.Contains(err.Error(), "context k3s sends") || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%v: %v", in, err)
		}
		if _, err := os.Stat(in["PATH"]); err == nil {
			t.Errorf("%v: the file was written", in)
		}
	}
	// Only the cluster changes to http: the context in the file links it to the token user.
	p := filepath.Join(t.TempDir(), "config")
	twice(t, map[string]string{"PATH": p, "CLUSTERS": clusters, "USERS": users, "CONTEXTS": contexts})
	if _, _, err := try(t, map[string]string{"PATH": p, "CLUSTERS": httpCluster}, false); err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Errorf("cluster changed to http: %v", err)
	}
	// This machine is fine.
	lo := strings.Replace(clusters, "https://127.0.0.1:6443", "http://localhost:8001", 1)
	if _, _, err := try(t, map[string]string{"PATH": p, "CLUSTERS": lo}, false); err != nil {
		t.Errorf("loopback: %v", err)
	}
	// An http context already in the file does not block an unrelated change.
	os.WriteFile(p, []byte(`{"apiVersion":"v1","kind":"Config","clusters":[{"name":"k3s","cluster":{"server":"http://10.0.0.1:8080"}}],
"users":[{"name":"admin","user":{"token":"s3cret-token"}}],"contexts":[{"name":"k3s","context":{"cluster":"k3s","user":"admin"}}]}`), 0o600)
	if _, _, err := try(t, map[string]string{"PATH": p, "PREFERENCES": "colors: true"}, false); err != nil {
		t.Errorf("unrelated change: %v", err)
	}
}

func TestMerge(t *testing.T) {
	got := merge(map[string]any{"a": map[string]any{"x": 1, "y": 2}, "b": []any{1}}, map[string]any{"a": map[string]any{"y": 3}, "b": []any{2}, "c": "n"})
	if !jsonEqual(got, map[string]any{"a": map[string]any{"x": 1, "y": 3}, "b": []any{2}, "c": "n"}) {
		t.Errorf("merge %v", got)
	}
}
