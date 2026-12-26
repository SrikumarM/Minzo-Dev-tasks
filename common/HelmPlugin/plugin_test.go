// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

const diffURL = "https://github.com/example/helm-diff"

// helmFake is the user's plugins folder; a URL installs the plugin diff, a local folder its plugin.yaml.
type helmFake struct {
	installed map[string]string // name -> version
	latest    string            // the version plugin update moves diff to
	version   string            // helm version --short
	f         kube.Fake
}

func newHelm(installed map[string]string) *helmFake {
	if installed == nil {
		installed = map[string]string{}
	}
	h := &helmFake{installed: installed, latest: "3.9.12", version: "v3.16.4+g7877b45"}
	h.f.Reply = h.reply
	return h
}

func (h *helmFake) reply(argv []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	switch strings.Join(argv[1:3], " ") {
	case "plugin list":
		out := "NAME   \tVERSION\tDESCRIPTION\n"
		for _, n := range slices.Sorted(maps.Keys(h.installed)) {
			out += n + "\t" + h.installed[n] + " \tsome plugin\n"
		}
		return cmdrun.Result{Stdout: out}, nil
	case "plugin install":
		name, ver := "diff", "3.9.11"
		if !strings.HasPrefix(argv[3], "https://") {
			name, ver = manifest(argv[3])
		}
		for _, a := range argv[4:] {
			if v, ok := strings.CutPrefix(a, "--version="); ok {
				ver = v
			}
			if strings.HasPrefix(a, "--verify") || strings.HasPrefix(a, "--keyring") {
				if !strings.HasPrefix(h.version, "v4") {
					return fail("Error: unknown flag: " + a)
				}
			}
		}
		if _, ok := h.installed[name]; ok {
			return fail("Error: plugin already exists")
		}
		h.installed[name] = ver
		return cmdrun.Result{Stdout: "Installed plugin: " + name}, nil
	case "plugin uninstall":
		if _, ok := h.installed[argv[3]]; !ok {
			return fail("Error: plugin: " + argv[3] + " not found")
		}
		delete(h.installed, argv[3])
		return cmdrun.Result{}, nil
	case "plugin update":
		h.installed[argv[3]] = h.latest
		return cmdrun.Result{Stdout: "Updated plugin: " + argv[3]}, nil
	case "version --short":
		return cmdrun.Result{Stdout: h.version}, nil
	}
	return fail("unknown command")
}

var inputs = []string{"STATE", "PLUGINPATH", "PLUGINNAME", "PLUGINVERSION", "VERIFY", "KEYRING"}

func try(t *testing.T, h *helmFake, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, h.f.Exec)
	return r, out.String(), err
}

// localPlugin is a plugin folder with a plugin.yaml.
func localPlugin(t *testing.T) string {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte("name: \"mzhello\"\r\nversion: 0.1.0\nusage: say hello\ncommand: \"$HELM_PLUGIN_DIR/hello.sh\"\n"), 0o644)
	return dir
}

