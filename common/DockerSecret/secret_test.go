// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

func init() { iterations = 1 } // the real count makes every test run slow

// stored is one object in the fake swarm, with the data it was given.
type stored struct {
	o    object
	data string
}

// swarm is a fake swarm manager holding objects; its Fake records the calls.
type swarm struct {
	objs       []*stored
	notManager bool
	inUse      map[string]bool // by name
	late       bool            // the service that uses them is not seen by service ls (made after the read)
	failCreate bool
	stdins     []string // the stdin of every create
	seq        int
	f          docker.Fake
}

func newSwarm() *swarm {
	s := &swarm{inUse: map[string]bool{}}
	s.f.Reply = s.reply
	return s
}

// add stores an object as if made by the task (with its hash label) or elsewhere (hashed false).
func (s *swarm) add(name, data string, labels map[string]string, hashed bool) *stored {
	s.seq++
	o := &stored{data: data}
	o.o.ID = fmt.Sprintf("x%03dabcdef", s.seq)
	o.o.Spec.Name = name
	o.o.Spec.Labels = map[string]string{}
	for k, v := range labels {
		o.o.Spec.Labels[k] = v
	}
	if hashed {
		o.o.Spec.Labels[hashKey], _ = hash([]byte(data))
	}
	s.objs = append(s.objs, o)
	return o
}

func (s *swarm) byName(n string) *stored {
	for _, o := range s.objs {
		if o.o.Spec.Name == n {
			return o
		}
	}
	return nil
}

func (s *swarm) names() []string {
	var n []string
	for _, o := range s.objs {
		n = append(n, o.o.Spec.Name)
	}
	slices.Sort(n)
	return n
}

