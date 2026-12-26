// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

const (
	pod = `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"web","namespace":"default","managedFields":[{"manager":"k"}],
		"annotations":{"kubectl.kubernetes.io/last-applied-configuration":"{}","keep":"me"}},
		"spec":{"containers":[{"name":"a","env":[{"name":"X","value":"1"}]},{"name":"b"}]},
		"status":{"phase":"Running","conditions":[{"type":"Ready","status":"True","reason":"Up"}],"containerStatuses":[{"ready":true},{"ready":true}]}}`
	podList = `{"apiVersion":"v1","kind":"List","items":[` + pod + `,{"apiVersion":"v1","kind":"Pod","metadata":{"name":"db","namespace":"data"}}]}`
	unknown = `error: the server doesn't have a resource type "Foo"`
)

// stub answers every kubectl call with the reply of its index (the last one again when there are fewer).
type stub struct {
	f       kube.Fake
	replies []reply
}

type reply struct {
	out, stderr string
}

func newStub(rs ...reply) *stub {
	s := &stub{replies: rs}
	s.f.Reply = func([]string) (cmdrun.Result, error) {
		r := s.replies[min(len(s.f.Calls), len(s.replies))-1]
		if r.stderr != "" {
			return cmdrun.Result{RC: 1, Stderr: r.stderr}, errors.New("exit 1")
		}
		return cmdrun.Result{Stdout: r.out}, nil
	}
	return s
}

var inputs = []string{"KIND", "APIVERSION", "NAME", "NAMESPACE", "LABELSELECTORS", "FIELDSELECTORS", "HIDDENFIELDS", "METADATAONLY",
	"WAIT", "WAITCONDITION", "WAITSLEEP", "WAITTIMEOUT", "CONNECTION", "KUBECONFIG", "CONTEXT", "HOST", "APIKEY", "CACERT",
	"CLIENTCERT", "CLIENTKEY", "VALIDATECERTS", "PROXY", "NOPROXY", "IMPERSONATEUSER", "IMPERSONATEGROUPS"}

// try runs the task on a fake clock; sleeps counts the waits.
func try(t *testing.T, s *stub, in map[string]string) (log string, sleeps int, err error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	clock := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	now = func() time.Time { return clock }
	sleep = func(d time.Duration) { clock = clock.Add(d); sleeps++ }
	defer func() { now, sleep = time.Now, time.Sleep }()
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	err = run(s.f.Exec)
	if len(s.f.Changes) != 0 {
		t.Errorf("an info task changed: %q", s.f.Changes)
	}
	return out.String(), sleeps, err
}

func output(log, name string) string {
	for _, l := range strings.Split(log, "\n") {
		if v, ok := strings.CutPrefix(l, "##mz[task.setvariable variable="+name+";isOutput=true]"); ok {
			return v
		}
	}
	return ""
}

// resources reads the result file.
func resources(t *testing.T, log string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(output(log, "resultFile"))
	if err != nil {
		t.Fatal(err)
	}
	var res struct{ Resources []map[string]any }
	if err := json.Unmarshal(data, &res); err != nil {
		t.Fatal(err)
	}
	return res.Resources
}

