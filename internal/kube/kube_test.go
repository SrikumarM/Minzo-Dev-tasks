// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/task"
)

const caPEM = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
const keyPEM = "-----BEGIN PRIVATE KEY-----\nS3CRETKEY\n-----END PRIVATE KEY-----"

var inputs = []string{"connection", "kubeconfig", "context", "host", "apiKey", "caCert", "clientCert", "clientKey",
	"validateCerts", "proxy", "noProxy", "impersonateUser", "impersonateGroups"}

// setInputs sets the inputs and connection values; a key starting with MZ_ is set as it is.
func setInputs(t *testing.T, in map[string]string) {
	t.Helper()
	secrets = nil // one task run each
	t.Setenv("MZ_TEMP", t.TempDir())
	for _, k := range inputs {
		t.Setenv("INPUT_"+strings.ToUpper(k), "")
	}
	for _, k := range []string{"SCHEME", "URL", "AUTH_TOKEN", "AUTH_KUBECONFIG", "DATA_CACERT", "DATA_INSECURE", "AUTH_CACERT", "AUTH_INSECURE"} {
		t.Setenv("MZ_CONNECTION_CONNECTION_"+k, "")
	}
	for k, v := range in {
		if strings.HasPrefix(k, "MZ_") {
			t.Setenv(k, v)
		} else {
			t.Setenv("INPUT_"+strings.ToUpper(k), v)
		}
	}
}

// kubeconfigOf runs one read and returns the env and the kubeconfig the command saw.
func kubeconfigOf(t *testing.T, c *Client, f *Fake) (env []string, cfg map[string]any) {
	t.Helper()
	f.Reply = func([]string) (cmdrun.Result, error) {
		for _, e := range f.Last.Env {
			if p, ok := strings.CutPrefix(e, "KUBECONFIG="); ok {
				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}
				if fi, _ := os.Stat(p); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
					t.Errorf("kubeconfig mode %v", fi.Mode())
				}
				json.Unmarshal(b, &cfg)
			}
		}
		return cmdrun.Result{}, nil
	}
	if _, err := c.Kubectl(cmdrun.Cmd{Argv: []string{"version"}}); err != nil {
		t.Fatal(err)
	}
	return f.Last.Env, cfg
}

// TestPlainHTTPLoopback: a token over http is fine to this machine, and http with no token anywhere.
func TestPlainHTTPLoopback(t *testing.T) {
	task.Out = io.Discard
	for _, in := range []map[string]string{
		{"host": "http://h:6443"},
		{"host": "http://localhost:8001", "apiKey": "k"},
		{"connection": "c", "MZ_CONNECTION_CONNECTION_SCHEME": "token", "MZ_CONNECTION_CONNECTION_AUTH_TOKEN": "T0KEN", "MZ_CONNECTION_CONNECTION_URL": "http://127.0.0.1:8001"},
		{"connection": "c", "MZ_CONNECTION_CONNECTION_SCHEME": "token", "MZ_CONNECTION_CONNECTION_AUTH_TOKEN": "T0KEN", "MZ_CONNECTION_CONNECTION_URL": "http://[::1]:8001"},
	} {
		setInputs(t, in)
		c, err := Open((&Fake{}).Exec)
		if err != nil {
			t.Errorf("%v: %v", in, err)
		}
		c.Close()
	}
}