func (s *swarm) reply(args []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	if s.notManager {
		return fail("Error response from daemon: This node is not a swarm manager. Use \"docker swarm init\" or \"docker swarm join\" to connect this node to swarm and try again.")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	last := args[len(args)-1]
	switch strings.Join(args[:2], " ") {
	case "service ls":
		if len(s.inUse) == 0 || s.late {
			return cmdrun.Result{}, nil
		}
		return cmdrun.Result{Stdout: "svc1\n"}, nil
	case "service inspect":
		if args[2] != "--format="+usedFormat || last != "svc1" {
			return fail("unexpected service inspect " + strings.Join(args, " "))
		}
		var ids []string
		for _, o := range s.objs {
			if s.inUse[o.o.Spec.Name] {
				ids = append(ids, o.o.ID)
			}
		}
		return cmdrun.Result{Stdout: strings.Join(ids, " ") + " \n"}, nil
	case kind + " inspect":
		if args[2] != "--format="+inspectFormat {
			return fail("unexpected format " + args[2])
		}
		o := s.byName(last)
		for _, x := range s.objs {
			if o == nil && strings.HasPrefix(x.o.ID, last) {
				o = x
			}
		}
		if o == nil {
			return fail("Error response from daemon: " + kind + " " + last + " not found")
		}
		b, _ := json.Marshal(o.o)
		return cmdrun.Result{Stdout: string(b)}, nil
	case kind + " ls":
		var lines []string
		for _, o := range s.objs {
			if _, ok := o.o.Spec.Labels[verKey]; ok {
				lines = append(lines, o.o.ID+" "+o.o.Spec.Name)
			}
		}
		return cmdrun.Result{Stdout: strings.Join(lines, "\n")}, nil
	case kind + " create":
		name := args[len(args)-2]
		if last != "-" || args[len(args)-3] != "--" {
			return fail("bad create " + strings.Join(args, " "))
		}
		if s.byName(name) != nil {
			return fail("Error response from daemon: rpc error: code = AlreadyExists desc = " + kind + " " + name + " already exists")
		}
		s.stdins = append(s.stdins, s.f.Last.Stdin)
		if s.failCreate {
			return fail("Error response from daemon: rpc error: code = InvalidArgument desc = " + kind + " data must be larger than 0")
		}
		o := s.add(name, s.f.Last.Stdin, nil, false)
		for _, a := range args[2 : len(args)-3] {
			if v, ok := strings.CutPrefix(a, "--label="); ok {
				k, val, _ := strings.Cut(v, "=")
				o.o.Spec.Labels[k] = val
			} else if v, ok := strings.CutPrefix(a, "--template-driver="); ok {
				o.o.Spec.Templating = &struct{ Name string }{v}
			}
		}
		return cmdrun.Result{Stdout: o.o.ID}, nil
	case kind + " rm":
		for i, o := range s.objs {
			if o.o.ID == last || o.o.Spec.Name == last {
				if s.inUse[o.o.Spec.Name] {
					return fail("Error response from daemon: rpc error: code = InvalidArgument desc = " + kind + " '" + o.o.Spec.Name + "' is in use by the following service: web")
				}
				s.objs = slices.Delete(s.objs, i, i+1)
				return cmdrun.Result{Stdout: last}, nil
			}
		}
		return fail("Error response from daemon: " + kind + " " + last + " not found")
	}
	return fail("unknown command")
}

var inputNames = []string{"NAME", "STATE", "DATA", "DATAISB64", "DATASRC", "LABELS", "FORCE", "ROLLINGVERSIONS", "VERSIONSTOKEEP",
	"TEMPLATEDRIVER", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// try runs the task once with the inputs on s and returns the log.
func try(t *testing.T, s *swarm, in map[string]string, checkOnly bool) (*task.Run, string, error) {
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
	err := run(r, s.f.Exec)
	return r, out.String(), err
}

func TestRun(t *testing.T) {
	type setup func(s *swarm)
	existing := func(s *swarm) { s.add("db", "pw1", map[string]string{"app": "web", "team": "a"}, true) }
	tests := []struct {
		name      string
		setup     setup
		in        map[string]string
		checkOnly bool
		changes   string // with x<n> IDs
		changed   bool
		left      string // names after, joined by spaces
		again     bool   // a second run must change nothing
	}{
		{"create", nil, map[string]string{"NAME": "db", "DATA": "pw1"}, false, "create", true, "db", true},
		{"create, labels and template", nil, map[string]string{"NAME": "db", "DATA": "pw1", "LABELS": "app=web\nteam=a", "TEMPLATEDRIVER": "golang"}, false, "create", true, "db", true},
		{"same: kept", existing, map[string]string{"NAME": "db", "DATA": "pw1", "LABELS": "app=web"}, false, "", false, "db", true},
		{"data differs", existing, map[string]string{"NAME": "db", "DATA": "pw2"}, false, "rm -- x001abcdef|create", true, "db", true},
		{"label differs", existing, map[string]string{"NAME": "db", "DATA": "pw1", "LABELS": "app=db"}, false, "rm -- x001abcdef|create", true, "db", true},
		{"template differs", existing, map[string]string{"NAME": "db", "DATA": "pw1", "TEMPLATEDRIVER": "Golang"}, false, "rm -- x001abcdef|create", true, "db", true},
		{"force", existing, map[string]string{"NAME": "db", "DATA": "pw1", "FORCE": "true"}, false, "rm -- x001abcdef|create", true, "db", false},
		{"no hash label: kept", func(s *swarm) { s.add("db", "pw1", nil, false) }, map[string]string{"NAME": "db", "DATA": "pw2"}, false, "", false, "db", true},
		{"no hash label, force", func(s *swarm) { s.add("db", "pw1", nil, false) }, map[string]string{"NAME": "db", "DATA": "pw2", "FORCE": "true"}, false, "rm -- x001abcdef|create", true, "db", false},
		{"edited hash label", func(s *swarm) { s.add("db", "pw1", map[string]string{hashKey: "pbkdf2-sha512:99999999999:x:y"}, false) }, map[string]string{"NAME": "db", "DATA": "pw1"}, false, "rm -- x001abcdef|create", true, "db", true},
		{"create, checkOnly", nil, map[string]string{"NAME": "db", "DATA": "pw1"}, true, "", true, "", false},
		{"differs, checkOnly", existing, map[string]string{"NAME": "db", "DATA": "pw2"}, true, "", true, "db", false},
		{"remove", existing, map[string]string{"NAME": "db", "STATE": "absent"}, false, "rm -- x001abcdef", true, "", true},
		{"remove, checkOnly", existing, map[string]string{"NAME": "db", "STATE": "Absent"}, true, "", true, "db", false},
		{"absent already", nil, map[string]string{"NAME": "db", "STATE": "absent"}, false, "", false, "", true},
		{"an ID prefix is not the name", func(s *swarm) { s.add("other", "pw", nil, true) }, map[string]string{"NAME": "x001", "DATA": "pw"}, false, "create", true, "other x001", true},
		{"absent: an ID prefix is not the name", func(s *swarm) { s.add("other", "pw", nil, true) }, map[string]string{"NAME": "x001", "STATE": "absent"}, false, "", false, "other", true},
		// rolling versions
		{"rolling: first", nil, map[string]string{"NAME": "db", "DATA": "pw1", "ROLLINGVERSIONS": "true"}, false, "create", true, "db_v1", true},
		{"rolling: same", rolling(2, "pw2"), map[string]string{"NAME": "db", "DATA": "pw2", "ROLLINGVERSIONS": "true"}, false, "", false, "db_v1 db_v2", true},
		{"rolling: new version", rolling(2, "pw2"), map[string]string{"NAME": "db", "DATA": "pw3", "ROLLINGVERSIONS": "true"}, false, "create", true, "db_v1 db_v2 db_v3", true},
		{"rolling: keep 2", rolling(3, "pw3"), map[string]string{"NAME": "db", "DATA": "pw4", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "2"}, false,
			"create|rm -- x001abcdef|rm -- x002abcdef", true, "db_v3 db_v4", true},
		{"rolling: keep 0 means 1", rolling(2, "pw2"), map[string]string{"NAME": "db", "DATA": "pw3", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "0"}, false,
			"create|rm -- x001abcdef|rm -- x002abcdef", true, "db_v3", true},
		{"rolling: keep lowered, no new data", rolling(3, "pw3"), map[string]string{"NAME": "db", "DATA": "pw3", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "1"}, false,
			"rm -- x001abcdef|rm -- x002abcdef", true, "db_v3", true},
		{"rolling: keep all", rolling(6, "pw6"), map[string]string{"NAME": "db", "DATA": "pw7", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "-1"}, false,
			"create", true, "db_v1 db_v2 db_v3 db_v4 db_v5 db_v6 db_v7", true},
		{"rolling: v10 is after v9", func(s *swarm) {
			s.add("db_v9", "old", map[string]string{verKey: "9"}, true)
			s.add("db_v10", "new", map[string]string{verKey: "10"}, true)
		}, map[string]string{"NAME": "db", "DATA": "new", "ROLLINGVERSIONS": "true"}, false, "", false, "db_v10 db_v9", true},
		{"rolling: other names untouched", func(s *swarm) {
			s.add("db_vault", "x", map[string]string{verKey: "1"}, true)
			s.add("xdb_v1", "x", map[string]string{verKey: "1"}, true)
			s.add("db_v1x", "x", map[string]string{verKey: "1"}, true)
			s.add("db_v2", "x", nil, true) // no version label: not ours
		}, map[string]string{"NAME": "db", "DATA": "pw", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "1"}, false, "create", true, "db_v1 db_v1x db_v2 db_vault xdb_v1", false},
		{"rolling: absent removes all", rolling(3, "pw3"), map[string]string{"NAME": "db", "STATE": "absent", "ROLLINGVERSIONS": "true"}, false,
			"rm -- x001abcdef|rm -- x002abcdef|rm -- x003abcdef", true, "", true},
		{"rolling: checkOnly", rolling(3, "pw3"), map[string]string{"NAME": "db", "DATA": "pw4", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "1"}, true, "", true, "db_v1 db_v2 db_v3", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newSwarm()
			if tc.setup != nil {
				tc.setup(s)
			}
			r, log, err := try(t, s, tc.in, tc.checkOnly)
			if err != nil {
				t.Fatal(err)
			}
			if got := short(s.f.Changes); got != tc.changes || r.Changed != tc.changed {
				t.Errorf("changes %q changed %v, want %q %v\n%s", got, r.Changed, tc.changes, tc.changed, log)
			}
			if got := strings.Join(s.names(), " "); got != tc.left {
				t.Errorf("left %q, want %q", got, tc.left)
			}
			if tc.checkOnly && !strings.Contains(log, "Would ") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			if strings.HasPrefix(tc.name, "no hash label: kept") && !strings.Contains(log, "has no "+hashKey+" label") {
				t.Errorf("no warning:\n%s", log)
			}
			if tc.again {
				s.f.Changes = nil
				r, log, err := try(t, s, tc.in, false)
				if err != nil || r.Changed || len(s.f.Changes) != 0 {
					t.Errorf("second run: %v changed %v changes %q\n%s", err, r.Changed, s.f.Changes, log)
				}
			}
		})
	}
}

// rolling makes versions db_v1 .. db_v<n>, the last holding data.
func rolling(n int, data string) func(s *swarm) {
	return func(s *swarm) {
		for i := 1; i <= n; i++ {
			d := fmt.Sprintf("pw%d", i)
			if i == n {
				d = data
			}
			s.add(fmt.Sprintf("db_v%d", i), d, map[string]string{verKey: fmt.Sprint(i)}, true)
		}
	}
}

// short is the changes without the object kind, and create without its labels.
func short(changes []string) string {
	var s []string
	for _, c := range changes {
		c = strings.TrimPrefix(c, kind+" ")
		if strings.HasPrefix(c, "create") {
			c = "create"
		}
		s = append(s, c)
	}
	return strings.Join(s, "|")
}

func TestCreateArgsAndOutputs(t *testing.T) {
	s := newSwarm()
	s.add("db", "pw1", map[string]string{"app": "web", "keep": "me"}, true)
	s.objs[0].o.Spec.Templating = &struct{ Name string }{"golang"}
	_, log, err := try(t, s, map[string]string{"NAME": "db", "DATA": "pw2", "LABELS": "app=web\nz=1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	c := s.f.Changes[1]
	if !strings.HasPrefix(c, kind+" create --label=app=web --label="+hashKey+"=pbkdf2-sha512:1:") ||
		!strings.HasSuffix(c, " --label=keep=me --label=z=1 --template-driver=golang -- db -") {
		t.Errorf("create %q", c)
	}
	o := s.byName("db")
	if !sameData(o.o.Spec.Labels[hashKey], []byte("pw2")) || sameData(o.o.Spec.Labels[hashKey], []byte("pw1")) {
		t.Errorf("hash label %q", o.o.Spec.Labels[hashKey])
	}
	if !strings.Contains(log, "variable="+kind+"Id;isOutput=true]"+o.o.ID+"\n") || !strings.Contains(log, "variable="+kind+"Name;isOutput=true]db\n") {
		t.Errorf("outputs:\n%s", log)
	}
	if !strings.Contains(log, "create the "+kind+" db (the data differs, label z)") {
		t.Errorf("reason missing:\n%s", log)
	}
	// rolling output names the new version
	s = newSwarm()
	_, log, _ = try(t, s, map[string]string{"NAME": "db", "DATA": "pw", "ROLLINGVERSIONS": "true"}, false)
	if !strings.Contains(log, kind+"Name;isOutput=true]db_v1\n") || !strings.Contains(s.f.Changes[0], "--label="+verKey+"=1 ") {
		t.Errorf("rolling:\n%s\n%q", log, s.f.Changes)
	}
}

func TestStdinIsExact(t *testing.T) {
	bin := "a\x00b\xff\n"
	for _, tc := range []struct{ in map[string]string }{
		{map[string]string{"DATA": "  line one\nline two\n"}},
		{map[string]string{"DATA": base64.StdEncoding.EncodeToString([]byte(bin)), "DATAISB64": "true"}},
	} {
		s := newSwarm()
		tc.in["NAME"] = "db"
		if _, _, err := try(t, s, tc.in, false); err != nil {
			t.Fatal(err)
		}
		want := tc.in["DATA"]
		if tc.in["DATAISB64"] != "" {
			want = bin
		}
		if len(s.stdins) != 1 || s.stdins[0] != want || !sameData(s.byName("db").o.Spec.Labels[hashKey], []byte(want)) {
			t.Errorf("stdin %q, want %q", s.stdins, want)
		}
	}
	f := filepath.Join(t.TempDir(), "s.bin")
	os.WriteFile(f, []byte(bin), 0o600)
	s := newSwarm()
	if _, _, err := try(t, s, map[string]string{"NAME": "db", "DATASRC": f}, false); err != nil || len(s.stdins) != 1 || s.stdins[0] != bin {
		t.Errorf("dataSrc: %v %q", err, s.stdins)
	}
}

// The data never reaches a command line, a log line other than the mask, an output or an error.
func TestSecretNeverShows(t *testing.T) {
	const pw = "Sup3r-S3cret-Value"
	b64 := base64.StdEncoding.EncodeToString([]byte(pw))
	for _, tc := range []struct {
		name  string
		setup func(s *swarm)
		in    map[string]string
	}{
		{"create", nil, map[string]string{"DATA": pw}},
		{"recreate", func(s *swarm) { s.add("db", "old", nil, true) }, map[string]string{"DATA": pw}},
		{"create fails", func(s *swarm) { s.failCreate = true }, map[string]string{"DATA": pw}},
		{"base64", nil, map[string]string{"DATA": b64, "DATAISB64": "true"}},
		{"bad base64", nil, map[string]string{"DATA": pw + "!", "DATAISB64": "true"}},
		{"bad name", nil, map[string]string{"DATA": pw, "NAME": "-x"}},
		{"too big", nil, map[string]string{"DATA": pw + strings.Repeat("x", maxData)}},
		{"over a log line", nil, map[string]string{"DATA": pw + strings.Repeat("x", 40<<10)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSwarm()
			if tc.setup != nil {
				tc.setup(s)
			}
			if tc.in["NAME"] == "" {
				tc.in["NAME"] = "db"
			}
			_, log, err := try(t, s, tc.in, false)
			// Data over the agent's 32 KiB line is not masked: the agent would refuse the line with an error.
			if masked := strings.Contains(log, "##mz[task.setsecret]"+tc.in["DATA"]+"\n"); masked != (len(tc.in["DATA"]) <= maxMask) {
				t.Errorf("data masked %t:\n%.300s", masked, log)
			}
			for _, l := range strings.Split(log, "\n") {
				if len(l) > 32<<10 {
					t.Errorf("a log line of %d bytes, over the agent's 32 KiB", len(l))
				}
			}
			if tc.in["DATAISB64"] != "" && err == nil && !strings.Contains(log, "##mz[task.setsecret]"+pw+"\n") {
				t.Errorf("decoded data not masked:\n%s", log)
			}
			var rest []string
			for _, l := range strings.Split(log, "\n") {
				if !strings.HasPrefix(l, "##mz[task.setsecret]") {
					rest = append(rest, l)
				}
			}
			all := strings.Join(rest, "\n") + strings.Join(s.f.Calls, "\n") + fmt.Sprint(err)
			for _, v := range []string{pw, b64} {
				if strings.Contains(all, v) || strings.Contains(all, v[:8]) {
					t.Errorf("the data shows:\n%s", all)
				}
			}
		})
	}
}

func TestErrors(t *testing.T) {
	s := newSwarm()
	s.notManager = true
	for _, in := range []map[string]string{{"NAME": "db", "DATA": "x"}, {"NAME": "db", "STATE": "absent"}, {"NAME": "db", "STATE": "absent", "ROLLINGVERSIONS": "true"}} {
		if _, _, err := try(t, s, in, false); err == nil || !strings.Contains(err.Error(), "not a swarm manager") {
			t.Errorf("not a manager %v: %v", in, err)
		}
	}
	s = newSwarm()
	s.add("db", "x", nil, true)
	s.inUse["db"] = true
	if _, _, err := try(t, s, map[string]string{"NAME": "db", "STATE": "absent"}, false); err == nil || !strings.Contains(err.Error(), "in use") {
		t.Errorf("in use: %v", err)
	}
	// rolling absent with a middle version in use removes every other version, then fails
	s = newSwarm()
	rolling(3, "pw3")(s)
	s.inUse["db_v2"] = true
	if _, _, err := try(t, s, map[string]string{"NAME": "db", "STATE": "absent", "ROLLINGVERSIONS": "true"}, false); err == nil || !strings.Contains(err.Error(), "in use") || strings.Join(s.names(), " ") != "db_v2" {
		t.Errorf("rolling absent, one in use: %v %q", err, s.names())
	}
	// an old version in use is kept, with a warning, and is no change
	s = newSwarm()
	rolling(3, "pw3")(s)
	s.inUse["db_v1"] = true
	r, log, err := try(t, s, map[string]string{"NAME": "db", "DATA": "pw3", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "1"}, false)
	if err != nil || !r.Changed || strings.Join(s.names(), " ") != "db_v1 db_v3" || !strings.Contains(log, "db_v1 is still in use") {
		t.Errorf("old in use: %v %v %q\n%s", err, r.Changed, s.names(), log)
	}
	if r, _, err := try(t, s, map[string]string{"NAME": "db", "DATA": "pw3", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "1"}, false); err != nil || r.Changed {
		t.Errorf("old in use, second run: %v %v", err, r.Changed)
	}
	// checkOnly cannot try the removal: it must still see the version in use and predict no change
	s.f.Changes = nil
	if r, log, err := try(t, s, map[string]string{"NAME": "db", "DATA": "pw3", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "1"}, true); err != nil || r.Changed ||
		strings.Contains(log, "Would remove") || !strings.Contains(log, "db_v1 is still in use") {
		t.Errorf("old in use, checkOnly: %v %v\n%s", err, r.Changed, log)
	}
	// a service made after the read: the rm says in use, and the version is still kept
	s.late = true
	if r, log, err := try(t, s, map[string]string{"NAME": "db", "DATA": "pw3", "ROLLINGVERSIONS": "true", "VERSIONSTOKEEP": "1"}, false); err != nil || r.Changed ||
		!strings.Contains(log, "Changing: remove the old version db_v1") || !strings.Contains(log, "db_v1 is still in use") {
		t.Errorf("old in use, late service: %v %v\n%s", err, r.Changed, log)
	}
	// a rolling name that grows past 64 characters fails before any change
	s = newSwarm()
	long := strings.Repeat("a", 62)
	if _, _, err := try(t, s, map[string]string{"NAME": long, "DATA": "x", "ROLLINGVERSIONS": "true"}, false); err == nil || !strings.Contains(err.Error(), "longer than 64") || len(s.f.Changes) != 0 {
		t.Errorf("long rolling name: %v %q", err, s.f.Changes)
	}
	s = newSwarm()
	s.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, s, map[string]string{"NAME": "db", "DATA": "x"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	s := newSwarm()
	if _, _, err := try(t, s, map[string]string{"NAME": "db", "DATA": "x", "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "60"}, false); err != nil {
		t.Fatal(err)
	}
	if got := s.f.Changes[0]; !strings.HasPrefix(got, "--host=tcp://10.0.0.5:2376 --tls --tlscacert= "+kind+" create ") || s.f.Last.Timeout.Seconds() != 60 {
		t.Errorf("changes %q timeout %v", got, s.f.Last.Timeout)
	}
}

// A replace first creates the new object under a spare name and removes that again: a create that is refused
// then leaves the old object as it was. The probe is no change, is never left behind and is not run in checkOnly.
func TestReplaceProbesTheCreate(t *testing.T) {
	long := strings.Repeat("d", 64)
	setup := func(refuse func(name string) bool) *swarm {
		s := newSwarm()
		s.add("db", "pw1", nil, true)
		s.add(long, "pw1", nil, true)
		reply := s.f.Reply
		s.f.Reply = func(args []string) (cmdrun.Result, error) {
			if slices.Contains(args, "create") {
				if n := args[len(args)-2]; len(n) > 64 || refuse(n) {
					return cmdrun.Result{RC: 1, Stderr: "Error response from daemon: refused " + n}, errors.New("the command exited with code 1")
				}
			}
			return reply(args)
		}
		return s
	}
	isProbe := func(n string) bool { return strings.Contains(n, "-mz-new-") }
	for name, id := range map[string]string{"db": "x001abcdef", long: "x002abcdef"} {
		s := setup(func(string) bool { return false })
		r, log, err := try(t, s, map[string]string{"NAME": name, "DATA": "pw2"}, false)
		if err != nil || !r.Changed || short(s.f.Changes) != "rm -- "+id+"|create" ||
			len(s.stdins) != 2 || s.stdins[0] != "pw2" || s.stdins[1] != "pw2" || slices.ContainsFunc(s.names(), isProbe) {
			t.Errorf("%s: %v changed %v changes %q stdins %q left %q\n%s", name, err, r.Changed, s.f.Changes, s.stdins, s.names(), log)
		}
	}
	// The probe is refused: nothing changes.
	s := setup(isProbe)
	r, _, err := try(t, s, map[string]string{"NAME": "db", "DATA": "pw2"}, false)
	if err == nil || !strings.Contains(err.Error(), "old one is kept") || r.Changed || len(s.f.Changes) != 0 ||
		s.byName("db") == nil || s.byName("db").o.ID != "x001abcdef" || slices.ContainsFunc(s.names(), isProbe) {
		t.Errorf("probe refused: %v changed %v changes %q left %q", err, r.Changed, s.f.Changes, s.names())
	}
	// The probe's create and its rm fail (a timeout may have made it): the error names it to remove.
	s = setup(isProbe)
	reply := s.f.Reply
	s.f.Reply = func(args []string) (cmdrun.Result, error) {
		if args[1] == "rm" && isProbe(args[len(args)-1]) {
			return cmdrun.Result{RC: 1, Stderr: "Error response from daemon: connection lost"}, errors.New("the command exited with code 1")
		}
		return reply(args)
	}
	if r, _, err = try(t, s, map[string]string{"NAME": "db", "DATA": "pw2"}, false); err == nil || !strings.Contains(err.Error(), "remove it by hand") ||
		!strings.Contains(err.Error(), "refused db-mz-new-") || r.Changed || s.byName("db") == nil {
		t.Errorf("probe create and rm fail: %v changed %v", err, r.Changed)
	}
	// The probe passes, the real create is refused all the same: the error says the old one is gone.
	s = setup(func(n string) bool { return n == "db" })
	if _, _, err = try(t, s, map[string]string{"NAME": "db", "DATA": "pw2"}, false); err == nil || !strings.Contains(err.Error(), "was removed already") {
		t.Errorf("create refused after the rm: %v", err)
	}
	// checkOnly creates nothing, not even the probe.
	s = setup(func(string) bool { return false })
	if r, _, err = try(t, s, map[string]string{"NAME": "db", "DATA": "pw2"}, true); err != nil || !r.Changed ||
		slices.ContainsFunc(s.f.Calls, func(c string) bool { return strings.Contains(c, " create ") }) {
		t.Errorf("checkOnly: %v %v %q", err, r.Changed, s.f.Calls)
	}
}