func TestQuery(t *testing.T) {
	tests := []struct {
		name  string
		in    map[string]string
		reply reply
		argv  string
		count string
		found string
	}{
		{"named pod", map[string]string{"KIND": "Pod", "NAME": "web", "NAMESPACE": "default"}, reply{out: pod},
			"kubectl get Pod.v1. web --ignore-not-found --namespace=default -o json", "1", "true"},
		{"named, missing", map[string]string{"KIND": "Pod", "NAME": "web"}, reply{},
			"kubectl get Pod.v1. web --ignore-not-found -o json", "0", "true"},
		{"all namespaces with selectors", map[string]string{"KIND": "Pod", "LABELSELECTORS": "app=web\nenv in (a,b)\n", "FIELDSELECTORS": "status.phase=Running"},
			reply{out: podList}, "kubectl get Pod.v1. --all-namespaces --selector=app=web,env in (a,b) --field-selector=status.phase=Running -o json", "2", "true"},
		{"name with selectors", map[string]string{"KIND": "Pod", "NAME": "web", "LABELSELECTORS": "app=web"}, reply{out: podList},
			"kubectl get Pod.v1. --selector=app=web --field-selector=metadata.name=web -o json", "2", "true"},
		{"grouped kind", map[string]string{"KIND": "Deployment", "APIVERSION": "apps/v1", "NAMESPACE": "web"}, reply{out: `{"kind":"List","items":[]}`},
			"kubectl get Deployment.v1.apps --namespace=web -o json", "0", "true"},
		{"rbac name", map[string]string{"KIND": "ClusterRole", "APIVERSION": "rbac.authorization.k8s.io/v1", "NAME": "system:node"},
			reply{out: `{"kind":"ClusterRole","metadata":{"name":"system:node"}}`}, "kubectl get ClusterRole.v1.rbac.authorization.k8s.io system:node --ignore-not-found -o json", "1", "true"},
		{"unknown kind", map[string]string{"KIND": "Foo", "APIVERSION": "example.com/v1"}, reply{stderr: unknown},
			"kubectl get Foo.v1.example.com --all-namespaces -o json", "0", "false"},
		{"no such kind in version", map[string]string{"KIND": "Foo"}, reply{stderr: `error: no matches for kind "Foo" in version "v1"`},
			"kubectl get Foo.v1. --all-namespaces -o json", "0", "false"},
		{"kind found in another group", map[string]string{"KIND": "Deployment"}, reply{out: `{"kind":"List","items":[{"apiVersion":"apps/v1","kind":"Deployment"}]}`},
			"kubectl get Deployment.v1. --all-namespaces -o json", "0", "false"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := newStub(tc.reply)
			log, _, err := try(t, s, tc.in)
			if err != nil {
				t.Fatal(err)
			}
			if len(s.f.Calls) != 1 || s.f.Calls[0] != tc.argv {
				t.Errorf("calls %q, want %q", s.f.Calls, tc.argv)
			}
			if output(log, "count") != tc.count || output(log, "apiFound") != tc.found || strconv.Itoa(len(resources(t, log))) != tc.count {
				t.Errorf("count %s apiFound %s\n%s", output(log, "count"), output(log, "apiFound"), log)
			}
		})
	}
}

func TestShape(t *testing.T) {
	s := newStub(reply{out: pod})
	log, _, err := try(t, s, map[string]string{"KIND": "Pod", "NAME": "web", "HIDDENFIELDS": "metadata.managedFields\nspec.containers[0].env\n" +
		"metadata.annotations[kubectl.kubernetes.io/last-applied-configuration]\nspec.containers[1]\nno.such[3].field\nstatus.conditions[9]"})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(resources(t, log)[0])
	want := `{"apiVersion":"v1","kind":"Pod","metadata":{"annotations":{"keep":"me"},"name":"web","namespace":"default"},` +
		`"spec":{"containers":[{"name":"a"}]},"status":{"conditions":[{"reason":"Up","status":"True","type":"Ready"}],"containerStatuses":[{"ready":true},{"ready":true}],"phase":"Running"}}`
	if string(got) != want {
		t.Errorf("hidden:\n%s\nwant\n%s", got, want)
	}
	log, _, _ = try(t, newStub(reply{out: podList}), map[string]string{"KIND": "Pod", "METADATAONLY": "true"})
	for _, r := range resources(t, log) {
		if r["spec"] != nil || r["status"] != nil || r["metadata"] == nil || r["kind"] != "Pod" {
			t.Errorf("metadataOnly: %v", r)
		}
	}
	if !strings.Contains(output(log, "json"), `"apiFound":true`) {
		t.Errorf("json output:\n%s", log)
	}
}

