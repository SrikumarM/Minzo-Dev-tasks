// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

func id(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// daemon is a fake Docker daemon with local images and a registry's images; its Fake records the calls.
type daemon struct {
	local, remote map[string]imageref.Image
	down          bool
	logins        []string // user:password:server of each sign-in, with DOCKER_CONFIG's seed file
	env           []string // Env of the last pull
	f             docker.Fake
}

func newDaemon(local, remote map[string]imageref.Image) *daemon {
	d := &daemon{local: map[string]imageref.Image{}, remote: remote}
	for k, v := range local {
		d.local[k] = v
	}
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
	ref := args[len(args)-1]
	switch strings.Join(args[:2], " ") {
	case "context inspect":
		return cmdrun.Result{Stdout: "unix:///run/user/1000/docker.sock"}, nil
	case "image inspect":
		img, ok := d.local[ref]
		if !ok {
			return fail("Error: No such image: " + ref)
		}
		b, _ := json.Marshal([]any{img})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "image pull":
		d.env = d.f.Last.Env
		img, ok := d.remote[ref]
		if !ok {
			return fail("Error response from daemon: manifest for " + ref + " not found: manifest unknown")
		}
		d.local[ref] = img
		return cmdrun.Result{Stdout: "Status: Downloaded newer image for " + ref}, nil
	}
	if args[0] == "login" {
		seed := ""
		for _, e := range d.f.Last.Env {
			if dir, ok := strings.CutPrefix(e, "DOCKER_CONFIG="); ok {
				b, _ := os.ReadFile(filepath.Join(dir, "config.json"))
				seed = string(b)
			}
		}
		d.logins = append(d.logins, strings.Join(args[1:], " ")+" stdin="+d.f.Last.Stdin+" seed="+seed)
		if d.f.Last.Stdin != "s3cret" {
			return fail("Error response from daemon: unauthorized: incorrect username or password")
		}
		return cmdrun.Result{Stdout: "Login Succeeded"}, nil
	}
	return fail("unknown command")
}

var inputs = []string{"NAME", "TAG", "PLATFORM", "PULL", "REGISTRY", "DIFF", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH",
	"CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// try runs the task once with the inputs on d and returns the log. Keys starting MZ_ are set as they are.
func try(t *testing.T, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	for _, k := range []string{"URL", "SCHEME", "AUTH_PASSWORD", "AUTH_TOKEN", "DATA_USERNAME"} {
		t.Setenv("MZ_CONNECTION_REGISTRY_"+k, in["MZ_CONNECTION_REGISTRY_"+k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", in["DOCKER_HOST"])
	t.Setenv("DOCKER_TLS_VERIFY", in["DOCKER_TLS_VERIFY"])
	t.Setenv("DOCKER_CERT_PATH", "")
	t.Setenv("DOCKER_CONFIG", "/home/agent/.docker")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, d.f.Exec)
	return r, out.String(), err
}

var (
	amd = imageref.Image{ID: id("a"), Os: "linux", Architecture: "amd64", RepoTags: []string{"alpine:3.22"}}
	arm = imageref.Image{ID: id("b"), Os: "linux", Architecture: "arm64", Variant: "v8", RepoTags: []string{"alpine:3.22"}}
	neu = imageref.Image{ID: id("c"), Os: "linux", Architecture: "amd64", RepoTags: []string{"alpine:3.22"}}
)

func TestRun(t *testing.T) {
	remote := map[string]imageref.Image{"alpine:3.22": amd, "alpine:latest": amd, "registry.example.com/team/app:1.0": amd}
	tests := []struct {
		name      string
		local     map[string]imageref.Image
		remote    map[string]imageref.Image
		in        map[string]string
		checkOnly bool
		changes   string
		changed   bool
	}{
		{"missing: pulled", nil, remote, map[string]string{"NAME": "alpine", "TAG": "3.22"}, false, "image pull -- alpine:3.22", true},
		{"tag default latest", nil, remote, map[string]string{"NAME": "alpine"}, false, "image pull -- alpine:latest", true},
		{"tag in name wins", nil, remote, map[string]string{"NAME": "alpine:3.22", "TAG": "9"}, false, "image pull -- alpine:3.22", true},
		{"up to date, always", map[string]imageref.Image{"alpine:3.22": amd}, remote, map[string]string{"NAME": "alpine:3.22"}, false, "image pull -- alpine:3.22", false},
		{"newer on the registry, always", map[string]imageref.Image{"alpine:3.22": neu}, remote, map[string]string{"NAME": "alpine:3.22"}, false, "image pull -- alpine:3.22", true},
		{"present, not_present", map[string]imageref.Image{"alpine:3.22": neu}, remote, map[string]string{"NAME": "alpine:3.22", "PULL": "not_present"}, false, "", false},
		{"other platform, not_present", map[string]imageref.Image{"alpine:3.22": arm}, remote, map[string]string{"NAME": "alpine:3.22", "PULL": "Not_Present", "PLATFORM": "linux/amd64"}, false,
			"image pull --platform=linux/amd64 -- alpine:3.22", true},
		{"same platform, not_present", map[string]imageref.Image{"alpine:3.22": arm}, remote, map[string]string{"NAME": "alpine:3.22", "PULL": "not_present", "PLATFORM": "linux/arm64"}, false, "", false},
		{"checkOnly always", map[string]imageref.Image{"alpine:3.22": amd}, remote, map[string]string{"NAME": "alpine:3.22"}, true, "", true},
		{"checkOnly missing", nil, remote, map[string]string{"NAME": "alpine:3.22", "PULL": "not_present"}, true, "", true},
		{"checkOnly present", map[string]imageref.Image{"alpine:3.22": amd}, remote, map[string]string{"NAME": "alpine:3.22", "PULL": "not_present"}, true, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon(tc.local, tc.remote)
			r, log, err := try(t, d, tc.in, tc.checkOnly)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(d.f.Changes, "|"); got != tc.changes || r.Changed != tc.changed {
				t.Errorf("changes %q changed %v, want %q %v\n%s", got, r.Changed, tc.changes, tc.changed, log)
			}
			if tc.checkOnly && tc.changed && !strings.Contains(log, "Would pull the image") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			if tc.checkOnly {
				return
			}
			want := d.local[strings.TrimPrefix(d.f.Calls[0], "image inspect -- ")].ID
			if !strings.Contains(log, "variable=imageId;isOutput=true]"+want+"\n") || !strings.Contains(log, `variable=json;isOutput=true]{"image":{`) || !strings.Contains(log, `"Id":"`+want) {
				t.Errorf("outputs missing %s:\n%s", want, log)
			}
			// A second run changes nothing (a pull=always run pulls again but reports no change).
			r, _, err = try(t, d, tc.in, false)
			if err != nil || r.Changed {
				t.Errorf("second run: %v changed %v", err, r.Changed)
			}
		})
	}
}

func TestRegistrySignIn(t *testing.T) {
	conn := map[string]string{"NAME": "registry.example.com/team/app:1.0", "REGISTRY": "corp", "MZ_CONNECTION_REGISTRY_URL": "https://registry.example.com/v2/",
		"MZ_CONNECTION_REGISTRY_SCHEME": "basic", "MZ_CONNECTION_REGISTRY_DATA_USERNAME": "ci", "MZ_CONNECTION_REGISTRY_AUTH_PASSWORD": "s3cret"}
	d := newDaemon(nil, map[string]imageref.Image{"registry.example.com/team/app:1.0": amd})
	_, log, err := try(t, d, conn, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.logins) != 1 || d.logins[0] != `--username=ci --password-stdin -- registry.example.com stdin=s3cret seed={"auths":{"registry.example.com":{}}}` {
		t.Errorf("logins %q", d.logins)
	}
	if !strings.Contains(log, "##mz[task.setsecret]s3cret") {
		t.Errorf("password not masked:\n%s", log)
	}
	for _, c := range d.f.Calls {
		if strings.Contains(c, "s3cret") {
			t.Errorf("the password reached a command line: %q", c)
		}
	}
	env := strings.Join(d.env, " ")
	if !strings.Contains(env, "DOCKER_HOST=unix:///run/user/1000/docker.sock") || !strings.Contains(env, "DOCKER_CERT_PATH=/home/agent/.docker") ||
		!strings.Contains(env, "DOCKER_CONFIG=") {
		t.Errorf("pull env %q", env)
	}
	// The private config folder is gone after the run.
	for _, e := range d.env {
		if dir, ok := strings.CutPrefix(e, "DOCKER_CONFIG="); ok {
			if _, err := os.Stat(dir); !os.IsNotExist(err) {
				t.Errorf("config folder %s left behind: %v", dir, err)
			}
		}
	}

	// Docker Hub: no server argument, the CLI's own Hub key; a token scheme; dockerHost given: no context read.
	hub := map[string]string{"NAME": "alpine:3.22", "REGISTRY": "hub", "MZ_CONNECTION_REGISTRY_URL": "https://index.docker.io/v1/", "DOCKERHOST": "unix:///var/run/docker.sock",
		"MZ_CONNECTION_REGISTRY_SCHEME": "token", "MZ_CONNECTION_REGISTRY_DATA_USERNAME": "ci", "MZ_CONNECTION_REGISTRY_AUTH_TOKEN": "s3cret"}
	d = newDaemon(nil, map[string]imageref.Image{"alpine:3.22": amd})
	if _, _, err := try(t, d, hub, false); err != nil {
		t.Fatal(err)
	}
	if len(d.logins) != 1 || d.logins[0] != `--username=ci --password-stdin stdin=s3cret seed={"auths":{"https://index.docker.io/v1/":{}}}` {
		t.Errorf("hub logins %q", d.logins)
	}
	if strings.Contains(strings.Join(d.f.Calls, "|"), "context inspect") || strings.Contains(strings.Join(d.env, " "), "DOCKER_HOST=") {
		t.Errorf("dockerHost given but the context was read: %q %q", d.f.Calls, d.env)
	}

	// A network daemon gets the sign-in only over TLS, or on loopback (TestInvalid has the refusals).
	for _, in := range []map[string]string{with(conn, "DOCKERHOST", "tcp://127.0.0.1:2375"), with(conn, "DOCKERHOST", "tcp://localhost:2375"),
		with(conn, "DOCKERHOST", "tcp://10.0.0.5:2376", "TLS", "true"), with(conn, "DOCKER_HOST", "tcp://10.0.0.5:2376", "DOCKER_TLS_VERIFY", "1")} {
		d = newDaemon(nil, map[string]imageref.Image{"registry.example.com/team/app:1.0": amd})
		if _, _, err := try(t, d, in, false); err != nil || len(d.logins) != 1 {
			t.Errorf("%v: %v, logins %q", in, err, d.logins)
		}
	}

	// checkOnly and not_present with the image present: no sign-in at all.
	d = newDaemon(map[string]imageref.Image{"registry.example.com/team/app:1.0": amd}, nil)
	for _, in := range []map[string]string{conn, with(conn, "PULL", "not_present")} {
		if _, _, err := try(t, d, in, in["PULL"] == ""); err != nil || len(d.logins) != 0 {
			t.Errorf("signed in when no pull runs: %v %q", err, d.logins)
		}
	}

	// A wrong password fails before the pull.
	d = newDaemon(nil, map[string]imageref.Image{"registry.example.com/team/app:1.0": amd})
	r, _, err := try(t, d, with(conn, "MZ_CONNECTION_REGISTRY_AUTH_PASSWORD", "wrong"), false)
	if err == nil || !strings.Contains(err.Error(), "sign in to registry.example.com") || len(d.f.Changes) != 0 || r.Changed {
		t.Errorf("wrong password: %v changes %q", err, d.f.Changes)
	}
	// An ssh:// current context is refused.
	d = newDaemon(nil, nil)
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if args[0] == "context" {
			return cmdrun.Result{Stdout: "ssh://root@db"}, nil
		}
		return d.reply(args)
	}
	if _, _, err := try(t, d, conn, false); err == nil || !strings.Contains(err.Error(), "ssh://") || len(d.f.Changes) != 0 {
		t.Errorf("ssh context: %v", err)
	}
	// A tcp:// current context is refused: its TLS files are not in the private config folder.
	d = newDaemon(nil, nil)
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if args[0] == "context" {
			return cmdrun.Result{Stdout: "tcp://build-host:2376"}, nil
		}
		return d.reply(args)
	}
	if _, _, err := try(t, d, conn, false); err == nil || !strings.Contains(err.Error(), "set dockerHost and the TLS inputs") || len(d.f.Changes) != 0 || len(d.logins) != 0 {
		t.Errorf("tcp context: %v %q", err, d.logins)
	}
	// checkOnly refuses the same context the real run would, without signing in.
	if _, _, err := try(t, d, conn, true); err == nil || !strings.Contains(err.Error(), "set dockerHost and the TLS inputs") || len(d.logins) != 0 {
		t.Errorf("tcp context in checkOnly: %v %q", err, d.logins)
	}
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

func TestDiff(t *testing.T) {
	d := newDaemon(map[string]imageref.Image{"alpine:3.22": neu}, map[string]imageref.Image{"alpine:3.22": amd})
	_, log, err := try(t, d, map[string]string{"NAME": "alpine:3.22", "DIFF": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "-id "+neu.ID) || !strings.Contains(log, "+id "+amd.ID) {
		t.Errorf("diff missing:\n%s", log)
	}
	_, log, _ = try(t, d, map[string]string{"NAME": "alpine:3.22", "DIFF": "true"}, true)
	if !strings.Contains(log, "+id unknown until the pull") {
		t.Errorf("checkOnly diff:\n%s", log)
	}
}

func TestErrors(t *testing.T) {
	d := newDaemon(nil, nil)
	r, _, err := try(t, d, map[string]string{"NAME": "alpine:9"}, false)
	if err == nil || !strings.Contains(err.Error(), "manifest unknown") || r.Changed {
		t.Errorf("missing on the registry: %v changed %v", err, r.Changed)
	}
	d.down = true
	if _, _, err := try(t, d, map[string]string{"NAME": "alpine"}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
	d = newDaemon(nil, nil)
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "alpine"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	// The pull ends but the image is not there under that name.
	d = newDaemon(nil, nil)
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if args[1] == "pull" {
			return cmdrun.Result{}, nil
		}
		return d.reply(args)
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "alpine"}, false); err == nil || !strings.Contains(err.Error(), "no image of that name") {
		t.Errorf("vanished: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	d := newDaemon(nil, map[string]imageref.Image{"alpine:latest": amd})
	if _, _, err := try(t, d, map[string]string{"NAME": "alpine", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "600"}, false); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Changes[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= image pull -- alpine:latest" {
		t.Errorf("changes %q", got)
	}
	if d.f.Last.Timeout.Seconds() != 600 {
		t.Errorf("timeout %v", d.f.Last.Timeout)
	}
}
