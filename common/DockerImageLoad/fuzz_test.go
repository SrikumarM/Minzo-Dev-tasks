// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzInputs: no panic on any path or archive content; a check-only run never reaches the CLI with a change,
// a change only ever loads the file given, and names read from the archive reach the CLI only after --.
func FuzzInputs(f *testing.F) {
	for _, s := range [][2]string{
		{"images.tar", `[{"Config":"` + strings.Repeat("a", 64) + `.json","RepoTags":["app:1.0"]}]`},
		{"images.tar", `[{"Config":"../../x","RepoTags":["--rm","x;echo INJECTED","$(echo INJECTED)"]}]`},
		{"-x", "[{]"},
		{"x;echo INJECTED", ""},
		{"images.tar", `[{"Config":"","RepoTags":null},{}]`},
	} {
		f.Add(s[0], s[1], false)
	}
	f.Fuzz(func(t *testing.T, name, manifest string, checkOnly bool) {
		if strings.ContainsRune(name, 0) {
			return // an environment variable cannot hold a NUL byte
		}
		dir := t.TempDir()
		p := filepath.Join(dir, "images.tar")
		var buf bytes.Buffer
		tw := tar.NewWriter(&buf)
		tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(manifest))})
		tw.Write([]byte(manifest))
		tw.Close()
		os.WriteFile(p, buf.Bytes(), 0o644)
		in := map[string]string{"PATH": filepath.Join(dir, name)}
		d := newDaemon(nil, map[string][]entry{p: nil})
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		for _, c := range d.f.Changes {
			if c != "image load --quiet --input="+p {
				t.Fatalf("unexpected change %q", c)
			}
		}
		for _, c := range d.f.Calls {
			if strings.HasPrefix(c, "image inspect") && !strings.HasPrefix(c, "image inspect -- ") {
				t.Fatalf("an archive name reached the CLI as an option: %q", c)
			}
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "load the images") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
	})
}
