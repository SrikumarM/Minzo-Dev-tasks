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
	base := map[string]string{"NAME": "n1", "TAINTS": "dedicated=gpu:NoSchedule", "STATE": "present"}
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
		{"name missing", w("NAME", ""), "name is required"},
		{"name spaces", w("NAME", "  "), "name is required"},
		{"name newline only", w("NAME", "\n"), "name is required"},
		{"name upper case", w("NAME", "Node1"), "input name"},
		{"name slash", w("NAME", "../n1"), "input name"},
		{"name too long", w("NAME", strings.Repeat("a", 254)), "input name"},
		{"taints missing", w("TAINTS", ""), "taints is required"},
		{"taints whitespace", w("TAINTS", " \n \n"), "taints is required"},
		{"no effect when present", w("TAINTS", "dedicated=gpu"), "needs an effect"},
		{"bad effect", w("TAINTS", "a=b:Never"), "effect must be"},
		{"effect injection", w("TAINTS", "a=b:NoSchedule;echo INJECTED"), "effect must be"},
		{"empty key", w("TAINTS", "=b:NoSchedule"), "the key"},
		{"key with space", w("TAINTS", "a b=c:NoSchedule"), "the key"},
		{"key dash", w("TAINTS", "-a=b:NoSchedule"), "the key"},
		{"key bad prefix", w("TAINTS", "Example.com/a=b:NoSchedule"), "the key"},
		{"key two slashes", w("TAINTS", "a/b/c=d:NoSchedule"), "the key"},
		{"key too long", w("TAINTS", strings.Repeat("a", 64)+"=b:NoSchedule"), "the key"},
		{"value bad", w("TAINTS", "a=b c:NoSchedule"), "the value"},
		{"value too long", w("TAINTS", "a="+strings.Repeat("b", 64)+":NoSchedule"), "the value"},
		{"value with =", w("TAINTS", "a=b=c:NoSchedule"), "the value"},
		{"twice", w("TAINTS", "a=b:NoSchedule\na=c:NoSchedule"), "given twice"},
		{"line 2 bad", w("TAINTS", "a=b:NoSchedule\n$(echo INJECTED):NoSchedule"), "line 2"},
		{"state unknown", w("STATE", "removed"), "input state"},
		{"replace yes", w("REPLACE", "yes"), "input replace"},
		{"validateCerts 1", w("VALIDATECERTS", "1"), "input validateCerts"},
		{"connection and kubeconfig", w("CONNECTION", "prod", "KUBECONFIG", "/etc/kube"), "connection cannot go with"},
		{"connection not delivered", w("CONNECTION", "prod"), "did not reach the step"},
		{"kubeconfig missing", w("KUBECONFIG", "/no/such/kubeconfig"), "input kubeconfig"},
		{"kubeconfig relative missing", w("KUBECONFIG", "kubeconfig"), "input kubeconfig"},
		{"kubeconfig dotdot", w("KUBECONFIG", "../../../../no/x"), "input kubeconfig"},
		{"apiKey without host", w("APIKEY", "abc"), "need host"},
		{"host not a URL", w("HOST", "10.0.0.1:6443"), "input host"},
		{"host injection", w("HOST", "https://h;echo INJECTED"), "input host"},
		{"context with host", w("HOST", "https://h:6443", "CONTEXT", "x"), "context needs a kubeconfig"},
		{"context newline", w("CONTEXT", "a\nb"), "input context"},
		{"proxy bad", w("PROXY", "proxy"), "input proxy"},
		{"impersonate dash", w("IMPERSONATEUSER", "--x"), "impersonateUser"},
	}
	for _, p := range injections {
		cases = append(cases, tcase{"name " + p, w("NAME", p), "input name"}, tcase{"taint " + p, w("TAINTS", p+"=v:NoSchedule"), "input taints"})
	}
	// An error shows a line only up to its first =, never the value.
	for _, in := range []string{"a=hunter2 x:NoSchedule", "a=hunter2:Never", "a b=hunter2:NoSchedule"} {
		if _, _, err := try(t, newCluster(), w("TAINTS", in), true); err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), `line 1 "a`) {
			t.Errorf("%q: %v", in, err)
		}
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				cl := newCluster()
				r, _, err := try(t, cl, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if r.Changed || len(cl.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, cl.f.Calls)
				}
			})
		}
	}
}
