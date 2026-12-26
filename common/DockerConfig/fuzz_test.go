// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a failed run made no change after its error, a check-only run never reaches the CLI
// with a change, an invalid name never reaches the CLI at all, and the data never shows in a command.
func FuzzInputs(f *testing.F) {
	for _, s := range [][7]string{
		{"db", "present", "pw", "", "app=web", "", "golang"},
		{"db", "absent", "", "", "", "true", ""},
		{"db", "", "cHc=", "true", "", "true", "3"},
		{"db.", "started", "pw", "yes", "=x", "1", "jinja"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", "", "--rm=x", "", "-2"},
		{"db", "present", "not b64!", "true", "a=b\rc", "", ""},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], s[6], false, true)
	}
	f.Fuzz(func(t *testing.T, name, state, data, b64, labels, rolling, other string, checkOnly, exists bool) {
		data = "MZDATA" + data // a marker to look for in the commands
		in := map[string]string{"NAME": name, "STATE": state, "DATA": data, "DATAISB64": b64, "LABELS": labels,
			"ROLLINGVERSIONS": rolling, "VERSIONSTOKEEP": other, "TEMPLATEDRIVER": other}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		s := newSwarm()
		if exists {
			s.add(strings.TrimSpace(name), "old", map[string]string{"app": "web"}, true)
			s.add(strings.TrimSpace(name)+"_v1", "old", map[string]string{verKey: "1"}, true)
		}
		_, _, err := try(t, s, in, checkOnly)
		if checkOnly && len(s.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", s.f.Changes)
		}
		if err != nil && len(s.f.Changes) > 0 && !strings.Contains(err.Error(), "docker "+kind) {
			t.Fatalf("error %v after changes %q", err, s.f.Changes)
		}
		if n := strings.TrimSpace(name); (len(n) > 64 || !objName.MatchString(n)) && len(s.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, s.f.Calls)
		}
		if !strings.Contains(name+labels+other, "MZDATA") && strings.Contains(strings.Join(s.f.Calls, "\n"), "MZDATA") {
			t.Fatalf("the data %q shows in a command: %q", data, s.f.Calls)
		}
	})
}