func TestRun(t *testing.T) {
	local := localPlugin(t)
	tests := []struct {
		name      string
		have      map[string]string
		in        map[string]string
		checkOnly bool
		changes   int
		after     string
	}{
		{"install from URL by name", nil, map[string]string{"PLUGINPATH": diffURL, "PLUGINNAME": "diff"}, false, 1, "diff=3.9.11"},
		{"install a version", nil, map[string]string{"PLUGINPATH": diffURL, "PLUGINNAME": "diff", "PLUGINVERSION": "v3.9.10"}, false, 1, "diff=v3.9.10"},
		{"install from URL without name", nil, map[string]string{"PLUGINPATH": diffURL}, false, 1, "diff=3.9.11"},
		{"install local", nil, map[string]string{"PLUGINPATH": local}, false, 1, "mzhello=0.1.0"},
		{"install, checkOnly", nil, map[string]string{"PLUGINPATH": diffURL, "PLUGINNAME": "diff"}, true, 0, ""},
		{"present already", map[string]string{"diff": "3.9.11"}, map[string]string{"PLUGINPATH": diffURL, "PLUGINNAME": "diff", "PLUGINVERSION": "v3.9.11"}, false, 0, "diff=3.9.11"},
		{"present local already", map[string]string{"mzhello": "0.1.0"}, map[string]string{"PLUGINPATH": local}, false, 0, "mzhello=0.1.0"},
		{"remove", map[string]string{"diff": "3.9.11", "secrets": "4.6.0"}, map[string]string{"STATE": "absent", "PLUGINNAME": "diff"}, false, 1, "secrets=4.6.0"},
		{"absent already", nil, map[string]string{"STATE": "absent", "PLUGINNAME": "diff"}, false, 0, ""},
		{"remove, checkOnly", map[string]string{"diff": "3.9.11"}, map[string]string{"STATE": "absent", "PLUGINNAME": "diff"}, true, 0, "diff=3.9.11"},
		{"latest updates", map[string]string{"diff": "3.9.11"}, map[string]string{"STATE": "latest", "PLUGINNAME": "diff"}, false, 1, "diff=3.9.12"},
		{"latest, checkOnly", map[string]string{"diff": "3.9.11"}, map[string]string{"STATE": "latest", "PLUGINNAME": "diff"}, true, 0, "diff=3.9.11"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHelm(tc.have)
			r, log, err := try(t, h, tc.in, tc.checkOnly)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, p := range parseList(must(h.reply([]string{"helm", "plugin", "list"})).Stdout) {
				got = append(got, p.Name+"="+p.Version)
			}
			if len(h.f.Changes) != tc.changes || r.Changed != (tc.changes > 0 || tc.checkOnly) || strings.Join(got, "|") != tc.after {
				t.Errorf("changes %q changed %v plugins %q, want %d changes and %q\n%s", h.f.Changes, r.Changed, got, tc.changes, tc.after, log)
			}
			if tc.checkOnly && !strings.Contains(log, "Would ") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			if !tc.checkOnly {
				// The second run: latest finds no newer version, a URL without a name hits helm's refusal.
				h.f.Changes = nil
				r, log, err := try(t, h, tc.in, false)
				if err != nil || r.Changed {
					t.Errorf("second run: %v changed %v %q\n%s", err, r.Changed, h.f.Changes, log)
				}
			}
		})
	}
}

func must(res cmdrun.Result, _ error) cmdrun.Result { return res }

// Plain http reaches only this machine, where no one on the network can swap the plugin.
func TestHTTPLoopback(t *testing.T) {
	for _, u := range []string{"http://localhost:8080/diff.tgz", "http://127.0.0.1/diff.tgz", "http://[::1]:8080/diff.tgz"} {
		h := newHelm(nil)
		if r, _, err := try(t, h, map[string]string{"PLUGINPATH": u, "PLUGINNAME": "diff"}, true); err != nil || !r.Changed {
			t.Errorf("%s: %v", u, err)
		}
	}
	// absent installs nothing, so an http path left in the inputs does not stop the removal.
	h := newHelm(map[string]string{"diff": "3.9.11"})
	if r, _, err := try(t, h, map[string]string{"STATE": "absent", "PLUGINNAME": "diff", "PLUGINPATH": "http://plugins.example.com/diff.tgz"}, false); err != nil ||
		!r.Changed || len(h.installed) != 0 {
		t.Errorf("absent with an http path: %v %v", err, h.installed)
	}
}

func TestCheckOnlyNothingToDo(t *testing.T) {
	for _, in := range []map[string]string{{"PLUGINPATH": diffURL, "PLUGINNAME": "diff"}, {"STATE": "absent", "PLUGINNAME": "secrets"}} {
		h := newHelm(map[string]string{"diff": "3.9.11"})
		if r, log, err := try(t, h, in, true); err != nil || r.Changed || strings.Contains(log, "Would ") {
			t.Errorf("%v: %v changed %v\n%s", in, err, r.Changed, log)
		}
	}
}

