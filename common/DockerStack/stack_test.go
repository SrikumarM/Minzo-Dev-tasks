// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

// spec is a service spec as swarm keeps it, with an env value the log must never show.
func spec(name, image string, replicas int) string {
	return fmt.Sprintf(`{"Name":%q,"Labels":{"com.docker.stack.image":%q,"com.docker.stack.namespace":"app"},"TaskTemplate":{"ContainerSpec":{"Image":%q,"Env":["PASSWORD=hunter2"]}},"Mode":{"Replicated":{"Replicas":%d}}}`, name, image, image+"@sha256:abc", replicas)
}

type svc struct {
	id, spec string
	version  int
}

// daemon is a fake swarm manager holding one stack; its Fake records the calls.
type daemon struct {
	services   map[string]*svc   // by name
	others     map[string]string // "network app_default" to ID
	want       map[string]string // the services a deploy of the compose files gives, name to spec
	config     string            // docker stack config output; empty fails
	rmLeaves   int               // stack rm leaves the networks this many times
	pending    bool              // swarm is already removing the networks: still listed, rm says not found
	down       bool
	notManager bool
	ids        int
	deployFile string // the content of the last compose file at deploy time
	deployMode os.FileMode
	f          docker.Fake
}

func newDaemon() *daemon {
	d := &daemon{services: map[string]*svc{}, others: map[string]string{}, want: map[string]string{}}
	d.f.Reply = d.reply
	return d
}

func (d *daemon) id() string { d.ids++; return fmt.Sprintf("id%d", d.ids) }

