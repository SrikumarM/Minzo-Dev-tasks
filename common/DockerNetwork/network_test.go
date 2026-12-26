// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

// daemon is a fake Docker daemon with networks and containers; its Fake records the calls.
type daemon struct {
	nets    map[string]*network
	members map[string]map[string]bool // network name -> container IDs
	ctrs    map[string]string          // container ID -> name
	created map[string]bool            // containers never started: they have no network ID yet
	seq     int
	f       docker.Fake
}

const (
	idWeb = "aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11aa11"
	idDB  = "bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22bb22"
	idJob = "cc33cc33cc33cc33cc33cc33cc33cc33cc33cc33cc33cc33cc33cc33cc33cc33"
	idNew = "dd44dd44dd44dd44dd44dd44dd44dd44dd44dd44dd44dd44dd44dd44dd44dd44"
)

func newDaemon() *daemon {
	d := &daemon{nets: map[string]*network{}, members: map[string]map[string]bool{},
		ctrs: map[string]string{idWeb: "web", idDB: "db", idJob: "job", idNew: "fresh"}, created: map[string]bool{idNew: true}}
	d.f.Reply = d.reply
	return d
}

// add makes a network as `docker network create` with these args would.
func (d *daemon) add(name string, args ...string) *network {
	d.seq++
	n := &network{Name: name, Id: fmt.Sprintf("%064x", 0xfeed0000+d.seq), Driver: "bridge", Scope: "local", Options: map[string]string{}, Labels: map[string]string{}}
	n.IPAM.Driver, n.IPAM.Options = "default", map[string]string{}
	t := true
	n.EnableIPv4 = &t
	for _, a := range args {
		k, v, _ := strings.Cut(a, "=")
		kk, vv, _ := strings.Cut(v, "=")
		last := len(n.IPAM.Config) - 1
		switch k {
		case "--driver":
			n.Driver = v
		case "--scope":
			n.Scope = v
		case "--config-from":
			n.ConfigFrom.Network = v
		case "--ipam-driver":
			n.IPAM.Driver = v
		case "--opt":
			n.Options[kk] = vv
		case "--label":
			n.Labels[kk] = vv
		case "--ipam-opt":
			n.IPAM.Options[kk] = vv
		case "--subnet":
			n.IPAM.Config = append(n.IPAM.Config, ipamEntry{Subnet: v})
		case "--ip-range":
			n.IPAM.Config[last].IPRange = v
		case "--gateway":
			n.IPAM.Config[last].Gateway = v
		case "--aux-address":
			if n.IPAM.Config[last].AuxiliaryAddresses == nil {
				n.IPAM.Config[last].AuxiliaryAddresses = map[string]string{}
			}
			n.IPAM.Config[last].AuxiliaryAddresses[kk] = vv
		case "--internal":
			n.Internal = v == "true"
		case "--attachable":
			n.Attachable = v == "true"
		case "--ingress":
			n.Ingress = v == "true"
		case "--ipv6":
			n.EnableIPv6 = v == "true"
		case "--ipv4":
			b := v == "true"
			n.EnableIPv4 = &b
		case "--config-only":
			n.ConfigOnly = v == "true"
		}
	}
	// Docker adds an IPv4 subnet when none is given, and an IPv6 one for an IPv6 network given none.
	has4, has6 := false, false
	for _, e := range n.IPAM.Config {
		has4, has6 = has4 || !strings.Contains(e.Subnet, ":"), has6 || strings.Contains(e.Subnet, ":")
	}
	if !has4 {
		n.IPAM.Config = append(n.IPAM.Config, ipamEntry{Subnet: "172.18.0.0/16", Gateway: "172.18.0.1"})
	}
	if n.EnableIPv6 && !has6 {
		n.IPAM.Config = append(n.IPAM.Config, ipamEntry{Subnet: "fd4e:1::/64", Gateway: "fd4e:1::1"})
	}
	d.nets[name], d.members[name] = n, map[string]bool{}
	return n
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	last := args[len(args)-1]
	switch strings.Join(args[:2], " ") {
	case "network inspect":
		n := d.nets[last]
		for _, x := range d.nets { // the daemon also matches an ID start
			if n == nil && strings.HasPrefix(x.Id, last) {
				n = x
			}
		}
		if n == nil {
			return fail("Error response from daemon: network " + last + " not found")
		}
		b, _ := json.Marshal([]any{n})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "container ls":
		// Like the daemon: the ID filter matches a container's stored network ID (none for one never
		// started), the name filter any part of a network name. Two filters with the same key are ORed.
		var out []string
		for id, cname := range d.ctrs {
			var nets []string
			match := false
			for name, n := range d.nets {
				if !d.members[name][id] {
					continue
				}
				nets = append(nets, name)
				match = match || !d.created[id] && args[4] == "--filter=network="+n.Id || strings.Contains(name, strings.TrimPrefix(args[5], "--filter=network="))
			}
			if match {
				out = append(out, id+" "+cname+" "+strings.Join(sorted(nets), ","))
			}
		}
		return cmdrun.Result{Stdout: strings.Join(out, "\n")}, nil
	case "container inspect":
		for id, name := range d.ctrs {
			if last == name || strings.HasPrefix(id, last) {
				return cmdrun.Result{Stdout: `[{"Id":"` + id + `","Name":"/` + name + `"}]`}, nil
			}
		}
		return fail("Error: No such container: " + last)
	case "network create":
		if d.nets[last] != nil {
			return fail("Error response from daemon: network with name " + last + " already exists")
		}
		d.add(last, args[2:len(args)-2]...)
		return cmdrun.Result{Stdout: d.nets[last].Id}, nil
	case "network rm":
		if len(d.members[last]) > 0 {
			return fail("Error response from daemon: error while removing network: network " + last + " has active endpoints")
		}
		delete(d.nets, last)
		return cmdrun.Result{Stdout: last}, nil
	case "network connect":
		d.members[args[3]][last] = true
		return cmdrun.Result{}, nil
	case "network disconnect":
		delete(d.members[args[3]], last)
		return cmdrun.Result{}, nil
	}
	return fail("unknown command " + strings.Join(args, " "))
}

