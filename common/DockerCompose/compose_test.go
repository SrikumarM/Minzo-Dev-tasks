// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

type fakeCt struct{ id, service, state, hash string }

// daemon is a fake Docker daemon with the compose plugin and one project; its Fake records the calls.
type daemon struct {
	project           string
	services          []string          // the services of the compose file
	hash              map[string]string // each service's configuration now; a container made from another is recreated
	cts               map[string]*fakeCt
	networks, volumes []string
	down, noPlugin    bool
	arrays            bool // ps and images answer with a JSON array, as compose before 2.21 did
	failUp            bool
	defs              []string            // the compose file contents seen through --file in a temp folder
	deps              map[string][]string // the services each service depends on, which up also brings up
	images            []string            // the project's images on the daemon, which down --rmi removes
	n                 int
	f                 docker.Fake
}

func newDaemon() *daemon {
	d := &daemon{project: "proj", services: []string{"db", "web"}, hash: map[string]string{"db": "h1", "web": "h1"}, cts: map[string]*fakeCt{}}
	d.f.Reply = d.reply
	return d
}

func (d *daemon) name(svc string) string { return d.project + "-" + svc + "-1" }

// mounts is the volume a service's container mounts: every container is on the default network, db alone has the volume.
func (d *daemon) mounts(svc string) string {
	if svc == "db" {
		return d.project + "_data"
	}
	return ""
}

// withOrphan runs every service and also a container of a service the compose file no longer has.
func withOrphan(d *daemon) { d.running().cts["proj-old-1"] = &fakeCt{"id99", "old", "running", "h1"} }

// running makes every service's container exist and run.
func (d *daemon) running() *daemon {
	for _, s := range d.services {
		d.n++
		d.cts[d.name(s)] = &fakeCt{fmt.Sprintf("id%d", d.n), s, "running", d.hash[s]}
	}
	d.networks = []string{d.project + "_default"}
	d.volumes = []string{d.project + "_data"}
	return d
}

