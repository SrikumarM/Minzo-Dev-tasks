// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

const ls = `{"Current":true,"Description":"Current DOCKER_HOST based configuration","DockerEndpoint":"unix:///var/run/docker.sock","Error":"","Name":"default"}
{"Current":false,"Description":"build box","DockerEndpoint":"tcp://10.0.0.5:2376","Error":"","Name":"build"}
{"Current":false,"Description":"","DockerEndpoint":"tcp://10.0.0.6:2376","Error":"","Name":"lab"}`

var inspect = map[string]string{
	"default": `{"Name":"default","Metadata":{},"Endpoints":{"docker":{"Host":"unix:///var/run/docker.sock","SkipTLSVerify":false}},"TLSMaterial":{},"Storage":{"MetadataPath":"\u003cIN MEMORY\u003e","TLSPath":"\u003cIN MEMORY\u003e"}}`,
	"build":   `{"Name":"build","Metadata":{"Description":"build box"},"Endpoints":{"docker":{"Host":"tcp://10.0.0.5:2376","SkipTLSVerify":false}},"TLSMaterial":{"docker":["ca.pem","cert.pem","key.pem"]},"Storage":{"MetadataPath":"/home/u/.docker/contexts/meta/ab","TLSPath":"/home/u/.docker/contexts/tls/ab"}}`,
	"lab":     `{"Name":"lab","Metadata":{},"Endpoints":{"docker":{"Host":"tcp://10.0.0.6:2376","SkipTLSVerify":true}},"TLSMaterial":{},"Storage":{"MetadataPath":"/home/u/.docker/contexts/meta/cd","TLSPath":"/home/u/.docker/contexts/tls/cd"}}`,
}

func fake() *docker.Fake {
	return &docker.Fake{Reply: func(args []string) (cmdrun.Result, error) {
		switch strings.Join(args[:2], " ") {
		case "context ls":
			return cmdrun.Result{Stdout: ls}, nil
		case "context inspect":
			var parts []string
			for _, n := range args[3:] {
				parts = append(parts, inspect[n])
			}
			return cmdrun.Result{Stdout: "[" + strings.Join(parts, ",") + "]"}, nil
		}
		return cmdrun.Result{RC: 1, Stderr: "unknown command"}, errors.New("exit 1")
	}}
}

// try runs the task and returns the decoded json output (nil when unset), the log and the error.
func try(t *testing.T, f *docker.Fake, in map[string]string) (*result, string, error) {
	t.Helper()
	for _, k := range []string{"NAME", "ONLYCURRENT", "CLICONTEXT", "CHECKONLY"} {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	err := run(f.Exec)
	for _, l := range strings.Split(out.String(), "\n") {
		if v, ok := strings.CutPrefix(l, "##mz[task.setvariable variable=json;isOutput=true]"); ok {
			var r result
			if e := json.Unmarshal([]byte(unescape.Replace(v)), &r); e != nil {
				t.Fatal(e)
			}
			return &r, out.String(), err
		}
	}
	return nil, out.String(), err
}

var unescape = strings.NewReplacer("%3B", ";", "%0D", "\r", "%0A", "\n", "%5D", "]", "%25", "%")

func names(r *result) string {
	var s []string
	for _, c := range r.Contexts {
		s = append(s, c.Name)
	}
	return strings.Join(s, ",")
}

func TestRun(t *testing.T) {
	r, log, err := try(t, fake(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if names(r) != "default,build,lab" || r.CurrentContextName != "default" || !r.Contexts[0].Current || r.Contexts[1].Current {
		t.Fatalf("all: %+v", r)
	}
	if d := r.Contexts[0]; d.MetaPath != "" || d.TLSPath != "" || d.Config.TLS || d.Config.DockerHost != "unix:///var/run/docker.sock" {
		t.Errorf("default: %+v", d)
	}
	b := r.Contexts[1].Config
	if !b.TLS || !b.ValidateCerts || b.CaPath != "/home/u/.docker/contexts/tls/ab/docker/ca.pem" || b.ClientKey != "/home/u/.docker/contexts/tls/ab/docker/key.pem" {
		t.Errorf("build: %+v", b)
	}
	if l := r.Contexts[2].Config; !l.TLS || l.ValidateCerts || l.CaPath != "" {
		t.Errorf("lab, skip verify: %+v", l)
	}
	if !strings.Contains(log, "variable=currentContextName;isOutput=true]default") || !strings.Contains(log, "variable=count;isOutput=true]3") {
		t.Errorf("outputs:\n%s", log)
	}

	f := fake()
	r, _, err = try(t, f, map[string]string{"NAME": "build"})
	if err != nil || names(r) != "build" || f.Calls[1] != "context inspect -- build" {
		t.Errorf("name: %v %+v %q", err, r, f.Calls)
	}
	r, _, err = try(t, fake(), map[string]string{"ONLYCURRENT": "true"})
	if err != nil || names(r) != "default" {
		t.Errorf("only current: %v %+v", err, r)
	}
	r, _, err = try(t, fake(), map[string]string{"ONLYCURRENT": "true", "CLICONTEXT": "lab"})
	if err != nil || names(r) != "lab" || !r.Contexts[0].Current || r.CurrentContextName != "lab" {
		t.Errorf("cliContext: %v %+v", err, r)
	}
}

func TestErrors(t *testing.T) {
	for _, in := range []map[string]string{{"NAME": "gone"}, {"CLICONTEXT": "gone"}} {
		if _, _, err := try(t, fake(), in); err == nil || !strings.Contains(err.Error(), "context gone does not exist") {
			t.Errorf("%v: %v", in, err)
		}
	}
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}}
	if _, _, err := try(t, f, nil); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	f = &docker.Fake{Reply: func([]string) (cmdrun.Result, error) { return cmdrun.Result{Stdout: "not json"}, nil }}
	if _, _, err := try(t, f, nil); err == nil || !strings.Contains(err.Error(), "context list") {
		t.Errorf("bad list: %v", err)
	}
}

// The user part and query of a context's host URL never reach the outputs; a host without them is kept as it is.
func TestHostPasswordHidden(t *testing.T) {
	for host, want := range map[string]string{
		"tcp://u:S3cretPw@10.0.0.7:2376": "tcp://10.0.0.7:2376",
		"ssh://u@10.0.0.7":               "ssh://10.0.0.7",
		"tcp://10.0.0.7:2376?token=Zq9":  "tcp://10.0.0.7:2376",
		"tcp://10.0.0.7:2376":            "tcp://10.0.0.7:2376",
		"unix:///var/run/docker.sock":    "unix:///var/run/docker.sock",
		"tcp://u:p#ss@10.0.0.7:2376":     "(hidden)",
		"tcp://u:1#ss@10.0.0.7:2376":     "(hidden)",
		"npipe:////./pipe/docker_engine": "npipe:////./pipe/docker_engine",
	} {
		var i inspected
		if err := json.Unmarshal([]byte(`{"Name":"p","Endpoints":{"docker":{"Host":"`+host+`"}}}`), &i); err != nil {
			t.Fatal(err)
		}
		if got := describe(i, "").Config.DockerHost; got != want {
			t.Errorf("%s gave %s, want %s", host, got, want)
		}
	}
}
