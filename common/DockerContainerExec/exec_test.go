// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

var allInputs = []string{"CONTAINER", "ARGV", "COMMAND", "CHDIR", "ENV", "USER", "STDIN", "STDINADDNEWLINE", "STRIPEMPTYENDS", "TTY", "DETACH",
	"DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// daemon fakes docker exec: the container web runs, stopped is stopped, anything else is missing.
type daemon struct {
	f       docker.Fake
	envFile string // what the --env-file held while the command ran
	rc      int
}

func newDaemon() *daemon {
	d := &daemon{}
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		for _, a := range args {
			if p, ok := strings.CutPrefix(a, "--env-file="); ok {
				b, _ := os.ReadFile(p)
				d.envFile = string(b)
			}
		}
		i := 0
		for i < len(args) && args[i] != "--" {
			i++
		}
		switch name := args[i+1]; name {
		case "web":
		case "stopped":
			return cmdrun.Result{RC: 1, Stderr: "Error response from daemon: container stopped is not running"}, errors.New("the command exited with code 1")
		default:
			return cmdrun.Result{RC: 1, Stderr: "Error response from daemon: No such container: " + name}, errors.New("the command exited with code 1")
		}
		if d.rc != 0 {
			return cmdrun.Result{RC: d.rc, Stdout: "partial", Stderr: "boom"}, errors.New("the command exited")
		}
		return cmdrun.Result{Stdout: "out\n\n", Stderr: "err"}, nil
	}
	return d
}

func try(t *testing.T, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range allInputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, d.f.Exec)
	return r, out.String(), err
}

func TestRun(t *testing.T) {
	tests := []struct {
		name  string
		in    map[string]string
		calls string
		stdin string
	}{
		{"argv", map[string]string{"CONTAINER": "web", "ARGV": "ls\n-la\n\n/a b\r\n"}, "exec -- web ls -la /a b", ""},
		{"command split", map[string]string{"CONTAINER": "web", "COMMAND": `sh -c 'echo $HOME; ls' "a \"b\"" c\ d`}, "exec -- web sh -c echo $HOME; ls a \"b\" c d", ""},
		{"all flags", map[string]string{"CONTAINER": "web", "COMMAND": "id", "CHDIR": "/srv", "USER": "1000:1000", "TTY": "true"},
			"exec --tty --workdir=/srv --user=1000:1000 -- web id", ""},
		{"stdin", map[string]string{"CONTAINER": "web", "COMMAND": "cat", "STDIN": "  hello\n\n"}, "exec --interactive -- web cat", "  hello\n"},
		{"stdin no newline", map[string]string{"CONTAINER": "web", "COMMAND": "cat", "STDIN": "hi", "STDINADDNEWLINE": "false"}, "exec --interactive -- web cat", "hi"},
		{"detach", map[string]string{"CONTAINER": "web", "COMMAND": "sleep 60", "DETACH": "true"}, "exec --detach -- web sleep 60", ""},
		{"windows chdir", map[string]string{"CONTAINER": "web", "COMMAND": "dir", "CHDIR": `C:\app`}, `exec --workdir=C:\app -- web dir`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon()
			r, log, err := try(t, d, tc.in, false)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(d.f.Changes, "|"); got != tc.calls || !r.Changed || d.f.Last.Stdin != tc.stdin {
				t.Errorf("changes %q changed %v stdin %q, want %q %q", got, r.Changed, d.f.Last.Stdin, tc.calls, tc.stdin)
			}
			if tc.in["DETACH"] == "true" {
				if strings.Contains(log, "variable=rc") {
					t.Errorf("detach set rc:\n%s", log)
				}
			} else if !strings.Contains(log, "variable=rc;isOutput=true]0") || !strings.Contains(log, "variable=stdout;isOutput=true]out%0A%0A") {
				t.Errorf("outputs:\n%s", log)
			}
		})
	}
}

