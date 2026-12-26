// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

// daemon is a fake Docker daemon in a swarm with two nodes, services web and db, and one task each.
type daemon struct {
	state    string
	manager  bool
	autolock bool
	down     bool
	big      bool // node ls fills cmdrun's 1 MiB cap exactly, ending in a line break
	f        docker.Fake
}

func newDaemon(state string, manager bool) *daemon {
	d := &daemon{state: state, manager: manager}
	d.f.Reply = d.reply
	return d
}

func fail(msg string) (cmdrun.Result, error) {
	return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	if d.down {
		return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	has := func(s string) bool {
		for _, a := range args {
			if a == s {
				return true
			}
		}
		return false
	}
	switch strings.Join(args[:2], " ") {
	case "info --format":
		var cl any
		if d.state == "active" && d.manager {
			cl = map[string]any{"ID": "cl1", "Spec": map[string]any{"EncryptionConfig": map[string]any{"AutoLockManagers": d.autolock}}}
		}
		b, _ := json.Marshal(map[string]any{"LocalNodeState": d.state, "ControlAvailable": d.state == "active" && d.manager, "Cluster": cl})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "node ls":
		if d.big {
			row := `{"ID":"n1","Hostname":"m1"}` + "\n"
			out := strings.Repeat(row, (1<<20)/len(row))
			out += strings.Repeat(" ", (1<<20)-len(out)-1) + "\n"
			if !d.f.Last.KeepEnds { // as cmdrun: the line break at the cut is trimmed
				out = strings.TrimRight(out, "\r\n")
			}
			return cmdrun.Result{Stdout: out}, nil
		}
		if has("--filter=role=manager") {
			return cmdrun.Result{Stdout: `{"ID":"n1","Hostname":"m1"}`}, nil
		}
		return cmdrun.Result{Stdout: "{\"ID\":\"n1\",\"Hostname\":\"m1\"}\n{\"ID\":\"n2\",\"Hostname\":\"w1\"}\n"}, nil
	case "service ls":
		if has("--quiet") {
			return cmdrun.Result{Stdout: "s1\ns2"}, nil
		}
		return cmdrun.Result{Stdout: `{"ID":"s1","Name":"web"}` + "\n" + `{"ID":"s2","Name":"db"}`}, nil
	case "service ps":
		var out []string
		for i, a := range args {
			if a == "--" {
				for _, s := range args[i+1:] {
					out = append(out, `{"ID":"t-`+s+`","Name":"`+s+`.1"}`)
				}
			}
		}
		return cmdrun.Result{Stdout: strings.Join(out, "\n")}, nil
	case "inspect --type":
		var out []string
		for _, id := range args[4:] {
			out = append(out, `{"ID":"`+id+`","Spec":{"Full":true}}`)
		}
		return cmdrun.Result{Stdout: "[" + strings.Join(out, ",") + "]"}, nil
	case "swarm unlock-key":
		return cmdrun.Result{Stdout: "SWMKEY-1-secretkey\n"}, nil
	}
	return fail("unknown command " + strings.Join(args, " "))
}

func try(t *testing.T, d *daemon, in map[string]string) (string, map[string]any, error) {
	t.Helper()
	for _, k := range []string{"NODES", "NODESFILTERS", "SERVICES", "SERVICESFILTERS", "TASKS", "TASKSFILTERS", "UNLOCKKEY", "VERBOSEOUTPUT",
		"DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"} {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	err := run(d.f.Exec)
	var result map[string]any
	if m := regexp.MustCompile(`variable=resultFile;isOutput=true\](\S+)`).FindStringSubmatch(out.String()); m != nil {
		b, _ := os.ReadFile(m[1])
		json.Unmarshal(b, &result)
	}
	return out.String(), result, err
}

func names(v any) string {
	var s []string
	list, _ := v.([]any)
	for _, o := range list {
		m := o.(map[string]any)
		id, _ := m["ID"].(string)
		if _, full := m["Spec"]; full {
			id += "+"
		}
		s = append(s, id)
	}
	return strings.Join(s, ",")
}

func TestRun(t *testing.T) {
	tests := []struct {
		name                   string
		in                     map[string]string
		nodes, services, tasks string
	}{
		{"facts only", nil, "", "", ""},
		{"all lists", map[string]string{"NODES": "true", "SERVICES": "true", "TASKS": "true"}, "n1,n2", "s1,s2", "t-s1,t-s2"},
		{"filters", map[string]string{"NODES": "true", "NODESFILTERS": "role=manager", "TASKS": "true", "TASKSFILTERS": "service=web\ndesired-state=running"}, "n1", "", "t-web"},
		{"verbose", map[string]string{"NODES": "true", "TASKS": "true", "VERBOSEOUTPUT": "true"}, "n1+,n2+", "", "t-s1+,t-s2+"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon("active", true)
			log, res, err := try(t, d, tc.in)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"canTalkToDocker;isOutput=true]true", "dockerSwarmActive;isOutput=true]true", "dockerSwarmManager;isOutput=true]true"} {
				if !strings.Contains(log, want) {
					t.Errorf("log lacks %s:\n%s", want, log)
				}
			}
			if names(res["nodes"]) != tc.nodes || names(res["services"]) != tc.services || names(res["tasks"]) != tc.tasks {
				t.Errorf("nodes %q services %q tasks %q", names(res["nodes"]), names(res["services"]), names(res["tasks"]))
			}
			if res["swarmFacts"].(map[string]any)["ID"] != "cl1" {
				t.Errorf("facts %v", res["swarmFacts"])
			}
			if tc.name == "filters" && !strings.Contains(strings.Join(d.f.Calls, "|"), "service ps --no-trunc --format {{json .}} --filter=desired-state=running -- web") {
				t.Errorf("calls %q", d.f.Calls)
			}
			if len(d.f.Changes) > 0 {
				t.Errorf("changes %q", d.f.Changes)
			}
		})
	}
}

