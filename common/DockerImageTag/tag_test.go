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

	"minzo.dev/plugins/common/DockerImagePull/imageref"
	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

func id(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// daemon is a fake Docker daemon holding images by name; its Fake records the calls.
type daemon struct {
	imgs map[string]imageref.Image
	down bool
	f    docker.Fake
}

func newDaemon(imgs map[string]imageref.Image) *daemon {
	d := &daemon{imgs: map[string]imageref.Image{}}
	for k, v := range imgs {
		d.imgs[k] = v
	}
	d.f.Reply = d.reply
	return d
}

func (d *daemon) find(ref string) (imageref.Image, bool) {
	if img, ok := d.imgs[ref]; ok {
		return img, true
	}
	for _, img := range d.imgs {
		if img.ID == ref {
			return img, true
		}
	}
	return imageref.Image{}, false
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
	case "image inspect":
		img, ok := d.find(args[3])
		if !ok {
			return fail("Error: No such image: " + args[3])
		}
		b, _ := json.Marshal([]any{img})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "image tag":
		img, ok := d.find(args[3])
		if !ok {
			return fail("Error response from daemon: No such image: " + args[3])
		}
		d.imgs[args[4]] = img
		return cmdrun.Result{}, nil
	}
	return fail("unknown command")
}

var inputs = []string{"NAME", "TAG", "REPOSITORY", "EXISTINGIMAGES", "DIFF", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH",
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

var (
	app   = imageref.Image{ID: id("a"), Os: "linux", Architecture: "amd64"}
	other = imageref.Image{ID: id("b"), Os: "linux", Architecture: "amd64"}
)

func TestRun(t *testing.T) {
	tests := []struct {
		name      string
		imgs      map[string]imageref.Image
		in        map[string]string
		checkOnly bool
		changes   string
		changed   bool
		want      map[string]string // name -> image ID after
	}{
		{"new names", map[string]imageref.Image{"app:1.0": app}, map[string]string{"NAME": "app:1.0", "REPOSITORY": "registry.example.com/team/app\napp:stable"}, false,
			"image tag -- " + app.ID + " registry.example.com/team/app:latest|image tag -- " + app.ID + " app:stable", true,
			map[string]string{"registry.example.com/team/app:latest": app.ID, "app:stable": app.ID}},
		{"tag input for source and targets", map[string]imageref.Image{"app:2": app}, map[string]string{"NAME": "app", "TAG": "2", "REPOSITORY": "web, web:x"}, false,
			"image tag -- " + app.ID + " web:2|image tag -- " + app.ID + " web:x", true, map[string]string{"web:2": app.ID, "web:x": app.ID}},
		{"by ID", map[string]imageref.Image{"app:1.0": app}, map[string]string{"NAME": app.ID, "REPOSITORY": "web:1"}, false,
			"image tag -- " + app.ID + " web:1", true, map[string]string{"web:1": app.ID}},
		{"already tagged", map[string]imageref.Image{"app:1.0": app, "web:1": app}, map[string]string{"NAME": "app:1.0", "REPOSITORY": "web:1"}, false, "", false, map[string]string{"web:1": app.ID}},
		{"same name twice", map[string]imageref.Image{"app:1.0": app}, map[string]string{"NAME": "app:1.0", "REPOSITORY": "web:1\nweb:1"}, false,
			"image tag -- " + app.ID + " web:1", true, map[string]string{"web:1": app.ID}},
		{"taken, overwrite", map[string]imageref.Image{"app:1.0": app, "web:1": other}, map[string]string{"NAME": "app:1.0", "REPOSITORY": "web:1"}, false,
			"image tag -- " + app.ID + " web:1", true, map[string]string{"web:1": app.ID}},
		{"taken, keep", map[string]imageref.Image{"app:1.0": app, "web:1": other}, map[string]string{"NAME": "app:1.0", "REPOSITORY": "web:1\nweb:2", "EXISTINGIMAGES": "Keep"}, false,
			"image tag -- " + app.ID + " web:2", true, map[string]string{"web:1": other.ID, "web:2": app.ID}},
		{"checkOnly", map[string]imageref.Image{"app:1.0": app, "web:1": other}, map[string]string{"NAME": "app:1.0", "REPOSITORY": "web:1"}, true, "", true, map[string]string{"web:1": other.ID}},
		{"checkOnly, nothing to do", map[string]imageref.Image{"app:1.0": app, "web:1": app}, map[string]string{"NAME": "app:1.0", "REPOSITORY": "web:1"}, true, "", false, nil},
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
			for n, want := range tc.want {
				if d.imgs[n].ID != want {
					t.Errorf("%s is %s, want %s", n, d.imgs[n].ID, want)
				}
			}
			if tc.checkOnly && tc.changed && !strings.Contains(log, "Would tag the image") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			if !strings.Contains(log, "variable=imageId;isOutput=true]"+app.ID+"\n") {
				t.Errorf("imageId output missing:\n%s", log)
			}
			if tc.checkOnly {
				return
			}
			d.f.Changes = nil
			r, log, err = try(t, d, tc.in, false)
			if err != nil || r.Changed || len(d.f.Changes) != 0 || !strings.Contains(log, "variable=taggedImages;isOutput=true]\n") {
				t.Errorf("second run: %v changed %v changes %q\n%s", err, r.Changed, d.f.Changes, log)
			}
		})
	}
}

func TestOutputsAndDiff(t *testing.T) {
	d := newDaemon(map[string]imageref.Image{"app:1.0": app, "web:1": other})
	_, log, err := try(t, d, map[string]string{"NAME": "app:1.0", "REPOSITORY": "web:1,web:2", "DIFF": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-web:1 " + other.ID, "+web:1 " + app.ID, "-web:2 absent", "+web:2 " + app.ID,
		"variable=taggedImages;isOutput=true]web:1,web:2\n", `variable=json;isOutput=true]{"image":{`, `"Id":"` + app.ID} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %q:\n%s", want, log)
		}
	}
}

func TestErrors(t *testing.T) {
	d := newDaemon(nil)
	for _, checkOnly := range []bool{false, true} {
		if _, _, err := try(t, d, map[string]string{"NAME": "app:1.0", "REPOSITORY": "web"}, checkOnly); err == nil || !strings.Contains(err.Error(), "not on the Docker daemon") {
			t.Errorf("missing source: %v", err)
		}
	}
	d.down = true
	if _, _, err := try(t, d, map[string]string{"NAME": "app:1.0", "REPOSITORY": "web"}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
	d = newDaemon(nil)
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "app", "REPOSITORY": "web"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	// A failed tag stops the run with the error.
	d = newDaemon(map[string]imageref.Image{"app:latest": app})
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if args[1] == "tag" {
			return cmdrun.Result{RC: 1, Stderr: "Error response from daemon: refusing"}, errors.New("exit 1")
		}
		return d.reply(args)
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "app", "REPOSITORY": "web,db"}, false); err == nil || !strings.Contains(err.Error(), "refusing") || len(d.f.Changes) != 1 {
		t.Errorf("failed tag: %v %q", err, d.f.Changes)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	d := newDaemon(map[string]imageref.Image{"app:latest": app})
	if _, _, err := try(t, d, map[string]string{"NAME": "app", "REPOSITORY": "web", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "30"}, false); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Changes[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= image tag -- "+app.ID+" web:latest" || d.f.Last.Timeout.Seconds() != 30 {
		t.Errorf("changes %q timeout %v", got, d.f.Last.Timeout)
	}
}