func TestWait(t *testing.T) {
	notReady := reply{out: `{"kind":"Deployment","metadata":{"name":"web","generation":2},"spec":{"replicas":2},"status":{"observedGeneration":2,"replicas":2,"updatedReplicas":2,"availableReplicas":1}}`}
	ready := reply{out: `{"kind":"Deployment","metadata":{"name":"web","generation":2},"spec":{"replicas":2},"status":{"observedGeneration":2,"replicas":2,"updatedReplicas":2,"availableReplicas":2}}`}
	dep := map[string]string{"KIND": "Deployment", "APIVERSION": "apps/v1", "NAME": "web", "WAIT": "true", "WAITSLEEP": "10", "WAITTIMEOUT": "60"}

	s := newStub(reply{}, notReady, ready)
	log, sleeps, err := try(t, s, dep)
	if err != nil || sleeps != 2 || len(s.f.Calls) != 3 || output(log, "count") != "1" {
		t.Errorf("wait: %v sleeps %d calls %d\n%s", err, sleeps, len(s.f.Calls), log)
	}
	if !strings.Contains(log, "Waiting: no object matches yet") || !strings.Contains(log, "Waiting: Deployment web is not ready") {
		t.Errorf("wait log:\n%s", log)
	}
	// A selector that matches nothing yet waits too.
	s = newStub(reply{out: `{"kind":"List","items":[]}`}, reply{out: `{"kind":"List","items":[` + ready.out + `]}`})
	if _, sleeps, err := try(t, s, map[string]string{"KIND": "Deployment", "APIVERSION": "apps/v1", "LABELSELECTORS": "app=web", "WAIT": "true"}); err != nil || sleeps != 1 {
		t.Errorf("empty list wait: %v sleeps %d", err, sleeps)
	}
	// A sleep longer than the time left is cut to it.
	if _, sleeps, err := try(t, newStub(notReady), map[string]string{"KIND": "Deployment", "APIVERSION": "apps/v1", "NAME": "web", "WAIT": "true",
		"WAITSLEEP": "3600", "WAITTIMEOUT": "120"}); err == nil || sleeps != 1 {
		t.Errorf("overshoot: %v sleeps %d", err, sleeps)
	}
	// Timeout: 60 s at 10 s a check is 7 reads, then the step fails.
	s = newStub(notReady)
	if _, sleeps, err := try(t, s, dep); err == nil || !strings.Contains(err.Error(), "waited 60 seconds: Deployment web is not ready") || sleeps != 6 {
		t.Errorf("timeout: %v sleeps %d", err, sleeps)
	}
	// wait false reads once, ready or not.
	dep["WAIT"] = "false"
	if _, sleeps, err := try(t, newStub(notReady), dep); err != nil || sleeps != 0 {
		t.Errorf("no wait: %v %d", err, sleeps)
	}
	// A kind not served yet (its CRD not installed) is waited for like a missing object, then fails.
	if _, sleeps, err := try(t, newStub(reply{stderr: unknown}), map[string]string{"KIND": "Foo", "WAIT": "true", "WAITTIMEOUT": "60", "WAITSLEEP": "10"}); err == nil ||
		!strings.Contains(err.Error(), "waited 60 seconds: the cluster does not serve the kind Foo in v1") || sleeps != 6 {
		t.Errorf("unknown kind wait: %v %d", err, sleeps)
	}
	if _, sleeps, err := try(t, newStub(reply{stderr: unknown}, notReady, ready), map[string]string{"KIND": "Deployment", "APIVERSION": "apps/v1", "NAME": "web", "WAIT": "true"}); err != nil || sleeps != 2 {
		t.Errorf("kind served later: %v %d", err, sleeps)
	}

	condPod := func(status, reason string) reply {
		return reply{out: `{"kind":"List","items":[{"kind":"Pod","metadata":{"name":"p"},"status":{"phase":"Pending","conditions":[{"type":"Ready","status":"` + status + `","reason":"` + reason + `"}]}}]}`}
	}
	for _, tc := range []struct {
		cond   string
		replys []reply
		sleeps int
	}{
		{"{type: Ready, status: True}", []reply{condPod("False", ""), condPod("True", "")}, 1},
		{"type: Ready\nstatus: \"False\"\nreason: Down\n", []reply{condPod("False", "Other"), condPod("False", "Down")}, 1},
		{"Ready", []reply{condPod("True", "")}, 0},
		{"{type: Ready, status: Unknown}", []reply{condPod("Unknown", "")}, 0},
		{"{type: ''}", []reply{condPod("False", "")}, 1}, // no type: the default Pod check, which a Pending pod fails until timeout
	} {
		s := newStub(tc.replys...)
		in := map[string]string{"KIND": "Pod", "NAMESPACE": "web", "WAIT": "true", "WAITCONDITION": tc.cond, "WAITSLEEP": "60", "WAITTIMEOUT": "60"}
		_, sleeps, err := try(t, s, in)
		if tc.cond == "{type: ''}" {
			if err == nil || !strings.Contains(err.Error(), "Pod p is not ready") {
				t.Errorf("empty type: %v", err)
			}
			continue
		}
		if err != nil || sleeps != tc.sleeps {
			t.Errorf("%q: %v sleeps %d", tc.cond, err, sleeps)
		}
	}
}

