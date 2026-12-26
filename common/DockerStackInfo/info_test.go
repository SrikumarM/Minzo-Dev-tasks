// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

const stacks = `{"Name":"app","Namespace":"","Orchestrator":"Swarm","Services":"2"}
{"Name":"db","Namespace":"","Orchestrator":"Swarm","Services":"1"}
`

// fake answers stack ls with out; mode "down" or "manager" fails as a stopped daemon or a worker node.
func fake(mode, out string) *docker.Fake {
	return &docker.Fake{Reply: func(args []string) (cmdrun.Result, error) {
		fail := func(msg string) (cmdrun.Result, error) {
			return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
		}
		switch {
		case mode == "down":
			return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
		case mode == "manager":
			return fail("Error response from daemon: This node is not a swarm manager.")
		case strings.Join(args[len(args)-3:], " ") != "stack ls --format={{json .}}":
			return fail("unknown command")
		}
		return cmdrun.Result{Stdout: out}, nil
	}}
}

var inputs = []string{"DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

func try(t *testing.T, f *docker.Fake, in map[string]string) (string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	err := run(f.Exec)
	return out.String(), err
}

func output(log, name string) string {
	for _, l := range strings.Split(log, "\n") {
		if v, ok := strings.CutPrefix(l, "##mz[task.setvariable variable="+name+";isOutput=true]"); ok {
			return strings.NewReplacer("%5D", "]", "%3B", ";", "%25", "%").Replace(v)
		}
	}
	return "<unset>"
}

func TestInfo(t *testing.T) {
	f := fake("", stacks)
	log, err := try(t, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"Name":"app","Namespace":"","Orchestrator":"Swarm","Services":"2"},{"Name":"db","Namespace":"","Orchestrator":"Swarm","Services":"1"}]`
	if output(log, "count") != "2" || output(log, "json") != want {
		t.Errorf("outputs:\n%s", log)
	}
	if b, err := os.ReadFile(output(log, "resultFile")); err != nil || string(b) != want {
		t.Errorf("result file %q %v", b, err)
	}
	if len(f.Changes) != 0 {
		t.Errorf("changes %q", f.Changes)
	}
	if log, err := try(t, fake("", ""), nil); err != nil || output(log, "count") != "0" || output(log, "json") != "[]" {
		t.Errorf("no stacks: %v\n%s", err, log)
	}
}

func TestErrors(t *testing.T) {
	for mode, want := range map[string]string{"down": "Cannot connect", "manager": "not a swarm manager"} {
		if _, err := try(t, fake(mode, ""), nil); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", mode, err)
		}
	}
	if _, err := try(t, fake("", "Name Services\napp 2\n"), nil); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Errorf("bad output: %v", err)
	}
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}}
	if _, err := try(t, f, nil); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	f := fake("", stacks)
	if _, err := try(t, f, map[string]string{"DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "30"}); err != nil {
		t.Fatal(err)
	}
	if got := f.Calls[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= stack ls --format={{json .}}" || f.Last.Timeout.Seconds() != 30 {
		t.Errorf("call %q timeout %v", got, f.Last.Timeout)
	}
}
