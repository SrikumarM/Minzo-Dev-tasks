// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

const (
	goodToken = "SWMTKN-1-0abc-def"
	caPEM     = "-----BEGIN CERTIFICATE-----\nMIIBmyca\n-----END CERTIFICATE-----"
	keyPEM    = "-----BEGIN EC PRIVATE KEY-----\nTOPSECRETKEY\n-----END EC PRIVATE KEY-----"
)

// daemon is a fake Docker daemon with one node's swarm state; its Fake records the calls.
type daemon struct {
	state     string // inactive, active, locked
	manager   bool
	spec      map[string]int64 // by flag name, durations in nanoseconds
	autolock  bool
	trustRoot string
	rotate    int64
	nodes     map[string]string // node -> status
	down      bool
	emptyInfo bool
	f         docker.Fake
}

func newDaemon(state string, manager bool) *daemon {
	d := &daemon{state: state, manager: manager, trustRoot: "-----BEGIN CERTIFICATE-----\nswarmroot\n-----END CERTIFICATE-----",
		spec:  map[string]int64{"--task-history-limit": 5, "--max-snapshots": 0, "--snapshot-interval": 10000, "--dispatcher-heartbeat": 5e9, "--cert-expiry": int64(2160 * time.Hour)},
		nodes: map[string]string{"w1": "down", "w2": "ready", "x9abc": "down"}}
	d.f.Reply = d.reply
	return d
}

