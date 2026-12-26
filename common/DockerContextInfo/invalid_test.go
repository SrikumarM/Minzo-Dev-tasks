// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x"}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]string
		want string
	}{
		{"name and onlyCurrent", map[string]string{"NAME": "build", "ONLYCURRENT": "true"}, "cannot be used together"},
		{"onlyCurrent yes", map[string]string{"ONLYCURRENT": "yes"}, "input onlyCurrent"},
		{"name path", map[string]string{"NAME": "../build"}, "input name"},
		{"name root", map[string]string{"NAME": "/"}, "input name"},
		{"name space inside", map[string]string{"NAME": "my box"}, "input name"},
		{"name too long", map[string]string{"NAME": strings.Repeat("a", 256)}, "input name"},
		{"cliContext slash", map[string]string{"CLICONTEXT": "a/b"}, "input cliContext"},
	}
	for _, p := range injections {
		cases = append(cases, struct {
			name string
			in   map[string]string
			want string
		}{"name " + p, map[string]string{"NAME": p}, "input name"}, struct {
			name string
			in   map[string]string
			want string
		}{"cliContext " + p, map[string]string{"CLICONTEXT": p}, "input cliContext"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, v := range c.in {
				if strings.ContainsRune(v, 0) {
					return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
				}
			}
			f := fake()
			_, _, err := try(t, f, c.in)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one holding %q", err, c.want)
			}
			if len(f.Calls) != 0 {
				t.Errorf("calls %q", f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic, nothing changed, and a bad name never reaches the CLI.
func FuzzInputs(f *testing.F) {
	f.Add("build", "", "false")
	f.Add("", "lab", "true")
	f.Add("gone", "gone", "yes")
	for _, p := range injections {
		f.Add(p, p, p)
	}
	f.Fuzz(func(t *testing.T, name, cli, only string) {
		in := map[string]string{"NAME": name, "CLICONTEXT": cli, "ONLYCURRENT": only}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return
			}
		}
		d := fake()
		_, _, err := try(t, d, in)
		if len(d.Changes) > 0 {
			t.Fatalf("changes %q", d.Changes)
		}
		for _, v := range []string{name, cli} {
			if v = strings.TrimSpace(v); v != "" && !contextName.MatchString(v) && (err == nil || len(d.Calls) > 0) {
				t.Fatalf("bad name %q: %v, calls %q", v, err, d.Calls)
			}
		}
	})
}
