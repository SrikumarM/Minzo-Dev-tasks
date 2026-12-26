// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a check-only run changes nothing, a failed run changed nothing unless the change itself
// failed, the password never reaches a command line, and a second run after success changes nothing.
func FuzzInputs(f *testing.F) {
	for _, s := range [][5]string{
		{"stable", "https://charts.example.com", "present", "", ""},
		{"stable", "", "absent", "", ""},
		{"stable", "https://charts.example.com", "present", "bob", "pw"},
		{"a/b", "oci://x", "latest", "bob", ""},
		{"x;echo INJECTED", "https://bob:pw@h", "present", "-u", "a\nb"},
		{"-x", "$(echo INJECTED)", "", "", "pw"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], false, true)
	}
	f.Fuzz(func(t *testing.T, name, url, state, user, password string, checkOnly, have bool) {
		in := map[string]string{"REPONAME": name, "REPOURL": url, "REPOSTATE": state, "REPOUSERNAME": user, "REPOPASSWORD": password}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		h := newHelm()
		if have {
			h = newHelm(entry{"stable", "https://charts.example.com"})
		}
		_, _, err := try(t, h, in, checkOnly)
		if checkOnly && len(h.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", h.f.Changes)
		}
		if err != nil && len(h.f.Changes) > 0 && !strings.Contains(err.Error(), "helm repo") {
			t.Fatalf("error %v after changes %q", err, h.f.Changes)
		}
		if p := strings.TrimSpace(password); len(p) > 2 {
			for _, c := range h.f.Calls {
				if strings.Contains(c, p) && !strings.Contains(name+url+user, p) {
					t.Fatalf("password on a command line: %q", c)
				}
			}
		}
		if err == nil && !checkOnly {
			h.f.Changes = nil
			if r, _, err := try(t, h, in, false); err != nil || r.Changed {
				t.Fatalf("second run: %v changed %v", err, r != nil && r.Changed)
			}
		}
	})
}
