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
	d := &daemon{nodes: map[string]*node{}}
	d.add("node-1", "abc", "node-1")
	d.f.Reply = d.reply
	return d
}

// add adds a worker node under key with the ID and the hostname it reports.
func (d *daemon) add(key, id, host string) {
	n := &node{ID: id}
	n.Description.Hostname = host
	n.Spec.Labels = map[string]string{"zone": "a", "disk": "ssd", "old": "1"}
	n.Spec.Role, n.Spec.Availability = "worker", "active"
	d.nodes[key] = n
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
	if strings.Join(args[:2], " ") == "node ls" {
		var lines []string
		for _, k := range slices.Sorted(maps.Keys(d.nodes)) {
			b, _ := json.Marshal(map[string]any{"ID": d.nodes[k].ID, "Hostname": d.nodes[k].Description.Hostname, "Status": "Ready"})
			lines = append(lines, string(b))
		}
		return cmdrun.Result{Stdout: strings.Join(lines, "\n") + "\n"}, nil
	}
	name := args[len(args)-1]
	var n *node
	for _, match := range []func(*node) bool{ // as the daemon: full ID, then hostname, then ID prefix
		func(x *node) bool { return x.ID == name },
		func(x *node) bool { return x.Description.Hostname == name },
		func(x *node) bool { return strings.HasPrefix(x.ID, name) },
	} {
		for _, k := range slices.Sorted(maps.Keys(d.nodes)) {
			if n == nil && match(d.nodes[k]) {
				n = d.nodes[k]
			}
		}
	}
	if n == nil {
		return fail("Error response from daemon: node " + name + " not found")
	}
	switch strings.Join(args[:2], " ") {
	case "node inspect":
		b, _ := json.Marshal([]any{map[string]any{"ID": n.ID, "Spec": n.Spec, "Description": map[string]any{"Hostname": n.Description.Hostname}}})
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
		{"drain and promote", map[string]string{"HOSTNAME": "abc", "AVAILABILITY": "drain", "ROLE": "manager"},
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

// A node picks its own hostname: promoting needs the full ID, and a hostname two nodes claim changes nothing.
func TestHostnameIsNotIdentity(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*daemon)
		in    map[string]string
		err   string
	}{
		{"promote by hostname", nil, map[string]string{"HOSTNAME": "node-1", "ROLE": "manager"}, "needs the node named by its full ID"},
		{"promote by a hostname that looks like an ID", func(d *daemon) { d.add("spoof", "zzz", "def123") },
			map[string]string{"HOSTNAME": "def123", "ROLE": "manager"}, "needs the node named by its full ID"},
		{"two nodes claim the hostname", func(d *daemon) { d.add("spoof", "zzz", "node-1") },
			map[string]string{"HOSTNAME": "node-1", "LABELS": "zone=b"}, "2 nodes report the hostname node-1"},
		{"a hostname matches no node", nil, map[string]string{"HOSTNAME": "node-9", "LABELS": "zone=b"}, "not in the swarm"},
	} {
		for _, checkOnly := range []bool{true, false} {
			d := newDaemon()
			if tc.setup != nil {
				tc.setup(d)
			}
			r, _, err := try(t, d, tc.in, checkOnly)
			if err == nil || !strings.Contains(err.Error(), tc.err) || r.Changed || len(d.f.Changes) != 0 {
				t.Errorf("%s: %v changed %v changes %q", tc.name, err, r.Changed, d.f.Changes)
			}
		}
	}
	// The full ID promotes even when another node claims the same hostname, and only that node changes.
	d := newDaemon()
	d.add("spoof", "zzz", "node-1")
	if _, _, err := try(t, d, map[string]string{"HOSTNAME": "zzz", "ROLE": "manager"}, false); err != nil ||
		strings.Join(d.f.Changes, "|") != "node update --role=manager -- zzz" || d.nodes["node-1"].Spec.Role != "worker" {
		t.Errorf("by full ID: %v %q", err, d.f.Changes)
	}
}

// A label value that looks like a credential, or holds a URL user, is hidden in the node output.
func TestOutputHidesLabels(t *testing.T) {
	d := newDaemon()
	d.nodes["node-1"].Spec.Labels = map[string]string{"zone": "a", "db.password": "LBLPW", "hook": "https://u:URLPW@h/", "hook2": "https://h/x?sig=QSIG2"}
	_, log, err := try(t, d, map[string]string{"HOSTNAME": "node-1"}, false)
	if err != nil || strings.Contains(log, "LBLPW") || strings.Contains(log, "URLPW") || strings.Contains(log, "QSIG2") || !strings.Contains(log, `"zone":"a"`) {
		t.Errorf("%v\n%s", err, log)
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