func fail(msg string) (cmdrun.Result, error) {
	return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	if d.emptyInfo && args[len(args)-1] == "{{json .Swarm}}" { // an old CLI: rc 0, the template rendered empty
		return cmdrun.Result{Stdout: `{"NodeID":"","LocalNodeState":""}`, Stderr: "error during connect: refused"}, nil
	}
	if d.down {
		return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	flags := map[string]string{}
	for _, a := range args[2:] {
		k, v, _ := strings.Cut(a, "=")
		flags[k] = v
	}
	last := args[len(args)-1]
	switch strings.Join(args[:2], " ") {
	case "info --format":
		var cl any
		if d.state == "active" && d.manager {
			cl = map[string]any{"ID": "cl1", "Spec": map[string]any{
				"Orchestration":    map[string]any{"TaskHistoryRetentionLimit": d.spec["--task-history-limit"]},
				"Raft":             map[string]any{"SnapshotInterval": d.spec["--snapshot-interval"], "KeepOldSnapshots": d.spec["--max-snapshots"]},
				"Dispatcher":       map[string]any{"HeartbeatPeriod": d.spec["--dispatcher-heartbeat"]},
				"CAConfig":         map[string]any{"NodeCertExpiry": d.spec["--cert-expiry"], "ForceRotate": d.rotate},
				"EncryptionConfig": map[string]any{"AutoLockManagers": d.autolock}},
				"TLSInfo": map[string]any{"TrustRoot": d.trustRoot + "\n"}}
		}
		b, _ := json.Marshal(map[string]any{"NodeID": "n1", "LocalNodeState": d.state, "ControlAvailable": d.state == "active" && d.manager, "Cluster": cl})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "swarm init":
		if d.state == "active" && !slices.Contains(args, "--force-new-cluster") {
			return fail("This node is already part of a swarm.")
		}
		if d.state == "active" && d.autolock { // as Docker 27: the node drops out of the swarm
			d.state, d.manager = "inactive", false
			return fail("Error response from daemon: Swarm is encrypted and needs to be unlocked before it can be used.")
		}
		d.state, d.manager = "active", true
		d.apply(flags)
		return cmdrun.Result{Stdout: "docker swarm join --token SWMTKN-1-printed 10.0.0.1:2377"}, nil
	case "swarm update":
		d.apply(flags)
		return cmdrun.Result{Stdout: "SWMKEY-1-printed"}, nil
	case "swarm join":
		if flags["--token"] != goodToken || last != "mgr1:2377" {
			return fail("Error response from daemon: rpc error: connection refused")
		}
		d.state, d.manager = "active", false
		return cmdrun.Result{Stdout: "This node joined a swarm as a worker."}, nil
	case "swarm leave":
		d.state, d.manager = "inactive", false
		return cmdrun.Result{}, nil
	case "swarm ca":
		if p, ok := flags["--ca-cert"]; ok {
			b, err := os.ReadFile(p)
			if err != nil {
				return fail(err.Error())
			}
			k, err := os.ReadFile(flags["--ca-key"])
			if err != nil || !strings.Contains(string(k), "TOPSECRETKEY") {
				return fail("bad key")
			}
			d.trustRoot = strings.TrimSpace(string(b))
		} else {
			d.rotate++
			d.trustRoot = "-----BEGIN CERTIFICATE-----\n" + base64.StdEncoding.EncodeToString([]byte("generated"+strconv.FormatInt(d.rotate, 10))) + "\n-----END CERTIFICATE-----"
		}
		return cmdrun.Result{Stdout: d.trustRoot}, nil
	case "swarm join-token":
		return cmdrun.Result{Stdout: "SWMTKN-1-" + last + "-token\n"}, nil
	case "swarm unlock-key":
		return cmdrun.Result{Stdout: "SWMKEY-1-unlock\n"}, nil
	case "node inspect":
		id := last
		st, ok := d.nodes[id]
		for k, v := range d.nodes { // as the daemon: an ID, a hostname (host-<ID> here) or an ID prefix
			if !ok && (last == "host-"+k || strings.HasPrefix(k, last)) {
				id, st, ok = k, v, true
			}
		}
		if !ok {
			return fail("Error response from daemon: node " + last + " not found")
		}
		b, _ := json.Marshal([]any{map[string]any{"ID": id, "Description": map[string]any{"Hostname": "host-" + id}, "Status": map[string]any{"State": st}}})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "node rm":
		delete(d.nodes, last)
		return cmdrun.Result{Stdout: last}, nil
	}
	return fail("unknown command " + strings.Join(args, " "))
}

func (d *daemon) apply(flags map[string]string) {
	for k, v := range flags {
		if _, ok := d.spec[k]; ok {
			if n, err := strconv.ParseInt(v, 10, 64); err == nil {
				d.spec[k] = n
			} else if dur, err := time.ParseDuration(v); err == nil {
				d.spec[k] = int64(dur)
			}
		}
		if k == "--autolock" {
			d.autolock = v == "true"
		}
	}
}

// exec is the fake's ExecFunc that, like the real one, logs a change's output: RunQuiet must hide it.
func (d *daemon) exec(c cmdrun.Cmd, change bool) (cmdrun.Result, error) {
	res, err := d.f.Exec(c, change)
	if change {
		task.Log("%s", res.Stdout)
	}
	return res, err
}

var allInputs = []string{"STATE", "FORCE", "ADVERTISEADDR", "LISTENADDR", "DATAPATHADDR", "DATAPATHPORT", "DEFAULTADDRPOOL", "SUBNETSIZE",
	"JOINTOKEN", "REMOTEADDRS", "NODEID", "AUTOLOCKMANAGERS", "TASKHISTORYRETENTIONLIMIT", "KEEPOLDSNAPSHOTS", "SNAPSHOTINTERVAL",
	"DISPATCHERHEARTBEATPERIOD", "NODECERTEXPIRY", "SIGNINGCACERT", "SIGNINGCAKEY", "CAFORCEROTATE", "ROTATEWORKERTOKEN",
	"ROTATEMANAGERTOKEN", "RETURNTOKENS", "DIFF", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY",
	"APIVERSION", "TIMEOUT", "DEBUG"}

// try runs the task once with the inputs on d and returns the log.
func try(t *testing.T, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range allInputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, d.exec)
	return r, out.String(), err
}

