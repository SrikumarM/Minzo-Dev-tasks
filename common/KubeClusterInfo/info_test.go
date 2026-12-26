// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

var replies = map[string]string{
	"version -o json":                `{"clientVersion":{"gitVersion":"v1.31.4"},"serverVersion":{"major":"1","minor":"31","gitVersion":"v1.31.4+k3s1","platform":"linux/amd64"}}`,
	"get --raw=/api":                 `{"kind":"APIVersions","versions":["v1"]}`,
	"get --raw=/apis":                `{"groups":[{"name":"apps","versions":[{"groupVersion":"apps/v1","version":"v1"}],"preferredVersion":{"groupVersion":"apps/v1"}},{"name":"autoscaling","versions":[{"groupVersion":"autoscaling/v2"},{"groupVersion":"autoscaling/v1"}],"preferredVersion":{"groupVersion":"autoscaling/v2"}},{"name":"metrics.k8s.io","versions":[{"groupVersion":"metrics.k8s.io/v1beta1"}],"preferredVersion":{"groupVersion":"metrics.k8s.io/v1beta1"}},{"name":"bad","versions":[{"groupVersion":"x;echo INJECTED/v1"}]}]}`,
	"get --raw=/api/v1":              `{"groupVersion":"v1","resources":[{"name":"pods","singularName":"pod","namespaced":true,"kind":"Pod","shortNames":["po"],"categories":["all"]},{"name":"pods/log","kind":"Pod","namespaced":true},{"name":"nodes","singularName":"node","namespaced":false,"kind":"Node","shortNames":["no"]}]}`,
	"get --raw=/apis/apps/v1":        `{"groupVersion":"apps/v1","resources":[{"name":"deployments","singularName":"deployment","namespaced":true,"kind":"Deployment","shortNames":["deploy"],"categories":["all"]}]}`,
	"get --raw=/apis/autoscaling/v2": `{"resources":[{"name":"horizontalpodautoscalers","singularName":"horizontalpodautoscaler","namespaced":true,"kind":"HorizontalPodAutoscaler"}]}`,
	"get --raw=/apis/autoscaling/v1": `{"resources":[{"name":"horizontalpodautoscalers","singularName":"horizontalpodautoscaler","namespaced":true,"kind":"HorizontalPodAutoscaler"}]}`,
	"config view --minify -o json":   `{"clusters":[{"name":"default","cluster":{"server":"https://127.0.0.1:6443","proxy-url":"http://u:pw-secret@proxy:3128/?key=q-secret","certificate-authority-data":"DATA+OMITTED"}}],"users":[{"name":"default","user":{"token":"REDACTED"}}]}`,
}

func fake() *kube.Fake {
	return &kube.Fake{Reply: func(argv []string) (cmdrun.Result, error) {
		argv = argv[1:]
		for len(argv) > 0 && strings.HasPrefix(argv[0], "--as") { // the client's impersonation flags
			argv = argv[1:]
		}
		if out, ok := replies[strings.Join(argv, " ")]; ok {
			return cmdrun.Result{Stdout: out}, nil
		}
		return cmdrun.Result{RC: 1, Stderr: "Error from server (ServiceUnavailable): the server is currently unable to handle the request"}, errors.New("exit 1")
	}}
}

var inputs = []string{"CONNECTION", "KUBECONFIG", "CONTEXT", "HOST", "APIKEY", "CACERT", "CLIENTCERT", "CLIENTKEY",
	"VALIDATECERTS", "PROXY", "NOPROXY", "IMPERSONATEUSER", "IMPERSONATEGROUPS", "CHECKONLY"}

func try(t *testing.T, f *kube.Fake, in map[string]string) (string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	err := run(f.Exec)
	return out.String(), err
}

func output(log, name string) string {
	for _, l := range strings.Split(log, "\n") {
		if v, ok := strings.CutPrefix(l, "##mz[task.setvariable variable="+name+";isOutput=true]"); ok {
			return v
		}
	}
	return ""
}

