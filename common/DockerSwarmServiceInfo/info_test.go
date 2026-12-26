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

const webService = `[{"ID":"k2l7xq9","Version":{"Index":21},"Spec":{"Name":"web","Labels":{"team":"web"},"TaskTemplate":{"ContainerSpec":{"Image":"nginx:1.27","Env":["TOKEN=s3cr3t-now","MODE=prod"]},"LogDriver":{"Name":"splunk","Options":{"splunk-token":"tok-s3cr3t","splunk-url":"https://logs"}}},"Mode":{"Replicated":{"Replicas":2}}},` +
	`"PreviousSpec":{"Name":"web","TaskTemplate":{"ContainerSpec":{"Image":"nginx:1.26","Env":["TOKEN=s3cr3t-old"]}}},"Endpoint":{"Spec":{}}}]`

// fake answers service inspect: web (or its ID start k2l7) exists, anything else is missing. fail, when
// set, is every command's error.
func fake(failMsg string) *docker.Fake {
	return &docker.Fake{Reply: func(args []string) (cmdrun.Result, error) {
		fail := func(msg string) (cmdrun.Result, error) {
			return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
		}
		if failMsg != "" {
			return fail(failMsg)
		}
		if strings.Join(args[len(args)-4:len(args)-1], " ") != "service inspect --" {
			return fail("unknown command")
		}
		if n := args[len(args)-1]; n == "web" || strings.HasPrefix("k2l7xq9", n) {
			return cmdrun.Result{Stdout: webService}, nil
		}
		return fail("Error: no such service: " + args[len(args)-1])
	}}
}

var inputs = []string{"NAME", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG", "CHECKONLY"}

// try runs the task with the inputs and returns the log and the error.
func try(t testing.TB, f *docker.Fake, in map[string]string) (string, error) {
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
	f := fake("")
	log, err := try(t, f, map[string]string{"NAME": "web", "CHECKONLY": "true"})
	if err != nil {
		t.Fatal(err)
	}
	js := output(log, "json")
	if output(log, "exists") != "true" || !strings.Contains(js, `"ID":"k2l7xq9"`) || len(f.Changes) != 0 {
		t.Errorf("found: changes %q\n%s", f.Changes, log)
	}
	if strings.Contains(log, "s3cr3t") || !strings.Contains(js, `"TOKEN=(hidden)","MODE=(hidden)"`) || !strings.Contains(js, `"splunk-url":"(hidden)"`) {
		t.Errorf("env values not hidden:\n%s", log)
	}
	b, err := os.ReadFile(output(log, "resultFile"))
	if err != nil || strings.Contains(string(b), "s3cr3t") || !strings.Contains(string(b), `"Replicas":2`) {
		t.Errorf("result file: %v %s", err, b)
	}
	log, err = try(t, f, map[string]string{"NAME": "other"})
	if err != nil || output(log, "exists") != "false" || output(log, "json") != "null" {
		t.Errorf("missing: %v\n%s", err, log)
	}
	if log, err = try(t, f, map[string]string{"NAME": "k2l7xq9"}); err != nil || output(log, "exists") != "true" {
		t.Errorf("by ID: %v\n%s", err, log)
	}
	// Docker also answers an ID prefix: that is not the service named.
	if log, err = try(t, f, map[string]string{"NAME": "k2l7"}); err != nil || output(log, "exists") != "false" || output(log, "json") != "null" {
		t.Errorf("by ID prefix: %v\n%s", err, log)
	}
}

// Every driver option value, command words after the program, credential-like labels and URL users and
// queries are hidden, in Spec and PreviousSpec alike.
func TestCredentialsHidden(t *testing.T) {
	svc := `[{"ID":"x1","Spec":{"Name":"web","Labels":{"team":"web","basicauth":"HASH1","hook":"https://u:URLPW@h/x","hook2":"https://h/x?sig=QSIG2"},
"TaskTemplate":{"ContainerSpec":{"Image":"redis:7","Command":["redis-server","--requirepass","CMDPW"],"Args":["ARGPW1","--db-password=ARGPW"],
"Labels":{"x.token":"CLTOK"},"Healthcheck":{"Test":["CMD-SHELL","curl -u a:HCPW http://h/"]},
"Mounts":[{"Type":"volume","Target":"/d","VolumeOptions":{"DriverConfig":{"Name":"local","Options":{"o":"addr=x,VOLPW"}}}}]},
"PluginSpec":{"Env":["P=PLUGENV"]},"Networks":[{"Target":"n1","DriverOpts":{"k":"NETOPT"}}],
"LogDriver":{"Name":"loki","Options":{"loki-url":"https://u:LOKIKEY@logs/push"}}}},
"PreviousSpec":{"Name":"web","TaskTemplate":{"ContainerSpec":{"Args":["--old=PREVARG"]}}},
"Endpoint":{"VirtualIPs":[{"Addr":"https://u:EPPW@h/?sig=QSIG"}]}}]`
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) { return cmdrun.Result{Stdout: svc}, nil }}
	log, err := try(t, f, map[string]string{"NAME": "web"})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"HASH1", "URLPW", "CMDPW", "ARGPW", "CLTOK", "HCPW", "VOLPW", "PLUGENV", "NETOPT", "LOKIKEY", "PREVARG", "EPPW", "QSIG", "QSIG2"} {
		if strings.Contains(log, s) {
			t.Errorf("the output shows %s:\n%s", s, log)
		}
	}
	for _, s := range []string{`"team":"web"`, `"redis-server"`, `"CMD-SHELL"`, `"https://h/"`} {
		if !strings.Contains(output(log, "json"), s) {
			t.Errorf("json lacks %s: %s", s, output(log, "json"))
		}
	}
}

func TestErrors(t *testing.T) {
	for _, msg := range []string{"Cannot connect to the Docker daemon at unix:///var/run/docker.sock",
		"Error response from daemon: This node is not a swarm manager. Use \"docker swarm init\" or \"docker swarm join\" to connect this node to swarm and try again."} {
		if _, err := try(t, fake(msg), map[string]string{"NAME": "web"}); err == nil || !strings.Contains(err.Error(), msg[:20]) {
			t.Errorf("%s: %v", msg, err)
		}
	}
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}}
	if _, err := try(t, f, map[string]string{"NAME": "web"}); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	f = fake("")
	if _, err := try(t, f, map[string]string{"NAME": "web", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true"}); err != nil || f.Calls[0] != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= service inspect -- web" {
		t.Errorf("daemon inputs: %v %q", err, f.Calls)
	}
}
