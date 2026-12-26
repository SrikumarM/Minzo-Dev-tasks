// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a check-only run changes nothing, a failed run changed nothing unless helm's own change
// failed, and a second run after success changes nothing.
func FuzzInputs(f *testing.F) {
	for _, s := range [][5]string{
		{"present", diffURL, "diff", "", ""},
		{"absent", "", "diff", "", ""},
		{"latest", "", "diff", "", ""},
		{"present", diffURL, "", "v3.9.11", "false"},
		{"removed", "ftp://x", "a/b", "-1", "yes"},
		{"present", "x;echo INJECTED", "$(echo INJECTED)", "`x`", ""},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], false, true)
	}
	f.Fuzz(func(t *testing.T, state, path, name, ver, verify string, checkOnly, have bool) {
		in := map[string]string{"STATE": state, "PLUGINPATH": path, "PLUGINNAME": name, "PLUGINVERSION": ver, "VERIFY": verify}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		h := newHelm(nil)
		if have {
			h = newHelm(map[string]string{"diff": "3.9.11"})
		}
		_, _, err := try(t, h, in, checkOnly)
		if checkOnly && len(h.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", h.f.Changes)
		}
		if err != nil && len(h.f.Changes) > 0 && !strings.Contains(err.Error(), "helm plugin") {
			t.Fatalf("error %v after changes %q", err, h.f.Changes)
		}
		if err == nil && !checkOnly {
			h.f.Changes = nil
			if r, _, err := try(t, h, in, false); err != nil || r.Changed {
				t.Fatalf("second run: %v changed %v", err, r != nil && r.Changed)
			}
		}
	})
}