var inputNames = []string{"NAME", "STATE", "DRIVER", "DRIVEROPTIONS", "LABELS", "IPAMDRIVER", "IPAMDRIVEROPTIONS", "IPAMCONFIG", "CONNECTED", "APPENDS",
	"INTERNAL", "ATTACHABLE", "INGRESS", "ENABLEIPV4", "ENABLEIPV6", "SCOPE", "CONFIGONLY", "CONFIGFROM", "FORCE", "DIFF",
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

func (d *daemon) on(net string) string {
	var s []string
	for id := range d.members[net] {
		s = append(s, d.ctrs[id])
	}
	return strings.Join(sorted(s), ",")
}

func sorted(s []string) []string {
	for i := range s {
		for j := i + 1; j < len(s); j++ {
			if s[j] < s[i] {
				s[i], s[j] = s[j], s[i]
			}
		}
	}
	return s
}

// changes are the changing calls with the network IDs left out, joined by |.
func changes(d *daemon) string { return strings.Join(d.f.Changes, "|") }

func TestRun(t *testing.T) {
	ipam := "[{subnet: 172.30.0.0/16, iprange: 172.30.5.0/24, gateway: 172.30.0.1, auxAddresses: {router: 172.30.0.2}}]"
	tests := []struct {
		name      string
		setup     func(d *daemon)
		in        map[string]string
		checkOnly bool
		changes   string
		on        string // containers on the network after, "-" when it is gone
		again     bool   // a second run changes nothing
	}{
		{"create", nil, map[string]string{"NAME": "app"}, false, "network create -- app", "", true},
		{"create with all", nil, map[string]string{"NAME": "app", "DRIVER": "bridge", "DRIVEROPTIONS": "com.docker.network.bridge.name=br-app", "LABELS": "team=web",
			"IPAMDRIVER": "default", "IPAMDRIVEROPTIONS": "x=1", "IPAMCONFIG": ipam, "INTERNAL": "true", "ATTACHABLE": "false", "ENABLEIPV6": "false", "ENABLEIPV4": "true",
			"SCOPE": "local", "CONNECTED": "web, db"}, false,
			"network create --driver=bridge --scope=local --ipam-driver=default --internal=true --attachable=false --ipv4=true --ipv6=false --opt=com.docker.network.bridge.name=br-app --label=team=web --ipam-opt=x=1 --subnet=172.30.0.0/16 --ip-range=172.30.5.0/24 --gateway=172.30.0.1 --aux-address=router=172.30.0.2 -- app|" +
				"network connect -- app " + idWeb + "|network connect -- app " + idDB, "db,web", true},
		{"create, checkOnly", nil, map[string]string{"NAME": "app", "CONNECTED": "web"}, true, "", "-", false},
		{"exists, kept", func(d *daemon) { d.add("app", "--label=team=web"); d.members["app"][idWeb] = true }, map[string]string{"NAME": "app", "LABELS": "team=web", "DRIVER": "bridge"}, false, "", "web", true},
		{"same ipam, kept", func(d *daemon) {
			d.add("app", "--subnet=172.30.0.0/16", "--ip-range=172.30.5.0/24", "--gateway=172.30.0.1", "--aux-address=router=172.30.0.2")
		},
			map[string]string{"NAME": "app", "IPAMCONFIG": ipam}, false, "", "", true},
		{"label differs: recreated, containers back", func(d *daemon) { d.add("app", "--label=team=db"); d.members["app"][idWeb] = true },
			map[string]string{"NAME": "app", "LABELS": "team=web"}, false,
			"network disconnect -- app " + idWeb + "|network rm -- app|network create --label=team=web -- app|network connect -- app " + idWeb, "web", true},
		{"subnet differs: recreated", func(d *daemon) { d.add("app") }, map[string]string{"NAME": "app", "IPAMCONFIG": "[{subnet: 172.30.0.0/16}]"}, false,
			"network rm -- app|network create --subnet=172.30.0.0/16 -- app", "", true},
		{"flag differs, checkOnly", func(d *daemon) { d.add("app") }, map[string]string{"NAME": "app", "INTERNAL": "true"}, true, "", "", false},
		{"force recreates", func(d *daemon) { d.add("app") }, map[string]string{"NAME": "app", "FORCE": "true"}, false, "network rm -- app|network create -- app", "", false},
		{"connect missing one", func(d *daemon) { d.add("app"); d.members["app"][idWeb] = true }, map[string]string{"NAME": "app", "CONNECTED": "web\ndb", "APPENDS": "true"}, false,
			"network connect -- app " + idDB, "db,web", true},
		{"exact set disconnects others", func(d *daemon) { d.add("app"); d.members["app"][idWeb] = true; d.members["app"][idJob] = true },
			map[string]string{"NAME": "app", "CONNECTED": "db,web"}, false,
			"network connect -- app " + idDB + "|network disconnect -- app " + idJob, "db,web", true},
		{"appends keeps others", func(d *daemon) { d.add("app"); d.members["app"][idJob] = true }, map[string]string{"NAME": "app", "CONNECTED": "web", "APPENDS": "true"}, false,
			"network connect -- app " + idWeb, "job,web", true},
		{"connected by ID start", func(d *daemon) { d.add("app"); d.members["app"][idWeb] = true }, map[string]string{"NAME": "app", "CONNECTED": idWeb[:12]}, false, "", "web", true},
		{"empty connected leaves them", func(d *daemon) { d.add("app"); d.members["app"][idJob] = true }, map[string]string{"NAME": "app"}, false, "", "job", true},
		{"IPv6 subnet only", nil, map[string]string{"NAME": "app", "ENABLEIPV6": "true", "IPAMCONFIG": "[{subnet: fd00:1::/64, gateway: fd00:1::1}]"}, false,
			"network create --ipv6=true --subnet=fd00:1::/64 --gateway=fd00:1::1 -- app", "", true},
		{"IPv4 subnet, IPv6 on", nil, map[string]string{"NAME": "app", "ENABLEIPV6": "true", "IPAMCONFIG": "[{subnet: 172.30.0.0/16}]"}, false,
			"network create --ipv6=true --subnet=172.30.0.0/16 -- app", "", true},
		{"never started container is on it", func(d *daemon) { d.add("app"); d.members["app"][idNew] = true }, map[string]string{"NAME": "app", "CONNECTED": "fresh"}, false, "", "fresh", true},
		{"other network's container ignored", func(d *daemon) { d.add("app"); d.add("myapp"); d.members["myapp"][idJob] = true }, map[string]string{"NAME": "app", "CONNECTED": "web"}, false,
			"network connect -- app " + idWeb, "web", true},
		{"config only with a driver", func(d *daemon) { d.add("cfg", "--config-only=true").Driver = "null" }, map[string]string{"NAME": "cfg", "CONFIGONLY": "true", "DRIVER": "macvlan"}, false, "", "", true},
		{"remove", func(d *daemon) { d.add("app") }, map[string]string{"NAME": "app", "STATE": "absent"}, false, "network rm -- app", "-", true},
		{"remove, checkOnly", func(d *daemon) { d.add("app") }, map[string]string{"NAME": "app", "STATE": "absent"}, true, "", "", false},
		{"remove with force disconnects", func(d *daemon) { d.add("app"); d.members["app"][idWeb] = true }, map[string]string{"NAME": "app", "STATE": "absent", "FORCE": "true"}, false,
			"network disconnect -- app " + idWeb + "|network rm -- app", "-", true},
		{"absent already", nil, map[string]string{"NAME": "app", "STATE": "absent"}, false, "", "-", true},
		{"ID start is not the name", func(d *daemon) { d.add("other") }, map[string]string{"NAME": "0000", "STATE": "absent"}, false, "", "-", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon()
			if tc.setup != nil {
				tc.setup(d)
			}
			r, log, err := try(t, d, tc.in, tc.checkOnly)
			if err != nil {
				t.Fatalf("%v\n%s", err, log)
			}
			if got := changes(d); got != tc.changes || r.Changed != (tc.changes != "" || tc.checkOnly && tc.name != "absent already") {
				t.Errorf("changes\n%q\nwant\n%q\nchanged %v\n%s", got, tc.changes, r.Changed, log)
			}
			on := "-"
			if _, ok := d.nets[tc.in["NAME"]]; ok {
				on = d.on(tc.in["NAME"])
			}
			if on != tc.on {
				t.Errorf("containers on the network %q, want %q", on, tc.on)
			}
			if tc.checkOnly && !strings.Contains(log, "Would ") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			if tc.again {
				d.f.Changes = nil
				r, log, err := try(t, d, tc.in, false)
				if err != nil || r.Changed || len(d.f.Changes) != 0 {
					t.Errorf("second run: %v changed %v changes %q\n%s", err, r.Changed, d.f.Changes, log)
				}
			}
		})
	}
}

