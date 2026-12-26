// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
)

// FuzzInputs: no panic; a check-only run never reaches the CLI with a change, invalid names never reach the CLI,
// and every change tags the source image's ID as a checked name.
func FuzzInputs(f *testing.F) {
	for _, s := range [][4]string{
		{"app", "1.0", "web\nregistry.example.com/team/web:2", "overwrite"},
		{"app:1.0", "", "web:1, web:2", "keep"},
		{id("a"), "x", "web", ""},
		{"App", "-x", "web@" + id("c"), "replace"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`\n-x", "keep;x"},
	} {
		f.Add(s[0], s[1], s[2], s[3], false, true)
	}
	f.Fuzz(func(t *testing.T, name, tag, repository, existing string, checkOnly, taken bool) {
		in := map[string]string{"NAME": name, "TAG": tag, "REPOSITORY": repository, "EXISTINGIMAGES": existing}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		imgs := map[string]imageref.Image{"app:1.0": app, "app:latest": app, "web:1.0": app}
		if taken {
			imgs["web:latest"] = other
		}
		d := newDaemon(imgs)
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if _, e := imageref.Full("name", strings.TrimSpace(name), strings.TrimSpace(tag)); e != nil && len(d.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.f.Calls)
		}
		for _, c := range d.f.Changes {
			target := strings.TrimPrefix(c, "image tag -- "+app.ID+" ")
			if target == c {
				t.Fatalf("unexpected change %q", c)
			}
			if _, e := imageref.Target("x", target, "latest"); e != nil {
				t.Fatalf("unchecked target %q", target)
			}
		}
		if err != nil && len(d.f.Changes) > 0 {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
	})
}
