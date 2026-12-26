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

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

// fakePod is a pod on node n1: ds marks a DaemonSet pod, label its one label.
type fakePod struct {
	name, label string
	ds          bool
}

// cluster is a fake API server with node n1; its kubectl drain acts as the real one's output does.
type cluster struct {
	cordoned bool
	pods     []fakePod
	f        kube.Fake
}

func newCluster(cordoned bool, pods ...fakePod) *cluster {
	c := &cluster{cordoned: cordoned, pods: pods}
	c.f.Reply = c.reply
	return c
}

func (c *cluster) reply(argv []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("exit 1")
	}
	name := argv[2]
	if argv[1] == "get" { // kubectl get node <name> -o json --ignore-not-found
		name = argv[3]
	}
	if name != "n1" {
		if argv[1] == "get" {
			return cmdrun.Result{}, nil
		}
		return fail(`Error from server (NotFound): nodes "` + name + `" not found`)
	}
	switch argv[1] {
	case "get":
		b, _ := json.Marshal(map[string]any{"kind": "Node", "spec": map[string]any{"unschedulable": c.cordoned}})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "cordon", "uncordon":
		c.cordoned = argv[1] == "cordon"
		return cmdrun.Result{Stdout: "node/n1 " + argv[1] + "ed"}, nil
	case "drain":
		dry := slices.Contains(argv, "--dry-run=client")
		sel := ""
		for _, a := range argv {
			if s, ok := strings.CutPrefix(a, "--pod-selector="); ok {
				sel = s
			}
		}
		var out []string
		if c.cordoned {
			out = append(out, "node/n1 already cordoned")
		} else {
			out = append(out, "node/n1 cordoned")
		}
		var kept []fakePod
		for _, p := range c.pods {
			switch {
			case sel != "" && p.label != sel:
				kept = append(kept, p)
			case p.ds && !slices.Contains(argv, "--ignore-daemonsets"):
				return fail("error: unable to drain node \"n1\" due to error: cannot delete DaemonSet-managed Pods (use --ignore-daemonsets to ignore): kube-system/" + p.name)
			case p.ds:
				kept = append(kept, p)
			default:
				out = append(out, "evicting pod default/"+p.name)
			}
		}
		out = append(out, "node/n1 drained")
		if !dry {
			c.cordoned, c.pods = true, kept
		}
		return cmdrun.Result{Stdout: strings.Join(out, "\n")}, nil
	}
	return fail("unknown")
}

var inputs = []string{"NAME", "STATE", "FORCE", "IGNOREDAEMONSETS", "DELETEEMPTYDIRDATA", "DISABLEEVICTION", "TERMINATEGRACEPERIOD",
	"WAITTIMEOUT", "PODSELECTORS", "CONNECTION", "KUBECONFIG", "CONTEXT", "HOST", "APIKEY", "CACERT", "CLIENTCERT", "CLIENTKEY",
	"VALIDATECERTS", "PROXY", "NOPROXY", "IMPERSONATEUSER", "IMPERSONATEGROUPS"}

func try(t *testing.T, c *cluster, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, c.f.Exec)
	return r, out.String(), err
}

