// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a check-only run never changes the node, a failed run changed nothing unless the
// change itself failed, an invalid node name never reaches kubectl, and a second run after success changes nothing.
func FuzzInputs(f *testing.F) {
	for _, s := range [][5]string{
		{"n1", "drain", "true", "30", "app=web"},
		{"n1", "cordon", "", "", ""},
		{"n1", "uncordon", "false", "0", ""},
		{"n1", "", "true", "", "env in (a,b)\ntier!=db"},
		{"Node1", "evict", "yes", "-1", "--all"},
		{"x;echo INJECTED", "drain", "", "abc", "$(echo INJECTED)"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], false, true)
	}
	f.Fuzz(func(t *testing.T, name, state, ignoreDS, timeout, selectors string, checkOnly, cordoned bool) {
		in := map[string]string{"NAME": name, "STATE": state, "IGNOREDAEMONSETS": ignoreDS, "WAITTIMEOUT": timeout, "PODSELECTORS": selectors}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		c := newCluster(cordoned, fakePod{name: "web-1", label: "app=web"}, fakePod{name: "svclb-1", ds: true})
		_, _, err := try(t, c, in, checkOnly)
		if checkOnly && len(c.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", c.f.Changes)
		}
		if err != nil && len(c.f.Changes) > 0 && !strings.Contains(err.Error(), "kubectl ") {
			t.Fatalf("error %v after changes %q", err, c.f.Changes)
		}
		if !nodeName.MatchString(strings.TrimSpace(name)) && len(c.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached kubectl: %q", name, c.f.Calls)
		}
		if err == nil && !checkOnly {
			c.f.Changes = nil
			if r, _, err := try(t, c, in, false); err != nil || r.Changed {
				t.Fatalf("second run: %v changed %v", err, r != nil && r.Changed)
			}
		}
	})
}
