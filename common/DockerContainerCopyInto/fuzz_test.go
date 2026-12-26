// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a validation error comes before any call, a check-only run never writes, and
// the content never reaches the command line.
func FuzzInputs(f *testing.F) {
	for _, s := range [][6]string{
		{"web", "/etc/app.conf", "key=s3cr3t\n", "0644", "", "compare"},
		{"web", "/data/x", "AAEC", "755", "33", "always"},
		{"web", "/etc/link", "x", "", "", "whenMissing"},
		{"x;echo INJECTED", "etc/x", "", "rw", "-1", "true"},
		{"-x", "/", "$(echo INJECTED)", "0648", "root", "Always"},
		{"web", "/etc/..", "`id`", "-644", "99999999999", ""},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], false, false)
	}
	f.Fuzz(func(t *testing.T, container, target, content, mode, owner, force string, checkOnly, follow bool) {
		in := map[string]string{"CONTAINER": container, "CONTAINERPATH": target, "CONTENT": content, "MODE": mode, "OWNERID": owner, "GROUPID": owner, "FORCE": force}
		if follow {
			in["FOLLOW"] = "true"
		}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		b := newBox()
		_, _, err := try(t, b, in, checkOnly)
		if checkOnly && len(b.f.Changes) > 0 {
			t.Fatalf("a check-only run wrote %q", b.f.Changes)
		}
		if err != nil && len(b.f.Changes) > 0 && !strings.Contains(err.Error(), "docker cp") {
			t.Fatalf("error %v after changes %q", err, b.f.Changes)
		}
		if len(content) > 3 && strings.Contains(strings.Join(b.f.Calls, "|"), content) && !strings.Contains(target, content) && !strings.Contains(container, content) {
			t.Fatalf("content reached argv: %q", b.f.Calls)
		}
	})
}
