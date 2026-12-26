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
	type tc struct {
		in   map[string]string
		want string
	}
	cases := []tc{
		{map[string]string{"NAME": ""}, "name is required"},
		{map[string]string{"NAME": "  \n "}, "name is required"},
		{map[string]string{"NAME": "my.app"}, "input name"},
		{map[string]string{"NAME": strings.Repeat("a", 64)}, "input name"},
		{map[string]string{"NAME": "../etc"}, "input name"},
		{map[string]string{"NAME": "app-"}, "input name"},
		{map[string]string{"NAME": "app", "DOCKERHOST": "ssh://root@db"}, "ssh://"},
		{map[string]string{"NAME": "app", "TLS": "yes"}, "input tls"},
		{map[string]string{"NAME": "app", "TIMEOUT": "-1"}, "input timeout"},
		{map[string]string{"NAME": "app", "TIMEOUT": "abc"}, "input timeout"},
		{map[string]string{"NAME": "app", "TIMEOUT": strings.Repeat("9", 25)}, "input timeout"},
		{map[string]string{"NAME": "app", "APIVERSION": "latest"}, "input apiVersion"},
		{map[string]string{"NAME": "app", "DEBUG": "on"}, "input debug"},
		{map[string]string{"NAME": "app", "CLIENTKEY": "-----BEGIN PRIVATE KEY-----\nx\n-----END PRIVATE KEY-----"}, "go together"},
	}
	for _, p := range injections {
		cases = append(cases, tc{map[string]string{"NAME": p}, "input name"})
	}
	for _, c := range cases {
		t.Run(c.want, func(t *testing.T) {
			if strings.ContainsRune(c.in["NAME"], 0) {
				return // an environment variable cannot hold a NUL byte
			}
			f := fake("")
			_, err := try(t, f, c.in)
			if err == nil || !strings.Contains(err.Error(), c.want) || len(f.Calls) != 0 {
				t.Errorf("%q: error %v, want %q; calls %q", c.in, err, c.want, f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic, never a change, and an invalid name never reaches the CLI.
func FuzzInputs(f *testing.F) {
	for _, s := range append(injections, "app", "gone", "my.app", "app-", "a_b-c", "\n") {
		f.Add(s, "", "60")
	}
	f.Add("app", "tcp://h:2376", "abc")
	f.Fuzz(func(t *testing.T, name, host, timeout string) {
		if strings.ContainsRune(name+host+timeout, 0) {
			return // an environment variable cannot hold a NUL byte
		}
		fk := fake("")
		try(t, fk, map[string]string{"NAME": name, "DOCKERHOST": host, "TIMEOUT": timeout})
		if len(fk.Changes) != 0 {
			t.Fatalf("changes %q", fk.Changes)
		}
		if n := strings.TrimSpace(name); (len(n) > 63 || !stackName.MatchString(n)) && len(fk.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, fk.Calls)
		}
	})
}
