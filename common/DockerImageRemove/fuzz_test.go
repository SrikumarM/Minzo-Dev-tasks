// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
)

// FuzzInputs: no panic; a check-only run never reaches the CLI with a change, an invalid name never reaches
// the CLI, and a change only ever removes the one reference the inputs name.
func FuzzInputs(f *testing.F) {
	for _, s := range [][4]string{
		{"app", "1.0", "false", "true"},
		{id("a"), "", "true", ""},
		{"app@" + id("d"), "", "", "false"},
		{"App", "-x", "yes", "0"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", "--x"},
	} {
		f.Add(s[0], s[1], s[2], s[3], false)
	}
	f.Fuzz(func(t *testing.T, name, tag, force, prune string, checkOnly bool) {
		in := map[string]string{"NAME": name, "TAG": tag, "FORCE": force, "PRUNE": prune}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		ref, refErr := imageref.Full("name", strings.TrimSpace(name), strings.TrimSpace(tag))
		d := newDaemon(map[string][]string{id("a"): {"app:1.0", "app:latest"}})
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if refErr != nil && len(d.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.f.Calls)
		}
		for _, c := range d.f.Changes {
			if !strings.HasPrefix(c, "image rm ") || !strings.HasSuffix(c, " -- "+ref) {
				t.Fatalf("unexpected change %q for %q", c, ref)
			}
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "remove the image") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
	})
}