func TestRun(t *testing.T) {
	tests := []struct {
		name    string
		state   string
		manager bool
		in      map[string]string
		changes string // joined by |
		err     string
		again   bool // a second run changes nothing
		after   string
	}{
		{"init", "inactive", false, map[string]string{}, "swarm init", "", true, "active"},
		{"init with all", "inactive", false, map[string]string{"ADVERTISEADDR": "10.0.0.1", "LISTENADDR": "0.0.0.0:2377", "DATAPATHADDR": "eth1",
			"DATAPATHPORT": "4790", "DEFAULTADDRPOOL": "10.20.0.0/16\n10.30.0.0/16", "SUBNETSIZE": "26", "AUTOLOCKMANAGERS": "false",
			"TASKHISTORYRETENTIONLIMIT": "3", "KEEPOLDSNAPSHOTS": "1", "SNAPSHOTINTERVAL": "5000", "DISPATCHERHEARTBEATPERIOD": "10000000000", "NODECERTEXPIRY": "3600000000000"},
			"swarm init --advertise-addr=10.0.0.1 --listen-addr=0.0.0.0:2377 --data-path-addr=eth1 --data-path-port=4790 --default-addr-pool=10.20.0.0/16 --default-addr-pool=10.30.0.0/16 --default-addr-pool-mask-length=26 --task-history-limit=3 --max-snapshots=1 --snapshot-interval=5000 --dispatcher-heartbeat=10s --cert-expiry=1h0m0s --autolock=false",
			"", true, "active"},
		{"manager same", "active", true, map[string]string{"TASKHISTORYRETENTIONLIMIT": "5", "AUTOLOCKMANAGERS": "false", "ADVERTISEADDR": "10.9.9.9"}, "", "", true, "active"},
		{"manager update", "active", true, map[string]string{"TASKHISTORYRETENTIONLIMIT": "5", "SNAPSHOTINTERVAL": "200", "AUTOLOCKMANAGERS": "true"},
			"swarm update --snapshot-interval=200 --autolock=true", "", true, "active"},
		{"worker present", "active", false, map[string]string{}, "", "swarm worker", false, "active"},
		{"locked", "locked", true, map[string]string{}, "", `swarm state is "locked"`, false, "locked"},
		{"force new cluster", "active", true, map[string]string{"FORCE": "true"}, "swarm init --force-new-cluster", "", false, "active"},
		{"join", "inactive", false, map[string]string{"STATE": "join", "JOINTOKEN": goodToken, "REMOTEADDRS": "mgr1:2377", "ADVERTISEADDR": "eth0"},
			"swarm join --token=" + goodToken + " --advertise-addr=eth0 -- mgr1:2377", "", true, "active"},
		{"join second address", "inactive", false, map[string]string{"STATE": "join", "JOINTOKEN": goodToken, "REMOTEADDRS": "bad:2377, mgr1:2377"},
			"swarm join --token=" + goodToken + " -- bad:2377|swarm join --token=" + goodToken + " -- mgr1:2377", "", true, "active"},
		{"join all fail", "inactive", false, map[string]string{"STATE": "join", "JOINTOKEN": goodToken, "REMOTEADDRS": "bad:2377"},
			"swarm join --token=" + goodToken + " -- bad:2377", "connection refused", false, "inactive"},
		{"join already", "active", false, map[string]string{"STATE": "join", "JOINTOKEN": goodToken, "REMOTEADDRS": "mgr1:2377"}, "", "", true, "active"},
		{"absent not in one", "inactive", false, map[string]string{"STATE": "absent"}, "", "", true, "inactive"},
		{"absent worker", "active", false, map[string]string{"STATE": "absent"}, "swarm leave", "", true, "inactive"},
		{"absent manager no force", "active", true, map[string]string{"STATE": "absent"}, "", "needs force", false, "active"},
		{"absent manager force", "active", true, map[string]string{"STATE": "absent", "FORCE": "true"}, "swarm leave --force", "", true, "inactive"},
		{"remove down", "active", true, map[string]string{"STATE": "remove", "NODEID": "w1"}, "node rm -- w1", "", true, "active"},
		{"remove missing", "active", true, map[string]string{"STATE": "remove", "NODEID": "nope"}, "", "", true, "active"},
		{"remove ready", "active", true, map[string]string{"STATE": "remove", "NODEID": "w2"}, "", "not down", false, "active"},
		{"remove ready force", "active", true, map[string]string{"STATE": "remove", "NODEID": "w2", "FORCE": "true"}, "node rm --force -- w2", "", true, "active"},
		{"remove by hostname", "active", true, map[string]string{"STATE": "remove", "NODEID": "host-w1"}, "node rm -- w1", "", true, "active"},
		// docker node inspect also matches an ID prefix: that node is not the one named
		{"remove: an ID prefix is not the node", "active", true, map[string]string{"STATE": "remove", "NODEID": "x9", "FORCE": "true"}, "", "", true, "active"},
		{"remove on worker", "active", false, map[string]string{"STATE": "remove", "NODEID": "w1"}, "", "needs a swarm manager", false, "active"},
		{"inspect", "active", true, map[string]string{"STATE": "inspect", "SNAPSHOTINTERVAL": "1"}, "", "", true, "active"},
		{"rotate tokens", "active", true, map[string]string{"ROTATEWORKERTOKEN": "true", "ROTATEMANAGERTOKEN": "true"},
			"swarm join-token --rotate --quiet worker|swarm join-token --rotate --quiet manager", "", false, "active"},
		{"force rotate", "active", true, map[string]string{"CAFORCEROTATE": "2"}, "swarm ca --rotate --quiet|swarm ca --rotate --quiet", "", true, "active"},
		{"force rotate too far", "active", true, map[string]string{"CAFORCEROTATE": "21"}, "", "more than 20", false, "active"},
		{"force rotate lower", "active", true, map[string]string{"CAFORCEROTATE": "0"}, "", "", true, "active"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, checkOnly := range []bool{true, false} {
				d := newDaemon(tc.state, tc.manager)
				r, log, err := try(t, d, tc.in, checkOnly)
				// A check-only join stops at its first address, which may be the one that fails for real.
				wantErr := tc.err
				if checkOnly && strings.Contains(tc.changes, "bad:") {
					wantErr = ""
				}
				if wantErr == "" && err != nil || wantErr != "" && (err == nil || !strings.Contains(err.Error(), wantErr)) {
					t.Fatalf("checkOnly %v: error %v, want %q\n%s", checkOnly, err, wantErr, log)
				}
				if strings.Contains(log, "SWMTKN-1-printed") || strings.Contains(log, "SWMKEY-1-printed") {
					t.Errorf("a secret the CLI printed reached the log:\n%s", log)
				}
				got := strings.Join(d.f.Changes, "|")
				if checkOnly {
					if got != "" || d.state != tc.state {
						t.Fatalf("check-only run changed %q", got)
					}
					if want := tc.changes != "" && wantErr == ""; r.Changed != want {
						t.Errorf("check-only changed %v, want %v\n%s", r.Changed, want, log)
					}
					continue
				}
				if got != tc.changes {
					t.Errorf("changes\n%q\nwant\n%q", got, tc.changes)
				}
				if r.Changed != (tc.changes != "") || d.state != tc.after {
					t.Errorf("changed %v, state %s", r.Changed, d.state)
				}
				if tc.again && err == nil {
					d.f.Changes = nil
					r, log, err = try(t, d, tc.in, false)
					if err != nil || r.Changed || len(d.f.Changes) > 0 {
						t.Errorf("second run: %v, changed %v, %q\n%s", err, r.Changed, d.f.Changes, log)
					}
				}
			}
		})
	}
}

