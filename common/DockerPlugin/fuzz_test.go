// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a failed run made no change after its error, a check-only run never reaches the CLI
// with a change, and an invalid name never reaches the CLI at all.
func FuzzInputs(f *testing.F) {
	for _, s := range [][5]string{
		{"vieux/sshfs", "", "present", "DEBUG=1", "true"},
		{"rexray/ebs:0.11", "ebs", "enable", "", "30"},
		{"vieux/sshfs", "", "absent", "", ""},
		{"vieux/sshfs", "", "disable", "A=1\nA=2", "-1"},
		{"x;echo INJECTED", "$(echo INJECTED)", "started", "mount.source=/x", "abc"},
		{"-x", "--x", "Enable", "--rm=x", "yes"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], false, true, true)
	}
	f.Fuzz(func(t *testing.T, name, alias, state, opts, other string, checkOnly, exists, enabled bool) {
		in := map[string]string{"PLUGINNAME": name, "ALIAS": alias, "STATE": state, "PLUGINOPTIONS": opts,
			"ENABLETIMEOUT": other, "GRANTALLPERMISSIONS": other, "FORCEREMOVE": other}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		d := newDaemon()
		if exists {
			d.add(familiar(strings.TrimSpace(name)), enabled, map[string]string{"DEBUG": "0"})
		}
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "docker plugin") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
		if !pluginRef.MatchString(strings.TrimSpace(name)) && len(d.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.f.Calls)
		}
	})
}