func TestReady(t *testing.T) {
	for _, tc := range []struct {
		obj  string
		want bool
	}{
		{`{"kind":"Deployment","metadata":{"generation":1},"status":{"observedGeneration":1,"replicas":1,"updatedReplicas":1,"availableReplicas":1}}`, true},
		{`{"kind":"Deployment","metadata":{"generation":3},"spec":{"replicas":1},"status":{"observedGeneration":2,"replicas":1,"updatedReplicas":1,"availableReplicas":1}}`, false},
		{`{"kind":"Deployment","metadata":{},"spec":{"replicas":0},"status":{}}`, true},
		{`{"kind":"Deployment","metadata":{},"status":{}}`, false},
		{`{"kind":"DaemonSet","metadata":{"generation":1},"status":{"observedGeneration":1,"desiredNumberScheduled":2,"numberReady":2,"updatedNumberScheduled":2}}`, true},
		{`{"kind":"DaemonSet","metadata":{"generation":1},"status":{"observedGeneration":1,"desiredNumberScheduled":2,"numberReady":1,"updatedNumberScheduled":2}}`, false},
		{`{"kind":"DaemonSet","metadata":{}}`, false},
		{`{"kind":"Pod","status":{"phase":"Succeeded"}}`, true},
		{`{"kind":"Pod","status":{"phase":"Running","containerStatuses":[{"ready":true},{"ready":false}]}}`, false},
		{`{"kind":"Pod","status":{"phase":"Running","containerStatuses":[]}}`, false},
		{`{"kind":"Pod","status":{"phase":"Failed"}}`, false},
		{`{"kind":"ConfigMap"}`, true},
	} {
		d := json.NewDecoder(strings.NewReader(tc.obj))
		d.UseNumber()
		var m map[string]any
		d.Decode(&m)
		if ready(m) != tc.want {
			t.Errorf("ready(%s) = %v", tc.obj, !tc.want)
		}
	}
}

func TestParsePath(t *testing.T) {
	ok := map[string][]seg{
		"metadata.managedFields": {{"metadata", -1}, {"managedFields", -1}},
		"spec.containers[0].env": {{"spec", -1}, {"containers", -1}, {"0", 0}, {"env", -1}},
		"a[k.with.dots/x]":       {{"a", -1}, {"k.with.dots/x", -1}},
		"a[0][1]":                {{"a", -1}, {"0", 0}, {"1", 1}},
		"a[01]":                  {{"a", -1}, {"01", -1}},
		"[x]":                    {{"x", -1}},
	}
	for in, want := range ok {
		got, err := parsePath(in)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %v %v, want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"a.", ".a", "a..b", "a[]", "a[0", "a[0]b", "a[0].", "a]b[x]"} {
		if _, err := parsePath(in); err == nil {
			t.Errorf("%q parsed", in)
		}
	}
	// [0] on a mapping is the key "0".
	m := map[string]any{"0": "x", "1": "y"}
	p, _ := parsePath("[0]")
	if hide(m, p); len(m) != 1 || m["1"] != "y" {
		t.Errorf("mapping index: %v", m)
	}
}

func TestErrors(t *testing.T) {
	if _, _, err := try(t, newStub(reply{stderr: "Error from server (Forbidden): pods is forbidden"}), map[string]string{"KIND": "Pod"}); err == nil || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("forbidden: %v", err)
	}
	if _, _, err := try(t, newStub(reply{out: "nope"}), map[string]string{"KIND": "Pod"}); err == nil || !strings.Contains(err.Error(), "no JSON") {
		t.Errorf("bad JSON: %v", err)
	}
	big := `{"kind":"List","items":[{"x":"` + strings.Repeat("a", 1<<20) + `"}]}`
	if _, _, err := try(t, newStub(reply{out: big[:1<<20]}), map[string]string{"KIND": "Pod"}); err == nil || !strings.Contains(err.Error(), "over 1 MiB") {
		t.Errorf("big: %v", err)
	}
	s := &stub{}
	s.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "kubectl", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, s, map[string]string{"KIND": "Pod"}); err == nil || !strings.Contains(err.Error(), "kubectl is not on PATH") {
		t.Errorf("no kubectl: %v", err)
	}
}

