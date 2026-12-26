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

const webNetwork = `[{"Name":"web","Id":"8e2c9f0a1b2c","Scope":"local","Driver":"bridge","EnableIPv6":false,"IPAM":{"Driver":"default","Options":{},"Config":[{"Subnet":"172.20.0.0/16","Gateway":"172.20.0.1"}]},"Internal":false,"Attachable":false,"Containers":{"aa11":{"Name":"app","IPv4Address":"172.20.0.2/16"}},"Options":{},"Labels":{"app":"web"}}]`

// fake answers network inspect: web (or its ID start 8e2c) exists, anything else is missing; down is a stopped daemon.
func fake(down bool) *docker.Fake {
	return &docker.Fake{Reply: func(args []string) (cmdrun.Result, error) {
		fail := func(msg string) (cmdrun.Result, error) {
			return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
		}
		if down {
			return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
		}
		if strings.Join(args[len(args)-4:len(args)-1], " ") != "network inspect --" {
			return fail("unknown command")
		}
		if n := args[len(args)-1]; n == "web" || n == "8e2c" {
			return cmdrun.Result{Stdout: webNetwork}, nil
		}
		return fail("Error response from daemon: network " + args[len(args)-1] + " not found")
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
	log, err := try(t, f, map[string]string{"NAME": "web", "CHECKONLY": "true"})
	if err != nil {
		t.Fatal(err)
	}
	if output(log, "exists") != "true" || !strings.HasPrefix(output(log, "json"), `{"Name":"web","Id":"8e2c9f0a1b2c"`) || len(f.Changes) != 0 {
		t.Errorf("found: changes %q\n%s", f.Changes, log)
	}
	b, err := os.ReadFile(output(log, "resultFile"))
	if err != nil || !strings.Contains(string(b), `"Containers":{"aa11":{"Name":"app"`) {
		t.Errorf("result file: %v %s", err, b)
	}
	log, err = try(t, f, map[string]string{"NAME": "other"})
	if err != nil || output(log, "exists") != "false" || output(log, "json") != "null" {
		t.Errorf("missing: %v\n%s", err, log)
	}
}

func TestErrors(t *testing.T) {
	if _, err := try(t, fake(true), map[string]string{"NAME": "web"}); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}}
	if _, err := try(t, f, map[string]string{"NAME": "web"}); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	f = fake(false)
	if _, err := try(t, f, map[string]string{"NAME": "web", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true"}); err != nil || f.Calls[0] != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= network inspect -- web" {
		t.Errorf("daemon inputs: %v %q", err, f.Calls)
	}
}

func TestByID(t *testing.T) {
	log, err := try(t, fake(false), map[string]string{"NAME": "8e2c"})
	if err != nil || output(log, "exists") != "true" {
		t.Errorf("by ID: %v\n%s", err, log)
	}
}

// A credential in a driver or IPAM driver option, in any form, or in a label never reaches the json output
// or the result file: every option value is hidden, and labels that look like a credential.
func TestSecretOptionHidden(t *testing.T) {
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{Stdout: `[{"Name":"web","IPAM":{"Options":{"api-token":"S3cretPw","ipam.url":"https://u:S3cretPw@ipam.example.com"}},` +
			`"Options":{"auth":"S3cretPw","mtu":"1400","peer":"S3cretPw"},"Labels":{"app":"web","db.password":"S3cretPw"}}]`}, nil
	}}
	log, err := try(t, f, map[string]string{"NAME": "web"})
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(output(log, "resultFile"))
	if err != nil || strings.Contains(log, "S3cretPw") || strings.Contains(string(b), "S3cretPw") || !strings.Contains(string(b), `"mtu":"(hidden)"`) ||
		!strings.Contains(string(b), `"app":"web"`) {
		t.Errorf("password leaked or label lost: %v\n%s\n%s", err, log, b)
	}
}