func TestSigningCA(t *testing.T) {
	d := newDaemon("active", true)
	in := map[string]string{"SIGNINGCACERT": caPEM, "SIGNINGCAKEY": keyPEM}
	r, log, err := try(t, d, in, false)
	if err != nil || !r.Changed || len(d.f.Changes) != 1 || !strings.HasPrefix(d.f.Changes[0], "swarm ca --rotate --quiet --ca-cert=") {
		t.Fatalf("%v %v %q\n%s", err, r.Changed, d.f.Changes, log)
	}
	if !strings.HasPrefix(log, "##mz[task.setsecret]") || strings.Contains(strings.Join(d.f.Calls, " "), "TOPSECRET") {
		t.Errorf("the key reached argv or was not masked first:\n%s", log)
	}
	d.f.Changes = nil
	if r, _, err = try(t, d, in, false); err != nil || r.Changed {
		t.Errorf("second run: %v %v %q", err, r.Changed, d.f.Changes)
	}
	// A new swarm with a signing CA: init, then the CA rotation.
	d = newDaemon("inactive", false)
	if r, _, err = try(t, d, in, true); err != nil || !r.Changed || len(d.f.Changes) != 0 {
		t.Errorf("check-only: %v %v %q", err, r.Changed, d.f.Changes)
	}
	if _, _, err = try(t, d, in, false); err != nil || len(d.f.Changes) != 2 {
		t.Errorf("init with CA: %v %q", err, d.f.Changes)
	}
}

