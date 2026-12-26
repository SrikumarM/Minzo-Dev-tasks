// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x"}

type invalidCase struct {
	name string
	in   map[string]string
	want string
}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	base := map[string]string{"NAME": "app"}
	cases := []invalidCase{
		{"name upper case", with(base, "NAME", "App"), "input name"},
		{"name second bad", with(base, "NAME", "app\n../x"), "input name"},
		{"name absolute", with(base, "NAME", "/etc/passwd"), "input name"},
		{"name wildcard", with(base, "NAME", "app*"), "input name"},
		{"name bad digest", with(base, "NAME", "app@sha256:1"), "input name"},
		{"name too long", with(base, "NAME", strings.Repeat("a", 256)), "input name"},
		{"host ssh", with(base, "DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", with(base, "DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls on a socket", with(base, "DOCKERHOST", "unix:///var/run/docker.sock", "VALIDATECERTS", "true"), "tcp://"},
		{"tls yes", with(base, "TLS", "yes"), "input tls"},
		{"cert without key", with(base, "CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca missing file", with(base, "CAPATH", "ca.pem", "VALIDATECERTS", "true"), "input caPath"},
		{"timeout word", with(base, "TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", with(base, "TIMEOUT", "-1"), "input timeout"},
		{"timeout huge", with(base, "TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"api version", with(base, "APIVERSION", "v1.47"), "input apiVersion"},
		{"debug 1", with(base, "DEBUG", "1"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, invalidCase{"name " + p, with(base, "NAME", "app,"+p), "input name"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, v := range c.in {
				if strings.ContainsRune(v, 0) {
					return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
				}
			}
			d := newDaemon()
			if _, err := try(t, d, c.in); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one holding %q", err, c.want)
			}
			if len(d.f.Calls) != 0 {
				t.Errorf("calls %q", d.f.Calls)
			}
		})
	}
}