func fail(msg string) (cmdrun.Result, error) {
	return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	if d.down {
		return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // docker's global flags
		args = args[1:]
	}
	if len(args) >= 2 && args[1] == "ls" && (args[0] == "network" || args[0] == "volume") {
		l := d.networks
		if args[0] == "volume" {
			l = d.volumes
		}
		if !slices.Contains(args, "--filter=label=com.docker.compose.project="+d.project) {
			return fail("unexpected filter")
		}
		return cmdrun.Result{Stdout: strings.Join(l, "\n")}, nil
	}
	if args[0] != "compose" {
		return fail("unknown command")
	}
	if d.noPlugin {
		return fail("docker: 'compose' is not a docker command.\nSee 'docker --help'")
	}
	i, dry := 1, false
	for ; i < len(args) && strings.HasPrefix(args[i], "--"); i++ {
		dry = dry || args[i] == "--dry-run"
		if f, ok := strings.CutPrefix(args[i], "--file="); ok && strings.HasPrefix(filepath.Base(filepath.Dir(f)), "mz-docker-") {
			b, err := os.ReadFile(f)
			if err != nil {
				return fail(err.Error())
			}
			d.defs = append(d.defs, string(b))
		}
	}
	sub, rest := args[i], args[i+1:]
	var flags, svcs []string
	if j := slices.Index(rest, "--"); j >= 0 {
		flags, svcs = rest[:j], rest[j+1:]
	} else {
		flags = rest
	}
	all := len(svcs) == 0
	if all {
		svcs = d.services
	}
	has := func(f string) bool { return slices.Contains(flags, f) }
	var ev []string
	event := func(kind, name string, words ...string) {
		for _, w := range words {
			p := " "
			if dry {
				p = " DRY-RUN MODE - "
			}
			ev = append(ev, p+kind+" "+name+"  "+w)
		}
	}
	switch sub {
	case "config":
		return cmdrun.Result{Stdout: `{"name":"` + d.project + `","services":{},"networks":{"default":{"name":"` + d.project +
			`_default"}},"volumes":{"data":{"name":"` + d.project + `_data"}}}`}, nil
	case "ps", "images":
		var out []string
		for _, n := range slices.Sorted(func(yield func(string) bool) {
			for n := range d.cts {
				if !yield(n) {
					return
				}
			}
		}) {
			c := d.cts[n]
			if !(all && sub == "ps") && !slices.Contains(svcs, c.service) { // ps lists orphans too
				continue
			}
			var b []byte
			if sub == "ps" {
				b, _ = json.Marshal(map[string]any{"ID": c.id, "Name": n, "Service": c.service, "State": c.state, "Project": d.project, "Image": "nginx:latest",
					"Networks": d.project + "_default", "Mounts": d.mounts(c.service), "Command": `"redis-server --requirepass Zq9a"`,
					"Labels": "com.docker.compose.project=" + d.project + ",db.password=Zq9b,Zq9d,src=https://u:Zq9c,Zq9e@git.example.com"})
			} else {
				b, _ = json.Marshal(map[string]any{"ContainerName": n, "Repository": "nginx", "Tag": "latest", "ID": "sha256:abc"})
			}
			out = append(out, string(b))
		}
		if d.arrays || sub == "images" {
			return cmdrun.Result{Stdout: "[" + strings.Join(out, ",") + "]"}, nil
		}
		return cmdrun.Result{Stdout: strings.Join(out, "\n")}, nil
	case "up":
		if d.failUp && !dry {
			return fail("service web: image not found")
		}
		noStart := has("--no-start")
		if !has("--no-deps") {
			for _, s := range svcs {
				for _, dep := range d.deps[s] {
					if !slices.Contains(svcs, dep) {
						svcs = append([]string{dep}, svcs...)
					}
				}
			}
		}
		if net := d.project + "_default"; !slices.Contains(d.networks, net) {
			event("Network", net, "Creating", "Created")
			if !dry {
				d.networks = append(d.networks, net)
			}
		}
		for _, s := range svcs {
			n := d.name(s)
			c, ok := d.cts[n]
			switch {
			case !ok:
				event("Container", n, "Creating", "Created")
				if !dry {
					d.n++
					c = &fakeCt{fmt.Sprintf("id%d", d.n), s, "created", d.hash[s]}
					d.cts[n] = c
				}
			case !has("--no-recreate") && (has("--force-recreate") || c.hash != d.hash[s]):
				event("Container", n, "Recreate", "Recreated")
				if !dry {
					d.n++
					*c = fakeCt{fmt.Sprintf("id%d", d.n), s, "created", d.hash[s]}
				}
			case c.state == "running":
				event("Container", n, "Running")
			default: // compose 2.33 says Created for a stopped container it keeps as it is
				event("Container", n, "Created")
			}
			if !noStart && (c == nil || c.state != "running") {
				event("Container", n, "Starting", "Started")
				if !dry {
					c.state = "running"
				}
			}
		}
	case "stop":
		for _, s := range svcs {
			if c, ok := d.cts[d.name(s)]; ok && c.state == "running" {
				event("Container", d.name(s), "Stopping", "Stopped")
				c.state = "exited"
			}
		}
	case "restart":
		for _, s := range svcs {
			if _, ok := d.cts[d.name(s)]; ok {
				event("Container", d.name(s), "Restarting", "Started")
			}
		}
	case "down":
		for _, n := range slices.Sorted(maps.Keys(d.cts)) {
			s := d.cts[n].service
			if slices.Contains(svcs, s) || all && has("--remove-orphans") && !slices.Contains(d.services, s) {
				event("Container", n, "Stopping", "Stopped", "Removing", "Removed")
				if !dry {
					delete(d.cts, n)
				}
			}
		}
		if slices.ContainsFunc(flags, func(f string) bool { return strings.HasPrefix(f, "--rmi=") }) {
			for _, img := range d.images {
				event("Image", img, "Removing", "Removed")
			}
			if !dry {
				d.images = nil
			}
		}
		if all && !dry { // a container left (an orphan) keeps the network and volume it uses
			mounted := ""
			for _, c := range d.cts {
				mounted += d.mounts(c.service)
			}
			if len(d.cts) == 0 { // only the network and volume of the compose file
				d.networks = slices.DeleteFunc(d.networks, func(n string) bool { return n == d.project+"_default" })
			}
			if has("--volumes") && mounted == "" {
				d.volumes = slices.DeleteFunc(d.volumes, func(v string) bool { return v == d.project+"_data" })
			}
		}
	default:
		return fail("unknown compose command " + sub)
	}
	return cmdrun.Result{Stderr: strings.Join(ev, "\n")}, nil
}