func TestRun(t *testing.T) {
	f := fake()
	log, err := try(t, f, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Changes) != 0 {
		t.Errorf("changes %q", f.Changes)
	}
	if output(log, "clientVersion") != "v1.31.4" || output(log, "serverVersion") != "v1.31.4+k3s1" || output(log, "host") != "https://127.0.0.1:6443" {
		t.Errorf("scalars:\n%s", log)
	}
	if !strings.Contains(log, "Skipped the API group version metrics.k8s.io/v1beta1") || !strings.Contains(log, `Skipped the API group version "x%3Becho INJECTED/v1"`) {
		t.Errorf("warnings:\n%s", log)
	}
	for _, c := range f.Calls {
		if strings.Contains(c, "INJECTED") {
			t.Errorf("a bad group version reached kubectl: %s", c)
		}
	}
	data, err := os.ReadFile(output(log, "resultFile"))
	if err != nil {
		t.Fatal(err)
	}
	var res result
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatal(err)
	}
	pod, ok := res.Apis["v1"]["Pod"]
	if !ok || pod.Name != "pods" || !pod.Namespaced || !pod.Preferred || pod.ShortNames[0] != "po" || len(res.Apis["v1"]) != 2 {
		t.Errorf("v1: %+v", res.Apis["v1"])
	}
	if !res.Apis["autoscaling/v2"]["HorizontalPodAutoscaler"].Preferred || res.Apis["autoscaling/v1"]["HorizontalPodAutoscaler"].Preferred {
		t.Errorf("preferred: %+v", res.Apis)
	}
	if res.Apis["apps/v1"]["Deployment"].Categories == nil || res.Apis["v1"]["Node"].Categories == nil {
		t.Error("categories null instead of []")
	}
	if _, ok := res.Apis["metrics.k8s.io/v1beta1"]; ok {
		t.Error("a failed group is in the result")
	}
	if strings.Contains(string(data), "REDACTED") || strings.Contains(string(data), "OMITTED") || strings.Contains(string(data), "secret") ||
		res.Connection["server"] != "https://127.0.0.1:6443" || res.Connection["proxy-url"] != "http://proxy:3128/" {
		t.Errorf("connection: %v", res.Connection)
	}
	if !strings.Contains(string(res.Version.Server), `"platform":"linux/amd64"`) {
		t.Errorf("server version: %s", res.Version.Server)
	}
	if output(log, "json") == "" {
		t.Error("no json output for a small result")
	}
}

// A credential in a URL can be the user name or the query, not only the password.
func TestBare(t *testing.T) {
	for in, want := range map[string]string{
		"http://tok-secret@proxy:3128":           "http://proxy:3128",
		"https://u:pw-secret@h:6443/k8s?x=1#f":   "https://h:6443/k8s",
		"https://h:6443?access_token=tok-secret": "https://h:6443",
		"socks5://tok-secret@proxy:1080":         "socks5://proxy:1080",
		"u:pw-secret@proxy:3128":                 "",
		"https://u:pw%zz@h":                      "",
		"https://10.0.0.1:6443":                  "https://10.0.0.1:6443",
		"host:6443":                              "host:6443",
	} {
		if got := bare(in); got != want {
			t.Errorf("bare(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestErrors(t *testing.T) {
	// No server: kubectl version fails, the step fails.
	f := &kube.Fake{Reply: func(argv []string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stdout: `{"clientVersion":{}}`, Stderr: "The connection to the server localhost:8080 was refused"}, errors.New("exit 1")
	}}
	if _, err := try(t, f, nil); err == nil || !strings.Contains(err.Error(), "was refused") {
		t.Errorf("no server: %v", err)
	}
	f = &kube.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "kubectl", Err: exec.ErrNotFound}
	}}
	if _, err := try(t, f, nil); err == nil || !strings.Contains(err.Error(), "kubectl is not on PATH") {
		t.Errorf("no kubectl: %v", err)
	}
	// /apis failing fails the step: the result would be missing most of the cluster.
	f = fake()
	get := f.Reply
	f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[len(argv)-1] == "--raw=/apis" {
			return cmdrun.Result{RC: 1, Stderr: "forbidden"}, errors.New("exit 1")
		}
		return get(argv)
	}
	if _, err := try(t, f, nil); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("apis: %v", err)
	}
	// config view failing (in-cluster account) only leaves host empty.
	f = fake()
	get = f.Reply
	f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[1] == "config" {
			return cmdrun.Result{RC: 1}, errors.New("exit 1")
		}
		return get(argv)
	}
	if log, err := try(t, f, nil); err != nil || output(log, "serverVersion") == "" {
		t.Errorf("config view: %v", err)
	}
	// Bad JSON from kubectl version.
	f = &kube.Fake{Reply: func([]string) (cmdrun.Result, error) { return cmdrun.Result{Stdout: "nope"}, nil }}
	if _, err := try(t, f, nil); err == nil || !strings.Contains(err.Error(), "no server version") {
		t.Errorf("bad version: %v", err)
	}
}

// The cluster inputs reach kubectl as flags and environment.
func TestClusterInputs(t *testing.T) {
	f := fake()
	if _, err := try(t, f, map[string]string{"HOST": "https://10.0.0.1:6443", "APIKEY": "s3cret", "VALIDATECERTS": "false",
		"IMPERSONATEUSER": "jane", "IMPERSONATEGROUPS": "ops"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(f.Calls[0], "kubectl --as=jane --as-group=ops version") || strings.Contains(strings.Join(f.Calls, " "), "s3cret") {
		t.Errorf("calls %q", f.Calls)
	}
}