func TestUnlockKey(t *testing.T) {
	d := newDaemon("active", true)
	d.autolock = true
	log, res, err := try(t, d, map[string]string{"UNLOCKKEY": "true", "NODES": "true"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log, "##mz[task.setsecret]SWMKEY-1-secretkey\n##mz[task.setvariable variable=swarmUnlockKey;isOutput=true;isSecret=true]SWMKEY-1-secretkey\n") {
		t.Errorf("no secret output:\n%s", log)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "SWMKEY") || strings.Contains(strings.SplitN(log, "variable=json", 2)[1], "SWMKEY") {
		t.Errorf("the key reached the result")
	}
	d.autolock, d.f.Calls = false, nil
	if log, _, _ = try(t, d, map[string]string{"UNLOCKKEY": "true"}); !strings.Contains(log, "swarmUnlockKey;isOutput=true;isSecret=true]\n") || strings.Contains(strings.Join(d.f.Calls, "|"), "unlock-key") {
		t.Errorf("not locked:\n%s", log)
	}
}

// A list cut at the 1 MiB cap right after a line break must fail, never come back silently short.
func TestListAtTheCap(t *testing.T) {
	d := newDaemon("active", true)
	d.big = true
	if _, _, err := try(t, d, map[string]string{"NODES": "true"}); err == nil || !strings.Contains(err.Error(), "over 1 MiB") {
		t.Errorf("want the over 1 MiB error, got %v", err)
	}
}

func TestNotManager(t *testing.T) {
	for _, st := range []struct {
		state         string
		manager       bool
		active, isMgr string
	}{{"inactive", false, "false", "false"}, {"active", false, "true", "false"}} {
		d := newDaemon(st.state, st.manager)
		log, res, err := try(t, d, map[string]string{"NODES": "true", "UNLOCKKEY": "true"})
		if err != nil || !strings.Contains(log, "dockerSwarmActive;isOutput=true]"+st.active) || !strings.Contains(log, "dockerSwarmManager;isOutput=true]"+st.isMgr) ||
			!strings.Contains(log, "not a manager") || len(res) != 0 || len(d.f.Calls) != 1 {
			t.Errorf("%s: %v %v %q\n%s", st.state, err, res, d.f.Calls, log)
		}
	}
	d := newDaemon("active", true)
	d.down = true
	log, _, err := try(t, d, nil)
	if err == nil || !strings.Contains(log, "canTalkToDocker;isOutput=true]false") {
		t.Errorf("down: %v\n%s", err, log)
	}
}

var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "-x", "--x"}

