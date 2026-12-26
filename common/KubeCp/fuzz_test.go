// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a check-only run never copies, a failed run copied nothing unless the copy itself
// failed, and bad names never reach kubectl.
func FuzzInputs(f *testing.F) {
	for _, s := range [][6]string{
		{"ns1", "p1", "", "/tmp/f.txt", "", "to_pod"},
		{"ns1", "p1", "app", "/etc/app.conf", "", "from_pod"},
		{"ns1", "p1", "", "/tmp/new.yaml", "a: 1\n", ""},
		{"ns1", "p1", "", "/tmp", "a: 1\n", "to_pod"},
		{"Prod", "p1:x", "-c", "-C/", "x", "both"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", "/tmp/a\nb", "", "from_pod"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], true, false)
	}
	f.Fuzz(func(t *testing.T, ns, pod, container, remote, content, state string, useLocal, checkOnly bool) {
		_, file, _ := files(t)
		in := map[string]string{"NAMESPACE": ns, "POD": pod, "CONTAINER": container, "REMOTEPATH": remote, "CONTENT": content, "STATE": state}
		if useLocal {
			in["LOCALPATH"] = file
		}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		c := newCluster("app")
		_, _, err := try(t, c, in, checkOnly)
		if checkOnly && len(c.f.Changes) > 0 {
			t.Fatalf("a check-only run copied %q", c.f.Changes)
		}
		if err != nil && len(c.f.Changes) > 0 && !strings.Contains(err.Error(), "kubectl cp") {
			t.Fatalf("error %v after copies %q", err, c.f.Changes)
		}
		if (!dnsLabel.MatchString(strings.TrimSpace(ns)) || !dnsSubdomain.MatchString(strings.TrimSpace(pod))) && len(c.f.Calls) > 0 {
			t.Fatalf("bad names %q %q reached kubectl: %q", ns, pod, c.f.Calls)
		}
		if err == nil && !checkOnly && len(c.f.Changes) != map[bool]int{false: 1, true: 2}[in["CONTENT"] != "" && !useLocal] {
			t.Fatalf("a good run made %d copies", len(c.f.Changes))
		}
	})
}