func TestOutputs(t *testing.T) {
	d := newDaemon("active", true)
	d.autolock = true
	_, log, err := try(t, d, map[string]string{"STATE": "inspect", "RETURNTOKENS": "true"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"##mz[task.setsecret]SWMTKN-1-worker-token\n##mz[task.setvariable variable=workerJoinToken;isOutput=true;isSecret=true]SWMTKN-1-worker-token\n",
		"variable=managerJoinToken;isOutput=true;isSecret=true]SWMTKN-1-manager-token\n",
		"##mz[task.setsecret]SWMKEY-1-unlock\n##mz[task.setvariable variable=unlockKey;isOutput=true;isSecret=true]SWMKEY-1-unlock\n",
		"variable=nodeId;isOutput=true]n1\n", `variable=swarmFacts;isOutput=true]{"ID":"cl1"`,
	} {
		if !strings.Contains(log, want) {
			t.Errorf("log lacks %q:\n%s", want, log)
		}
	}
	// Without returnTokens no token is read; a worker gives no facts and, asked, a warning.
	d = newDaemon("active", false)
	_, log, _ = try(t, d, map[string]string{"STATE": "inspect"}, false)
	if strings.Contains(log, "SWMTKN") || !strings.Contains(log, "variable=swarmFacts;isOutput=true]\n") {
		t.Errorf("worker outputs:\n%s", log)
	}
	_, log, _ = try(t, d, map[string]string{"STATE": "inspect", "RETURNTOKENS": "true"}, false)
	if strings.Contains(log, "SWMTKN") || !strings.Contains(log, "only from a swarm manager") {
		t.Errorf("worker tokens:\n%s", log)
	}
	// The diff shows the settings a new swarm gets.
	d = newDaemon("inactive", false)
	_, log, _ = try(t, d, map[string]string{"DIFF": "true", "SNAPSHOTINTERVAL": "7"}, false)
	if !strings.Contains(log, "+snapshotInterval 7") {
		t.Errorf("init diff:\n%s", log)
	}
}

func TestJoinTokenMasked(t *testing.T) {
	d := newDaemon("inactive", false)
	_, log, err := try(t, d, map[string]string{"STATE": "join", "JOINTOKEN": goodToken, "REMOTEADDRS": "bad:2377"}, false)
	if err == nil || strings.Contains(err.Error(), goodToken) {
		t.Fatalf("error %v", err)
	}
	if !strings.HasPrefix(log, "##mz[task.setsecret]"+goodToken+"\n") {
		t.Errorf("the token is not masked first:\n%s", log)
	}
	// The token goes on argv: one warning says so, not one per address.
	_, log, _ = try(t, newDaemon("inactive", false), map[string]string{"STATE": "join", "JOINTOKEN": goodToken, "REMOTEADDRS": "bad:2377,bad2:2377"}, false)
	if strings.Count(log, "joinToken: the value is on the docker command line") != 1 {
		t.Errorf("want one argv warning:\n%s", log)
	}
}

// swarmFacts hides the default log driver's and external CAs' options, credential-like labels and URL
// users and queries.
func TestSwarmFactsHidden(t *testing.T) {
	d := newDaemon("active", true)
	inner := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if args[len(args)-1] == "{{json .Swarm}}" {
			return cmdrun.Result{Stdout: `{"NodeID":"n1","LocalNodeState":"active","ControlAvailable":true,"Cluster":{"ID":"cl1","Spec":{"Labels":{"team":"a","x.token":"CLTOK","hook2":"https://h/x?sig=QSIG2"},` +
				`"TaskDefaults":{"LogDriver":{"Name":"loki","Options":{"loki-url":"https://u:LOKIKEY@logs/push"}}},` +
				`"CAConfig":{"ExternalCAs":[{"URL":"https://u:CAPW@ca/sign?k=QSIG","Options":{"x":"CAOPT"}}]}}}}`}, nil
		}
		return inner(args)
	}
	_, log, err := try(t, d, map[string]string{"STATE": "inspect"}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"CLTOK", "LOKIKEY", "CAPW", "QSIG", "CAOPT", "QSIG2"} {
		if strings.Contains(log, s) {
			t.Errorf("swarmFacts shows %s:\n%s", s, log)
		}
	}
	if !strings.Contains(log, `"team":"a"`) || !strings.Contains(log, `"URL":"https://ca/sign"`) {
		t.Errorf("swarmFacts lost plain values:\n%s", log)
	}
}

func TestDaemonDownAndMissingCLI(t *testing.T) {
	d := newDaemon("inactive", false)
	d.down = true
	if _, _, err := try(t, d, map[string]string{}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") || len(d.f.Changes) > 0 {
		t.Errorf("down: %v %q", err, d.f.Changes)
	}
	d.f.Reply = func([]string) (cmdrun.Result, error) { return cmdrun.Result{RC: -1}, exec.ErrNotFound }
	if _, _, err := try(t, d, map[string]string{}, false); err == nil || !strings.Contains(err.Error(), "not on PATH") {
		t.Errorf("missing CLI: %v", err)
	}
}

