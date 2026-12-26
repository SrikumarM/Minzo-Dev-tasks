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

// daemon is a fake swarm manager holding nodes; its Fake records the calls.
type daemon struct {
	nodes  map[string]*node
	worker bool // the daemon is not a manager
	f      docker.Fake
}

func newDaemon() *daemon {
	n := &node{}
	n.Spec.Labels = map[string]string{"zone": "a", "disk": "ssd", "old": "1"}
	n.Spec.Role, n.Spec.Availability = "worker", "active"
	d := &daemon{nodes: map[string]*node{"node-1": n}}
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
	name := args[len(args)-1]
	host := name
	n, ok := d.nodes[name]
	if !ok && strings.HasPrefix("abc", name) { // as the daemon: node-1's ID abc, or a prefix of it
		host = "node-1"
		n, ok = d.nodes[host]
	}
	if !ok {
		return fail("Error response from daemon: node " + name + " not found")
	}
	switch strings.Join(args[:2], " ") {
	case "node inspect":
		b, _ := json.Marshal([]any{map[string]any{"ID": "abc", "Spec": n.Spec, "Description": map[string]any{"Hostname": host}}})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "node update":
		labels := maps.Clone(n.Spec.Labels)
		for _, a := range args[2 : len(args)-2] {
			k, v, _ := strings.Cut(a, "=")
			switch k {
			case "--label-add":
				lk, lv, _ := strings.Cut(v, "=")
				labels[lk] = lv
			case "--label-rm":
				delete(labels, v)
			case "--availability":
				n.Spec.Availability = v
			case "--role":
				n.Spec.Role = v
			}
		}
		n.Spec.Labels = labels
		return cmdrun.Result{Stdout: name}, nil
	}
	return fail("unknown command")
}

// try runs the task once with the inputs on d and returns the log.
func try(t *testing.T, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range []string{"HOSTNAME", "LABELS", "LABELSSTATE", "LABELSTOREMOVE", "AVAILABILITY", "ROLE",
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
	tests := []struct {
		name    string
		in      map[string]string
		changes string
		labels  string // the node's labels after, sorted key=value joined by ,
		err     string
	}{
		{"nothing given", map[string]string{"HOSTNAME": "node-1"}, "", "disk=ssd,old=1,zone=a", ""},
		{"same values", map[string]string{"HOSTNAME": "node-1", "LABELS": "zone=a", "AVAILABILITY": "active", "ROLE": "worker"}, "", "disk=ssd,old=1,zone=a", ""},
		{"merge add and change", map[string]string{"HOSTNAME": "node-1", "LABELS": "zone=b\nrack=r1,r2"},
			"node update --label-add=rack=r1,r2 --label-add=zone=b -- abc", "disk=ssd,old=1,rack=r1,r2,zone=b", ""},
		{"merge remove", map[string]string{"HOSTNAME": "node-1", "LABELSTOREMOVE": "old, missing, old"}, "node update --label-rm=old -- abc", "disk=ssd,zone=a", ""},
		{"remove but labels keeps it", map[string]string{"HOSTNAME": "node-1", "LABELS": "old=1", "LABELSTOREMOVE": "old"}, "", "disk=ssd,old=1,zone=a", ""},
		{"replace", map[string]string{"HOSTNAME": "node-1", "LABELS": "zone=a\nnew=x", "LABELSSTATE": "replace", "LABELSTOREMOVE": "zone"},
			"node update --label-add=new=x --label-rm=disk --label-rm=old -- abc", "new=x,zone=a", ""},
		{"replace with none removes all", map[string]string{"HOSTNAME": "node-1", "LABELSSTATE": "replace"},
			"node update --label-rm=disk --label-rm=old --label-rm=zone -- abc", "", ""},
		{"drain and promote", map[string]string{"HOSTNAME": "node-1", "AVAILABILITY": "drain", "ROLE": "manager"},
			"node update --availability=drain --role=manager -- abc", "disk=ssd,old=1,zone=a", ""},
		{"empty value", map[string]string{"HOSTNAME": "node-1", "LABELS": "flag="}, "node update --label-add=flag= -- abc", "disk=ssd,flag=,old=1,zone=a", ""},
		{"missing node", map[string]string{"HOSTNAME": "node-9", "ROLE": "manager"}, "", "disk=ssd,old=1,zone=a", "not in the swarm"},
		{"by its ID", map[string]string{"HOSTNAME": "abc", "LABELS": "zone=b"}, "node update --label-add=zone=b -- abc", "disk=ssd,old=1,zone=b", ""},
		// docker node inspect also matches an ID prefix: that node is not the one named
		{"an ID prefix is not the node", map[string]string{"HOSTNAME": "ab", "LABELS": "zone=b"}, "", "disk=ssd,old=1,zone=a", "not in the swarm"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, checkOnly := range []bool{true, false} {
				d := newDaemon()
				r, log, err := try(t, d, tc.in, checkOnly)
				if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
					t.Fatalf("error %v, want %q", err, tc.err)
				}
				if checkOnly {
					if len(d.f.Changes) > 0 || r.Changed != (tc.changes != "") {
						t.Errorf("check-only: changed %v, changes %q\n%s", r.Changed, d.f.Changes, log)
					}
					continue
				}
				if got := strings.Join(d.f.Changes, "|"); got != tc.changes || r.Changed != (tc.changes != "") {
					t.Errorf("changes %q, want %q", got, tc.changes)
				}
				var kv []string
				for _, k := range slices.Sorted(maps.Keys(d.nodes["node-1"].Spec.Labels)) {
					kv = append(kv, k+"="+d.nodes["node-1"].Spec.Labels[k])
				}
				if got := strings.Join(kv, ","); got != tc.labels {
					t.Errorf("labels %q, want %q", got, tc.labels)
				}
				if tc.err == "" {
					if !strings.Contains(log, `variable=node;isOutput=true]{"Description":{"Hostname":"node-1"},"ID":"abc"`) {
						t.Errorf("no node output:\n%s", log)
					}
					d.f.Changes = nil
					if r, _, err = try(t, d, tc.in, false); err != nil || r.Changed || len(d.f.Changes) > 0 {
						t.Errorf("second run: %v %v %q", err, r.Changed, d.f.Changes)
					}
				}
			}
		})
	}
}

