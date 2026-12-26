// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

func id(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// daemon is a fake Docker daemon holding images by ID with their names; its Fake records the calls.
type daemon struct {
	imgs  map[string][]string // ID -> names
	inUse string              // an ID a stopped container uses
	down  bool
	f     docker.Fake
}

func newDaemon(imgs map[string][]string) *daemon {
	d := &daemon{imgs: map[string][]string{}}
	for k, v := range imgs {
		d.imgs[k] = slices.Clone(v)
	}
	d.f.Reply = d.reply
	return d
}

func (d *daemon) find(ref string) (string, bool) {
	for k, names := range d.imgs {
		if k == ref || slices.Contains(names, imageref.Normal(ref)) {
			return k, true
		}
	}
	return "", false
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
	ref := args[len(args)-1]
	k, ok := d.find(ref)
	switch strings.Join(args[:2], " ") {
	case "image inspect":
		if !ok {
			return fail("Error: No such image: " + ref)
		}
		b, _ := json.Marshal([]any{imageref.Image{ID: k, RepoTags: d.imgs[k], Os: "linux", Architecture: "amd64"}})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "image rm":
		force := slices.Contains(args, "--force")
		if !ok {
			return fail("Error response from daemon: No such image: " + ref)
		}
		if k == d.inUse && !force {
			return fail("Error response from daemon: conflict: unable to remove repository reference " + ref + " (must force) - container 1234 is using its referenced image")
		}
		names := d.imgs[k]
		if k == ref && len(names) > 1 && !force {
			return fail("Error response from daemon: conflict: unable to delete " + k[7:19] + " (must be forced) - image is referenced in multiple repositories")
		}
		var out []string
		if k != ref {
			out = append(out, "Untagged: "+ref)
			d.imgs[k] = slices.DeleteFunc(names, func(n string) bool { return n == imageref.Normal(ref) })
		} else {
			for _, n := range names {
				out = append(out, "Untagged: "+n)
			}
			d.imgs[k] = nil
		}
		if len(d.imgs[k]) == 0 {
			delete(d.imgs, k)
			out = append(out, "Deleted: "+k)
			if !slices.Contains(args, "--no-prune") {
				out = append(out, "Deleted: "+id("f"))
			}
		}
		return cmdrun.Result{Stdout: strings.Join(out, "\n")}, nil
	}
	return fail("unknown command")
}

var inputs = []string{"NAME", "TAG", "FORCE", "PRUNE", "DIFF", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH",
	"CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// try runs the task once with the inputs on d and returns the log.
func try(t *testing.T, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputs {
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

func TestRun(t *testing.T) {
	a := id("a")
	two := map[string][]string{a: {"app:1.0", "app:latest"}}
	one := map[string][]string{a: {"alpine:3.22"}}
	tests := []struct {
		name      string
		imgs      map[string][]string
		in        map[string]string
		checkOnly bool
		changes   string
		changed   bool
		left      map[string][]string
		out       string // part of the log
	}{
		{"one of two names", two, map[string]string{"NAME": "app", "TAG": "1.0"}, false, "image rm -- app:1.0", true, map[string][]string{a: {"app:latest"}},
			"variable=untagged;isOutput=true]app:1.0\n"},
		{"tag default latest", two, map[string]string{"NAME": "app"}, false, "image rm -- app:latest", true, map[string][]string{a: {"app:1.0"}}, "variable=deleted;isOutput=true]\n"},
		{"last name deletes", one, map[string]string{"NAME": "alpine:3.22"}, false, "image rm -- alpine:3.22", true, map[string][]string{},
			"variable=deleted;isOutput=true]" + a + "," + id("f") + "\n"},
		{"hub name", one, map[string]string{"NAME": "docker.io/library/alpine:3.22"}, false, "image rm -- docker.io/library/alpine:3.22", true, map[string][]string{}, "variable=imageId;isOutput=true]" + a},
		{"no prune", one, map[string]string{"NAME": "alpine:3.22", "PRUNE": "false"}, false, "image rm --no-prune -- alpine:3.22", true, map[string][]string{},
			"variable=deleted;isOutput=true]" + a + "\n"},
		{"by ID with force", two, map[string]string{"NAME": a, "FORCE": "true"}, false, "image rm --force -- " + a, true, map[string][]string{}, "variable=untagged;isOutput=true]app:1.0,app:latest\n"},
		{"absent", one, map[string]string{"NAME": "app:9"}, false, "", false, one, "variable=imageId;isOutput=true]\n"},
		{"checkOnly", one, map[string]string{"NAME": "alpine:3.22"}, true, "", true, one, "Would remove the image alpine:3.22"},
		{"checkOnly absent", one, map[string]string{"NAME": "web"}, true, "", false, one, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon(tc.imgs)
			r, log, err := try(t, d, tc.in, tc.checkOnly)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(d.f.Changes, "|"); got != tc.changes || r.Changed != tc.changed {
				t.Errorf("changes %q changed %v, want %q %v\n%s", got, r.Changed, tc.changes, tc.changed, log)
			}
			if len(d.imgs) != len(tc.left) || len(tc.left) > 0 && !slices.Equal(d.imgs[a], tc.left[a]) {
				t.Errorf("left %v, want %v", d.imgs, tc.left)
			}
			if !strings.Contains(log, tc.out) {
				t.Errorf("log lacks %q:\n%s", tc.out, log)
			}
			if tc.checkOnly {
				return
			}
			d.f.Changes = nil
			r, _, err = try(t, d, tc.in, false)
			if err != nil || r.Changed || len(d.f.Changes) != 0 {
				t.Errorf("second run: %v changed %v changes %q", err, r.Changed, d.f.Changes)
			}
		})
	}
}

func TestDiff(t *testing.T) {
	a := id("a")
	for _, checkOnly := range []bool{false, true} {
		d := newDaemon(map[string][]string{a: {"app:1.0", "app:latest"}})
		_, log, err := try(t, d, map[string]string{"NAME": "app:1.0", "DIFF": "true"}, checkOnly)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(log, "-name app:1.0") || !strings.Contains(log, " name app:latest") || strings.Contains(log, "-id ") {
			t.Errorf("checkOnly %v diff:\n%s", checkOnly, log)
		}
		d = newDaemon(map[string][]string{a: {"app:1.0"}})
		_, log, _ = try(t, d, map[string]string{"NAME": "app:1.0", "DIFF": "true"}, checkOnly)
		if !strings.Contains(log, "-id "+a) || !strings.Contains(log, "-name app:1.0") {
			t.Errorf("checkOnly %v diff of the last name:\n%s", checkOnly, log)
		}
	}
}

func TestErrors(t *testing.T) {
	a := id("a")
	d := newDaemon(map[string][]string{a: {"app:1.0", "app:latest"}})
	r, _, err := try(t, d, map[string]string{"NAME": a}, false)
	if err == nil || !strings.Contains(err.Error(), "must be forced") || len(d.imgs[a]) != 2 {
		t.Errorf("ID with two names, no force: %v", err)
	}
	if !r.Changed {
		t.Error("a failed change still reports the attempt as changed")
	}
	d = newDaemon(map[string][]string{a: {"app:1.0"}})
	d.inUse = a
	if _, _, err := try(t, d, map[string]string{"NAME": "app:1.0"}, false); err == nil || !strings.Contains(err.Error(), "must force") {
		t.Errorf("in use: %v", err)
	}
	d.down = true
	if _, _, err := try(t, d, map[string]string{"NAME": "app"}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
	d = newDaemon(nil)
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "app"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	d := newDaemon(map[string][]string{id("a"): {"app:latest"}})
	if _, _, err := try(t, d, map[string]string{"NAME": "app", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "30", "DEBUG": "true"}, false); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Changes[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= --debug image rm -- app:latest" || d.f.Last.Timeout.Seconds() != 30 {
		t.Errorf("changes %q timeout %v", got, d.f.Last.Timeout)
	}
}
