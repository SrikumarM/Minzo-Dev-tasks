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
	base := map[string]string{"NAME": "n1", "STATE": "drain"}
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
		{"state unknown", w("STATE", "evict"), "input state"},
		{"force yes", w("FORCE", "yes"), "input force"},
		{"ignoreDaemonsets 1", w("IGNOREDAEMONSETS", "1"), "input ignoreDaemonsets"},
		{"deleteEmptydirData on", w("DELETEEMPTYDIRDATA", "on"), "input deleteEmptydirData"},
		{"disableEviction y", w("DISABLEEVICTION", "y"), "input disableEviction"},
		{"grace abc", w("TERMINATEGRACEPERIOD", "abc"), "input terminateGracePeriod"},
		{"grace -1", w("TERMINATEGRACEPERIOD", "-1"), "input terminateGracePeriod"},
		{"grace huge", w("TERMINATEGRACEPERIOD", "99999999999999999999"), "input terminateGracePeriod"},
		{"grace too long", w("TERMINATEGRACEPERIOD", "31536001"), "input terminateGracePeriod"},
		{"timeout abc", w("WAITTIMEOUT", "1m"), "input waitTimeout"},
		{"timeout -5", w("WAITTIMEOUT", "-5"), "input waitTimeout"},
		{"selector dash", w("PODSELECTORS", "app=web\n--all"), "input podSelectors"},
		{"selector control", w("PODSELECTORS", "app=web\x1b"), "input podSelectors"},
		{"connection and kubeconfig", w("CONNECTION", "prod", "KUBECONFIG", "/etc/kube"), "connection cannot go with"},
		{"connection not delivered", w("CONNECTION", "prod"), "did not reach the step"},
		{"kubeconfig missing", w("KUBECONFIG", "/no/such/kubeconfig"), "input kubeconfig"},
		{"kubeconfig dotdot", w("KUBECONFIG", "../../../../no/x"), "input kubeconfig"},
		{"apiKey without host", w("APIKEY", "abc"), "need host"},
		{"host not a URL", w("HOST", "10.0.0.1:6443"), "input host"},
		{"host injection", w("HOST", "https://h;echo INJECTED"), "input host"},
		{"context with host", w("HOST", "https://h:6443", "CONTEXT", "x"), "context needs a kubeconfig"},
		{"validateCerts 1", w("VALIDATECERTS", "1"), "input validateCerts"},
		{"proxy bad", w("PROXY", "proxy"), "input proxy"},
		{"impersonate dash", w("IMPERSONATEUSER", "--x"), "impersonateUser"},
	}
	for _, p := range injections {
		cases = append(cases, tcase{"name " + p, w("NAME", p), "input name"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				cl := newCluster(false, fakePod{name: "web-1"})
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