// The daemon inputs reach the CLI as global flags.
func TestDaemonFlags(t *testing.T) {
	d := newDaemon("active", true)
	if _, _, err := try(t, d, map[string]string{"STATE": "inspect", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "DEBUG": "true"}, false); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.f.Calls[0], "--host=tcp://10.0.0.5:2376 --tls --tlscacert= --debug info") {
		t.Errorf("calls %q", d.f.Calls)
	}
}

// The counter rotations come first, so the given signing CA stays the root; CRLF text is the same certificate.
func TestSigningCAWithForceRotate(t *testing.T) {
	d := newDaemon("active", true)
	in := map[string]string{"SIGNINGCACERT": caPEM, "SIGNINGCAKEY": keyPEM, "CAFORCEROTATE": "1"}
	if _, _, err := try(t, d, in, false); err != nil || len(d.f.Changes) != 2 || d.f.Changes[0] != "swarm ca --rotate --quiet" {
		t.Fatalf("%v %q", err, d.f.Changes)
	}
	d.f.Changes = nil
	in["SIGNINGCACERT"] = strings.ReplaceAll(caPEM, "\n", "\r\n")
	if r, log, err := try(t, d, in, false); err != nil || r.Changed {
		t.Errorf("second run: %v %q\n%s", err, d.f.Changes, log)
	}
}

// A check-only absent has not left: nodeId and swarmFacts stay as they are now.
func TestAbsentCheckOnlyOutputs(t *testing.T) {
	d := newDaemon("active", true)
	_, log, err := try(t, d, map[string]string{"STATE": "absent", "FORCE": "true"}, true)
	if err != nil || !strings.Contains(log, "variable=nodeId;isOutput=true]n1\n") || !strings.Contains(log, `variable=swarmFacts;isOutput=true]{"ID":"cl1"`) {
		t.Errorf("%v\n%s", err, log)
	}
}

// An old CLI prints an empty swarm state with rc 0 when the daemon is down: that is an error, never "not in a swarm".
func TestEmptyInfo(t *testing.T) {
	d := newDaemon("active", true)
	d.emptyInfo = true
	for _, st := range []string{"absent", "present", "inspect"} {
		r, _, err := try(t, d, map[string]string{"STATE": st, "FORCE": "true"}, true)
		if err == nil || !strings.Contains(err.Error(), "refused") || r.Changed {
			t.Errorf("%s: %v %v", st, err, r.Changed)
		}
	}
}

func TestAutolockWarning(t *testing.T) {
	d := newDaemon("active", true)
	if _, log, err := try(t, d, map[string]string{"AUTOLOCKMANAGERS": "true"}, false); err != nil || !strings.Contains(log, "docker swarm unlock-key") {
		t.Errorf("%v\n%s", err, log)
	}
	if _, log, _ := try(t, d, map[string]string{"AUTOLOCKMANAGERS": "true"}, false); strings.Contains(log, "unlock-key") {
		t.Errorf("warned when already locked:\n%s", log)
	}
	// A swarm init that fails locks nothing: no warning.
	d = newDaemon("inactive", false)
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if slices.Contains(args, "init") {
			return fail("Error response from daemon: init failed")
		}
		return d.reply(args)
	}
	if _, log, err := try(t, d, map[string]string{"AUTOLOCKMANAGERS": "true"}, false); err == nil || strings.Contains(log, "unlock-key") {
		t.Errorf("warned after a failed init: %v\n%s", err, log)
	}
}

// Docker cannot force a new cluster from an autolocked swarm and leaves the node out of it: refuse first.
func TestForceAutolocked(t *testing.T) {
	for _, checkOnly := range []bool{true, false} {
		d := newDaemon("active", true)
		d.autolock = true
		_, log, err := try(t, d, map[string]string{"FORCE": "true"}, checkOnly)
		if err == nil || !strings.Contains(err.Error(), "autolocked") || len(d.f.Changes) > 0 || d.state != "active" {
			t.Errorf("checkOnly %v: %v %q %s\n%s", checkOnly, err, d.f.Changes, d.state, log)
		}
	}
}
