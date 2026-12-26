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

const appTasks = `{"CurrentState":"Running 2 minutes ago","DesiredState":"Running","Error":"","ID":"q1w2e3","Image":"nginx:1","Name":"app_web.1","Node":"node1","Ports":""}
{"CurrentState":"Shutdown 5 minutes ago","DesiredState":"Shutdown","Error":"task: non-zero exit (1)","ID":"r4t5y6","Image":"nginx:1","Name":"app_web.1","Node":"node1","Ports":""}
`

// fake answers stack ps: app has two tasks, anything else is missing; mode is "down", "manager" or "".
func fake(mode string) *docker.Fake {
	return &docker.Fake{Reply: func(args []string) (cmdrun.Result, error) {
		fail := func(msg string) (cmdrun.Result, error) {
			return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
		}
		switch {
		case mode == "down":
			return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
		case mode == "manager":
			return fail("Error response from daemon: This node is not a swarm manager.")
		case strings.Join(args[len(args)-6:len(args)-1], " ") != "stack ps --no-trunc --format={{json .}} --":
			return fail("unknown command")
		case args[len(args)-1] == "app":
			return cmdrun.Result{Stdout: appTasks}, nil
		}
		return fail("nothing found in stack: " + args[len(args)-1])
	}}
}

var inputs = []string{"NAME", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// try runs the task with the inputs and returns the log and the error.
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
	f := fake("")
	log, err := try(t, f, map[string]string{"NAME": "app"})
	if err != nil {
		t.Fatal(err)
	}
	if output(log, "exists") != "true" || output(log, "count") != "2" || !strings.Contains(output(log, "json"), `"Error":"task: non-zero exit (1)"`) {
		t.Errorf("outputs:\n%s", log)
	}
	b, err := os.ReadFile(output(log, "resultFile"))
	if err != nil || !strings.HasPrefix(string(b), `[{"CurrentState":"Running 2 minutes ago"`) {
		t.Errorf("result file %q %v", b, err)
	}
	if len(f.Changes) != 0 {
		t.Errorf("changes %q", f.Changes)
	}

	log, err = try(t, f, map[string]string{"NAME": "gone"})
	if err != nil || output(log, "exists") != "false" || output(log, "count") != "0" || output(log, "json") != "[]" {
		t.Errorf("missing stack: %v\n%s", err, log)
	}
}

func TestErrors(t *testing.T) {
	for mode, want := range map[string]string{"down": "Cannot connect", "manager": "not a swarm manager"} {
		if _, err := try(t, fake(mode), map[string]string{"NAME": "app"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", mode, err)
		}
	}
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}}
	if _, err := try(t, f, map[string]string{"NAME": "app"}); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	f = &docker.Fake{Reply: func([]string) (cmdrun.Result, error) { return cmdrun.Result{Stdout: "not json\n"}, nil }}
	if _, err := try(t, f, map[string]string{"NAME": "app"}); err == nil || !strings.Contains(err.Error(), "not JSON") {
		t.Errorf("bad output: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	f := fake("")
	if _, err := try(t, f, map[string]string{"NAME": "app", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "DEBUG": "true"}); err != nil {
		t.Fatal(err)
	}
	if got := f.Calls[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= --debug stack ps --no-trunc --format={{json .}} -- app" {
		t.Errorf("call %q", got)
	}
}