func TestVerifyAndKeyring(t *testing.T) {
	keyring := filepath.Join(t.TempDir(), "pubring.gpg")
	os.WriteFile(keyring, []byte("keys"), 0o600)
	in := map[string]string{"PLUGINPATH": diffURL, "PLUGINNAME": "diff", "VERIFY": "false", "KEYRING": keyring}
	h := newHelm(nil)
	h.version = "v4.0.0+gabc"
	if _, _, err := try(t, h, in, false); err != nil || len(h.f.Changes) != 1 ||
		h.f.Changes[0] != "helm plugin install "+diffURL+" --verify=false --keyring="+keyring {
		t.Errorf("helm 4: %v %q", err, h.f.Changes)
	}
	h = newHelm(nil)
	if _, _, err := try(t, h, in, false); err == nil || !strings.Contains(err.Error(), "keyring needs helm 4") || len(h.f.Changes) != 0 {
		t.Errorf("helm 3 keyring: %v %q", err, h.f.Changes)
	}
	// The default verify true needs no flag on helm 4 or helm 3, nor a look at the version.
	for _, v := range []string{"v3.16.4", "v4.0.0"} {
		h = newHelm(nil)
		h.version = v
		if _, _, err := try(t, h, map[string]string{"PLUGINPATH": diffURL, "PLUGINNAME": "diff", "VERIFY": "true"}, false); err != nil ||
			h.f.Changes[0] != "helm plugin install "+diffURL || slices.Contains(h.f.Calls, "helm version --short") {
			t.Errorf("%s verify true: %v %q", v, err, h.f.Calls)
		}
	}
	// The agent fills in verify true for absent and latest too.
	h = newHelm(map[string]string{"diff": "3.9.11"})
	if _, _, err := try(t, h, map[string]string{"STATE": "latest", "PLUGINNAME": "diff", "VERIFY": "true"}, false); err != nil || h.installed["diff"] != "3.9.12" {
		t.Errorf("latest with verify: %v %v", err, h.installed)
	}
	if _, _, err := try(t, h, map[string]string{"STATE": "absent", "PLUGINNAME": "diff", "VERIFY": "true"}, false); err != nil || len(h.installed) != 0 {
		t.Errorf("absent with verify: %v %v", err, h.installed)
	}
	h = newHelm(nil)
	if _, _, err := try(t, h, map[string]string{"PLUGINPATH": diffURL, "PLUGINNAME": "diff", "VERIFY": "false"}, false); err != nil ||
		h.f.Changes[0] != "helm plugin install "+diffURL {
		t.Errorf("helm 3 verify false: %v %q", err, h.f.Changes)
	}
}

func TestErrors(t *testing.T) {
	h := newHelm(map[string]string{"diff": "3.9.11"})
	if _, _, err := try(t, h, map[string]string{"PLUGINPATH": diffURL, "PLUGINNAME": "diff", "PLUGINVERSION": "3.9.0"}, false); err == nil ||
		!strings.Contains(err.Error(), "is installed, not 3.9.0") || len(h.f.Changes) != 0 {
		t.Errorf("other version: %v %q", err, h.f.Changes)
	}
	h = newHelm(nil)
	if _, _, err := try(t, h, map[string]string{"STATE": "latest", "PLUGINNAME": "diff"}, false); err == nil || !strings.Contains(err.Error(), "is not installed") {
		t.Errorf("latest of none: %v", err)
	}
	h.version = "nonsense"
	if _, _, err := try(t, h, map[string]string{"PLUGINPATH": diffURL, "VERIFY": "false"}, false); err == nil || !strings.Contains(err.Error(), "not a version") {
		t.Errorf("bad helm version: %v", err)
	}
	h.f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[2] == "install" {
			return cmdrun.Result{RC: 1, Stderr: "Error: exec: git not found"}, errors.New("exit 1")
		}
		return h.reply(argv)
	}
	if _, _, err := try(t, h, map[string]string{"PLUGINPATH": diffURL}, false); err == nil || !strings.Contains(err.Error(), "git not found") {
		t.Errorf("install fails: %v", err)
	}
	h.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "helm", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, h, map[string]string{"PLUGINPATH": diffURL}, false); err == nil || !strings.Contains(err.Error(), "helm is not on PATH") {
		t.Errorf("no helm: %v", err)
	}
}