func TestTokenConnection(t *testing.T) {
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	setInputs(t, map[string]string{"connection": "prod", "MZ_CONNECTION_CONNECTION_SCHEME": "token",
		"MZ_CONNECTION_CONNECTION_URL": "https://10.0.0.1:6443", "MZ_CONNECTION_CONNECTION_AUTH_TOKEN": "T0KEN",
		"MZ_CONNECTION_CONNECTION_DATA_CACERT": caPEM, "impersonateUser": "ops", "impersonateGroups": "a,b",
		"proxy": "http://proxy:3128", "noProxy": "localhost"})
	f := &Fake{}
	c, err := Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	env, cfg := kubeconfigOf(t, c, f)
	b, _ := json.Marshal(cfg)
	s := string(b)
	for _, want := range []string{`"server":"https://10.0.0.1:6443"`, `"token":"T0KEN"`, `"certificate-authority-data":"LS0t`, `"current-context":"mz"`} {
		if !strings.Contains(s, want) {
			t.Errorf("kubeconfig %s lacks %s", s, want)
		}
	}
	if got := strings.Join(f.Last.Argv, " "); got != "kubectl --as=ops --as-group=a --as-group=b version" || strings.Contains(got, "T0KEN") {
		t.Errorf("argv %q", got)
	}
	if !strings.Contains(strings.Join(env, " "), "HTTPS_PROXY=http://proxy:3128 HTTP_PROXY=http://proxy:3128 NO_PROXY=localhost") {
		t.Errorf("env %q", env)
	}
	if !strings.Contains(out.String(), "##mz[task.setsecret]T0KEN\n") {
		t.Errorf("token not masked: %q", out.String())
	}
	c.Helm(cmdrun.Cmd{Argv: []string{"list"}})
	if got := strings.Join(f.Last.Argv, " "); got != "helm --kube-as-user=ops --kube-as-group=a --kube-as-group=b list" {
		t.Errorf("helm argv %q", got)
	}
	dir := c.dir
	c.Close()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("Close left %s", dir)
	}
}

func TestOtherSources(t *testing.T) {
	task.Out = io.Discard
	// A connection kubeconfig, with a context and no certificate check: written, flags for both tools.
	setInputs(t, map[string]string{"connection": "dev", "MZ_CONNECTION_CONNECTION_SCHEME": "kubeconfig",
		"MZ_CONNECTION_CONNECTION_AUTH_KUBECONFIG": `{"apiVersion":"v1","kind":"Config","current-context":"x"}`,
		"context": "kind-dev", "validateCerts": "false"})
	f := &Fake{}
	c, err := Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	if _, cfg := kubeconfigOf(t, c, f); cfg["current-context"] != "x" {
		t.Errorf("kubeconfig %v", cfg)
	}
	if got := strings.Join(f.Last.Argv, " "); got != "kubectl --context=kind-dev --insecure-skip-tls-verify=true version" {
		t.Errorf("argv %q", got)
	}
	c.HelmRun(&task.Run{}, "x", cmdrun.Cmd{Argv: []string{"uninstall", "web"}})
	if got := f.Changes[0]; got != "helm --kube-context=kind-dev --kube-insecure-skip-tls-verify=true uninstall web" {
		t.Errorf("helm %q", got)
	}
	c.Close()

	// A kubeconfig file: used where it is and never removed.
	path := filepath.Join(t.TempDir(), "config")
	os.WriteFile(path, []byte("apiVersion: v1\n"), 0o600)
	setInputs(t, map[string]string{"kubeconfig": path})
	f = &Fake{}
	c, err = Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	c.Kubectl(cmdrun.Cmd{Argv: []string{"version"}})
	c.Close()
	if f.Last.Env[0] != "KUBECONFIG="+path || c.dir != "" {
		t.Errorf("env %q dir %q", f.Last.Env, c.dir)
	}
	if _, err := os.Stat(path); err != nil {
		t.Errorf("Close removed the user's kubeconfig: %v", err)
	}

	// host with client certificates from text and a file.
	certFile := filepath.Join(t.TempDir(), "c.pem")
	os.WriteFile(certFile, []byte(caPEM), 0o644)
	setInputs(t, map[string]string{"host": "https://k3s:6443", "clientCert": certFile, "clientKey": keyPEM, "validateCerts": "false"})
	f = &Fake{}
	c, err = Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	_, cfg := kubeconfigOf(t, c, f)
	b, _ := json.Marshal(cfg)
	if s := string(b); !strings.Contains(s, `"client-key-data":"LS0t`) || !strings.Contains(s, `"insecure-skip-tls-verify":true`) || strings.Contains(s, "token") {
		t.Errorf("kubeconfig %s", s)
	}
	if got := strings.Join(f.Last.Argv, " "); got != "kubectl version" {
		t.Errorf("argv %q: the insecure setting belongs in the file", got)
	}
	c.Close()

	// Nothing: the tools' own defaults.
	setInputs(t, nil)
	f = &Fake{}
	c, _ = Open(f.Exec)
	c.Kubectl(cmdrun.Cmd{Argv: []string{"version"}})
	if len(f.Last.Env) != 0 || strings.Join(f.Last.Argv, " ") != "kubectl version" {
		t.Errorf("defaults: %q %q", f.Last.Env, f.Last.Argv)
	}
}

