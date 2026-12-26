// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; the task never changes anything, and a name reaches the CLI only after --.
func FuzzInputs(f *testing.F) {
	for _, s := range []string{"", "app", "app:1.0\nalpine:3.22", id("a"), "App", "x;echo INJECTED", "-x,--rm", "app@sha256:1"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, name string) {
		if strings.ContainsRune(name, 0) {
			return // an environment variable cannot hold a NUL byte
		}
		d := newDaemon()
		try(t, d, map[string]string{"NAME": name})
		if len(d.f.Changes) > 0 {
			t.Fatalf("an info run changed %q", d.f.Changes)
		}
		for _, c := range d.f.Calls {
			if c != "image ls --quiet --no-trunc" && !strings.HasPrefix(c, "image inspect -- ") {
				t.Fatalf("unexpected call %q", c)
			}
		}
	})
}
