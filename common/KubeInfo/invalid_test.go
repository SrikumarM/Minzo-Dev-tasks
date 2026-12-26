// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x"}

// Every bad input fails with an error naming it, before kubectl runs at all.
func TestInvalid(t *testing.T) {
	base := map[string]string{"KIND": "Pod", "NAME": "web"}
	w := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	type tcase = struct {
		name string
		in   map[string]string
		want string
	}
	cases := []tcase{
		{"kind missing", w("KIND", ""), "kind is required"},
		{"kind spaces", w("KIND", "  "), "kind is required"},
		{"kind newline only", w("KIND", "\n"), "kind is required"},
		{"kind dotted", w("KIND", "pods.v1"), "input kind"},
		{"kind slash", w("KIND", "apps/Deployment"), "input kind"},
		{"apiVersion no v", w("APIVERSION", "apps/1"), "input apiVersion"},
		{"apiVersion two slashes", w("APIVERSION", "a/b/v1"), "input apiVersion"},
		{"apiVersion upper", w("APIVERSION", "Apps/v1"), "input apiVersion"},
		{"name too long", w("NAME", strings.Repeat("a", 254)), "input name"},
		{"name slash", w("NAME", "../web"), "input name"},
		{"name space", w("NAME", "a b"), "input name"},
		{"namespace upper", w("NAMESPACE", "Web"), "input namespace"},
		{"namespace too long", w("NAMESPACE", strings.Repeat("a", 64)), "input namespace"},
		{"namespace dot", w("NAMESPACE", "a.b"), "input namespace"},
		{"label bad", w("LABELSELECTORS", "app=web;x"), "input labelSelectors"},
		{"label dash", w("LABELSELECTORS", "-app"), "input labelSelectors"},
		{"label line 2", w("LABELSELECTORS", "app=web\n$(x)"), "input labelSelectors"},
		{"field bad", w("FIELDSELECTORS", "status.phase=Run ning"), "input fieldSelectors"},
		{"field dash", w("FIELDSELECTORS", "--all"), "input fieldSelectors"},
		{"hidden empty segment", w("HIDDENFIELDS", "metadata..name"), "input hiddenFields"},
		{"hidden open bracket", w("HIDDENFIELDS", "spec.containers[0"), "input hiddenFields"},
		{"hidden trailing dot", w("HIDDENFIELDS", "spec."), "input hiddenFields"},
		{"metadataOnly yes", w("METADATAONLY", "yes"), "input metadataOnly"},
		{"wait 1", w("WAIT", "1"), "input wait"},
		{"waitSleep abc", w("WAITSLEEP", "abc"), "input waitSleep"},
		{"waitSleep 0", w("WAITSLEEP", "0"), "input waitSleep"},
		{"waitSleep -1", w("WAITSLEEP", "-1"), "input waitSleep"},
		{"waitSleep huge", w("WAITSLEEP", "99999999999999999999"), "input waitSleep"},
		{"waitTimeout big", w("WAITTIMEOUT", "86401"), "input waitTimeout"},
		{"waitTimeout abc", w("WAITTIMEOUT", "1h"), "input waitTimeout"},
		{"condition bad yaml", w("WAITCONDITION", "{type: Ready"), "input waitCondition"},
		{"condition list", w("WAITCONDITION", "[Ready]"), "input waitCondition"},
		{"condition status", w("WAITCONDITION", "{type: Ready, status: Maybe}"), "input waitCondition"},
		{"condition key", w("WAITCONDITION", "{type: Ready, state: True}"), "input waitCondition"},
		{"condition number", w("WAITCONDITION", "{type: 5}"), "input waitCondition"},
		{"condition control", w("WAITCONDITION", "{type: \"a\\nb\"}"), "input waitCondition"},
		{"validateCerts yes", w("VALIDATECERTS", "yes"), "input validateCerts"},
		{"connection not delivered", w("CONNECTION", "prod"), "did not reach the step"},
		{"kubeconfig missing", w("KUBECONFIG", "/no/such/kubeconfig"), "input kubeconfig"},
		{"kubeconfig relative", w("KUBECONFIG", "../../x"), "input kubeconfig"},
		{"apiKey without host", w("APIKEY", "abc"), "need host"},
		{"host injection", w("HOST", "https://h;echo INJECTED"), "input host"},
		{"proxy bad", w("PROXY", "proxy"), "input proxy"},
	}
	for _, p := range injections {
		cases = append(cases, tcase{"name " + p, w("NAME", p), "input name"}, tcase{"kind " + p, w("KIND", p), "input kind"},
			tcase{"namespace " + p, w("NAMESPACE", p), "input namespace"}, tcase{"apiVersion " + p, w("APIVERSION", p), "input apiVersion"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, v := range c.in {
				if strings.ContainsRune(v, 0) {
					return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
				}
			}
			s := newStub(reply{out: pod})
			_, _, err := try(t, s, c.in)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one holding %q", err, c.want)
			}
			if len(s.f.Calls) != 0 {
				t.Errorf("calls %q", s.f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic, never a change; an input error means kubectl never ran; a bad name never reaches it.
func FuzzInputs(f *testing.F) {
	for _, s := range [][7]string{
		{"Pod", "v1", "web", "default", "app=web", "metadata.managedFields", ""},
		{"Deployment", "apps/v1", "", "", "env in (a,b)\ntier!=x", "spec.containers[0].env", "{type: Ready}"},
		{"Pod", "", "system:node", "", "", "a[k.x]\n[0]", "Ready"},
		{"x;echo INJECTED", "$(echo INJECTED)", "-x", "A", "-a", "a..b", "{type: Ready"},
		{"Pod", "v1", "web\nx", "`x`", "a;b", "a[", "[x]"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], s[6], true)
	}
	f.Fuzz(func(t *testing.T, kind, version, name, ns, labels, hidden, cond string, wait bool) {
		in := map[string]string{"KIND": kind, "APIVERSION": version, "NAME": name, "NAMESPACE": ns, "LABELSELECTORS": labels,
			"HIDDENFIELDS": hidden, "WAITCONDITION": cond, "WAIT": map[bool]string{true: "true"}[wait], "WAITTIMEOUT": "10"}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		s := newStub(reply{out: podList})
		_, _, err := try(t, s, in)
		if err != nil && !strings.HasPrefix(err.Error(), "waited") && len(s.f.Calls) != 0 {
			t.Fatalf("input error %v after calls %q", err, s.f.Calls)
		}
		if n := strings.TrimSpace(name); n != "" && !objName.MatchString(n) && len(s.f.Calls) != 0 {
			t.Fatalf("bad name %q reached kubectl: %q", name, s.f.Calls)
		}
	})
}
