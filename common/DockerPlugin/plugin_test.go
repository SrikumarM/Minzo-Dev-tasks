// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

type installed struct {
	id      string
	enabled bool
	env     map[string]string
}

// daemon is a fake Docker daemon with installed plugins and a registry to install from.
type daemon struct {
	plugins  map[string]*installed // by the name docker shows
	registry map[string]bool       // remote -> asks for permissions
	setFails bool
	f        docker.Fake
}

func newDaemon() *daemon {
	d := &daemon{plugins: map[string]*installed{}, registry: map[string]bool{"vieux/sshfs:latest": true, "rexray/ebs:0.11": false}}
	d.f.Reply = d.reply
	return d
}

func (d *daemon) add(name string, enabled bool, env map[string]string) {
	d.plugins[name] = &installed{id: "f00d" + name, enabled: enabled, env: env}
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	i := slices.Index(args, "--")
	if len(args) < 2 || args[0] != "plugin" || i < 0 {
		return fail("bad command")
	}
	flags, name, rest := args[2:i], args[i+1], args[i+2:]
	p := d.plugins[familiar(name)]
	if p == nil && args[1] != "install" {
		for _, x := range d.plugins {
			if strings.HasPrefix(x.id, name) {
				p = x
			}
		}
		if p == nil {
			return fail("Error: No such plugin: " + name)
		}
	}
	switch args[1] {
	case "inspect":
		for n, x := range d.plugins {
			if x == p {
				var env []string
				for _, k := range slices.Sorted(maps.Keys(x.env)) {
					env = append(env, k+"="+x.env[k])
				}
				b, _ := json.Marshal([]any{map[string]any{"Id": x.id, "Name": n, "Enabled": x.enabled, "Settings": map[string]any{"Env": env, "Mounts": []any{}}}})
				return cmdrun.Result{Stdout: string(b)}, nil
			}
		}
	case "install":
		perms, ok := d.registry[familiar(name)]
		if !ok {
			return fail("Error response from daemon: pull access denied for " + name)
		}
		local := name
		if perms && !slices.Contains(flags, "--grant-all-permissions") {
			return fail("Error: plugin " + name + " is requesting privileges: denied")
		}
		if !slices.Contains(flags, "--disable") {
			return fail("the task should install disabled")
		}
		for _, f := range flags {
			if a, ok := strings.CutPrefix(f, "--alias="); ok {
				local = a
			}
		}
		if d.plugins[familiar(local)] != nil {
			return fail("Error response from daemon: plugin " + local + " already exists")
		}
		env := map[string]string{"DEBUG": "0"}
		for _, kv := range rest {
			k, v, _ := strings.Cut(kv, "=")
			env[k] = v
		}
		d.add(familiar(local), false, env)
		return cmdrun.Result{Stdout: "Installed plugin " + name}, nil
	case "enable":
		if p.enabled {
			return fail("Error response from daemon: plugin " + name + " is already enabled")
		}
		p.enabled = true
	case "disable":
		if !p.enabled {
			return fail("Error response from daemon: plugin " + name + " is already disabled")
		}
		p.enabled = false
	case "set":
		if p.enabled {
			return fail("Error response from daemon: cannot set on an active plugin, disable plugin before setting")
		}
		if d.setFails {
			return fail("Error response from daemon: setting not allowed")
		}
		for _, kv := range rest {
			k, v, _ := strings.Cut(kv, "=")
			p.env[k] = v
		}
	case "rm":
		if p.enabled && !slices.Contains(flags, "--force") {
			return fail("Error response from daemon: plugin " + name + " is enabled")
		}
		for n, x := range d.plugins {
			if x == p {
				delete(d.plugins, n)
			}
		}
	default:
		return fail("unknown command")
	}
	return cmdrun.Result{Stdout: name}, nil
}