// deployed puts the stack in place as a deploy of want would.
func (d *daemon) deployed() *daemon {
	for n, s := range d.want {
		d.services[n] = &svc{id: d.id(), spec: s, version: 1}
	}
	d.others["network app_default"] = d.id()
	return d
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	if d.down {
		return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
	}
	if d.notManager {
		return fail("Error response from daemon: This node is not a swarm manager. Use \"docker swarm init\" or \"docker swarm join\" to connect this node to swarm and try again.")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	last := args[len(args)-1]
	switch strings.Join(args[:2], " ") {
	case "service ls", "network ls", "secret ls", "config ls":
		if args[2] != "--filter=label=com.docker.stack.namespace=app" {
			return cmdrun.Result{}, nil
		}
		var out []string
		if args[0] == "service" {
			for n, s := range d.services {
				out = append(out, s.id+" "+n)
			}
		}
		for k, id := range d.others {
			if kind, n, _ := strings.Cut(k, " "); kind == args[0] {
				out = append(out, id+" "+n)
			}
		}
		return cmdrun.Result{Stdout: strings.Join(out, "\n") + "\n"}, nil
	case "service inspect":
		for _, s := range d.services {
			if s.id == last {
				return cmdrun.Result{Stdout: fmt.Sprintf("[\n    {\n        \"ID\": %q,\n        \"Version\": {\"Index\": %d},\n        \"UpdatedAt\": \"2026-12-26T10:00:0%dZ\",\n        \"Spec\": %s\n    }\n]\n", s.id, s.version, s.version%10, s.spec)}, nil
			}
		}
		return fail("Error: no such service: " + last)
	case "secret inspect", "config inspect":
		for k, id := range d.others {
			if id == last && args[2] == `--format={"ID":{{json .ID}},"Spec":{{json .Spec.Labels}}}` {
				return cmdrun.Result{Stdout: fmt.Sprintf(`{"ID":%q,"Spec":{"com.docker.stack.namespace":"app","name":%q}}`, id, strings.SplitN(k, " ", 2)[1])}, nil
			}
			if id == last { // a big config: cmdrun keeps only the first 1 MiB of its full inspect, data included
				return cmdrun.Result{Stdout: fmt.Sprintf(`[{"ID":%q,"Version":{"Index":3},"Spec":{"Data":"aHVudGVy`, id)}, nil
			}
		}
		return fail("Error response from daemon: " + args[0] + " " + last + " not found")
	case "stack config":
		if d.config == "" {
			return fail("docker: 'stack config' is not a docker command.")
		}
		return cmdrun.Result{Stdout: d.config}, nil
	case "stack deploy":
		for _, a := range args {
			if p, ok := strings.CutPrefix(a, "--compose-file="); ok {
				b, _ := os.ReadFile(p)
				if fi, err := os.Stat(p); err == nil {
					d.deployFile, d.deployMode = string(b), fi.Mode().Perm()
				}
			}
		}
		for n, s := range d.want {
			if cur, ok := d.services[n]; ok {
				cur.spec, cur.version = s, cur.version+1 // a deploy updates every service, changed or not
			} else {
				d.services[n] = &svc{id: d.id(), spec: s, version: 1}
			}
		}
		for n := range d.services {
			if _, ok := d.want[n]; !ok && strings.Contains(strings.Join(args, " "), "--prune") {
				delete(d.services, n)
			}
		}
		if _, ok := d.others["network app_default"]; !ok {
			d.others["network app_default"] = d.id()
		}
		return cmdrun.Result{Stdout: "Updating service app_web (id: x)\n"}, nil
	case "stack rm":
		d.services = map[string]*svc{}
		if d.pending {
			msg := ""
			for k, id := range d.others {
				if strings.HasPrefix(k, "network ") {
					msg += "Failed to remove network " + id + ": Error response from daemon: network " + id + " not found"
				}
			}
			return fail(msg + "Failed to remove some resources from stack: app\n")
		}
		for k := range d.others {
			if !strings.HasPrefix(k, "network ") || d.rmLeaves == 0 {
				delete(d.others, k)
			}
		}
		if d.rmLeaves > 0 {
			d.rmLeaves--
			return fail("Failed to remove network id2: Error response from daemon: network has active endpoints\nFailed to remove some resources from stack: app")
		}
		return cmdrun.Result{Stdout: "Removing service app_web\nRemoving network app_default\n"}, nil
	}
	return fail("unknown command")
}

var inputNames = []string{"NAME", "STATE", "COMPOSEFILES", "DEFINITION", "PRUNE", "WITHREGISTRYAUTH", "RESOLVEIMAGE", "DETACH",
	"ABSENTRETRIES", "ABSENTRETRIESINTERVAL", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// composeFile is a compose file on disk for the tests; its content does not matter to the fake.
func composeFile(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "stack.yml")
	if err := os.WriteFile(p, []byte("services:\n  web:\n    image: nginx:1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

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

func output(log, name string) string {
	for _, l := range strings.Split(log, "\n") {
		if v, ok := strings.CutPrefix(l, "##mz[task.setvariable variable="+name+";isOutput=true]"); ok {
			return strings.NewReplacer("%5D", "]", "%3B", ";", "%0A", "\n", "%0D", "\r", "%25", "%").Replace(v)
		}
	}
	return "<unset>"
}

const config = "services:\n  web:\n    image: nginx:1\n    environment:\n      PASSWORD: hunter2\n    deploy:\n      replicas: 2\n  db:\n    image: postgres:17\n    deploy:\n      mode: global\nnetworks:\n  default: {}\n"

func TestDeploy(t *testing.T) {
	web, db := spec("app_web", "nginx:1", 2), spec("app_db", "postgres:17", 1)
	file := composeFile(t)
	tests := []struct {
		name    string
		setup   func(d *daemon)
		in      map[string]string
		actions string
	}{
		{"new stack", func(d *daemon) { d.want = map[string]string{"app_web": web, "app_db": db} },
			map[string]string{},
			`[{"what":"service","id":"app_db","status":"created"},{"what":"service","id":"app_web","status":"created"},{"what":"network","id":"app_default","status":"created"}]`},
		{"same specs: no change", func(d *daemon) { d.want = map[string]string{"app_web": web}; d.deployed() },
			map[string]string{}, `[]`},
		{"spec differs", func(d *daemon) {
			d.want = map[string]string{"app_web": spec("app_web", "nginx:1", 1)}
			d.deployed().want["app_web"] = web
		}, map[string]string{}, `[{"what":"service","id":"app_web","status":"updated"}]`},
		{"new service", func(d *daemon) { d.want = map[string]string{"app_web": web}; d.deployed().want["app_db"] = db },
			map[string]string{}, `[{"what":"service","id":"app_db","status":"created"}]`},
		{"prune", func(d *daemon) {
			d.want = map[string]string{"app_web": web, "app_db": db}
			delete(d.deployed().want, "app_db")
		},
			map[string]string{"PRUNE": "true"}, `[{"what":"service","id":"app_db","status":"removed"}]`},
		{"no prune keeps a service", func(d *daemon) {
			d.want = map[string]string{"app_web": web, "app_db": db}
			delete(d.deployed().want, "app_db")
		},
			map[string]string{}, `[]`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon()
			tc.setup(d)
			in := map[string]string{"NAME": "app", "COMPOSEFILES": file}
			for k, v := range tc.in {
				in[k] = v
			}
			r, log, err := try(t, d, in, false)
			if err != nil {
				t.Fatal(err)
			}
			if got := output(log, "actions"); got != tc.actions || r.Changed != (tc.actions != "[]") {
				t.Errorf("actions %s changed %v, want %s\n%s", got, r.Changed, tc.actions, log)
			}
			if deploy := "stack deploy --compose-file=" + file + " " + map[bool]string{true: "--prune ", false: ""}[in["PRUNE"] == "true"] + "-- app"; strings.Join(d.f.Changes, "|") != deploy {
				t.Errorf("changes %q, want %q", d.f.Changes, deploy)
			}
			if strings.Contains(log, "hunter2") || strings.Contains(log, "aHVudGVyMg") {
				t.Errorf("an env value or config data reached the log:\n%s", log)
			}
			if wantDiff := map[bool]string{true: `{"app_web":["Mode.Replicated.Replicas"]}`, false: `{}`}[tc.name == "spec differs"]; output(log, "stackSpecDiff") != wantDiff {
				t.Errorf("stackSpecDiff %s, want %s", output(log, "stackSpecDiff"), wantDiff)
			}
			// The second run deploys again and reports no change.
			d.f.Changes = nil
			r, log, err = try(t, d, in, false)
			if err != nil || r.Changed || output(log, "actions") != "[]" || len(d.f.Changes) != 1 {
				t.Errorf("second run: %v changed %v changes %q\n%s", err, r.Changed, d.f.Changes, log)
			}
		})
	}
}

func TestDeployFlagsAndDefinition(t *testing.T) {
	d := newDaemon()
	d.want = map[string]string{"app_web": spec("app_web", "nginx:1", 1)}
	def := "services:\n  web:\n    image: nginx:1\n"
	file := composeFile(t)
	_, log, err := try(t, d, map[string]string{"NAME": "app", "COMPOSEFILES": file, "DEFINITION": def, "PRUNE": "True", "WITHREGISTRYAUTH": "true",
		"RESOLVEIMAGE": "Never", "DETACH": "false", "TIMEOUT": "600"}, false)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Fields(d.f.Changes[0])
	tmp := strings.TrimPrefix(argv[3], "--compose-file=")
	want := []string{"stack", "deploy", "--compose-file=" + file, "--compose-file=" + tmp, "--prune", "--with-registry-auth", "--resolve-image=never", "--detach=false", "--", "app"}
	if strings.Join(argv, " ") != strings.Join(want, " ") {
		t.Errorf("deploy %q, want %q", argv, want)
	}
	if d.deployFile != def {
		t.Errorf("definition file holds %q", d.deployFile)
	}
	if runtime.GOOS != "windows" && d.deployMode != 0o600 {
		t.Errorf("definition file mode %v", d.deployMode)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Errorf("the definition file is left: %v", err)
	}
	if d.f.Last.Timeout != 600*time.Second {
		t.Errorf("timeout %v", d.f.Last.Timeout)
	}
	if !strings.Contains(log, "Changing: deploy the stack app") {
		t.Errorf("log:\n%s", log)
	}
}

func TestAbsent(t *testing.T) {
	var slept []time.Duration
	sleep = func(d time.Duration) { slept = append(slept, d) }
	defer func() { sleep = time.Sleep }()
	tests := []struct {
		name      string
		setup     func(d *daemon)
		in        map[string]string
		checkOnly bool
		changes   int
		changed   bool
		err       string
		sleeps    int
	}{
		{"removed", func(d *daemon) { d.deployed() }, nil, false, 1, true, "", 0},
		{"only a network left", func(d *daemon) { d.others["network app_default"] = "n1" }, nil, false, 1, true, "", 0},
		{"only a secret left", func(d *daemon) { d.others["secret app_pw"] = "s1" }, nil, false, 1, true, "", 0},
		// a config whose full inspect passes the 1 MiB the CLI's output is kept to: only its labels are read
		{"only a big config left", func(d *daemon) { d.others["config app_conf"] = "c1" }, nil, false, 1, true, "", 0},
		{"missing already", func(d *daemon) {}, nil, false, 0, false, "", 0},
		{"checkOnly", func(d *daemon) { d.deployed() }, nil, true, 0, true, "", 0},
		{"rm fails, no retries", func(d *daemon) { d.deployed().rmLeaves = 1 }, nil, false, 1, true, "active endpoints", 0},
		// A second absent run right after the first: the networks are still listed while swarm removes them.
		{"networks pending deletion", func(d *daemon) {
			d.others["network app_default"], d.others["network app_front"], d.pending = "n1", "n2", true
		}, nil, false, 1, false, "", 0},
		{"retries until gone", func(d *daemon) { d.deployed().rmLeaves = 2 }, map[string]string{"ABSENTRETRIES": "3", "ABSENTRETRIESINTERVAL": "2"}, false, 3, true, "", 2},
		{"retries run out", func(d *daemon) { d.deployed().rmLeaves = 5 }, map[string]string{"ABSENTRETRIES": "2"}, false, 3, true,
			"the stack app still has network app_default after 2 retries", 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			slept = nil
			d := newDaemon()
			d.want = map[string]string{"app_web": spec("app_web", "nginx:1", 1)}
			tc.setup(d)
			in := map[string]string{"NAME": "app", "STATE": "absent", "COMPOSEFILES": "/no/such/file.yml"}
			for k, v := range tc.in {
				in[k] = v
			}
			r, log, err := try(t, d, in, tc.checkOnly)
			if tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Fatalf("error %v, want %q\n%s", err, tc.err, log)
			}
			if len(d.f.Changes) != tc.changes || r.Changed != tc.changed || len(slept) != tc.sleeps {
				t.Errorf("changes %q changed %v sleeps %v", d.f.Changes, r.Changed, slept)
			}
			wantSleep := time.Second // the default interval
			if in["ABSENTRETRIESINTERVAL"] == "2" {
				wantSleep = 2 * time.Second
			}
			if tc.sleeps > 0 && slept[0] != wantSleep {
				t.Errorf("slept %v", slept)
			}
			if tc.checkOnly && !strings.Contains(log, "Would remove the stack app") {
				t.Errorf("no Would line:\n%s", log)
			}
			if tc.name == "removed" && !strings.Contains(output(log, "actions"), `{"what":"network","id":"app_default","status":"removed"}`) {
				t.Errorf("actions %s", output(log, "actions"))
			}
			if tc.err == "" && !tc.checkOnly && !d.pending { // pending is itself the second run
				d.f.Changes = nil
				r, _, err := try(t, d, in, false)
				if err != nil || r.Changed || len(d.f.Changes) != 0 {
					t.Errorf("second run: %v changed %v changes %q", err, r.Changed, d.f.Changes)
				}
			}
		})
	}
}

func TestPendingOnly(t *testing.T) {
	nf := "Failed to remove network n1: Error response from daemon: network n1 not found"
	trailer := "Failed to remove some resources from stack: app\n"
	for _, tc := range []struct {
		stderr string
		want   bool
	}{
		{nf + trailer, true},
		{nf + strings.ReplaceAll(nf, "n1", "n2") + trailer, true},
		{nf + "Failed to remove network n2: Error response from daemon: network has active endpoints" + trailer, false},
		{nf + "Failed to remove service s1: Error response from daemon: boom" + trailer, false},
		{trailer, false},
		{"", false},
		{nf + "Failed to remove some resources from stack: other\n", false},
	} {
		if got := pendingOnly(tc.stderr, "app"); got != tc.want {
			t.Errorf("pendingOnly(%q) = %v", tc.stderr, got)
		}
	}
}

func TestCheckOnly(t *testing.T) {
	file := composeFile(t)
	web, db := spec("app_web", "nginx:1", 2), spec("app_db", "postgres:17", 1)
	tests := []struct {
		name    string
		setup   func(d *daemon)
		in      map[string]string
		changed bool
		would   string // a Would line, or the warning when nothing would change
	}{
		{"new stack", func(d *daemon) { d.config = config }, nil, true, "the service app_db would be created"},
		{"same", func(d *daemon) {
			d.config = config
			d.want = map[string]string{"app_web": web, "app_db": db}
			d.deployed()
		}, nil, false, "compared only"},
		{"image differs", func(d *daemon) {
			d.config = config
			d.want = map[string]string{"app_web": spec("app_web", "nginx:0", 2), "app_db": db}
			d.deployed()
		}, nil, true, "app_web would be updated (image)"},
		{"replicas differ", func(d *daemon) {
			d.config = config
			d.want = map[string]string{"app_web": spec("app_web", "nginx:1", 3), "app_db": db}
			d.deployed()
		}, nil, true, "app_web would be updated (replicas 2)"},
		{"global service ignores replicas", func(d *daemon) {
			d.config = config
			d.want = map[string]string{"app_web": web, "app_db": spec("app_db", "postgres:17", 7)}
			d.deployed()
		}, nil, false, "compared only"},
		{"prune", func(d *daemon) {
			d.config = config
			d.want = map[string]string{"app_web": web, "app_db": db, "app_old": spec("app_old", "busybox", 1)}
			d.deployed()
		}, map[string]string{"PRUNE": "true"}, true, "app_old would be removed"},
		{"no stack config", func(d *daemon) { d.want = map[string]string{"app_web": web}; d.deployed() }, nil, true, "cannot read the stack's compose model"},
		{"unreadable config", func(d *daemon) { d.config = "services:\n  web:\n    environment: [PASSWORD=hunter2 x"; d.deployed() }, nil, true, "cannot read the stack's compose model"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon()
			tc.setup(d)
			in := map[string]string{"NAME": "app", "COMPOSEFILES": file}
			for k, v := range tc.in {
				in[k] = v
			}
			r, log, err := try(t, d, in, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(d.f.Changes) != 0 || r.Changed != tc.changed || !strings.Contains(log, tc.would) {
				t.Errorf("changes %q changed %v, want %v and %q in:\n%s", d.f.Changes, r.Changed, tc.changed, tc.would, log)
			}
			if strings.Contains(log, "hunter2") {
				t.Errorf("an env value reached the log:\n%s", log)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	file := composeFile(t)
	for _, state := range []string{"present", "absent"} {
		d := newDaemon()
		d.notManager = true
		if _, _, err := try(t, d, map[string]string{"NAME": "app", "STATE": state, "COMPOSEFILES": file}, false); err == nil || !strings.Contains(err.Error(), "not a swarm manager") {
			t.Errorf("not a manager, %s: %v", state, err)
		}
		d = newDaemon()
		d.down = true
		if _, _, err := try(t, d, map[string]string{"NAME": "app", "STATE": state, "COMPOSEFILES": file}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") || len(d.f.Changes) != 0 {
			t.Errorf("daemon down, %s: %v", state, err)
		}
	}
	d := newDaemon()
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "app", "COMPOSEFILES": file}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	// A failed deploy fails the step with the CLI's message.
	d = newDaemon()
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if args[0] == "stack" {
			return cmdrun.Result{RC: 1, Stderr: "services.web Additional property foo is not allowed"}, errors.New("exit 1")
		}
		return cmdrun.Result{}, nil
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "app", "COMPOSEFILES": file}, false); err == nil || !strings.Contains(err.Error(), "Additional property") {
		t.Errorf("bad compose: %v", err)
	}
	// The check fails on it too, through docker stack config.
	r, _, err := try(t, d, map[string]string{"NAME": "app", "COMPOSEFILES": file}, true)
	if err == nil || !strings.Contains(err.Error(), "Additional property") || r.Changed || len(d.f.Changes) != 1 {
		t.Errorf("bad compose, checkOnly: %v changed %v changes %q", err, r.Changed, d.f.Changes)
	}
}

func TestDiff(t *testing.T) {
	a := snapshot{services: map[string]object{"app_web": {ID: "1", Spec: json.RawMessage(`{"Name":"app_web"}`)}},
		others: map[string]object{"config app_c": {ID: "c1"}, "secret app_s": {ID: "s1", Spec: json.RawMessage(`{"Labels":{"v":"1"}}`)}}}
	b := snapshot{services: map[string]object{"app_web": {ID: "2", Spec: json.RawMessage(`{"Name":"app_web"}`)}},
		others: map[string]object{"config app_c": {ID: "c2"}, "secret app_s": {ID: "s1", Spec: json.RawMessage(`{"Labels":{"v":"2"}}`)}}}
	acts, _ := diff(a, b)
	got, _ := json.Marshal(acts)
	if string(got) != `[{"what":"service","id":"app_web","status":"recreated"},{"what":"config","id":"app_c","status":"recreated"},{"what":"secret","id":"app_s","status":"updated"}]` {
		t.Errorf("diff %s", got)
	}
	if acts, _ := diff(a, a); len(acts) != 0 {
		t.Error("a snapshot differs from itself")
	}
	// The spec diff names the fields, never their values.
	_, sd := diff(snapshot{services: map[string]object{"app_web": {ID: "1", Spec: json.RawMessage(spec("app_web", "nginx:1", 1))}}},
		snapshot{services: map[string]object{"app_web": {ID: "1", Spec: json.RawMessage(strings.Replace(spec("app_web", "nginx:2", 3), "hunter2", "hunter3", 1))}}})
	got, _ = json.Marshal(sd)
	if string(got) != `{"app_web":["Labels.com.docker.stack.image","Mode.Replicated.Replicas","TaskTemplate.ContainerSpec.Env","TaskTemplate.ContainerSpec.Image"]}` {
		t.Errorf("spec diff %s", got)
	}
}
