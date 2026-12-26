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

const webJSON = `[{"Id":"abc123","Name":"/web","Path":"redis-server","Args":["--requirepass","s3cr3t-arg"],
"State":{"Running":true,"Health":{"Status":"healthy","Log":[{"ExitCode":0,"Output":"s3cr3t-probe"}]}},
"Config":{"Image":"nginx","Env":["DB_PASSWORD=s3cr3t-env"],"Entrypoint":["docker-entrypoint.sh","s3cr3t-ep"],"Cmd":["s3cr3t-cmd"],
"Healthcheck":{"Test":["CMD-SHELL","redis-cli -a s3cr3t-hc ping"]},"Labels":{"app":"web","db.token":"s3cr3t-label","src":"https://u:s3cr3t-url@git.example.com"}},
"HostConfig":{"Memory":1073741824,"LogConfig":{"Type":"splunk","Config":{"splunk-token":"s3cr3t-log"}},"StorageOpt":{"size":"s3cr3t-storage"},
"Mounts":[{"Type":"volume","VolumeOptions":{"Labels":{"k":"pass=s3cr3t-vl"},"DriverConfig":{"Options":{"o":"password=s3cr3t-mount"}}}}]},
"NetworkSettings":{"Networks":{"app":{"DriverOpts":{"k":"s3cr3t-net"}}}}}]`

// fakeDaemon knows one container, web, unless down.
func fakeDaemon(down bool) *docker.Fake {
	return &docker.Fake{Reply: func(args []string) (cmdrun.Result, error) {
		fail := func(msg string) (cmdrun.Result, error) {
			return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
		}
		if down {
			return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
		}
		if strings.Join(args, " ") == "container inspect -- web" {
			return cmdrun.Result{Stdout: webJSON}, nil
		}
		return fail("Error: No such container: " + args[len(args)-1])
	}}
}

func try(t *testing.T, f *docker.Fake, in map[string]string) (string, error) {
	t.Helper()
	for _, k := range []string{"NAME", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"} {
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

func TestExists(t *testing.T) {
	f := fakeDaemon(false)
	log, err := try(t, f, map[string]string{"NAME": "web"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "variable=exists;isOutput=true]true") || !strings.Contains(log, `variable=json;isOutput=true]{`) ||
		!strings.Contains(log, `"Id":"abc123"`) || !strings.Contains(log, `"DB_PASSWORD=(hidden)"`) || !strings.Contains(log, `"Memory":1073741824`) {
		t.Errorf("outputs missing:\n%s", log)
	}
	for _, want := range []string{`"Path":"redis-server"`, `"Entrypoint":["docker-entrypoint.sh","(hidden)"`, `"Cmd":["(hidden)"`,
		`"Args":["(hidden)","(hidden)"`, `"Test":["CMD-SHELL","(hidden)"`, `"app":"web"`, `"Output":"(hidden)"`} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %s:\n%s", want, log)
		}
	}
	// Env values, driver options, command arguments, health checks and credential-like labels can be
	// credentials: no output or file may hold them.
	if strings.Contains(log, "s3cr3t") {
		t.Errorf("a secret reached the outputs:\n%s", log)
	}
	if len(f.Changes) != 0 || len(f.Calls) != 1 {
		t.Errorf("calls %q changes %q", f.Calls, f.Changes)
	}
	file := log[strings.Index(log, "variable=resultFile;isOutput=true]")+len("variable=resultFile;isOutput=true]"):]
	file = file[:strings.IndexByte(file, '\n')]
	if b, err := os.ReadFile(file); err != nil || !strings.Contains(string(b), `"Id":"abc123"`) || strings.Contains(string(b), "s3cr3t") {
		t.Errorf("result file %s: %q %v", file, b, err)
	}
}

func TestMissing(t *testing.T) {
	log, err := try(t, fakeDaemon(false), map[string]string{"NAME": "db"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "variable=exists;isOutput=true]false") || !strings.Contains(log, "variable=json;isOutput=true]null") {
		t.Errorf("outputs missing:\n%s", log)
	}
}

func TestErrors(t *testing.T) {
	if _, err := try(t, fakeDaemon(true), map[string]string{"NAME": "web"}); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}}
	if _, err := try(t, f, map[string]string{"NAME": "web"}); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	f = fakeDaemon(false)
	if _, err := try(t, f, map[string]string{"NAME": "web", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true"}); err != nil || f.Calls[0] != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= container inspect -- web" {
		t.Errorf("daemon inputs: %v %q", err, f.Calls)
	}
}