func TestOpenInvalid(t *testing.T) {
	task.Out = io.Discard
	conn := map[string]string{"connection": "prod", "MZ_CONNECTION_CONNECTION_SCHEME": "token",
		"MZ_CONNECTION_CONNECTION_URL": "https://10.0.0.1:6443", "MZ_CONNECTION_CONNECTION_AUTH_TOKEN": "T0KEN"}
	with := func(base map[string]string, kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	cases := []struct {
		in   map[string]string
		want string
	}{
		{with(conn, "kubeconfig", "/etc/x"), "connection cannot go with"},
		{with(conn, "host", "https://h:6443"), "connection cannot go with"},
		{with(conn, "apiKey", "k"), "connection cannot go with"},
		{with(conn, "context", "x"), "context needs a kubeconfig"},
		{with(conn, "MZ_CONNECTION_CONNECTION_SCHEME", "basic"), "auth scheme basic"},
		{with(conn, "MZ_CONNECTION_CONNECTION_SCHEME", "none"), "auth scheme none"},
		{with(conn, "MZ_CONNECTION_CONNECTION_SCHEME", ""), "did not reach the step"},
		{with(conn, "MZ_CONNECTION_CONNECTION_AUTH_TOKEN", ""), "has no token"},
		{with(conn, "MZ_CONNECTION_CONNECTION_URL", "ftp://h"), "URL of the connection"},
		{with(conn, "MZ_CONNECTION_CONNECTION_URL", "http://10.0.0.1:6443"), "is plain http"},
		{with(conn, "MZ_CONNECTION_CONNECTION_URL", "HTTP://10.0.0.1:6443"), "is plain http"},
		{with(conn, "MZ_CONNECTION_CONNECTION_URL", "http://127.0.0.1.example.com:6443"), "is plain http"},
		{map[string]string{"host": "http://h:6443", "apiKey": "S3CRETK"}, "is plain http"},
		{with(conn, "MZ_CONNECTION_CONNECTION_SCHEME", "kubeconfig"), "has no kubeconfig"},
		{map[string]string{"kubeconfig": "/no/such/config"}, "input kubeconfig"},
		{map[string]string{"kubeconfig": "/"}, "input kubeconfig"},
		{map[string]string{"kubeconfig": "/etc/x", "host": "https://h:6443"}, "kubeconfig cannot go with"},
		{map[string]string{"apiKey": "k"}, "need host"},
		{map[string]string{"caCert": caPEM}, "need host"},
		{map[string]string{"host": "h:6443"}, "input host"},
		{map[string]string{"host": "https://u:p@h:6443"}, "input host"},
		{map[string]string{"host": "https://h:6443;echo INJECTED"}, "input host"},
		{map[string]string{"host": "https://h:6443", "clientCert": caPEM}, "go together"},
		{map[string]string{"host": "https://h:6443", "clientKey": keyPEM}, "go together"},
		{map[string]string{"host": "https://h:6443", "caCert": caPEM, "validateCerts": "false"}, "caCert cannot go"},
		{map[string]string{"host": "https://h:6443", "caCert": "/no/ca.pem"}, "input caCert"},
		{map[string]string{"host": "https://h:6443", "caCert": "-----BEGIN"}, "input caCert"},
		{map[string]string{"host": "https://h:6443", "context": "x"}, "context needs a kubeconfig"},
		{map[string]string{"validateCerts": "yes"}, "input validateCerts"},
		{map[string]string{"context": "a\nb"}, "input context"},
		{map[string]string{"proxy": "proxy:3128"}, "input proxy"},
		{map[string]string{"impersonateUser": "-x"}, "impersonateUser"},
		{map[string]string{"impersonateGroups": "admins"}, "needs impersonateUser"},
		{map[string]string{"proxy": "ftp://u:PR0XYPW@p:21"}, "input proxy"},
		{map[string]string{"apiKey": "a\rb", "host": "https://h:6443"}, "input apiKey"},
	}
	for _, tc := range cases {
		setInputs(t, tc.in)
		f := &Fake{}
		_, err := Open(f.Exec)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err %v, want %q", tc.in, err, tc.want)
		}
		if err != nil && (strings.Contains(err.Error(), "T0KEN") || strings.Contains(err.Error(), "S3CRET") || strings.Contains(err.Error(), "PR0XYPW")) {
			t.Errorf("%v: a secret reached the error", tc.in)
		}
		if len(f.Calls) != 0 {
			t.Errorf("%v: calls %q", tc.in, f.Calls)
		}
	}
}

