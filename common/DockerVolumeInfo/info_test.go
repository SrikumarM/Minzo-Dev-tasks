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

const dataVolume = `[{"CreatedAt":"2026-12-26T10:00:00Z","Driver":"local","Labels":{"app":"web"},"Mountpoint":"/var/lib/docker/volumes/data/_data","Name":"data","Options":null,"Scope":"local"}]`

// fake answers volume inspect: data exists, anything else is missing; down is a stopped daemon.
func fake(down bool) *docker.Fake {
	return &docker.Fake{Reply: func(args []string) (cmdrun.Result, error) {
		fail := func(msg string) (cmdrun.Result, error) {
			return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
		}
		if down {
			return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
		}
		if strings.Join(args[len(args)-4:len(args)-1], " ") != "volume inspect --" {
			return fail("unknown command")
		}
		if args[len(args)-1] == "data" {
			return cmdrun.Result{Stdout: dataVolume}, nil
		}
		return fail("Error response from daemon: get " + args[len(args)-1] + ": no such volume")
	}}
}

var inputs = []string{"NAME", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG", "CHECKONLY"}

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
			return v
		}
	}
	return "<unset>"
}

func TestRun(t *testing.T) {
	f := fake(false)
	log, err := try(t, f, map[string]string{"NAME": "data", "CHECKONLY": "true"})
	if err != nil {
		t.Fatal(err)
	}
	if output(log, "exists") != "true" || !strings.HasPrefix(output(log, "json"), `{"CreatedAt":"2026-12-26T10:00:00Z","Driver":"local"`) || len(f.Changes) != 0 {
		t.Errorf("found: changes %q\n%s", f.Changes, log)
	}
	b, err := os.ReadFile(output(log, "resultFile"))
	if err != nil || !strings.Contains(string(b), `"Mountpoint":"/var/lib/docker/volumes/data/_data"`) {
		t.Errorf("result file: %v %s", err, b)
	}
	log, err = try(t, f, map[string]string{"NAME": "other"})
	if err != nil || output(log, "exists") != "false" || output(log, "json") != "null" {
		t.Errorf("missing: %v\n%s", err, log)
	}
}

func TestErrors(t *testing.T) {
	if _, err := try(t, fake(true), map[string]string{"NAME": "data"}); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}}
	if _, err := try(t, f, map[string]string{"NAME": "data"}); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	f = fake(false)
	if _, err := try(t, f, map[string]string{"NAME": "data", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true"}); err != nil || f.Calls[0] != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= volume inspect -- data" {
		t.Errorf("daemon inputs: %v %q", err, f.Calls)
	}
}

// A credential in the volume's options, in any form, or in a label never reaches the json output or the
// result file: every option value is hidden, and labels that look like a credential.
func TestSecretOptionHidden(t *testing.T) {
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{Stdout: `[{"Driver":"local","Name":"share","Labels":{"app":"web","src":"https://u:S3cretPw@git.example.com"},` +
			`"Options":{"device":"//h/s","o":"username=u,password=S3cretPw","share":"https://svc:S3cretPw@storage.example.com","type":"cifs"}}]`}, nil
	}}
	log, err := try(t, f, map[string]string{"NAME": "share"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(output(log, "resultFile"))
	if err != nil || strings.Contains(log, "S3cretPw") || strings.Contains(string(b), "S3cretPw") {
		t.Errorf("password leaked: %v\n%s\n%s", err, log, b)
	}
	if want := `{"Driver":"local","Labels":{"app":"web","src":"(hidden)"},"Name":"share","Options":{"device":"(hidden)","o":"(hidden)","share":"(hidden)","type":"(hidden)"}}`; output(log, "json") != want {
		t.Errorf("json %s, want %s", output(log, "json"), want)
	}
}
