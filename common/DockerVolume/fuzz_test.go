// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a failed run made no change after its error, a check-only run never reaches the CLI
// with a change, and an invalid name never reaches the CLI at all.
func FuzzInputs(f *testing.F) {
	for _, s := range [][6]string{
		{"data", "present", "local", "type=nfs\no=addr=10.0.0.1,rw", "app=web", "options-changed"},
		{"data", "absent", "", "", "", ""},
		{"data", "", "", "", "app=db", "always"},
		{"a", "started", "-x", "type", "=x", "sometimes"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", "--rm=x", "a=b\rc", "never"},
		{"data", "present", "rexray/ebs:latest", "k=v\nk=w", "x\ny", "Never"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], false, true)
	}
	f.Fuzz(func(t *testing.T, name, state, driver, opts, labels, recreate string, checkOnly, exists bool) {
		in := map[string]string{"VOLUMENAME": name, "STATE": state, "DRIVER": driver, "DRIVEROPTIONS": opts, "LABELS": labels, "RECREATE": recreate}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		vols := map[string]volume{}
		if exists {
			vols[strings.TrimSpace(name)] = volume{Driver: "local", Labels: map[string]string{"app": "web"}}
		}
		d := newDaemon(vols)
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "docker volume") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
		if !volumeName.MatchString(strings.TrimSpace(name)) && len(d.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.f.Calls)
		}
	})
}