func TestGetAndErrors(t *testing.T) {
	task.Out = io.Discard
	setInputs(t, nil)
	f := &Fake{Reply: func(argv []string) (cmdrun.Result, error) {
		switch argv[3] {
		case "n1":
			return cmdrun.Result{Stdout: `{"metadata":{"name":"n1"}}`}, nil
		case "gone":
			return cmdrun.Result{}, nil
		case "bad":
			return cmdrun.Result{Stdout: "not json"}, nil
		case "down":
			return cmdrun.Result{RC: 1, Stderr: "The connection to the server was refused"}, errors.New("exit 1")
		}
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "kubectl", Err: exec.ErrNotFound}
	}}
	c, _ := Open(f.Exec)
	type obj struct {
		Metadata struct{ Name string }
	}
	if v, found, err := Get[obj](c, "node", "n1"); err != nil || !found || v.Metadata.Name != "n1" {
		t.Errorf("n1: %+v %v %v", v, found, err)
	}
	if f.Calls[0] != "kubectl get node n1 -o json --ignore-not-found" {
		t.Errorf("call %q", f.Calls[0])
	}
	if _, found, err := Get[obj](c, "node", "gone"); err != nil || found {
		t.Errorf("gone: %v %v", found, err)
	}
	if _, _, err := Get[obj](c, "node", "bad"); err == nil {
		t.Error("bad JSON gave no error")
	}
	if _, _, err := Get[obj](c, "node", "down"); err == nil || !strings.Contains(err.Error(), "kubectl get node: The connection") {
		t.Errorf("down: %v", err)
	}
	if _, _, err := Get[obj](c, "node", "nocli"); err == nil || !strings.Contains(err.Error(), "kubectl is not on PATH") {
		t.Errorf("nocli: %v", err)
	}
	r := &task.Run{CheckOnly: true}
	if _, err := c.KubectlRun(r, "patch", cmdrun.Cmd{Argv: []string{"patch"}}); err != nil || !r.Changed || len(f.Changes) != 0 {
		t.Errorf("checkOnly: %v %v %q", err, r.Changed, f.Changes)
	}
	var out bytes.Buffer
	task.Out = &out
	f.Reply = func([]string) (cmdrun.Result, error) {
		task.Log("token: SECRETOUT")
		return cmdrun.Result{}, nil
	}
	if _, err := c.HelmRunQuiet(&task.Run{}, "install", cmdrun.Cmd{Argv: []string{"install"}}); err != nil ||
		strings.Contains(out.String(), "SECRETOUT") || !strings.Contains(out.String(), "Changing: install") || len(f.Changes) != 1 {
		t.Errorf("quiet: %v %q %q", err, out.String(), f.Changes)
	}
	task.Out = io.Discard
	if _, err := c.TempFile("a/b", nil); err == nil {
		t.Error("TempFile took a/b")
	}
}

