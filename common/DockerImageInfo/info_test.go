// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

func id(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// daemon is a fake Docker daemon holding images by name and ID; its Fake records the calls.
type daemon struct {
	imgs map[string]imageref.Image
	down bool
	f    docker.Fake
}

func newDaemon() *daemon {
	a := imageref.Image{ID: id("a"), RepoTags: []string{"app:1.0", "app:latest"}}
	b := imageref.Image{ID: id("b"), RepoTags: []string{"alpine:3.22"}}
	d := &daemon{imgs: map[string]imageref.Image{"app:1.0": a, "app:latest": a, "alpine:3.22": b, a.ID: a, b.ID: b}}
	d.f.Reply = d.reply
	return d
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	if d.down {
		return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	switch strings.Join(args[:2], " ") {
	case "image ls":
		// One ID per name, as docker image ls prints it.
		return cmdrun.Result{Stdout: id("a") + "\n" + id("a") + "\n" + id("b") + "\n"}, nil
	case "image inspect":
		img, ok := d.imgs[imageref.Normal(args[3])]
		if !ok {
			return fail("Error: No such image: " + args[3])
		}
		b, _ := json.Marshal([]any{img})
		return cmdrun.Result{Stdout: string(b)}, nil
	}
	return fail("unknown command")
}

var inputs = []string{"NAME", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// try runs the task once with the inputs on d and returns the log.
func try(t *testing.T, d *daemon, in map[string]string) (string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	err := run(d.f.Exec)
	return out.String(), err
}

func with(m map[string]string, kv ...string) map[string]string {
	n := map[string]string{}
	for k, v := range m {
		n[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		n[kv[i]] = kv[i+1]
	}
	return n
}

// result reads the result file the run wrote.
func result(t *testing.T, log string) []imageref.Image {
	t.Helper()
	_, rest, ok := strings.Cut(log, "variable=resultFile;isOutput=true]")
	if !ok {
		t.Fatalf("no resultFile:\n%s", log)
	}
	path, _, _ := strings.Cut(rest, "\n")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var r struct{ Images []imageref.Image }
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r.Images
}

func TestRun(t *testing.T) {
	tests := []struct {
		name  string
		in    map[string]string
		ids   string
		calls string
	}{
		{"all", nil, id("a") + "," + id("b"), "image ls --quiet --no-trunc|image inspect -- " + id("a") + "|image inspect -- " + id("b")},
		{"by name, latest default", map[string]string{"NAME": "app"}, id("a"), "image inspect -- app:latest"},
		{"two names of one image", map[string]string{"NAME": "app:1.0\napp"}, id("a"), "image inspect -- app:1.0|image inspect -- app:latest"},
		{"missing left out", map[string]string{"NAME": "web, docker.io/library/alpine:3.22"}, id("b"), "image inspect -- web:latest|image inspect -- docker.io/library/alpine:3.22"},
		{"by ID", map[string]string{"NAME": id("b")}, id("b"), "image inspect -- " + id("b")},
		{"none found", map[string]string{"NAME": "web"}, "", "image inspect -- web:latest"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon()
			log, err := try(t, d, tc.in)
			if err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, img := range result(t, log) {
				ids = append(ids, img.ID)
			}
			if got := strings.Join(ids, ","); got != tc.ids {
				t.Errorf("images %q, want %q", got, tc.ids)
			}
			if got := strings.Join(d.f.Calls, "|"); got != tc.calls || len(d.f.Changes) != 0 {
				t.Errorf("calls %q, want %q; changes %q", got, tc.calls, d.f.Changes)
			}
			if !strings.Contains(log, "variable=count;isOutput=true]"+strconv.Itoa(len(ids))+"\n") || !strings.Contains(log, `variable=json;isOutput=true]{"images":[`) {
				t.Errorf("outputs:\n%s", log)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	d := newDaemon()
	d.down = true
	for _, in := range []map[string]string{nil, {"NAME": "app"}} {
		if _, err := try(t, d, in); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
			t.Errorf("daemon down: %v", err)
		}
	}
	d = newDaemon()
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, err := try(t, d, nil); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	// A failure other than "no such image" is an error, not a missing image.
	d = newDaemon()
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: "permission denied while trying to connect to the Docker daemon socket"}, errors.New("exit 1")
	}
	if _, err := try(t, d, map[string]string{"NAME": "app"}); err == nil || !strings.Contains(err.Error(), "permission denied") {
		t.Errorf("permission: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	d := newDaemon()
	if _, err := try(t, d, map[string]string{"NAME": "app", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "30"}); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Calls[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= image inspect -- app:latest" || d.f.Last.Timeout.Seconds() != 30 {
		t.Errorf("calls %q timeout %v", got, d.f.Last.Timeout)
	}
}
