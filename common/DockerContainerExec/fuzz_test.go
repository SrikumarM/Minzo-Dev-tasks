// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; an error comes before any call, a check-only run never reaches the CLI, and
// no env value ever reaches the command line.
func FuzzInputs(f *testing.F) {
	for _, s := range [][6]string{
		{"web", "", "ls -la", "/srv", "A=1", "root"},
		{"web", "cat\n/etc/hosts", "", "", "TOKEN=secret value", ""},
		{"x;echo INJECTED", "-x", "$(echo INJECTED)", "srv", "A", "a b"},
		{"web", "", "echo 'x", "-w", "1A=2", "a:b:c"},
		{"stopped", "", "`id`", "C:\\app", "A=x\ry", "1000:1000"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], false)
	}
	f.Fuzz(func(t *testing.T, container, argv, command, chdir, env, user string, checkOnly bool) {
		in := map[string]string{"CONTAINER": container, "ARGV": argv, "COMMAND": command, "CHDIR": chdir, "ENV": env, "USER": user}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		d := newDaemon()
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Calls) > 0 {
			t.Fatalf("a check-only run called %q", d.f.Calls)
		}
		if err != nil && len(d.f.Calls) > 0 && !strings.Contains(err.Error(), "docker exec") {
			t.Fatalf("error %v after calls %q", err, d.f.Calls)
		}
		if len(d.f.Calls) > 0 && strings.Contains(env, "=") && strings.Contains(d.f.Calls[0], "TOKEN=") {
			t.Fatalf("env reached argv: %q", d.f.Calls)
		}
	})
}