// Review fixes: the kubeconfig of a connection is not masked whole, helm cannot take the cluster from
// HELM_KUBE* variables, no secret in an Open error, a blank Secret writes nothing, a timeout keeps its reason.
func TestSecretsEnvAndStops(t *testing.T) {
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	setInputs(t, map[string]string{"connection": "dev", "MZ_CONNECTION_CONNECTION_SCHEME": "kubeconfig",
		"MZ_CONNECTION_CONNECTION_AUTH_KUBECONFIG": "apiVersion: v1\nkind: Config\n"})
	f := &Fake{}
	c, err := Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "kind: Config") {
		t.Errorf("the whole kubeconfig was masked: %q", out.String())
	}
	c.Helm(cmdrun.Cmd{Argv: []string{"list"}, Env: []string{"X=1"}})
	env := strings.Join(f.Last.Env, " ")
	if !strings.Contains(env, "HELM_KUBEAPISERVER= HELM_KUBETOKEN=") || !strings.HasSuffix(env, "X=1") {
		t.Errorf("helm env %q", env)
	}
	c.Kubectl(cmdrun.Cmd{Argv: []string{"version"}})
	if strings.Contains(strings.Join(f.Last.Env, " "), "HELM_") {
		t.Errorf("kubectl env %q", f.Last.Env)
	}
	c.Close()
	setInputs(t, nil)
	c, _ = Open(f.Exec)
	if c.Helm(cmdrun.Cmd{Argv: []string{"list"}}); len(f.Last.Env) != 0 {
		t.Errorf("no cluster given, yet helm env %q", f.Last.Env)
	}

	task.Out = io.Discard
	for _, in := range []map[string]string{
		{"host": "https://u:PASSW0RD@h:6443"},
		{"connection": "prod", "MZ_CONNECTION_CONNECTION_SCHEME": "token", "MZ_CONNECTION_CONNECTION_AUTH_TOKEN": "t",
			"MZ_CONNECTION_CONNECTION_URL": "ftp://u:PASSW0RD@h"},
		{"host": "https://h:6443", "clientCert": caPEM, "clientKey": "S3CRETB64KEY"},
	} {
		setInputs(t, in)
		_, err := Open(nil)
		if err == nil || strings.Contains(err.Error(), "PASSW0RD") || strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("%v: err %v", in, err)
		}
	}
	out.Reset()
	task.Out = &out
	Secret(" \n ")
	if out.Len() != 0 {
		t.Errorf("blank Secret wrote %q", out.String())
	}
	task.Out = io.Discard
	setInputs(t, nil)
	f = &Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1, Stderr: "W1226 some note"}, errors.New("the command did not end within 5s and was stopped")
	}}
	c, _ = Open(f.Exec)
	if _, err := c.Kubectl(cmdrun.Cmd{Argv: []string{"wait", "x"}}); err == nil || !strings.Contains(err.Error(), "did not end within 5s") ||
		!strings.Contains(err.Error(), "W1226 some note") {
		t.Errorf("timeout: %v", err)
	}
}

// A registered secret that crosses byte 500 of stderr is replaced whole, and the cut keeps whole runes.
func TestStderrSecretsAndCut(t *testing.T) {
	task.Out = io.Discard
	setInputs(t, nil)
	long := "TOPSECRET-" + strings.Repeat("z", 40)
	Secret(long)
	Secret("TOPSECRET")
	stderr := strings.Repeat("a", 480) + long + strings.Repeat("b", 100)
	f := &Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: stderr}, errors.New("exit 1")
	}}
	c, _ := Open(f.Exec)
	_, err := c.Helm(cmdrun.Cmd{Argv: []string{"list"}})
	if err == nil || strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), "zzz") || !strings.Contains(err.Error(), "a***b") {
		t.Errorf("secret across the cut: %v", err)
	}
	if got := cut(strings.Repeat("a", 499)+"é", 500); got != strings.Repeat("a", 499)+" ..." {
		t.Errorf("cut %q", got)
	}
}