func TestNotManagerAndMissingCLI(t *testing.T) {
	d := newDaemon()
	d.worker = true
	if _, _, err := try(t, d, map[string]string{"HOSTNAME": "node-1"}, false); err == nil || !strings.Contains(err.Error(), "not a swarm manager") {
		t.Errorf("worker: %v", err)
	}
	d.f.Reply = func([]string) (cmdrun.Result, error) { return cmdrun.Result{RC: -1}, exec.ErrNotFound }
	if _, _, err := try(t, d, map[string]string{"HOSTNAME": "node-1"}, false); err == nil || !strings.Contains(err.Error(), "not on PATH") {
		t.Errorf("missing CLI: %v", err)
	}
}

// A manager that demotes itself can no longer read the node: the change is made, so the run succeeds.
func TestDemoteSelf(t *testing.T) {
	d := newDaemon()
	d.nodes["node-1"].Spec.Role = "manager"
	inner := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		res, err := inner(args)
		if slices.Contains(args, "update") {
			d.worker = true // the node is a worker from now on
		}
		return res, err
	}
	r, log, err := try(t, d, map[string]string{"HOSTNAME": "node-1", "ROLE": "worker"}, false)
	if err != nil || !r.Changed || d.nodes["node-1"].Spec.Role != "worker" || !strings.Contains(log, "variable=node;isOutput=true]\n") {
		t.Errorf("demote self: %v changed %v role %s\n%s", err, r.Changed, d.nodes["node-1"].Spec.Role, log)
	}
	// Any other failed read after an update still fails the step.
	d = newDaemon()
	inner = d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		res, err := inner(args)
		if slices.Contains(args, "update") {
			d.worker = true
		}
		return res, err
	}
	if _, _, err := try(t, d, map[string]string{"HOSTNAME": "node-1", "AVAILABILITY": "drain"}, false); err == nil {
		t.Error("a failed read after an availability change gave no error")
	}
}