func TestOutputAndDiff(t *testing.T) {
	d := newDaemon()
	_, log, err := try(t, d, map[string]string{"NAME": "app", "LABELS": "team=web", "CONNECTED": "web", "DIFF": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, `variable=network;isOutput=true]{"Name":"app"`) || !strings.Contains(log, "+label team=web") || !strings.Contains(log, "+container web") {
		t.Errorf("output or diff missing:\n%s", log)
	}
	_, log, _ = try(t, d, map[string]string{"NAME": "app", "STATE": "absent", "FORCE": "true", "DIFF": "true"}, false)
	if !strings.Contains(log, "variable=network;isOutput=true]\n") || !strings.Contains(log, "-label team=web") {
		t.Errorf("absent: empty output and diff:\n%s", log)
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		name  string
		setup func(d *daemon)
		in    map[string]string
		want  string
	}{
		{"unknown container", nil, map[string]string{"NAME": "app", "CONNECTED": "ghost"}, "container ghost in connected does not exist"},
		{"in use", func(d *daemon) { d.add("app"); d.members["app"][idWeb] = true }, map[string]string{"NAME": "app", "STATE": "absent"}, "set force"},
		{"remove bridge", func(d *daemon) { d.add("bridge") }, map[string]string{"NAME": "bridge", "STATE": "absent", "FORCE": "true"}, "made by Docker itself"},
		{"recreate host", func(d *daemon) { d.add("host") }, map[string]string{"NAME": "host", "INTERNAL": "true"}, "made by Docker itself"},
		{"ipv4 on old daemon", func(d *daemon) { d.add("app").EnableIPv4 = nil }, map[string]string{"NAME": "app", "ENABLEIPV4": "false"}, "Docker 28"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// A check-only run fails as the real run would.
			for _, checkOnly := range []bool{false, true} {
				d := newDaemon()
				if c.setup != nil {
					c.setup(d)
				}
				_, _, err := try(t, d, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("checkOnly %v: error %v, want %q", checkOnly, err, c.want)
				}
				if len(d.f.Changes) != 0 {
					t.Errorf("changes %q", d.f.Changes)
				}
			}
		})
	}
	d := newDaemon()
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "app"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	d = newDaemon()
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock"}, errors.New("exit 1")
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "app"}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
}

