// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

// helmFake is the helm repository config: a list of repositories, as helm keeps it.
type helmFake struct {
	repos []entry
	stdin []string
	f     kube.Fake
}

func newHelm(repos ...entry) *helmFake {
	h := &helmFake{repos: repos}
	h.f.Reply = h.reply
	return h
}

func (h *helmFake) reply(argv []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	h.stdin = append(h.stdin, h.f.Last.Stdin)
	switch strings.Join(argv[1:3], " ") {
	case "repo list":
		if len(h.repos) == 0 {
			return fail("Error: no repositories to show")
		}
		b, _ := json.Marshal(h.repos)
		return cmdrun.Result{Stdout: string(b)}, nil
	case "repo add":
		force := strings.Contains(strings.Join(argv, " "), "--force-update")
		for i, e := range h.repos {
			if e.Name == argv[3] {
				if !force && e.URL != argv[4] {
					return fail("Error: repository name (" + argv[3] + ") already exists, please specify a different name")
				}
				h.repos[i].URL = argv[4]
				return cmdrun.Result{Stdout: `"` + argv[3] + `" has been added to your repositories`}, nil
			}
		}
		h.repos = append(h.repos, entry{argv[3], argv[4]})
		return cmdrun.Result{Stdout: `"` + argv[3] + `" has been added to your repositories`}, nil
	case "repo remove":
		for i, e := range h.repos {
			if e.Name == argv[3] {
				h.repos = append(h.repos[:i], h.repos[i+1:]...)
				return cmdrun.Result{}, nil
			}
		}
		return fail("Error: no repo named " + argv[3] + " found")
	}
	return fail("unknown command")
}

var inputs = []string{"REPONAME", "REPOURL", "REPOSTATE", "REPOUSERNAME", "REPOPASSWORD", "PASSCREDENTIALS", "FORCEUPDATE", "INSECURESKIPTLSVERIFY"}

func try(t *testing.T, h *helmFake, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	tmp := t.TempDir()
	t.Setenv("MZ_TEMP", tmp)
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, h.f.Exec)
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
	return r, out.String(), err
}

func TestRun(t *testing.T) {
	stable := entry{"stable", "https://charts.example.com"}
	tests := []struct {
		name      string
		have      []entry
		in        map[string]string
		checkOnly bool
		changes   int
		after     string
	}{
		{"add to none", nil, map[string]string{"REPOURL": "https://charts.example.com"}, false, 1, "stable=https://charts.example.com"},
		{"add keeps others", []entry{{"other", "http://o"}}, map[string]string{"REPOURL": "https://charts.example.com"}, false, 1, "other=http://o|stable=https://charts.example.com"},
		{"present already", []entry{stable}, map[string]string{"REPOURL": "https://charts.example.com/"}, false, 0, "stable=https://charts.example.com"},
		{"add, checkOnly", nil, map[string]string{"REPOURL": "https://charts.example.com"}, true, 0, ""},
		{"replace with forceUpdate", []entry{{"stable", "https://old"}}, map[string]string{"REPOURL": "https://charts.example.com", "FORCEUPDATE": "true"}, false, 1, "stable=https://charts.example.com"},
		{"remove", []entry{stable, {"other", "http://o"}}, map[string]string{"REPOSTATE": "absent"}, false, 1, "other=http://o"},
		{"absent already", nil, map[string]string{"REPOSTATE": "absent"}, false, 0, ""},
		{"remove, checkOnly", []entry{stable}, map[string]string{"REPOSTATE": "Absent"}, true, 0, "stable=https://charts.example.com"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHelm(tc.have...)
			tc.in["REPONAME"] = "stable"
			r, log, err := try(t, h, tc.in, tc.checkOnly)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, e := range h.repos {
				got = append(got, e.Name+"="+e.URL)
			}
			if len(h.f.Changes) != tc.changes || r.Changed != (tc.changes > 0 || tc.checkOnly) || strings.Join(got, "|") != tc.after {
				t.Errorf("changes %q changed %v repos %q, want %d changes and %q\n%s", h.f.Changes, r.Changed, got, tc.changes, tc.after, log)
			}
			if tc.checkOnly && !strings.Contains(log, "Would ") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			if !tc.checkOnly && tc.in["FORCEUPDATE"] == "" {
				h.f.Changes = nil
				if r, _, err := try(t, h, tc.in, false); err != nil || r.Changed || len(h.f.Changes) != 0 {
					t.Errorf("second run: %v changed %v %q", err, r.Changed, h.f.Changes)
				}
			}
		})
	}
}