func TestKeepEnds(t *testing.T) {
	d := newDaemon()
	if _, _, err := try(t, d, map[string]string{"CONTAINER": "web", "COMMAND": "id"}, false); err != nil || d.f.Last.KeepEnds {
		t.Errorf("default should strip: %v %v", err, d.f.Last.KeepEnds)
	}
	if _, _, err := try(t, d, map[string]string{"CONTAINER": "web", "COMMAND": "id", "STRIPEMPTYENDS": "false"}, false); err != nil || !d.f.Last.KeepEnds {
		t.Errorf("false should keep ends: %v %v", err, d.f.Last.KeepEnds)
	}
}

func TestEnvFile(t *testing.T) {
	d := newDaemon()
	_, log, err := try(t, d, map[string]string{"CONTAINER": "web", "COMMAND": "env", "ENV": "TOKEN=s3cr3t value \nEMPTY=\n  A_1=x=y\r\n"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if d.envFile != "TOKEN=s3cr3t value \nEMPTY=\nA_1=x=y\n" {
		t.Errorf("env file %q", d.envFile)
	}
	if strings.Contains(strings.Join(d.f.Calls, " "), "s3cr3t") || strings.Count(log, "s3cr3t") != 1 || !strings.Contains(log, "##mz[task.setsecret]s3cr3t value") {
		t.Errorf("a value reached argv or the log: %q\n%s", d.f.Calls, log)
	}
	if strings.Contains(log, "setsecret]x=y") { // under 4 characters: masking it would hide x=y all over the log
		t.Errorf("a short value was masked:\n%s", log)
	}
	p := d.f.Changes[0][len("exec --env-file="):strings.Index(d.f.Changes[0], " -- ")]
	if _, err := os.Stat(p); err == nil {
		t.Errorf("env file %s left behind", p)
	}
}

func TestCheckOnly(t *testing.T) {
	d := newDaemon()
	r, log, err := try(t, d, map[string]string{"CONTAINER": "web", "COMMAND": "rm -rf /data", "ENV": "A=b"}, true)
	if err != nil || !r.Changed || len(d.f.Calls) != 0 || !strings.Contains(log, "Would run rm in the container web") {
		t.Errorf("checkOnly: %v changed %v calls %q\n%s", err, r.Changed, d.f.Calls, log)
	}
	// checkOnly writes no env file: with a temp folder that cannot be made it still passes.
	for _, k := range allInputs {
		t.Setenv("INPUT_"+k, map[string]string{"CONTAINER": "web", "COMMAND": "id", "ENV": "A=b"}[k])
	}
	notDir := t.TempDir() + "/file"
	if err := os.WriteFile(notDir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MZ_TEMP", notDir)
	if err := run(&task.Run{CheckOnly: true}, d.f.Exec); err != nil {
		t.Errorf("checkOnly wrote the env file: %v", err)
	}
}

func TestErrors(t *testing.T) {
	d := newDaemon()
	d.rc = 3
	_, log, err := try(t, d, map[string]string{"CONTAINER": "web", "COMMAND": "false"}, false)
	if err == nil || !strings.Contains(err.Error(), "boom") || !strings.Contains(log, "variable=rc;isOutput=true]3") || !strings.Contains(log, "variable=stdout;isOutput=true]partial") {
		t.Errorf("rc 3: %v\n%s", err, log)
	}
	for _, name := range []string{"stopped", "gone"} {
		if _, _, err := try(t, newDaemon(), map[string]string{"CONTAINER": name, "COMMAND": "id"}, false); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: %v", name, err)
		}
	}
	d = newDaemon()
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"CONTAINER": "web", "COMMAND": "id"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
}

func TestSplit(t *testing.T) {
	for line, want := range map[string][]string{
		`a  b`:             {"a", "b"},
		`'a b' "c\$d" e\f`: {"a b", "c$d", "ef"},
		`""`:               {""},
		`x'y'z`:            {"xyz"},
	} {
		if got, err := split(line); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("split(%q) = %q %v, want %q", line, got, err, want)
		}
	}
	for _, bad := range []string{`'a`, `"a`, `a\`} {
		if _, err := split(bad); err == nil {
			t.Errorf("split(%q) gave no error", bad)
		}
	}
}
