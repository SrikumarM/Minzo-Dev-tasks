// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a check-only run never reaches the CLI with a change; a failed run made no change
// unless the CLI failed; an invalid hostname never reaches the CLI; a run never leaves a label it was told to
// replace away.
func FuzzInputs(f *testing.F) {
	for _, s := range [][6]string{
		{"node-1", "zone=b\nrack=1", "merge", "old", "drain", "manager"},
		{"node-1", "", "replace", "", "", ""},
		{"../x", "zone", "append", "-x", "down", "leader"},
		{"x;echo INJECTED", "--rm=x", "", "a b", "", "worker;x"},
		{"node-1", "a=b\rc", "merge", "zone, zone", "active", "worker"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], false)
	}
	f.Fuzz(func(t *testing.T, host, labels, state, remove, avail, role string, checkOnly bool) {
		in := map[string]string{"HOSTNAME": host, "LABELS": labels, "LABELSSTATE": state, "LABELSTOREMOVE": remove, "AVAILABILITY": avail, "ROLE": role}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		d := newDaemon()
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "docker node") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
		if !nodeName.MatchString(strings.TrimSpace(host)) && len(d.f.Calls) > 0 {
			t.Fatalf("invalid hostname %q reached the CLI: %q", host, d.f.Calls)
		}
		if err == nil && !checkOnly && strings.EqualFold(strings.TrimSpace(state), "replace") && strings.TrimSpace(labels) == "" && len(d.nodes["node-1"].Spec.Labels) > 0 && strings.TrimSpace(host) == "node-1" {
			t.Fatalf("replace with no labels left %v", d.nodes["node-1"].Spec.Labels)
		}
	})
}
