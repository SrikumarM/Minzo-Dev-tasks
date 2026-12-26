// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
	"time"
)

// FuzzInputs: no panic; a check-only run never reaches the CLI with a change, a failed run made no
// change unless the CLI itself failed, and an invalid name never reaches the CLI at all.
func FuzzInputs(f *testing.F) {
	for _, s := range [][7]string{
		{"app", "present", "", "services:\n  web:\n    image: nginx:1\n", "always", "true", "0"},
		{"app", "absent", "", "", "", "", "3"},
		{"app", "", "FILE\nFILE", "", "never", "false", ""},
		{"app.", "started", "-c", "", "sometimes", "yes", "-1"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", "a\x00b", "always --prune", "1", "abc"},
		{"app", "Absent", "../../etc/passwd", "", "Changed", "TRUE", "99999"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], s[6], false, true)
	}
	f.Fuzz(func(t *testing.T, name, state, files, definition, resolve, prune, retries string, checkOnly, exists bool) {
		files = strings.ReplaceAll(files, "FILE", composeFile(t))
		in := map[string]string{"NAME": name, "STATE": state, "COMPOSEFILES": files, "DEFINITION": definition,
			"RESOLVEIMAGE": resolve, "PRUNE": prune, "ABSENTRETRIES": retries, "ABSENTRETRIESINTERVAL": "0"}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		sleep = func(time.Duration) {}
		defer func() { sleep = time.Sleep }()
		d := newDaemon()
		d.want = map[string]string{"app_web": spec("app_web", "nginx:1", 1)}
		d.config = config
		if exists {
			d.deployed()
		}
		d.rmLeaves = 1
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "docker stack") && !strings.Contains(err.Error(), "the stack ") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
		if n := strings.TrimSpace(name); (len(n) > 63 || !stackName.MatchString(n)) && len(d.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.f.Calls)
		}
	})
}
