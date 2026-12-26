// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a check-only run never patches, a failed run patched nothing unless the patch itself
// failed, an invalid node name never reaches kubectl, and a second run after success changes nothing.
func FuzzInputs(f *testing.F) {
	for _, s := range [][4]string{
		{"n1", "dedicated=gpu:NoSchedule", "present", ""},
		{"n1", "dedicated", "absent", ""},
		{"n1", "a=b:NoSchedule\na=c:NoSchedule", "present", "true"},
		{"n1", "example.com/k=v:NoExecute", "", "false"},
		{"Node1", "a=b:Never", "removed", "yes"},
		{"x;echo INJECTED", "$(echo INJECTED):NoSchedule", "present", ""},
		{"n1", "-a=b:NoSchedule\n=x", "absent", ""},
	} {
		f.Add(s[0], s[1], s[2], s[3], false, true)
	}
	f.Fuzz(func(t *testing.T, name, taints, state, replace string, checkOnly, tainted bool) {
		in := map[string]string{"NAME": name, "TAINTS": taints, "STATE": state, "REPLACE": replace}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		c := newCluster()
		if tainted {
			c = newCluster(taint{Key: "a", Value: "b", Effect: "NoSchedule"}, taint{Key: "dedicated", Effect: "NoExecute"})
		}
		_, _, err := try(t, c, in, checkOnly)
		if checkOnly && len(c.f.Changes) > 0 {
			t.Fatalf("a check-only run patched %q", c.f.Changes)
		}
		if err != nil && len(c.f.Changes) > 0 && !strings.Contains(err.Error(), "kubectl patch") {
			t.Fatalf("error %v after patches %q", err, c.f.Changes)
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
