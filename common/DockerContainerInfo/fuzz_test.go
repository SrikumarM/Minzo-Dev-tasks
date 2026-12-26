// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic, never a change, and an invalid name never reaches the CLI.
func FuzzInputs(f *testing.F) {
	for _, s := range [][3]string{{"web", "", ""}, {"db", "unix:///var/run/docker.sock", "30"}, {"x;echo INJECTED", "ssh://x", "-1"}, {"-x", "tcp://", "abc"}} {
		f.Add(s[0], s[1], s[2])
	}
	f.Fuzz(func(t *testing.T, name, host, timeout string) {
		in := map[string]string{"NAME": name, "DOCKERHOST": host, "TIMEOUT": timeout}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return
			}
		}
		d := fakeDaemon(false)
		_, _ = try(t, d, in)
		if len(d.Changes) > 0 {
			t.Fatalf("an info task changed %q", d.Changes)
		}
		if !containerName.MatchString(strings.TrimSpace(name)) && len(d.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.Calls)
		}
	})
}
