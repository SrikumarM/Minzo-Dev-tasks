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

// FuzzInputs: no panic; a check-only run never reaches the CLI with a change, and a change only ever saves
// to the path given, with every name after --. The archive's content is fuzzed too.
func FuzzInputs(f *testing.F) {
	for _, s := range [][4]string{
		{"app:1.0\ndb", "1.0", "", `[{"Config":"` + strings.Repeat("a", 64) + `.json","RepoTags":["app:1.0"]}]`},
		{id("a"), "", "linux/amd64", ""},
		{"App", "-x", "--rm", "[{]"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", `[{"Config":"../../etc/passwd"}]`},
	} {
		f.Add(s[0], s[1], s[2], s[3], false, true)
	}
	f.Fuzz(func(t *testing.T, names, tag, platform, manifest string, checkOnly, exists bool) {
		in := map[string]string{"NAMES": names, "TAG": tag, "PLATFORM": platform}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		p := filepath.Join(t.TempDir(), "a.tar")
		if exists {
			writeRaw(t, p, manifest)
		}
		in["PATH"] = p
		d := newDaemon(t, images())
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		for _, c := range d.f.Changes {
			if !strings.HasPrefix(c, "image save --output="+p+" ") || !strings.Contains(c, " -- ") {
				t.Fatalf("unexpected change %q", c)
			}
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "save ") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
	})
}

// writeRaw writes a tar holding only manifest.json with the text given.
func writeRaw(t *testing.T, p, manifest string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "manifest.json", Mode: 0o644, Size: int64(len(manifest))})
	tw.Write([]byte(manifest))
	tw.Close()
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}