// allInputs are every input the task reads, for clearing them between runs.
var allInputs = []string{"PROJECTSRC", "FILES", "DEFINITION", "PROJECTNAME", "STATE", "SERVICES", "PROFILES", "ENVFILES",
	"SCALE", "PULL", "BUILD", "RECREATE", "DEPENDENCIES", "RENEWANONVOLUMES", "REMOVEORPHANS", "REMOVEIMAGES",
	"REMOVEVOLUMES", "STOPTIMEOUT", "WAIT", "WAITTIMEOUT", "ASSUMEYES", "CHECKFILESEXISTING", "IGNOREBUILDEVENTS",
	"DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// projectDir is a temp project folder holding a compose.yaml.
func projectDir(t testing.TB) string {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "compose.yaml"), []byte("services:\n  web:\n    image: nginx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// try runs the task once with the inputs on d and returns the log. PROJECTSRC "@" is a project folder.
func try(t testing.TB, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range allInputs {
		v := in[k]
		if k == "PROJECTSRC" && v == "@" {
			v = projectDir(t)
		}
		t.Setenv("INPUT_"+k, v)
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

// subs is each change from the compose subcommand on, without the project flags.
func subs(changes []string) string {
	var out []string
	for _, c := range changes {
		w := strings.Fields(c)
		i := slices.IndexFunc(w, func(s string) bool { return !strings.HasPrefix(s, "--") && s != "compose" })
		out = append(out, strings.Join(w[i:], " "))
	}
	return strings.Join(out, "|")
}

// output is the value of an output in the log.
func output(log, name string) string {
	_, v, _ := strings.Cut(log, "##mz[task.setvariable variable="+name+";isOutput=true]")
	v, _, _ = strings.Cut(v, "\n")
	return strings.NewReplacer("%5D", "]", "%3B", ";", "%0A", "\n", "%0D", "\r", "%25", "%").Replace(v)
}

func TestRun(t *testing.T) {
	tests := []struct {
		name      string
		setup     func(d *daemon)
		in        map[string]string
		checkOnly bool
		changes   string
		changed   bool
		actions   string // a part of the actions output
		again     bool   // a second run changes again (recreate always, a counted build, restarted)
	}{
		{"up from nothing", nil, map[string]string{}, false, "up --detach", true,
			`{"what":"container","id":"proj-db-1","status":"created"},{"what":"container","id":"proj-db-1","status":"started"}`, false},
		{"up, all running", func(d *daemon) { d.running() }, map[string]string{}, false, "up --detach", false, `[]`, false},
		{"up, configuration changed", func(d *daemon) { d.running().hash["web"] = "h2" }, map[string]string{}, false, "up --detach", true,
			`[{"what":"container","id":"proj-web-1","status":"recreated"}]`, false},
		{"up, one stopped", func(d *daemon) { d.running().cts["proj-db-1"].state = "exited" }, map[string]string{}, false, "up --detach", true,
			`[{"what":"container","id":"proj-db-1","status":"started"}]`, false},
		{"up, recreate always", func(d *daemon) { d.running() }, map[string]string{"RECREATE": "always"}, false, "up --detach --force-recreate", true, `"recreated"`, true},
		{"up, recreate never keeps a changed one", func(d *daemon) { d.running().hash["web"] = "h2" }, map[string]string{"RECREATE": "never"}, false,
			"up --detach --no-recreate", false, `[]`, false},
		{"up, a service only", nil, map[string]string{"SERVICES": "web"}, false, "up --detach -- web", true, `"proj-web-1"`, false},
		{"up, build counted", func(d *daemon) { d.running() }, map[string]string{"BUILD": "always", "IGNOREBUILDEVENTS": "false"}, false,
			"up --detach --build", true, `{"what":"image","id":"proj","status":"built"}`, true},
		{"up, build not counted", func(d *daemon) { d.running() }, map[string]string{"BUILD": "always"}, false, "up --detach --build", false, `[]`, false},
		{"up, old compose arrays", func(d *daemon) { d.arrays = true }, map[string]string{}, false, "up --detach", true, `"created"`, false},
		{"check: up from nothing", nil, map[string]string{}, true, "", true, `{"what":"network","id":"proj_default","status":"created"}`, false},
		{"check: all running", func(d *daemon) { d.running() }, map[string]string{}, true, "", false, `[]`, false},
		{"check: configuration changed", func(d *daemon) { d.running().hash["db"] = "h2" }, map[string]string{"WAIT": "true"}, true, "", true,
			`[{"what":"container","id":"proj-db-1","status":"recreated"}]`, false},
		{"stop running", func(d *daemon) { d.running() }, map[string]string{"STATE": "stopped", "STOPTIMEOUT": "5"}, false,
			"up --no-start --timeout=5|stop --timeout=5", true, `{"what":"container","id":"proj-db-1","status":"stopped"}`, false},
		{"stop from nothing", nil, map[string]string{"STATE": "stopped"}, false, "up --no-start", true, `"created"`, false},
		{"check: stop running", func(d *daemon) { d.running() }, map[string]string{"STATE": "stopped"}, true, "", true, `"stopped"`, false},
		{"check: stopped already", func(d *daemon) {
			d.running()
			for _, c := range d.cts {
				c.state = "exited"
			}
		}, map[string]string{"STATE": "stopped"}, true, "", false, `[]`, false},
		{"restart", func(d *daemon) { d.running() }, map[string]string{"STATE": "restarted", "DEPENDENCIES": "false"}, false, "restart --no-deps", true, `"restarted"`, true},
		{"restart nothing", nil, map[string]string{"STATE": "restarted"}, false, "", false, `[]`, false},
		{"check: restart", func(d *daemon) { d.running() }, map[string]string{"STATE": "restarted"}, true, "", true, `"restarted"`, false},
		{"down", func(d *daemon) { d.running() }, map[string]string{"STATE": "absent"}, false, "down", true,
			`{"what":"network","id":"proj_default","status":"removed"}]`, false},
		{"down with volumes and images", func(d *daemon) { d.running() }, map[string]string{"STATE": "absent", "REMOVEVOLUMES": "true", "REMOVEIMAGES": "all", "REMOVEORPHANS": "true"}, false,
			"down --remove-orphans --rmi=all --volumes", true, `{"what":"volume","id":"proj_data","status":"removed"}`, false},
		{"down a service", func(d *daemon) { d.running() }, map[string]string{"STATE": "absent", "SERVICES": "web"}, false, "down -- web", true,
			`[{"what":"container","id":"proj-web-1","status":"removed"}]`, false},
		{"absent already", nil, map[string]string{"STATE": "absent"}, false, "", false, `[]`, false},
		{"up a service starts its stopped dependency", func(d *daemon) {
			d.running().cts["proj-db-1"].state = "exited"
			d.deps = map[string][]string{"web": {"db"}}
		}, map[string]string{"SERVICES": "web"}, false, "up --detach -- web", true, `[{"what":"container","id":"proj-db-1","status":"started"}]`, false},
		{"check: up a service starts its stopped dependency", func(d *daemon) {
			d.running().cts["proj-db-1"].state = "exited"
			d.deps = map[string][]string{"web": {"db"}}
		}, map[string]string{"SERVICES": "web"}, true, "", true, `{"what":"container","id":"proj-db-1","status":"started"}`, false},
		{"down removes images left without containers", func(d *daemon) { d.images = []string{"nginx:latest"} }, map[string]string{"STATE": "absent", "REMOVEIMAGES": "all"}, false,
			"down --rmi=all", true, `[{"what":"image","id":"nginx:latest","status":"removed"}]`, false},
		{"check: down removes images left without containers", func(d *daemon) { d.images = []string{"nginx:latest"} }, map[string]string{"STATE": "absent", "REMOVEIMAGES": "all"}, true,
			"", true, `[{"what":"image","id":"nginx:latest","status":"removed"}]`, false},
		{"check: down", func(d *daemon) { d.running() }, map[string]string{"STATE": "absent", "REMOVEVOLUMES": "true"}, true, "", true, `"proj_data","status":"removed"`, false},
		{"down leaves an orphan and its network", withOrphan, map[string]string{"STATE": "absent"}, false, "down", true,
			`[{"what":"container","id":"proj-db-1","status":"removed"},{"what":"container","id":"proj-web-1","status":"removed"}]`, false},
		{"check: down leaves an orphan and its network", withOrphan, map[string]string{"STATE": "absent"}, true, "", true,
			`[{"what":"container","id":"proj-db-1","status":"removed"},{"what":"container","id":"proj-web-1","status":"removed"}]`, false},
		{"down with volumes leaves an orphan and its network", withOrphan, map[string]string{"STATE": "absent", "REMOVEVOLUMES": "true"}, false, "down --volumes", true,
			`[{"what":"container","id":"proj-db-1","status":"removed"},{"what":"container","id":"proj-web-1","status":"removed"},{"what":"volume","id":"proj_data","status":"removed"}]`, false},
		{"check: down with volumes leaves an orphan and its network", withOrphan, map[string]string{"STATE": "absent", "REMOVEVOLUMES": "true"}, true, "", true,
			`[{"what":"container","id":"proj-db-1","status":"removed"},{"what":"container","id":"proj-web-1","status":"removed"},{"what":"volume","id":"proj_data","status":"removed"}]`, false},
		{"down leaves a network the compose file no longer has", func(d *daemon) { d.running().networks = append(d.networks, "proj_old") }, map[string]string{"STATE": "absent"}, false,
			"down", true, `{"what":"container","id":"proj-web-1","status":"removed"},{"what":"network","id":"proj_default","status":"removed"}]`, false},
		{"check: down removes an orphan with removeOrphans", withOrphan, map[string]string{"STATE": "absent", "REMOVEORPHANS": "true"}, true, "", true,
			`{"what":"container","id":"proj-old-1","status":"removed"},{"what":"container","id":"proj-web-1","status":"removed"},{"what":"network"`, false},
		{"check: absent already", nil, map[string]string{"STATE": "absent"}, true, "", false, `[]`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon()
			if tc.setup != nil {
				tc.setup(d)
			}
			in := map[string]string{"PROJECTSRC": "@"}
			for k, v := range tc.in {
				in[k] = v
			}
			before := fmt.Sprint(d.cts, d.networks, d.volumes)
			r, log, err := try(t, d, in, tc.checkOnly)
			if err != nil {
				t.Fatalf("%v\n%s", err, log)
			}
			if got := subs(d.f.Changes); got != tc.changes || r.Changed != tc.changed {
				t.Errorf("changes %q changed %v, want %q %v\n%s", got, r.Changed, tc.changes, tc.changed, log)
			}
			if acts := output(log, "actions"); !strings.Contains(acts, tc.actions) {
				t.Errorf("actions %s, want %s", acts, tc.actions)
			}
			if tc.checkOnly {
				if now := fmt.Sprint(d.cts, d.networks, d.volumes); now != before {
					t.Errorf("checkOnly changed the daemon")
				}
				if tc.changed != strings.Contains(log, "Would change the ") {
					t.Errorf("checkOnly Would lines wrong:\n%s", log)
				}
				return
			}
			// A second run with the same inputs changes nothing.
			r, log, err = try(t, d, in, false)
			if err != nil || r.Changed != tc.again {
				t.Errorf("second run: %v changed %v, want %v\n%s", err, r.Changed, tc.again, log)
			}
			// And a check-only run then agrees.
			if r, _, err = try(t, d, in, true); err != nil || r.Changed != tc.again {
				t.Errorf("check after: %v changed %v, want %v", err, r.Changed, tc.again)
			}
		})
	}
}

func TestEveryInputReachesTheCommand(t *testing.T) {
	d := newDaemon()
	dir := projectDir(t)
	in := map[string]string{"PROJECTSRC": dir, "FILES": "compose.yaml\nover, ride.yml", "PROJECTNAME": "proj", "ENVFILES": "a.env\n/etc/b.env",
		"PROFILES": "debug, tools", "SERVICES": "web,db", "SCALE": "web=3\ndb = 0", "PULL": "always", "BUILD": "never", "RECREATE": "auto",
		"DEPENDENCIES": "false", "RENEWANONVOLUMES": "true", "REMOVEORPHANS": "true", "STOPTIMEOUT": "0", "WAIT": "true",
		"WAITTIMEOUT": "90", "ASSUMEYES": "true", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "600"}
	if _, log, err := try(t, d, in, false); err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	want := "--host=tcp://10.0.0.5:2376 --tls --tlscacert= compose --ansi=never --project-directory=" + dir + " --file=compose.yaml --file=over, ride.yml" +
		" --project-name=proj --env-file=a.env --env-file=/etc/b.env --profile=debug --profile=tools up --detach --pull=always --no-build" +
		" --no-deps --renew-anon-volumes --remove-orphans --scale=db=0 --scale=web=3 --timeout=0 --wait --wait-timeout=90 --yes -- web db"
	if len(d.f.Changes) != 1 || d.f.Changes[0] != want {
		t.Errorf("changes %q\nwant %q", d.f.Changes, want)
	}
	for _, call := range d.f.Calls {
		if strings.Contains(call, "--dry-run") {
			t.Errorf("a real run made a dry run: %s", call)
		}
	}
	if d.f.Last.Timeout.Seconds() != 600 || d.f.Last.Dir != dir {
		t.Errorf("timeout %v dir %q", d.f.Last.Timeout, d.f.Last.Dir)
	}
	// The dry run of a check-only run has the same flags, without --wait.
	d = newDaemon()
	if _, _, err := try(t, d, in, true); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(d.f.Calls, func(s string) bool { return strings.Contains(s, "--dry-run") })
	if i < 0 || strings.Contains(d.f.Calls[i], "--wait") || !strings.Contains(d.f.Calls[i], "--no-deps --renew-anon-volumes") {
		t.Errorf("dry run %q", d.f.Calls)
	}
	// Down gets the stop timeout and the services.
	d = newDaemon().running()
	if _, _, err := try(t, d, map[string]string{"PROJECTSRC": dir, "STATE": "absent", "STOPTIMEOUT": "30", "SERVICES": "db", "REMOVEIMAGES": "local"}, false); err != nil {
		t.Fatal(err)
	}
	if got := subs(d.f.Changes); got != "down --rmi=local --timeout=30 -- db" {
		t.Errorf("down %q", got)
	}
}

func TestDefinition(t *testing.T) {
	d := newDaemon()
	def := "  # an indented first line\nservices:\n  web:\n    image: nginx\n    environment:\n      PASSWORD: s3cret\n"
	_, log, err := try(t, d, map[string]string{"DEFINITION": def, "PROJECTNAME": "proj"}, false)
	if err != nil {
		t.Fatalf("%v\n%s", err, log)
	}
	if len(d.defs) == 0 || d.defs[0] != def {
		t.Fatalf("the compose file seen was %q", d.defs)
	}
	var file string
	for _, w := range strings.Fields(d.f.Changes[0]) {
		if f, ok := strings.CutPrefix(w, "--file="); ok {
			file = f
		}
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("the temp compose file %s is left: %v", file, err)
	}
	if strings.Contains(log, "s3cret") || strings.Contains(strings.Join(d.f.Calls, " "), "s3cret") || d.f.Last.Dir != "" {
		t.Errorf("the definition leaked or dir set %q:\n%s", d.f.Last.Dir, log)
	}
}

func TestDefinitionFileMode(t *testing.T) {
	d := newDaemon()
	var mode os.FileMode
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		for _, a := range args {
			if f, ok := strings.CutPrefix(a, "--file="); ok {
				if fi, err := os.Stat(f); err == nil {
					mode = fi.Mode().Perm()
				}
			}
		}
		return d.reply(args)
	}
	if _, _, err := try(t, d, map[string]string{"DEFINITION": "services: {}", "PROJECTNAME": "proj"}, true); err != nil {
		t.Fatal(err)
	}
	if mode != 0o600 && os.PathSeparator == '/' {
		t.Errorf("the temp compose file has mode %v, want 0600", mode)
	}
}

func TestEvents(t *testing.T) {
	out := "[+] Running 4/4\n" +
		" ✔ DRY-RUN MODE -  Network proj_default  Created\n" +
		" ✔ DRY-RUN MODE -  Volume \"proj_data\"  Created\n" +
		" DRY-RUN MODE -  Container proj-db-1  Running\n" +
		" DRY-RUN MODE -  Container proj-web-1  Recreate\n" +
		" DRY-RUN MODE -  Container proj-web-1  Recreated\n" +
		"Container proj-web-1  Starting\n" +
		"Container proj-web-1  Started\n" +
		"Container proj-web-1  Waiting\n" +
		" web Pulling \n web Pulled\n" +
		"Container\n"
	got, _ := json.Marshal(events(out))
	want := `[{"what":"network","id":"proj_default","status":"created"},{"what":"volume","id":"proj_data","status":"created"},` +
		`{"what":"container","id":"proj-web-1","status":"recreated"},{"what":"container","id":"proj-web-1","status":"started"}]`
	if string(got) != want {
		t.Errorf("events\n%s\nwant\n%s", got, want)
	}
}

func TestOutputs(t *testing.T) {
	d := newDaemon().running()
	_, log, err := try(t, d, map[string]string{"PROJECTSRC": "@"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := output(log, "containers"); !strings.Contains(got, `"Name":"proj-db-1"`) || !strings.HasPrefix(got, "[{") {
		t.Errorf("containers %s", got)
	}
	// The command after the program and credential-like labels are hidden.
	if got := output(log, "containers"); strings.Contains(log, "Zq9") || !strings.Contains(got, `"Command":"redis-server (hidden)"`) ||
		!strings.Contains(got, `"Labels":"com.docker.compose.project=proj,db.password=(hidden),src=(hidden)"`) {
		t.Errorf("containers %s", got)
	}
	if got := output(log, "images"); !strings.Contains(got, `"Repository":"nginx"`) {
		t.Errorf("images %s", got)
	}
	if strings.Contains(log, "resultFile") {
		t.Errorf("a small result made a result file:\n%s", log)
	}
	// Too many containers for an output: the list goes to resultFile.
	for i := 0; i < 200; i++ {
		s := fmt.Sprintf("svc%03d", i)
		d.services = append(d.services, s)
		d.hash[s] = "h1"
	}
	_, log, err = try(t, d, map[string]string{"PROJECTSRC": "@"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if output(log, "containers") != "" || !strings.Contains(log, "the containers output is empty") {
		t.Errorf("containers not capped:\n%.2000s", log)
	}
	f := output(log, "resultFile")
	b, err := os.ReadFile(f)
	if err != nil || !strings.Contains(string(b), `"svc199"`) {
		t.Errorf("result file %s: %v", f, err)
	}
	// Every output the step sets, at every size, is declared in task.yaml: a list over its cap with the whole
	// result under the json cap makes infoout.Write set json too.
	yml, err := os.ReadFile("task.yaml")
	if err != nil {
		t.Fatal(err)
	}
	outs := string(yml[strings.Index(string(yml), "\noutputs:"):])
	d = newDaemon()
	for i := 0; i < 200; i += 10 {
		for j := i; j < i+10; j++ {
			s := fmt.Sprintf("svc%03d", j)
			d.services = append(d.services, s)
			d.hash[s] = "h1"
		}
		_, log, err = try(t, d, map[string]string{"PROJECTSRC": "@"}, false)
		for _, m := range regexp.MustCompile(`variable=(\w+);isOutput=true`).FindAllStringSubmatch(log, -1) {
			if !strings.Contains(outs, "\n  - name: "+m[1]+"\n") {
				t.Fatalf("%d services: the output %s is not declared (%v)", i+10, m[1], err)
			}
		}
	}
	// Absent: empty lists.
	_, log, _ = try(t, d, map[string]string{"PROJECTSRC": "@", "STATE": "absent"}, false)
	if output(log, "containers") != "[]" || output(log, "images") != "[]" {
		t.Errorf("absent outputs:\n%s", log)
	}
}

func TestErrors(t *testing.T) {
	in := map[string]string{"PROJECTSRC": "@"}
	d := newDaemon()
	d.down = true
	if _, _, err := try(t, d, in, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") || len(d.f.Changes) != 0 {
		t.Errorf("daemon down: %v", err)
	}
	d = newDaemon()
	d.noPlugin = true
	if _, _, err := try(t, d, in, true); err == nil || !strings.Contains(err.Error(), "compose plugin is not installed") {
		t.Errorf("no plugin: %v", err)
	}
	d = newDaemon()
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, in, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	d = newDaemon()
	d.failUp = true
	r, _, err := try(t, d, in, false)
	if err == nil || !strings.Contains(err.Error(), "image not found") || !r.Changed {
		t.Errorf("up fails: %v changed %v (a failed change may have changed something)", err, r.Changed)
	}
	d = newDaemon()
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if slices.Contains(args, "ps") {
			return cmdrun.Result{Stdout: "{not json"}, nil
		}
		return d.reply(args)
	}
	if _, _, err := try(t, d, in, false); err == nil || !strings.Contains(err.Error(), "compose ps") || len(d.f.Changes) != 0 {
		t.Errorf("bad ps: %v", err)
	}
	d = newDaemon()
	d.project = ""
	if _, _, err := try(t, d, in, false); err == nil || !strings.Contains(err.Error(), "no project name") {
		t.Errorf("no project name: %v", err)
	}
}

func TestJSONList(t *testing.T) {
	for _, s := range []string{"", "[]", "  \n", `[{"a":1},{"a":2}]`, "{\"a\":1}\n{\"a\":2}\n"} {
		l, err := jsonList(s)
		if err != nil || len(l) != 0 && len(l) != 2 {
			t.Errorf("%q: %v %d", s, err, len(l))
		}
	}
	if _, err := jsonList(`{"a":1} x`); err == nil {
		t.Error("garbage after an object was read")
	}
}