func TestSwarmRemoveWaits(t *testing.T) {
	wait = 0
	d := newDaemon()
	d.add("mesh", "--scope=swarm", "--ingress=true")
	gone := 0
	reply := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if strings.Join(args[:2], " ") == "network rm" {
			res, err := reply(args)
			d.add("mesh", "--scope=swarm", "--ingress=true") // still there for two more checks
			gone = 2
			return res, err
		}
		if strings.Join(args[:2], " ") == "network inspect" && gone > 0 {
			if gone--; gone == 0 {
				delete(d.nets, "mesh")
			}
		}
		return reply(args)
	}
	if _, _, err := try(t, d, map[string]string{"NAME": "mesh", "STATE": "absent"}, false); err != nil || d.f.Last.Argv[1] != "network" {
		t.Fatalf("%v %q", err, d.f.Calls)
	}
	if _, ok := d.nets["mesh"]; ok {
		t.Error("mesh still there")
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	d := newDaemon()
	if _, _, err := try(t, d, map[string]string{"NAME": "app", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "30"}, false); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Changes[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= network create -- app" {
		t.Errorf("changes %q", got)
	}
}

// A credential-like driver option is masked, hidden in the diff and warned of as on the command line; the
// network output hides every option value, and labels that look like a credential.
func TestSecretOptionHidden(t *testing.T) {
	d := newDaemon()
	_, log, err := try(t, d, map[string]string{"NAME": "app", "DRIVEROPTIONS": "auth=S3cretPw\nmtu=1400", "IPAMDRIVEROPTIONS": "api-token=S3cretPw",
		"LABELS": "app=web\nsrc=https://u:S3cretPw@git.example.com", "DIFF": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	masked := false
	for _, l := range strings.Split(log, "\n") {
		if l == "##mz[task.setsecret]S3cretPw" {
			masked = true
		} else if strings.Contains(l, "S3cretPw") && l != "##mz[task.setsecret]https://u:S3cretPw@git.example.com" {
			t.Errorf("the secret is in the line %q", l)
		}
	}
	if !masked || !strings.Contains(log, "+option auth=(hidden)") || !strings.Contains(log, "+option mtu=1400") || !strings.Contains(log, `"auth":"(hidden)"`) ||
		!strings.Contains(log, `"mtu":"(hidden)"`) || !strings.Contains(log, "+label src=(hidden)") || !strings.Contains(log, "+label app=web") {
		t.Errorf("not masked or hidden:\n%s", log)
	}
	const onArgv = ": the value is on the docker command line, where other local users can see it in the process list"
	if !strings.Contains(log, "]driverOptions"+onArgv) || !strings.Contains(log, "]labels"+onArgv) || !strings.Contains(log, "]ipamDriverOptions"+onArgv) || strings.Count(log, onArgv) != 3 {
		t.Errorf("argv warnings:\n%s", log)
	}
	// Nothing created, nothing warned.
	if _, log, _ = try(t, d, map[string]string{"NAME": "app", "DRIVEROPTIONS": "auth=S3cretPw\nmtu=1400", "IPAMDRIVEROPTIONS": "api-token=S3cretPw"}, false); strings.Contains(log, onArgv) {
		t.Errorf("a warning with nothing created:\n%s", log)
	}
}

// A recreate whose remove fails puts the containers back; one whose create fails says the network is gone.
func TestRecreateFailures(t *testing.T) {
	for _, step := range []string{"network rm", "network create", "network disconnect"} {
		d := newDaemon()
		d.add("app", "--label=team=db")
		d.members["app"][idWeb] = true
		if step == "network disconnect" {
			d.members["app"][idDB] = true // disconnected after web, and that one fails
		}
		inner := d.f.Reply
		d.f.Reply = func(args []string) (cmdrun.Result, error) {
			if strings.Join(args[:2], " ") == step && (step != "network disconnect" || args[len(args)-1] == idDB) {
				return cmdrun.Result{RC: 1, Stderr: "Error response from daemon: refused"}, errors.New("the command exited with code 1")
			}
			return inner(args)
		}
		_, log, err := try(t, d, map[string]string{"NAME": "app", "LABELS": "team=web"}, false)
		if err == nil {
			t.Fatalf("%s failing: no error\n%s", step, log)
		}
		if step == "network disconnect" && d.on("app") != "db,web" {
			t.Errorf("disconnect failed: containers on the network %q, changes %q", d.on("app"), changes(d))
		}
		if step == "network rm" && (d.on("app") != "web" || !strings.Contains(changes(d), "network connect -- app "+idWeb)) {
			t.Errorf("rm failed: containers on the network %q, changes %q", d.on("app"), changes(d))
		}
		if step == "network create" && !strings.Contains(err.Error(), "is gone now; containers disconnected from it: web") {
			t.Errorf("create failed: %v", err)
		}
	}
}
