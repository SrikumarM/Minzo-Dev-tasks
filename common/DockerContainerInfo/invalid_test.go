// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x", "../etc", "/", "x y"}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	cases := []struct{ name, key, value, want string }{
		{"name missing", "NAME", "", "name is required"},
		{"name spaces", "NAME", "   ", "name is required"},
		{"name newline only", "NAME", "\n", "name is required"},
		{"name too long", "NAME", strings.Repeat("a", 256), "input name"},
		{"host ssh", "DOCKERHOST", "ssh://root@db", "ssh://"},
		{"host http", "DOCKERHOST", "http://db:2375", "dockerHost"},
		{"tls yes", "TLS", "yes", "input tls"},
		{"ca missing", "CAPATH", "../../none.pem", "input caPath"},
		{"timeout word", "TIMEOUT", "abc", "input timeout"},
		{"timeout negative", "TIMEOUT", "-1", "input timeout"},
		{"timeout huge", "TIMEOUT", strings.Repeat("9", 25), "input timeout"},
		{"api version", "APIVERSION", "v1", "input apiVersion"},
		{"debug 1", "DEBUG", "1", "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, struct{ name, key, value, want string }{"name " + p, "NAME", p, "input name"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if strings.ContainsRune(c.value, 0) {
				return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
			}
			in := map[string]string{"NAME": "web", c.key: c.value}
			f := fakeDaemon(false)
			_, err := try(t, f, in)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one holding %q", err, c.want)
			}
			if len(f.Calls) != 0 {
				t.Errorf("calls %q", f.Calls)
			}
		})
	}
}
