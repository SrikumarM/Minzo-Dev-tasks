// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a check-only run never reaches the CLI with a change, a run that fails on its
// inputs never reaches the CLI at all, and an invalid service name never reaches it.
func FuzzInputs(f *testing.F) {
	for _, s := range [][7]string{
		{"@", "", "present", "web", "web=2", "", "always"},
		{"@", "proj", "absent", "", "", "", ""},
		{"", "proj", "stopped", "db,web", "", "services:\n  web:\n    image: nginx\n", "missing"},
		{"", "", "present", "", "", "services: {}", "never"},
		{"@", "Proj", "started", "-d", "web=-1", "", "sometimes"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", "a b", "web", "\n", "--pull"},
		{"@", "p", "restarted", "web\nweb", "web=1\nweb=2", "", "policy"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], s[6], false, true)
	}
	f.Fuzz(func(t *testing.T, src, name, state, services, scale, def, pull string, checkOnly, exists bool) {
		in := map[string]string{"PROJECTSRC": src, "PROJECTNAME": name, "STATE": state, "SERVICES": services, "SCALE": scale, "DEFINITION": def, "PULL": pull}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		d := newDaemon()
		if exists {
			d.running()
		}
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if err != nil && !strings.Contains(err.Error(), "docker ") && len(d.f.Calls) > 0 {
			t.Fatalf("error %v after calls %q", err, d.f.Calls)
		}
		for _, s := range strings.FieldsFunc(services, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' }) {
			if s = strings.TrimSpace(s); s != "" && !serviceName.MatchString(s) && len(d.f.Calls) > 0 {
				t.Fatalf("invalid service %q reached the CLI: %q", s, d.f.Calls)
			}
		}
	})
}
