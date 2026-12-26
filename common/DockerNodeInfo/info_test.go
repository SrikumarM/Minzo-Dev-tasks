// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

// daemon is a fake swarm manager; its Fake records the calls.
type daemon struct {
	nodes  []string // hostnames; the IDs are id-<hostname>
	worker bool
	f      docker.Fake
}

func newDaemon(nodes ...string) *daemon {
	d := &daemon{nodes: nodes}
	d.f.Reply = d.reply
	return d
}

func fail(msg string) (cmdrun.Result, error) {
	return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	if d.worker {
		return fail("Error response from daemon: This node is not a swarm manager.")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	switch strings.Join(args[:2], " ") {
	case "node ls":
		var ids []string
		for _, n := range d.nodes {
			ids = append(ids, "id-"+n)
		}
		return cmdrun.Result{Stdout: strings.Join(ids, "\n")}, nil
	case "node inspect":
		var out []string
		for _, a := range args[3:] {
			found := false
			for i, n := range d.nodes {
				if a == n || a == "id-"+n || a == "self" && i == 0 {
					out, found = append(out, `{"Description":{"Hostname":"`+n+`"},"ID":"id-`+n+`"}`), true
				}
			}
			for _, n := range d.nodes { // as the daemon: an ID prefix also matches
				if !found && strings.HasPrefix("id-"+n, a) {
					out, found = append(out, `{"Description":{"Hostname":"`+n+`"},"ID":"id-`+n+`"}`), true
				}
			}
			if !found {
				return fail("Error response from daemon: node " + a + " not found")
			}
		}
		return cmdrun.Result{Stdout: "[" + strings.Join(out, ",") + "]"}, nil
	}
	return fail("unknown command")
}

func try(t *testing.T, d *daemon, in map[string]string) (string, error) {
	t.Helper()
	for _, k := range []string{"NAME", "SELF", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"} {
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

// A label value that looks like a credential, or holds a URL user, is hidden in the json output.
func TestLabelsHidden(t *testing.T) {
	f := &docker.Fake{Reply: func(args []string) (cmdrun.Result, error) {
		return cmdrun.Result{Stdout: `[{"ID":"n1","Description":{"Hostname":"m1","Engine":{"Labels":{"zone":"a","x.token":"ENGTOK"}}},"Spec":{"Labels":{"hook":"https://u:URLPW@h/","hook2":"https://h/x?sig=QSIG2"}}}]`}, nil
	}}
	d := &daemon{f: *f}
	log, err := try(t, d, map[string]string{"NAME": "m1"})
	if err != nil || strings.Contains(log, "ENGTOK") || strings.Contains(log, "URLPW") || strings.Contains(log, "QSIG2") || !strings.Contains(log, `"zone":"a"`) {
		t.Errorf("%v\n%s", err, log)
	}
}

func TestRun(t *testing.T) {
	tests := []struct {
		name  string
		nodes []string
		in    map[string]string
		json  string
		err   string
	}{
		{"all", []string{"m1", "w1"}, nil, `[{"Description":{"Hostname":"m1"},"ID":"id-m1"},{"Description":{"Hostname":"w1"},"ID":"id-w1"}]`, ""},
		{"none", nil, nil, `[]`, ""},
		{"names with a missing one", []string{"m1", "w1"}, map[string]string{"NAME": "w1, nope\nid-m1"}, `[{"Description":{"Hostname":"w1"},"ID":"id-w1"},{"Description":{"Hostname":"m1"},"ID":"id-m1"}]`, ""},
		{"a node named twice is listed once", []string{"m1", "w1"}, map[string]string{"NAME": "w1, id-w1\nw1"}, `[{"Description":{"Hostname":"w1"},"ID":"id-w1"}]`, ""},
		{"an ID prefix is not the node", []string{"m1", "w1"}, map[string]string{"NAME": "id-w"}, `[]`, ""},
		{"self", []string{"m1", "w1"}, map[string]string{"SELF": "true"}, `[{"Description":{"Hostname":"m1"},"ID":"id-m1"}]`, ""},
		{"self wins over name", []string{"m1", "w1"}, map[string]string{"NAME": "w1", "SELF": "true"}, `[{"Description":{"Hostname":"m1"},"ID":"id-m1"}]`, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon(tc.nodes...)
			log, err := try(t, d, tc.in)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) || len(d.f.Calls) > 0 {
					t.Fatalf("error %v, calls %q", err, d.f.Calls)
				}
				return
			}
			if err != nil || !strings.Contains(log, "variable=json;isOutput=true]"+task.Escape(tc.json)+"\n") || !strings.Contains(log, "variable=resultFile;") {
				t.Errorf("%v\n%s", err, log)
			}
			if len(d.f.Changes) > 0 {
				t.Errorf("changes %q", d.f.Changes)
			}
		})
	}
	d := newDaemon("m1")
	d.worker = true
	if _, err := try(t, d, nil); err == nil || !strings.Contains(err.Error(), "not a swarm manager") {
		t.Errorf("worker: %v", err)
	}
}

var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "-x", "--x", "../x", "/"}

func TestInvalid(t *testing.T) {
	cases := map[string]map[string]string{
		"self yes":    {"SELF": "yes"},
		"host ssh":    {"DOCKERHOST": "ssh://db"},
		"timeout abc": {"TIMEOUT": "abc"},
		"name long":   {"NAME": strings.Repeat("a", 256)},
	}
	for _, s := range injections {
		cases["name "+s] = map[string]string{"NAME": "m1," + s}
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			d := newDaemon("m1")
			if _, err := try(t, d, in); err == nil || len(d.f.Calls) > 0 {
				t.Errorf("error %v, calls %q", err, d.f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic, never a change, and an invalid name never reaches the CLI.
func FuzzInputs(f *testing.F) {
	f.Add("m1,w1", "")
	f.Add("", "true")
	f.Add("x;echo INJECTED\n-x", "yes")
	f.Fuzz(func(t *testing.T, name, self string) {
		if strings.ContainsRune(name+self, 0) {
			return // an environment variable cannot hold a NUL byte
		}
		d := newDaemon("m1", "w1")
		_, err := try(t, d, map[string]string{"NAME": name, "SELF": self})
		if len(d.f.Changes) > 0 {
			t.Fatalf("changes %q", d.f.Changes)
		}
		for _, n := range task.List("name") {
			if !nodeName.MatchString(n) && (err == nil || len(d.f.Calls) > 0) {
				t.Fatalf("invalid name %q: %v, calls %q", n, err, d.f.Calls)
			}
		}
	})
}
