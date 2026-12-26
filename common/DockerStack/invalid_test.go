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
	file := composeFile(t)
	base := map[string]string{"NAME": "app", "STATE": "present", "COMPOSEFILES": file}
	w := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	cases := []struct {
		name string
		in   map[string]string
		want string
	}{
		{"name missing", w("NAME", ""), "name is required"},
		{"name spaces", w("NAME", "   "), "name is required"},
		{"name newline only", w("NAME", "\n"), "name is required"},
		{"name with a dot", w("NAME", "my.app"), "input name"},
		{"name ends with -", w("NAME", "app-"), "input name"},
		{"name with a slash", w("NAME", "../etc"), "input name"},
		{"name with a space", w("NAME", "my app"), "input name"},
		{"name too long", w("NAME", strings.Repeat("a", 64)), "input name"},
		{"state unknown", w("STATE", "started"), "input state"},
		{"state injection", w("STATE", "present;echo INJECTED"), "input state"},
		{"no compose", w("COMPOSEFILES", ""), "composeFiles or definition is required"},
		{"compose whitespace", w("COMPOSEFILES", " \n \n"), "composeFiles or definition is required"},
		{"definition whitespace", w("COMPOSEFILES", "", "DEFINITION", "  \n\t\n"), "composeFiles or definition is required"},
		{"compose missing file", w("COMPOSEFILES", "/no/such/stack.yml"), "input composeFiles"},
		{"compose relative missing", w("COMPOSEFILES", "stack.yml"), "input composeFiles"},
		{"compose dotdot", w("COMPOSEFILES", "../../../../etc/none.yml"), "input composeFiles"},
		{"compose root", w("COMPOSEFILES", "/"), "input composeFiles"},
		{"compose dash", w("COMPOSEFILES", "-c=/etc/passwd"), "input composeFiles"},
		{"compose control char", w("COMPOSEFILES", file+"\x01"), "input composeFiles"},
		{"compose dash in absent", w("STATE", "absent", "COMPOSEFILES", "--prune"), "input composeFiles"},
		{"prune yes", w("PRUNE", "yes"), "input prune"},
		{"auth 1", w("WITHREGISTRYAUTH", "1"), "input withRegistryAuth"},
		{"detach no", w("DETACH", "no"), "input detach"},
		{"resolve unknown", w("RESOLVEIMAGE", "sometimes"), "input resolveImage"},
		{"resolve injection", w("RESOLVEIMAGE", "always --prune"), "input resolveImage"},
		{"retries word", w("ABSENTRETRIES", "abc"), "input absentRetries"},
		{"retries negative", w("ABSENTRETRIES", "-1"), "input absentRetries"},
		{"retries huge", w("ABSENTRETRIES", strings.Repeat("9", 25)), "input absentRetries"},
		{"retries over max", w("ABSENTRETRIES", "1001"), "input absentRetries"},
		{"interval negative", w("ABSENTRETRIESINTERVAL", "-5"), "input absentRetriesInterval"},
		{"interval over max", w("ABSENTRETRIESINTERVAL", "3601"), "input absentRetriesInterval"},
		{"interval float", w("ABSENTRETRIESINTERVAL", "1.5"), "input absentRetriesInterval"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls on a socket", w("DOCKERHOST", "unix:///var/run/docker.sock", "VALIDATECERTS", "true"), "tcp://"},
		{"tls yes", w("TLS", "yes"), "input tls"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca relative missing", w("CAPATH", "ca.pem"), "input caPath"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", w("TIMEOUT", "-1"), "input timeout"},
		{"api version", w("APIVERSION", "v1.47"), "input apiVersion"},
		{"debug 1", w("DEBUG", "1"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, struct {
			name string
			in   map[string]string
			want string
		}{"name " + p, w("NAME", p), "input name"}, struct {
			name string
			in   map[string]string
			want string
		}{"compose " + p, w("COMPOSEFILES", p), "input composeFiles"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				d := newDaemon()
				r, _, err := try(t, d, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if r.Changed || len(d.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, d.f.Calls)
				}
			})
		}
	}
}