func TestInvalid(t *testing.T) {
	cases := map[string]map[string]string{
		"nodes yes":           {"NODES": "yes"},
		"tasks 1":             {"TASKS": "1"},
		"verbose maybe":       {"VERBOSEOUTPUT": "maybe"},
		"unlock Y":            {"UNLOCKKEY": "Y"},
		"filter without =":    {"NODESFILTERS": "role"},
		"filter empty value":  {"NODESFILTERS": "role="},
		"filter upper key":    {"SERVICESFILTERS": "Name=web"},
		"filter dash value":   {"TASKSFILTERS": "service=-x"},
		"filter control char": {"TASKSFILTERS": "name=a\x01b"},
		"filter CR":           {"TASKSFILTERS": "name=a\rb"},
		"host ssh":            {"DOCKERHOST": "ssh://db"},
		"timeout -1":          {"TIMEOUT": "-1"},
	}
	for _, s := range injections {
		cases["filter key "+s] = map[string]string{"NODESFILTERS": s + "=x"}
	}
	for name, in := range cases {
		t.Run(name, func(t *testing.T) {
			d := newDaemon("active", true)
			if _, _, err := try(t, d, in); err == nil || len(d.f.Calls) > 0 {
				t.Errorf("error %v, calls %q", err, d.f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic, never a change, and a bad filter never reaches the CLI.
func FuzzInputs(f *testing.F) {
	f.Add("true", "role=manager", "true", "service=web\ndesired-state=running", "false")
	f.Add("yes", "role", "1", "service=-x", "maybe")
	f.Add("true", "x;echo INJECTED=1", "true", "name=a\rb", "true")
	f.Fuzz(func(t *testing.T, nodes, nodesFilters, tasks, tasksFilters, verbose string) {
		in := map[string]string{"NODES": nodes, "NODESFILTERS": nodesFilters, "TASKS": tasks, "TASKSFILTERS": tasksFilters, "VERBOSEOUTPUT": verbose}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		d := newDaemon("active", true)
		_, _, err := try(t, d, in)
		if len(d.f.Changes) > 0 {
			t.Fatalf("changes %q", d.f.Changes)
		}
		for _, name := range []string{"nodesFilters", "tasksFilters"} {
			if _, ferr := filters(name); ferr != nil && (err == nil || len(d.f.Calls) > 0) {
				t.Fatalf("bad %s: %v, calls %q", name, err, d.f.Calls)
			}
		}
	})
}

// An old CLI prints an empty swarm state with rc 0 when the daemon is down.
func TestEmptyInfo(t *testing.T) {
	d := newDaemon("active", true)
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{Stdout: `{"LocalNodeState":""}`, Stderr: "error during connect: refused"}, nil
	}
	log, _, err := try(t, d, map[string]string{"NODES": "true"})
	if err == nil || !strings.Contains(err.Error(), "refused") || !strings.Contains(log, "canTalkToDocker;isOutput=true]false") {
		t.Errorf("%v\n%s", err, log)
	}
}

// With verboseOutput, env values and credential-like driver options of services and tasks never reach the
// json output or the result file.
func TestVerboseHidesSecrets(t *testing.T) {
	d := newDaemon("active", true)
	inner := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if strings.Join(args[:3], " ") == "inspect --type service" {
			return cmdrun.Result{Stdout: `[{"ID":"s1","Spec":{"TaskTemplate":{"ContainerSpec":{"Env":["DB_PASSWORD=S3cretPw","MODE"],` +
				`"Mounts":[{"VolumeOptions":{"DriverConfig":{"Options":{"o":"password=S3cretPw","type":"cifs"}}}}]},"LogDriver":{"Options":{"splunk-token":"S3cretPw"}}}},` +
				`"PreviousSpec":{"TaskTemplate":{"ContainerSpec":{"Env":["DB_PASSWORD=S3cretPw"]}}}}]`}, nil
		}
		if strings.Join(args[:3], " ") == "inspect --type task" {
			return cmdrun.Result{Stdout: `[{"ID":"t1","Spec":{"ContainerSpec":{"Env":["DB_PASSWORD=S3cretPw"]},"LogDriver":{"Options":{"splunk-token":"S3cretPw","mode":"blocking"}}}}]`}, nil
		}
		return inner(args)
	}
	log, result, err := try(t, d, map[string]string{"SERVICES": "true", "TASKS": "true", "VERBOSEOUTPUT": "true"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(result)
	if strings.Contains(log, "S3cretPw") || strings.Contains(string(b), "S3cretPw") {
		t.Errorf("a secret leaked:\n%s\n%s", log, b)
	}
	for _, want := range []string{`"DB_PASSWORD=(hidden)"`, `"MODE=(hidden)"`, `"o":"(hidden)"`, `"type":"(hidden)"`, `"mode":"(hidden)"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s missing in %s", want, b)
		}
	}
}

// Command words after the program, credential-like labels, every driver option value and URL users and
// queries are hidden too, in the verbose lists and in swarmFacts.
func TestVerboseHidesCommandsLabelsURLs(t *testing.T) {
	d := newDaemon("active", true)
	inner := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		switch strings.Join(args[:3], " ") {
		case "info --format {{json .Swarm}}":
			return cmdrun.Result{Stdout: `{"LocalNodeState":"active","ControlAvailable":true,"Cluster":{"ID":"cl1","Spec":{"Labels":{"x.token":"CLTOK"},` +
				`"TaskDefaults":{"LogDriver":{"Name":"loki","Options":{"loki-url":"https://u:LOKIKEY@logs/push"}}},` +
				`"CAConfig":{"ExternalCAs":[{"URL":"https://u:CAPW@ca/sign?k=QSIG","Options":{"x":"CAOPT"}}]}}}}`}, nil
		case "inspect --type service":
			return cmdrun.Result{Stdout: `[{"ID":"s1","Spec":{"Labels":{"team":"web","basicauth":"HASH1","hook2":"https://h/x?sig=QSIG2"},"TaskTemplate":{"ContainerSpec":{"Image":"redis:7",` +
				`"Command":["redis-server","--requirepass","CMDPW"],"Args":["--db-password=ARGPW"],"Healthcheck":{"Test":["CMD-SHELL","curl -u a:HCPW h"]}},` +
				`"Networks":[{"Target":"n1","DriverOpts":{"k":"NETOPT"}}]}}}]`}, nil
		}
		return inner(args)
	}
	log, result, err := try(t, d, map[string]string{"SERVICES": "true", "VERBOSEOUTPUT": "true"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(result)
	for _, s := range []string{"CLTOK", "LOKIKEY", "CAPW", "QSIG", "CAOPT", "HASH1", "CMDPW", "ARGPW", "HCPW", "NETOPT", "QSIG2"} {
		if strings.Contains(log, s) || strings.Contains(string(b), s) {
			t.Errorf("%s leaked: %s", s, b)
		}
	}
	for _, want := range []string{`"team":"web"`, `"redis-server"`, `"CMD-SHELL"`, `"URL":"https://ca/sign"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("%s missing in %s", want, b)
		}
	}
}
