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
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

const (
	infoJSON = `{"ID":"abc","Containers":2,"ServerVersion":"27.5.1","OperatingSystem":"Docker in Docker","ClientInfo":{"Version":"27.5.1"}}`
	psJSON   = `{"Command":"\"nginx -g 'daemon off;'\"","CreatedAt":"2026-12-26 10:00:00 +0000 UTC","ID":"aa11","Image":"nginx","Labels":"app=web","Names":"web","Ports":"80/tcp","State":"running","Status":"Up 2 minutes"}`
	imgJSON  = `{"ID":"sha256:1","Repository":"nginx","Tag":"latest","CreatedAt":"2026-12-01","Size":"190MB","Containers":"N/A"}`
	netJSON  = `{"ID":"n1","Name":"bridge","Driver":"bridge","Scope":"local","IPv6":"false"}`
	volJSON  = `{"Name":"data","Driver":"local","Scope":"local","Mountpoint":""}`
	dfJSON   = `{"Type":"Images","TotalCount":"1","Active":"1","Size":"190MB","Reclaimable":"0B (0%)"}`
	dfVJSON  = `{"Images":[{"ID":"sha256:1"}],"Containers":[],"Volumes":[],"BuildCache":[]}`
)

// fake is a daemon; rows overrides the container ls output.
func fake(info, ps string) *docker.Fake {
	f := &docker.Fake{}
	f.Reply = func(args []string) (cmdrun.Result, error) {
		for len(args) > 0 && strings.HasPrefix(args[0], "--") {
			args = args[1:]
		}
		out := map[string]string{"info --format": info, "container ls": ps, "image ls": imgJSON, "network ls": netJSON, "volume ls": volJSON, "system df": dfJSON}[strings.Join(args[:2], " ")]
		if slicesContains(args, "--verbose") {
			out = dfVJSON
		}
		if out == "" {
			return cmdrun.Result{RC: 1, Stderr: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock"}, errors.New("exit 1")
		}
		if !f.Last.KeepEnds { // as cmdrun does
			out = strings.TrimRight(out, "\r\n")
		}
		return cmdrun.Result{Stdout: out}, nil
	}
	return f
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

var inputs = []string{"CONTAINERS", "CONTAINERSALL", "CONTAINERSFILTERS", "IMAGES", "IMAGESFILTERS", "NETWORKS", "NETWORKSFILTERS",
	"VOLUMES", "VOLUMESFILTERS", "DISKUSAGE", "VERBOSEOUTPUT", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY",
	"APIVERSION", "TIMEOUT", "DEBUG", "CHECKONLY"}

// try runs the task and returns the result file decoded (nil when none), the log and the error.
func try(t *testing.T, f *docker.Fake, in map[string]string) (map[string]any, string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	err := run(f.Exec)
	for _, l := range strings.Split(out.String(), "\n") {
		if p, ok := strings.CutPrefix(l, "##mz[task.setvariable variable=resultFile;isOutput=true]"); ok {
			b, e := os.ReadFile(p)
			var m map[string]any
			if e == nil {
				e = json.Unmarshal(b, &m)
			}
			if e != nil {
				t.Fatal(e)
			}
			return m, out.String(), err
		}
	}
	return nil, out.String(), err
}

func TestRun(t *testing.T) {
	f := fake(infoJSON, psJSON)
	m, log, err := try(t, f, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m["canTalkToDocker"] != true || m["hostInfo"].(map[string]any)["ServerVersion"] != "27.5.1" || len(m) != 2 || len(f.Calls) != 1 {
		t.Errorf("info only: %v %q", m, f.Calls)
	}
	if !strings.Contains(log, "variable=canTalkToDocker;isOutput=true]true") || !strings.Contains(log, "variable=json;isOutput=true]") {
		t.Errorf("outputs:\n%s", log)
	}

	f = fake(infoJSON, psJSON)
	m, _, err = try(t, f, map[string]string{"CONTAINERS": "true", "CONTAINERSALL": "true", "CONTAINERSFILTERS": "status=running\nlabel=app=web\nlabel=tier=front", "IMAGES": "true",
		"NETWORKS": "true", "VOLUMES": "true", "VOLUMESFILTERS": "dangling=true", "DISKUSAGE": "true", "CHECKONLY": "true"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"info --format {{json .}}", "container ls --format {{json .}} --no-trunc --all --filter=status=running --filter=label=app=web --filter=label=tier=front",
		"image ls --format {{json .}} --no-trunc", "network ls --format {{json .}} --no-trunc", "volume ls --format {{json .}} --filter=dangling=true", "system df --format {{json .}}"}
	if got := strings.Join(f.Calls, "|"); got != strings.Join(want, "|") || len(f.Changes) != 0 {
		t.Errorf("calls\n%s\nwant\n%s", got, strings.Join(want, "|"))
	}
	c := m["containers"].([]any)[0].(map[string]any)
	if len(c) != 7 || c["Names"] != "web" || c["Labels"] != nil {
		t.Errorf("short container: %v", c)
	}
	if d := m["diskUsage"].([]any)[0].(map[string]any); d["Type"] != "Images" || len(m["volumes"].([]any)) != 1 {
		t.Errorf("disk use / volumes: %v", m)
	}

	m, _, err = try(t, fake(infoJSON, psJSON), map[string]string{"CONTAINERS": "true", "DISKUSAGE": "true", "VERBOSEOUTPUT": "true"})
	if err != nil {
		t.Fatal(err)
	}
	if c := m["containers"].([]any)[0].(map[string]any); c["Labels"] != "app=web" || c["State"] != "running" {
		t.Errorf("verbose container: %v", c)
	}
	if d := m["diskUsage"].(map[string]any); d["Images"] == nil {
		t.Errorf("verbose disk use: %v", d)
	}
}

// The result hides what can hold a credential: command arguments and credential-like labels of the rows,
// daemon labels, and the user part and query of proxy and mirror URLs.
func TestCredentialsHidden(t *testing.T) {
	info := `{"ID":"abc","HttpProxy":"http://u:Zq9a@proxy.example.com:3128","HttpsProxy":"http://proxy.example.com:3128?token=Zq9b","NoProxy":"localhost,10.0.0.0/8",` +
		`"Labels":["env=prod","vault.token=Zq9c"],"RegistryConfig":{"Mirrors":["https://u:Zq9d@mirror.example.com/","http://u:1#Zq9k@m3.example.com","http://u:12/Zq9l@m4.example.com"],` +
		`"IndexConfigs":{"docker.io":{"Mirrors":["https://u:Zq9e@m2.example.com/"]}}}}`
	ps := `{"Command":"\"redis-server --requirepass Zq9f\"","ID":"aa11","Labels":"app=web,db.password=Zq9g,Zq9m,src=https://u:Zq9h,Zq9n@git.example.com","Names":"web"}`
	f := fake(info, ps)
	dfv := `{"Images":[],"Containers":[{"Command":"\"app --token=Zq9i\"","Labels":"app=web"}],"Volumes":[{"Name":"v","Labels":"cred=Zq9j"}],"BuildCache":[]}`
	reply := f.Reply
	f.Reply = func(args []string) (cmdrun.Result, error) {
		if slicesContains(args, "--verbose") {
			return cmdrun.Result{Stdout: dfv}, nil
		}
		return reply(args)
	}
	m, log, err := try(t, f, map[string]string{"CONTAINERS": "true", "DISKUSAGE": "true", "VERBOSEOUTPUT": "true"})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(m)
	if strings.Contains(string(b)+log, "Zq9") {
		t.Errorf("a credential is left: %s\n%s", b, log)
	}
	for _, want := range []string{`"HttpProxy":"http://proxy.example.com:3128"`, `"HttpsProxy":"http://proxy.example.com:3128"`, `"NoProxy":"localhost,10.0.0.0/8"`,
		`"env=prod"`, `"https://mirror.example.com/"`, `"Command":"redis-server (hidden)"`, `"Labels":"app=web,db.password=(hidden),src=(hidden)"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("missing %s in %s", want, b)
		}
	}
}

func TestCaps(t *testing.T) {
	var many strings.Builder
	for i := range maxRows + 5 {
		fmt.Fprintf(&many, `{"ID":"c%d","Names":"n%d"}`+"\n", i, i)
	}
	m, log, err := try(t, fake(infoJSON, many.String()), map[string]string{"CONTAINERS": "true"})
	if err != nil || len(m["containers"].([]any)) != maxRows || fmt.Sprint(m["truncated"]) != "[containers]" || !strings.Contains(log, "type=warning]The containers list was cut") {
		t.Errorf("cap: %v %v\n%.300s", err, m["truncated"], log)
	}
	// Cut at 1 MiB right after a line break, with fewer than maxRows rows: still reported as cut.
	rows512 := strings.Repeat(`{"ID":"`+strings.Repeat("a", 2048-10)+`"}`+"\n", keep/2048)
	m, log, err = try(t, fake(infoJSON, rows512), map[string]string{"CONTAINERS": "true"})
	if err != nil || len(m["containers"].([]any)) != keep/2048 || fmt.Sprint(m["truncated"]) != "[containers]" || !strings.Contains(log, "type=warning]The containers list was cut") {
		t.Errorf("1 MiB at a line break: %v %v\n%.300s", err, m["truncated"], log)
	}
	// Output cut at 1 MiB: the partial last line is dropped, not an error.
	big := strings.Repeat(`{"ID":"`+strings.Repeat("a", 1000)+`"}`+"\n", 1100)[:keep]
	rows, cut, err := parseRows(big, []string{"ID"}, false)
	if err != nil || !cut || len(rows) != maxRows {
		t.Errorf("1 MiB: %v %v %d", err, cut, len(rows))
	}
	rows, cut, err = parseRows(strings.Repeat(`{"ID":"x"}`+"\n", 3), []string{"ID"}, false)
	if err != nil || cut || len(rows) != 3 {
		t.Errorf("small: %v %v %d", err, cut, len(rows))
	}
}

func TestErrors(t *testing.T) {
	for name, f := range map[string]*docker.Fake{
		"daemon down":   fake("", psJSON),
		"server errors": fake(`{"ServerErrors":["Cannot connect to the Docker daemon at unix:///var/run/docker.sock"]}`, psJSON),
		"bad json":      fake("not json", psJSON),
		"bad row":       fake(infoJSON, "{"),
	} {
		_, log, err := try(t, f, map[string]string{"CONTAINERS": "true"})
		want := "variable=canTalkToDocker;isOutput=true]false"
		if name == "bad row" { // docker info worked: the daemon answers, only the list failed
			want = "variable=canTalkToDocker;isOutput=true]true"
		}
		if err == nil || strings.Count(log, "variable=canTalkToDocker;") != 1 || !strings.Contains(log, want) {
			t.Errorf("%s: %v\n%s", name, err, log)
		}
	}
	f := &docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}}
	if _, _, err := try(t, f, nil); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	f = fake(infoJSON, psJSON)
	if _, _, err := try(t, f, map[string]string{"DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true"}); err != nil || !strings.HasPrefix(f.Calls[0], "--host=tcp://10.0.0.5:2376 --tls --tlscacert= info") {
		t.Errorf("daemon inputs: %v %q", err, f.Calls)
	}
}