var inputNames = []string{"PLUGINNAME", "ALIAS", "STATE", "PLUGINOPTIONS", "FORCEREMOVE", "ENABLETIMEOUT", "GRANTALLPERMISSIONS", "DIFF",
	"DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// try runs the task once with the inputs on d and returns the log.
func try(t *testing.T, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputNames {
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
	disabled := func(d *daemon) { d.add("vieux/sshfs:latest", false, map[string]string{"DEBUG": "0"}) }
	enabled := func(d *daemon) { d.add("vieux/sshfs:latest", true, map[string]string{"DEBUG": "0"}) }
	sshfs := map[string]string{"PLUGINNAME": "vieux/sshfs", "GRANTALLPERMISSIONS": "true"}
	w := func(kv ...string) map[string]string {
		m := maps.Clone(sshfs)
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	tests := []struct {
		name      string
		setup     func(d *daemon)
		in        map[string]string
		checkOnly bool
		changes   string
		changed   bool
		state     string // of vieux/sshfs:latest after: missing, enabled, disabled
	}{
		{"install", nil, sshfs, false, "plugin install --disable --grant-all-permissions -- vieux/sshfs", true, "disabled"},
		{"install with settings", nil, w("PLUGINOPTIONS", "DEBUG=1\nsshkey.source=x"), false, "", false, "missing"}, // refused: see TestInvalid
		{"install, no permissions asked", nil, map[string]string{"PLUGINNAME": "rexray/ebs:0.11", "PLUGINOPTIONS": "REGION=eu\nDEBUG=1"}, false,
			"plugin install --disable -- rexray/ebs:0.11 DEBUG=1 REGION=eu", true, "missing"},
		{"install and enable", nil, w("STATE", "enable", "ENABLETIMEOUT", "90"), false,
			"plugin install --disable --grant-all-permissions -- vieux/sshfs|plugin enable --timeout=90 -- vieux/sshfs", true, "enabled"},
		{"present, disabled: kept", disabled, sshfs, false, "", false, "disabled"},
		{"present, enabled: kept", enabled, sshfs, false, "", false, "enabled"},
		{"present, setting differs, disabled", disabled, w("PLUGINOPTIONS", "DEBUG=1"), false, "plugin set -- vieux/sshfs DEBUG=1", true, "disabled"},
		{"present, setting differs, enabled", enabled, w("PLUGINOPTIONS", "DEBUG=1\nNEW=x"), false,
			"plugin disable -- vieux/sshfs|plugin set -- vieux/sshfs DEBUG=1 NEW=x|plugin enable -- vieux/sshfs", true, "enabled"},
		{"present, same setting", enabled, w("PLUGINOPTIONS", "DEBUG=0"), false, "", false, "enabled"},
		{"enable", disabled, w("STATE", "Enable"), false, "plugin enable -- vieux/sshfs", true, "enabled"},
		{"enable, already", enabled, w("STATE", "enable"), false, "", false, "enabled"},
		{"enable with a setting", disabled, w("STATE", "enable", "PLUGINOPTIONS", "DEBUG=1"), false,
			"plugin set -- vieux/sshfs DEBUG=1|plugin enable -- vieux/sshfs", true, "enabled"},
		{"disable", enabled, w("STATE", "disable"), false, "plugin disable -- vieux/sshfs", true, "disabled"},
		{"disable, already", disabled, w("STATE", "disable"), false, "", false, "disabled"},
		{"disable with a setting", enabled, w("STATE", "disable", "PLUGINOPTIONS", "DEBUG=1"), false,
			"plugin disable -- vieux/sshfs|plugin set -- vieux/sshfs DEBUG=1", true, "disabled"},
		{"absent", disabled, w("STATE", "absent"), false, "plugin rm -- vieux/sshfs", true, "missing"},
		{"absent, enabled, force", enabled, w("STATE", "absent", "FORCEREMOVE", "true"), false, "plugin rm --force -- vieux/sshfs", true, "missing"},
		{"absent already", nil, w("STATE", "absent"), false, "", false, "missing"},
		{"absent, with a tag", disabled, w("STATE", "absent", "PLUGINNAME", "vieux/sshfs:latest"), false, "plugin rm -- vieux/sshfs:latest", true, "missing"},
		{"absent, docker.io name", disabled, w("STATE", "absent", "PLUGINNAME", "docker.io/vieux/sshfs"), false, "plugin rm -- docker.io/vieux/sshfs", true, "missing"},
		{"install, checkOnly", nil, w("STATE", "enable"), true, "", true, "missing"},
		{"setting, checkOnly", enabled, w("PLUGINOPTIONS", "DEBUG=1"), true, "", true, "enabled"},
		{"absent, checkOnly", disabled, w("STATE", "absent"), true, "", true, "disabled"},
		{"an ID prefix is not the plugin", func(d *daemon) { d.add("other:latest", false, nil); d.plugins["other:latest"].id = "abc123" },
			map[string]string{"PLUGINNAME": "abc", "STATE": "absent"}, false, "", false, "missing"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon()
			if tc.setup != nil {
				tc.setup(d)
			}
			r, log, err := try(t, d, tc.in, tc.checkOnly)
			if tc.name == "install with settings" {
				if err == nil {
					t.Error("a mount setting was not refused")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(d.f.Changes, "|"); got != tc.changes || r.Changed != tc.changed {
				t.Errorf("changes %q changed %v, want %q %v\n%s", got, r.Changed, tc.changes, tc.changed, log)
			}
			st := "missing"
			if p := d.plugins["vieux/sshfs:latest"]; p != nil {
				st = map[bool]string{true: "enabled", false: "disabled"}[p.enabled]
			}
			if st != tc.state {
				t.Errorf("state %s, want %s", st, tc.state)
			}
			if tc.checkOnly && !strings.Contains(log, "Would ") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			if !tc.checkOnly {
				d.f.Changes = nil
				r, log, err := try(t, d, tc.in, false)
				if err != nil || r.Changed || len(d.f.Changes) != 0 {
					t.Errorf("second run: %v changed %v changes %q\n%s", err, r.Changed, d.f.Changes, log)
				}
			}
		})
	}
}

func TestAliasOutputAndDiff(t *testing.T) {
	d := newDaemon()
	in := map[string]string{"PLUGINNAME": "rexray/ebs:0.11", "ALIAS": "ebs", "STATE": "enable", "PLUGINOPTIONS": "REGION=eu", "DIFF": "true"}
	_, log, err := try(t, d, in, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(d.f.Changes, "|"); got != "plugin install --disable --alias=ebs -- rexray/ebs:0.11 REGION=eu|plugin enable -- ebs" {
		t.Errorf("changes %q", got)
	}
	if d.plugins["ebs:latest"] == nil || !d.plugins["ebs:latest"].enabled {
		t.Errorf("plugins %v", d.plugins)
	}
	if !strings.Contains(log, `variable=plugin;isOutput=true]{"Enabled":true,"Id":"f00debs:latest","Name":"ebs:latest"`) {
		t.Errorf("plugin output:\n%s", log)
	}
	if !strings.Contains(log, "+enabled true") || !strings.Contains(log, "+env REGION=eu") {
		t.Errorf("diff:\n%s", log)
	}
	d.f.Changes = nil
	if r, _, err := try(t, d, in, false); err != nil || r.Changed {
		t.Errorf("second run by alias: %v %v %q", err, r.Changed, d.f.Changes)
	}
	_, log, _ = try(t, d, map[string]string{"PLUGINNAME": "rexray/ebs:0.11", "ALIAS": "ebs", "STATE": "absent", "FORCEREMOVE": "true"}, false)
	if !strings.Contains(log, "variable=plugin;isOutput=true]\n") || d.plugins["ebs:latest"] != nil {
		t.Errorf("absent should set an empty output:\n%s", log)
	}
}

// A setting made by hand, such as a secret key, reaches neither the output nor the diff.
func TestSettingsHidden(t *testing.T) {
	d := newDaemon()
	d.add("rexray/ebs:0.11", false, map[string]string{"EBS_SECRETKEY": "hand-set-key", "REGION": "us"})
	_, log, err := try(t, d, map[string]string{"PLUGINNAME": "rexray/ebs:0.11", "STATE": "enable", "PLUGINOPTIONS": "REGION=eu", "DIFF": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log, "hand-set-key") || !strings.Contains(log, task.Escape(`"Env":["EBS_SECRETKEY=(hidden)","REGION=(hidden)"]`)) ||
		!strings.Contains(log, "-env REGION=us") || !strings.Contains(log, "+env REGION=eu") {
		t.Errorf("log:\n%s", log)
	}
	// A credential-like setting given: masked, hidden in the diff (the old value too, so the diff shows no
	// change), warned of as on the command line.
	_, log, err = try(t, d, map[string]string{"PLUGINNAME": "rexray/ebs:0.11", "STATE": "enable", "PLUGINOPTIONS": "EBS_SECRETKEY=new-key-1", "DIFF": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "hand-set-key") || strings.Contains(l, "new-key-1") && l != "##mz[task.setsecret]new-key-1" {
			t.Errorf("a key is in the line %q", l)
		}
	}
	if !strings.Contains(log, "##mz[task.setsecret]new-key-1") || !strings.Contains(log, "Changing: set EBS_SECRETKEY") ||
		strings.Count(log, "]pluginOptions: the value is on the docker command line, where other local users can see it in the process list") != 1 {
		t.Errorf("log:\n%s", log)
	}
	// Args set by hand (docker plugin set p args=...) are hidden in the output too.
	if out := redact([]byte(`{"Name":"p","Settings":{"Args":["--secret-access-key=hand-set-arg"],"Env":["A=b"]}}`)); strings.Contains(out, "hand-set-arg") ||
		!strings.Contains(out, `"Args":["(hidden)"]`) {
		t.Errorf("redact: %s", out)
	}
}

func TestErrors(t *testing.T) {
	d := newDaemon()
	_, _, err := try(t, d, map[string]string{"PLUGINNAME": "vieux/sshfs"}, false)
	if err == nil || !strings.Contains(err.Error(), "set grantAllPermissions true") || len(d.plugins) != 0 {
		t.Errorf("permissions not granted: %v", err)
	}
	if _, _, err := try(t, d, map[string]string{"PLUGINNAME": "nobody/none"}, false); err == nil || !strings.Contains(err.Error(), "pull access denied") {
		t.Errorf("unknown plugin: %v", err)
	}
	if _, _, err := try(t, d, map[string]string{"PLUGINNAME": "vieux/sshfs", "STATE": "disable"}, true); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("disable missing: %v", err)
	}
	d.add("vieux/sshfs:latest", true, nil)
	d.f.Changes = nil
	for _, co := range []bool{false, true} {
		if _, _, err := try(t, d, map[string]string{"PLUGINNAME": "vieux/sshfs", "STATE": "absent"}, co); err == nil || !strings.Contains(err.Error(), "set forceRemove true") || len(d.f.Changes) != 0 {
			t.Errorf("absent enabled: %v %q", err, d.f.Changes)
		}
	}
	// a setting that fails on an enabled plugin enables it again
	d.setFails = true
	if _, _, err := try(t, d, map[string]string{"PLUGINNAME": "vieux/sshfs", "PLUGINOPTIONS": "DEBUG=1"}, false); err == nil || !d.plugins["vieux/sshfs:latest"].enabled ||
		strings.Join(d.f.Changes, "|") != "plugin disable -- vieux/sshfs|plugin set -- vieux/sshfs DEBUG=1|plugin enable -- vieux/sshfs" {
		t.Errorf("set fails: %v %q", err, d.f.Changes)
	}
	d = newDaemon()
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"PLUGINNAME": "vieux/sshfs"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	d = newDaemon()
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock"}, errors.New("exit 1")
	}
	if _, _, err := try(t, d, map[string]string{"PLUGINNAME": "vieux/sshfs", "STATE": "absent"}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
}

func TestFamiliar(t *testing.T) {
	for in, want := range map[string]string{"vieux/sshfs": "vieux/sshfs:latest", "docker.io/vieux/sshfs:1": "vieux/sshfs:1", "library/x": "x:latest",
		"reg:5000/a/b": "reg:5000/a/b:latest", "a/b@sha256:ab": "a/b@sha256:ab"} {
		if got := familiar(in); got != want {
			t.Errorf("familiar(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	d := newDaemon()
	if _, _, err := try(t, d, map[string]string{"PLUGINNAME": "rexray/ebs:0.11", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "600"}, false); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Changes[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= plugin install --disable -- rexray/ebs:0.11" || d.f.Last.Timeout.Seconds() != 600 {
		t.Errorf("changes %q timeout %v", got, d.f.Last.Timeout)
	}
}