func TestSecretHidden(t *testing.T) {
	sec := `{"kind":"List","items":[{"kind":"Secret","metadata":{"name":"db"},"data":{"password":"czNjcmV0","multi":"bGluZTEKbGluZTI="},"stringData":{"x":"plain"}}]}`
	log, _, err := try(t, newStub(reply{out: sec}), map[string]string{"KIND": "secrets", "NAMESPACE": "web"})
	if err != nil {
		t.Fatal(err)
	}
	// Output variables are not masked by the agent, so the values must never reach the json output.
	for _, v := range []string{"czNjcmV0", "s3cret", "bGluZTEKbGluZTI=", "line1", "plain"} {
		if strings.Contains(log, v) {
			t.Errorf("%s reached the log or an output:\n%s", v, log)
		}
	}
	if !strings.Contains(log, `\"password\":\"(hidden)\"`) && !strings.Contains(log, `"password":"(hidden)"`) {
		t.Errorf("key names should stay, values hidden:\n%s", log)
	}
	// One object by name, with metadataOnly: every annotation value goes too, as kubectl and other tools keep
	// their copy of the applied object, values and all, there; the annotation keys stay.
	one := `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","annotations":{"kubectl.kubernetes.io/last-applied-configuration":` +
		`"{\"data\":{\"password\":\"czNjcmV0\"}}","kapp.k14s.io/original":"{\"data\":{\"password\":\"czNjcmV0\"}}","keep":"me"}},"data":{"password":"czNjcmV0"}}`
	for _, meta := range []string{"false", "true"} {
		log, _, err := try(t, newStub(reply{out: one}), map[string]string{"KIND": "Secret", "NAME": "db", "METADATAONLY": meta})
		data, _ := os.ReadFile(output(log, "resultFile"))
		if err != nil || strings.Contains(log+string(data), "czNjcmV0") || strings.Contains(string(data), `"me"`) ||
			!strings.Contains(string(data), `"kapp.k14s.io/original":"(hidden)"`) || !strings.Contains(string(data), `"keep":"(hidden)"`) {
			t.Errorf("metadataOnly %s: %v\n%s\n%s", meta, err, log, data)
		}
	}
}

// Env values, args and the command after its program can hold credentials in any kind, as can kubectl's
// last-applied copy; other annotations, names and the program stay.
func TestCommandsHidden(t *testing.T) {
	dep := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","annotations":{"kubectl.kubernetes.io/last-applied-configuration":"tok-secret","keep":"me"}},` +
		`"spec":{"template":{"spec":{"initContainers":[{"name":"i","command":["/bin/init","--token=tok-secret"]}],"containers":[{"name":"a",` +
		`"command":["/app"],"args":["--password","tok-secret"],"env":[{"name":"DB_PW","value":"tok-secret"},{"name":"REF","valueFrom":{"secretKeyRef":{"name":"db","key":"pw"}}}],` +
		`"livenessProbe":{"exec":{"command":["sh","-c","curl -u admin:tok-secret localhost"]}}}],` +
		`"volumes":[{"name":"v","csi":{"driver":"smb.csi.k8s.io","volumeAttributes":{"source":"tok-secret"}}},{"name":"f","flexVolume":{"driver":"x","options":{"token":"tok-secret"}}}]}}}}`
	log, _, err := try(t, newStub(reply{out: dep}), map[string]string{"KIND": "Deployment", "APIVERSION": "apps/v1", "NAME": "web"})
	data, _ := os.ReadFile(output(log, "resultFile"))
	got := string(data)
	if err != nil || strings.Contains(log+got, "tok-secret") {
		t.Errorf("a credential reached the output: %v\n%s", err, got)
	}
	for _, want := range []string{`"keep":"me"`, `"command":["/bin/init","(hidden)"]`, `"command":["/app"]`, `"args":["(hidden)","(hidden)"]`,
		`{"name":"DB_PW","value":"(hidden)"}`, `"secretKeyRef":{"key":"pw","name":"db"}`, `"command":["sh","(hidden)","(hidden)"]`,
		`"kubectl.kubernetes.io/last-applied-configuration":"(hidden)"`, `"driver":"smb.csi.k8s.io","volumeAttributes":{"source":"(hidden)"}`,
		`"options":{"token":"(hidden)"}`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %s in\n%s", want, got)
		}
	}
	// Volume driver options of a StorageClass: parameters and the value after = of mount options.
	sc := `{"apiVersion":"storage.k8s.io/v1","kind":"StorageClass","metadata":{"name":"smb"},"provisioner":"smb.csi.k8s.io",` +
		`"parameters":{"csi.storage.k8s.io/node-stage-secret-name":"tok-secret"},"mountOptions":["dir_mode=0777","password=tok-secret","nobrl"]}`
	log, _, err = try(t, newStub(reply{out: sc}), map[string]string{"KIND": "StorageClass", "APIVERSION": "storage.k8s.io/v1", "NAME": "smb"})
	data, _ = os.ReadFile(output(log, "resultFile"))
	if got = string(data); err != nil || strings.Contains(log+got, "tok-secret") || !strings.Contains(got, `"provisioner":"smb.csi.k8s.io"`) ||
		!strings.Contains(got, `"parameters":{"csi.storage.k8s.io/node-stage-secret-name":"(hidden)"}`) ||
		!strings.Contains(got, `"mountOptions":["dir_mode=(hidden)","password=(hidden)","nobrl"]`) {
		t.Errorf("storage class: %v\n%s", err, got)
	}
}