func TestRun(t *testing.T) {
	web, ds := fakePod{name: "web-1", label: "app=web"}, fakePod{name: "svclb-1", ds: true}
	tests := []struct {
		name     string
		cordoned bool
		pods     []fakePod
		in       map[string]string
		change   string // the changing command, or "" for none
		result   string
	}{
		{"cordon", false, nil, map[string]string{"STATE": "cordon"}, "kubectl cordon n1", "node n1 cordoned"},
		{"cordon, already", true, nil, map[string]string{"STATE": "cordon"}, "", "node n1 is already cordoned"},
		{"uncordon", true, nil, map[string]string{"STATE": "uncordon"}, "kubectl uncordon n1", "node n1 uncordoned"},
		{"uncordon, already", false, nil, map[string]string{"STATE": "Uncordon"}, "", "node n1 is already uncordoned"},
		{"cordon ignores drain inputs", false, nil, map[string]string{"STATE": "cordon", "FORCE": "true", "PODSELECTORS": "app=web"}, "kubectl cordon n1", "node n1 cordoned"},
		{"drain", false, []fakePod{web}, nil, "kubectl drain n1", "node n1 drained, 1 pods removed"},
		{"drain an empty node only cordons", false, nil, nil, "kubectl drain n1", "node n1 drained, 0 pods removed"},
		{"drain, cordoned with pods left", true, []fakePod{web}, nil, "kubectl drain n1", "node n1 drained, 1 pods removed"},
		{"drain, already", true, nil, map[string]string{"STATE": "drain"}, "", "node n1 is already drained"},
		{"drain, only DaemonSet pods left", true, []fakePod{ds}, map[string]string{"IGNOREDAEMONSETS": "true"}, "", "node n1 is already drained"},
		{"drain with every option", false, []fakePod{web, ds, {name: "db-1", label: "app=db"}}, map[string]string{"FORCE": "true", "IGNOREDAEMONSETS": "TRUE",
			"DELETEEMPTYDIRDATA": "true", "DISABLEEVICTION": "true", "TERMINATEGRACEPERIOD": "0", "WAITTIMEOUT": "120", "PODSELECTORS": "app=web\n\n"},
			"kubectl drain n1 --force --ignore-daemonsets --delete-emptydir-data --disable-eviction --grace-period=0 --timeout=120s --pod-selector=app=web",
			"node n1 drained, 1 pods removed"},
		{"false options add no flags", false, []fakePod{web}, map[string]string{"FORCE": "false", "DISABLEEVICTION": "false"}, "kubectl drain n1", "node n1 drained, 1 pods removed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.in == nil {
				tc.in = map[string]string{}
			}
			tc.in["NAME"] = "n1"
			for _, checkOnly := range []bool{true, false} {
				c := newCluster(tc.cordoned, tc.pods...)
				r, log, err := try(t, c, tc.in, checkOnly)
				if err != nil {
					t.Fatal(err)
				}
				if r.Changed != (tc.change != "") {
					t.Errorf("checkOnly %v: changed %v", checkOnly, r.Changed)
				}
				if checkOnly {
					if len(c.f.Changes) != 0 || c.cordoned != tc.cordoned || tc.change != "" && !strings.Contains(log, "Would ") {
						t.Errorf("checkOnly changed something: %q\n%s", c.f.Changes, log)
					}
					// Nothing ran: the result says what would happen.
					want := tc.result
					if tc.change != "" {
						want = strings.Replace(strings.Replace(want, "n1 ", "n1 would be ", 1), " removed", " to remove", 1)
					}
					if !strings.Contains(log, "variable=result;isOutput=true]"+want+"\n") {
						t.Errorf("checkOnly: want result %q:\n%s", want, log)
					}
					continue
				}
				if want := []string{tc.change}; tc.change == "" && len(c.f.Changes) != 0 || tc.change != "" && !slices.Equal(c.f.Changes, want) {
					t.Errorf("changes %q, want %q", c.f.Changes, tc.change)
				}
				if !strings.Contains(log, "variable=result;isOutput=true]"+tc.result+"\n") {
					t.Errorf("want result %q:\n%s", tc.result, log)
				}
				c.f.Changes = nil
				if r, _, err := try(t, c, tc.in, false); err != nil || r.Changed || len(c.f.Changes) != 0 {
					t.Errorf("second run: %v changed %v %q", err, r.Changed, c.f.Changes)
				}
			}
		})
	}
}

func TestErrors(t *testing.T) {
	// A pod the drain cannot remove fails the dry run, before the node is cordoned.
	c := newCluster(false, fakePod{name: "svclb-1", ds: true})
	if _, _, err := try(t, c, map[string]string{"NAME": "n1"}, false); err == nil || !strings.Contains(err.Error(), "DaemonSet-managed") ||
		len(c.f.Changes) != 0 || c.cordoned {
		t.Errorf("DaemonSet pods: %v %q", err, c.f.Changes)
	}
	// A selector with a comma reaches kubectl whole.
	c = newCluster(false)
	if _, _, err := try(t, c, map[string]string{"NAME": "n1", "PODSELECTORS": "env in (a,b)\ntier!=db"}, false); err != nil ||
		len(c.f.Changes) != 1 || !strings.HasSuffix(c.f.Changes[0], " --pod-selector=env in (a,b),tier!=db") {
		t.Errorf("selectors: %v %q", err, c.f.Changes)
	}
	if _, _, err := try(t, c, map[string]string{"NAME": "n9"}, false); err == nil || !strings.Contains(err.Error(), "node n9 was not found") {
		t.Errorf("missing node: %v", err)
	}
	c = newCluster(false)
	get := c.reply
	c.f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[1] == "drain" && !slices.Contains(argv, "--dry-run=client") {
			return cmdrun.Result{RC: 1, Stderr: "error: timed out waiting for the condition"}, errors.New("exit 1")
		}
		return get(argv)
	}
	if _, _, err := try(t, c, map[string]string{"NAME": "n1"}, false); err == nil || !strings.Contains(err.Error(), "kubectl drain n1: error: timed out") {
		t.Errorf("drain failed: %v", err)
	}
	c.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "kubectl", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, c, map[string]string{"NAME": "n1"}, false); err == nil || !strings.Contains(err.Error(), "kubectl is not on PATH") {
		t.Errorf("no kubectl: %v", err)
	}
}
