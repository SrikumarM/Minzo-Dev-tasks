// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
)

// FuzzInputs: no panic; a failed run made no change after its error, a check-only run never reaches the CLI
// with a change, and a change only ever pulls the one reference the inputs name.
func FuzzInputs(f *testing.F) {
	for _, s := range [][5]string{
		{"alpine", "3.22", "", "always", ""},
		{"registry.example.com/team/app:1.0", "", "linux/amd64", "not_present", "corp"},
		{"alpine@" + id("d"), "", "", "", ""},
		{"Alpine", "-x", "--rm", "never", ""},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", "always;x", "corp"},
		{id("a"), "a\nb", "linux/arm/v7/x", "Not_Present", ""},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], false, true)
	}
	f.Fuzz(func(t *testing.T, name, tag, platform, pull, registry string, checkOnly, exists bool) {
		in := map[string]string{"NAME": name, "TAG": tag, "PLATFORM": platform, "PULL": pull, "REGISTRY": registry,
			"MZ_CONNECTION_REGISTRY_URL": "https://registry.example.com", "MZ_CONNECTION_REGISTRY_DATA_USERNAME": "ci", "MZ_CONNECTION_REGISTRY_AUTH_PASSWORD": "s3cret"}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		ref, refErr := imageref.Full("name", strings.TrimSpace(name), strings.TrimSpace(tag))
		local := map[string]imageref.Image{}
		if exists {
			local[ref] = amd
		}
		d := newDaemon(local, map[string]imageref.Image{ref: neu})
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if refErr != nil && len(d.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.f.Calls)
		}
		for _, c := range d.f.Changes {
			if !strings.HasPrefix(c, "image pull ") || !strings.HasSuffix(c, " -- "+ref) {
				t.Fatalf("unexpected change %q for %q", c, ref)
			}
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "pull the image") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
	})
}
