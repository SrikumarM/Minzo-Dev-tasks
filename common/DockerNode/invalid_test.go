// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "-x", "--x"}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	w := func(kv ...string) map[string]string {
		m := map[string]string{"HOSTNAME": "node-1", "LABELS": "zone=a"}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	type tc struct {
		name string
		in   map[string]string
		want string
	}
	cases := []tc{
		{"hostname missing", w("HOSTNAME", ""), "hostname is required"},
		{"hostname spaces", w("HOSTNAME", "   "), "hostname is required"},
		{"hostname newline only", w("HOSTNAME", "\n"), "hostname is required"},
		{"hostname path", w("HOSTNAME", "../etc"), "input hostname"},
		{"hostname too long", w("HOSTNAME", strings.Repeat("a", 256)), "input hostname"},
		{"labels without =", w("LABELS", "zone"), "labels line 1"},
		{"labels empty key", w("LABELS", "=a"), "labels line 1"},
		{"labels dash key", w("LABELS", "zone=a\n--rm=x"), "labels line 2"},
		{"labels space in key", w("LABELS", "my zone=a"), "labels line 1"},
		{"labels twice", w("LABELS", "zone=a\nzone=b"), "key zone twice"},
		{"labels control char", w("LABELS", "zone=a\x01b"), "control character"},
		{"labels CR inside", w("LABELS", "zone=a\rb"), "control character"},
		{"labelsState unknown", w("LABELSSTATE", "append"), "input labelsState"},
		{"labelsToRemove dash", w("LABELSTOREMOVE", "-x"), "input labelsToRemove"},
		{"labelsToRemove space", w("LABELSTOREMOVE", "a b"), "input labelsToRemove"},
		{"availability unknown", w("AVAILABILITY", "down"), "input availability"},
		{"role unknown", w("ROLE", "leader"), "input role"},
		{"role injection", w("ROLE", "manager;echo INJECTED"), "input role"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"tls yes", w("TLS", "yes"), "input tls"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout huge", w("TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"debug 1", w("DEBUG", "1"), "input debug"},
	}
	for _, s := range injections {
		cases = append(cases, tc{"hostname " + s, w("HOSTNAME", s), "input hostname"},
			tc{"labelsToRemove " + s, w("LABELSTOREMOVE", s), "input labelsToRemove"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				d := newDaemon()
				r, _, err := try(t, d, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if r.Changed || len(d.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, d.f.Calls)
				}
			})
		}
	}
}
