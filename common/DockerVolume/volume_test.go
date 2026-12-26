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

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

// daemon is a fake Docker daemon holding volumes; its Fake records the calls.
type daemon struct {
	vols map[string]volume
	down bool
	f    docker.Fake
}

func newDaemon(vols map[string]volume) *daemon {
	d := &daemon{vols: vols}
	if d.vols == nil {
		d.vols = map[string]volume{}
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
	name := args[len(args)-1]
	switch strings.Join(args[:2], " ") {
	case "volume inspect":
		v, ok := d.vols[name]
		if !ok {
			return fail("Error response from daemon: get " + name + ": no such volume")
		}
		b, _ := json.Marshal([]any{map[string]any{"Name": name, "Driver": v.Driver, "Options": v.Options, "Labels": v.Labels, "Scope": "local"}})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "volume create":
		v := volume{Driver: "local", Options: map[string]string{}, Labels: map[string]string{}}
		for _, a := range args[2 : len(args)-2] {
			k, val, _ := strings.Cut(a, "=")
			switch k {
			case "--driver":
				v.Driver = val
			case "--opt":
				ok, ov, _ := strings.Cut(val, "=")
				v.Options[ok] = ov
			case "--label":
				lk, lv, _ := strings.Cut(val, "=")
				v.Labels[lk] = lv
			}
		}
		d.vols[name] = v
		return cmdrun.Result{Stdout: name}, nil
	case "volume rm":
		if name == "busy" {
			return fail("Error response from daemon: remove busy: volume is in use")
		}
		delete(d.vols, name)
		return cmdrun.Result{Stdout: name}, nil
	}
	return fail("unknown command")
}

// try runs the task once with the inputs on d and returns the log.
func try(t *testing.T, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range []string{"VOLUMENAME", "STATE", "DRIVER", "DRIVEROPTIONS", "LABELS", "RECREATE", "DIFF",
		"DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"} {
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
	nfs := volume{Driver: "local", Options: map[string]string{"type": "nfs", "o": "addr=10.0.0.1,rw"}, Labels: map[string]string{"app": "web", "x": "1"}}
	tests := []struct {
		name      string
		vols      map[string]volume
		in        map[string]string
		checkOnly bool
		changes   string
		changed   bool
		left      bool // the volume exists after
	}{
		{"create", nil, map[string]string{"VOLUMENAME": "data"}, false, "volume create -- data", true, true},
		{"create with all", nil, map[string]string{"VOLUMENAME": "data", "DRIVER": "local", "DRIVEROPTIONS": "type=nfs\no=addr=10.0.0.1,rw\n", "LABELS": "app=web\r\nx=1"}, false,
			"volume create --driver=local --opt=o=addr=10.0.0.1,rw --opt=type=nfs --label=app=web --label=x=1 -- data", true, true},
		{"exists: kept", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data"}, false, "", false, true},
		{"same options: kept", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data", "DRIVER": "local", "DRIVEROPTIONS": "o=addr=10.0.0.1,rw", "LABELS": "app=web", "RECREATE": "options-changed"}, false, "", false, true},
		{"differs, never: kept", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data", "LABELS": "app=db"}, false, "", false, true},
		{"differs, options-changed: recreated", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data", "LABELS": "app=db", "RECREATE": "options-changed"}, false,
			"volume rm -- data|volume create --label=app=db -- data", true, true},
		{"new option key, options-changed", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data", "DRIVEROPTIONS": "device=:/x", "RECREATE": "options-changed"}, false,
			"volume rm -- data|volume create --opt=device=:/x -- data", true, true},
		{"other driver, options-changed", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data", "DRIVER": "rexray/ebs:latest", "RECREATE": "options-changed"}, false,
			"volume rm -- data|volume create --driver=rexray/ebs:latest -- data", true, true},
		{"always", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data", "RECREATE": "always"}, false, "volume rm -- data|volume create -- data", true, true},
		{"always keeps a plugin driver", map[string]volume{"data": {Driver: "rexray/ebs:latest"}}, map[string]string{"VOLUMENAME": "data", "RECREATE": "always"}, false,
			"volume rm -- data|volume create --driver=rexray/ebs:latest -- data", true, true},
		{"plugin driver without its tag: kept", map[string]volume{"data": {Driver: "vieux/sshfs:latest"}}, map[string]string{"VOLUMENAME": "data", "DRIVER": "vieux/sshfs", "RECREATE": "options-changed"}, false,
			"", false, true},
		{"always, checkOnly", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data", "RECREATE": "always"}, true, "", true, true},
		{"create, checkOnly", nil, map[string]string{"VOLUMENAME": "data"}, true, "", true, false},
		{"remove", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data", "STATE": "absent"}, false, "volume rm -- data", true, false},
		{"remove, checkOnly", map[string]volume{"data": nfs}, map[string]string{"VOLUMENAME": "data", "STATE": "absent"}, true, "", true, true},
		{"absent already", nil, map[string]string{"VOLUMENAME": "data", "STATE": "absent"}, false, "", false, false},
		{"state case", nil, map[string]string{"VOLUMENAME": "data", "STATE": "Absent"}, false, "", false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			vols := map[string]volume{}
			for k, v := range tc.vols {
				vols[k] = v
			}
			d := newDaemon(vols)
			r, log, err := try(t, d, tc.in, tc.checkOnly)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(d.f.Changes, "|"); got != tc.changes || r.Changed != tc.changed {
				t.Errorf("changes %q changed %v, want %q %v\n%s", got, r.Changed, tc.changes, tc.changed, log)
			}
			if _, ok := d.vols["data"]; ok != tc.left {
				t.Errorf("volume left %v, want %v", ok, tc.left)
			}
			if tc.name == "differs, never: kept" && !strings.Contains(log, "type=warning]The volume data differs (label app)") {
				t.Errorf("no warning:\n%s", log)
			}
			if tc.checkOnly && !strings.Contains(log, "Would ") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			// A second run with the same inputs changes nothing, except recreate always.
			if !tc.checkOnly && tc.in["RECREATE"] != "always" {
				d.f.Changes = nil
				r, _, err := try(t, d, tc.in, false)
				if err != nil || r.Changed || len(d.f.Changes) != 0 {
					t.Errorf("second run: %v changed %v changes %q", err, r.Changed, d.f.Changes)
				}
			}
		})
	}
}

func TestOutputAndDiff(t *testing.T) {
	d := newDaemon(nil)
	_, log, err := try(t, d, map[string]string{"VOLUMENAME": "data", "LABELS": "app=web", "DIFF": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, `##mz[task.setvariable variable=volume;isOutput=true]{"Driver":"local","Labels":{"app":"web"}`) {
		t.Errorf("volume output missing:\n%s", log)
	}
	if !strings.Contains(log, "+label app=web") || !strings.Contains(log, "+driver local") {
		t.Errorf("diff missing:\n%s", log)
	}
	_, log, _ = try(t, d, map[string]string{"VOLUMENAME": "data", "STATE": "absent"}, false)
	if !strings.Contains(log, "variable=volume;isOutput=true]\n") {
		t.Errorf("absent should set an empty volume output:\n%s", log)
	}
}

// A password in a driver option, given or only in the existing volume, is masked and never in the diff or output.
func TestSecretOptions(t *testing.T) {
	const pw = "S3cretPw"
	check := func(t *testing.T, log string) {
		t.Helper()
		masked := false
		for _, l := range strings.Split(log, "\n") {
			if strings.HasPrefix(l, "##mz[task.setsecret]") {
				masked = masked || l == "##mz[task.setsecret]"+pw
				continue
			}
			if strings.Contains(l, pw) {
				t.Errorf("the password is in the line %q", l)
			}
		}
		if !strings.Contains(log, "option o=(hidden)") || !strings.Contains(log, `"o":"(hidden)"`) {
			t.Errorf("no hidden option in the diff and output:\n%s", log)
		}
		if !masked {
			t.Errorf("the password is not masked:\n%s", log)
		}
	}
	d := newDaemon(nil)
	_, log, err := try(t, d, map[string]string{"VOLUMENAME": "data", "DRIVEROPTIONS": "type=cifs\no=username=u,password=" + pw + "\ndevice=//h/s", "DIFF": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	check(t, log)
	if !strings.Contains(log, "option type=cifs") || !strings.Contains(log, `"type":"(hidden)"`) {
		t.Errorf("a plain option is hidden in the diff, or shown in the output:\n%s", log)
	}
	if strings.Count(log, "]driverOptions: the value is on the docker command line, where other local users can see it in the process list") != 1 {
		t.Errorf("no argv warning:\n%s", log)
	}
	// Only in the daemon: the inspect output and the diff of a later run still hide it.
	_, log, err = try(t, d, map[string]string{"VOLUMENAME": "data", "LABELS": "x=1", "RECREATE": "never", "DIFF": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, pw) {
			t.Errorf("the password from inspect is in the line %q", l)
		}
	}
	if !strings.Contains(log, `"o":"(hidden)"`) || strings.Contains(log, "command line") {
		t.Errorf("no hidden option in the output, or a warning with no create:\n%s", log)
	}
	// Any option value, and a label that looks like a credential, is hidden in the output; a URL with a
	// user part is hidden in the diff too.
	d = newDaemon(nil)
	_, log, err = try(t, d, map[string]string{"VOLUMENAME": "web", "DRIVEROPTIONS": "share=https://svc:Zq9pw@storage.example.com/x\nmode=fast",
		"LABELS": "app=web\nsrc=https://u:Zq9lb@git.example.com", "DIFF": "true"}, false)
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "Zq9") && !strings.HasPrefix(l, "##mz[task.setsecret]https://svc:Zq9pw@") && !strings.HasPrefix(l, "##mz[task.setsecret]https://u:Zq9lb@") {
			t.Errorf("a credential is in the line %q", l)
		}
	}
	if err != nil || !strings.Contains(log, `"mode":"(hidden)"`) || !strings.Contains(log, `"app":"web"`) ||
		!strings.Contains(log, "+label src=(hidden)") || !strings.Contains(log, "+option mode=fast") ||
		strings.Count(log, "]labels: the value is on the docker command line") != 1 {
		t.Errorf("%v\n%s", err, log)
	}
}

func TestErrors(t *testing.T) {
	d := newDaemon(nil)
	d.down = true
	for _, state := range []string{"present", "absent"} {
		if _, _, err := try(t, d, map[string]string{"VOLUMENAME": "data", "STATE": state}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
			t.Errorf("daemon down, %s: %v", state, err)
		}
	}
	d = newDaemon(map[string]volume{"busy": {Driver: "local"}})
	if _, _, err := try(t, d, map[string]string{"VOLUMENAME": "busy", "STATE": "absent"}, false); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("busy: %v", err)
	}
	d = newDaemon(nil)
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"VOLUMENAME": "data"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	d := newDaemon(nil)
	if _, _, err := try(t, d, map[string]string{"VOLUMENAME": "data", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "60"}, false); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Changes[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= volume create -- data" || d.f.Last.Timeout.Seconds() != 60 {
		t.Errorf("changes %q timeout %v", got, d.f.Last.Timeout)
	}
}