func TestFlagsAndPassword(t *testing.T) {
	h := newHelm()
	_, log, err := try(t, h, map[string]string{"REPONAME": "priv", "REPOURL": "https://charts.example.com", "REPOUSERNAME": "bob",
		"REPOPASSWORD": "s3cret-pw", "PASSCREDENTIALS": "true", "INSECURESKIPTLSVERIFY": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "helm repo add priv https://charts.example.com --pass-credentials --insecure-skip-tls-verify --username=bob --password-stdin"
	if len(h.f.Changes) != 1 || h.f.Changes[0] != want {
		t.Errorf("changes %q, want %q", h.f.Changes, want)
	}
	if h.stdin[len(h.stdin)-1] != "s3cret-pw" {
		t.Errorf("stdin %q", h.stdin)
	}
	if !strings.Contains(log, "##mz[task.setsecret]s3cret-pw") {
		t.Errorf("password not masked:\n%s", log)
	}
	for _, c := range h.f.Calls {
		if strings.Contains(c, "s3cret") {
			t.Errorf("password on a command line: %q", c)
		}
	}
	if strings.Count(log, "s3cret-pw") != 1 {
		t.Errorf("password in the log beyond the mask:\n%s", log)
	}
}

func TestErrors(t *testing.T) {
	h := newHelm(entry{"stable", "https://old"})
	if _, _, err := try(t, h, map[string]string{"REPONAME": "stable", "REPOURL": "https://new"}, false); err == nil ||
		!strings.Contains(err.Error(), "set forceUpdate") || len(h.f.Changes) != 0 {
		t.Errorf("other URL: %v %q", err, h.f.Changes)
	}
	// A repository added with a login in its URL: the password reaches neither the error nor the log.
	h = newHelm(entry{"stable", "https://bob:hunter2@old"})
	if _, log, err := try(t, h, map[string]string{"REPONAME": "stable", "REPOURL": "https://new"}, false); err == nil ||
		strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "points to https://old,") || strings.Contains(log, "hunter2") {
		t.Errorf("stored login: %v\n%s", err, log)
	}
	if _, log, _ := try(t, h, map[string]string{"REPONAME": "stable", "REPOURL": "https://new", "FORCEUPDATE": "true"}, false); strings.Contains(log, "hunter2") {
		t.Errorf("stored login logged:\n%s", log)
	}
	// A token as the user name, or in the query, is a credential too: neither reaches the error nor the log.
	h = newHelm(entry{"stable", "https://ghp_tok3n@old/charts?access_token=qtok3n"})
	if _, log, err := try(t, h, map[string]string{"REPONAME": "stable", "REPOURL": "https://new"}, false); err == nil ||
		strings.Contains(err.Error()+log, "tok3n") || !strings.Contains(err.Error(), "points to https://old/charts,") {
		t.Errorf("stored token: %v\n%s", err, log)
	}
	if _, log, _ := try(t, h, map[string]string{"REPONAME": "stable", "REPOURL": "https://new", "FORCEUPDATE": "true"}, false); strings.Contains(log, "tok3n") {
		t.Errorf("stored token logged:\n%s", log)
	}
	// A login over plain http is refused, except to this machine; removing such a repository still works.
	h = newHelm()
	login := map[string]string{"REPONAME": "priv", "REPOURL": "http://charts.example.com", "REPOUSERNAME": "bob", "REPOPASSWORD": "pw"}
	if _, _, err := try(t, h, login, false); err == nil || !strings.Contains(err.Error(), "need an https repoUrl") || len(h.f.Calls) != 0 {
		t.Errorf("login over http: %v %q", err, h.f.Calls)
	}
	for _, u := range []string{"http://localhost:8879", "http://127.0.0.1:8879/charts", "http://[::1]:8879"} {
		login["REPOURL"] = u
		if r, _, err := try(t, newHelm(), login, false); err != nil || !r.Changed {
			t.Errorf("login over loopback %s: %v", u, err)
		}
	}
	login["REPOURL"], login["REPOSTATE"] = "http://charts.example.com", "absent"
	h = newHelm(entry{"priv", "http://charts.example.com"})
	if r, _, err := try(t, h, login, false); err != nil || !r.Changed {
		t.Errorf("absent over http: %v", err)
	}
	h = newHelm(entry{"stable", "https://old"})
	h.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: "Error: permission denied"}, errors.New("exit 1")
	}
	if _, _, err := try(t, h, map[string]string{"REPONAME": "stable", "REPOURL": "https://new"}, false); err == nil ||
		!strings.Contains(err.Error(), "permission denied") || len(h.f.Changes) != 0 {
		t.Errorf("list failure: %v %q", err, h.f.Changes)
	}
	h.f.Reply = func([]string) (cmdrun.Result, error) { return cmdrun.Result{Stdout: "not json"}, nil }
	if _, _, err := try(t, h, map[string]string{"REPONAME": "stable", "REPOURL": "https://new"}, false); err == nil || !strings.Contains(err.Error(), "no JSON") {
		t.Errorf("bad JSON: %v", err)
	}
	h.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "helm", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, h, map[string]string{"REPONAME": "stable", "REPOURL": "https://new"}, false); err == nil || !strings.Contains(err.Error(), "helm is not on PATH") {
		t.Errorf("no helm: %v", err)
	}
}
