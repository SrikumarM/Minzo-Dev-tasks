// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; nothing selected means no call at all; only selected kinds are pruned; a
// check-only run prunes nothing; and an error comes before any prune or from the CLI.
func FuzzInputs(f *testing.F) {
	for _, s := range []struct {
		sel               uint8
		cf, imf, vf, keep string
	}{
		{1, "until=24h\nlabel=app=web", "", "", ""},
		{2, "", "dangling=false", "", ""},
		{8, "", "", "all=true", ""},
		{31, "label!=keep", "until=2026-01-02", "label=x", "10GB"},
		{0, "until=24h", "", "", ""},
		{31, "status=running", "dangling=yes", "until=1h", "-1"},
		{17, "x;echo INJECTED=1", "$(echo INJECTED)=x", "--all=true", "1GB;echo INJECTED"},
	} {
		f.Add(s.sel, s.cf, s.imf, s.vf, s.keep, false)
	}
	f.Fuzz(func(t *testing.T, sel uint8, containersFilters, imagesFilters, volumesFilters, keep string, checkOnly bool) {
		in := map[string]string{"CONTAINERSFILTERS": containersFilters, "IMAGESFILTERS": imagesFilters, "VOLUMESFILTERS": volumesFilters, "BUILDERCACHEKEEPSTORAGE": keep}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		objects := []string{"container", "image", "network", "volume", "builder"}
		for i, k := range []string{"CONTAINERS", "IMAGES", "NETWORKS", "VOLUMES", "BUILDERCACHE"} {
			if sel&(1<<i) != 0 {
				in[k] = "true"
			}
		}
		h := newHost()
		_, _, err := try(t, h, in, checkOnly)
		if sel&31 == 0 && len(h.f.Calls) > 0 {
			t.Fatalf("nothing selected, yet calls %q", h.f.Calls)
		}
		if checkOnly && len(h.f.Changes) > 0 {
			t.Fatalf("a check-only run pruned %q", h.f.Changes)
		}
		for _, c := range h.f.Changes {
			i := 0
			for i < len(objects) && !strings.HasPrefix(c, objects[i]+" prune ") {
				i++
			}
			if i == len(objects) || sel&(1<<i) == 0 {
				t.Fatalf("pruned %q, not selected (sel %d)", c, sel)
			}
		}
		if err != nil && len(h.f.Calls) > 0 && !strings.Contains(err.Error(), "docker ") {
			t.Fatalf("error %v after calls %q", err, h.f.Calls)
		}
	})
}
