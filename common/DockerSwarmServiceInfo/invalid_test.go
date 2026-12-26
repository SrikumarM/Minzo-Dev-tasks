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
	w := func(kv ...string) map[string]string {
		m := map[string]string{"NAME": "web"}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	cases := []invalidCase{
		{"name missing", w("NAME", ""), "name is required"},
		{"name spaces", w("NAME", "   "), "name is required"},
		{"name newline only", w("NAME", "\n"), "name is required"},
		{"name with a colon", w("NAME", "a:b"), "input name"},
		{"name path", w("NAME", "../etc"), "input name"},
		{"name root", w("NAME", "/"), "input name"},
		{"name space inside", w("NAME", "my web"), "input name"},
		{"name too long", w("NAME", strings.Repeat("a", 256)), "input name"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls yes", w("TLS", "yes"), "input tls"},
		{"tls on a socket", w("DOCKERHOST", "unix:///var/run/docker.sock", "VALIDATECERTS", "true"), "tcp://"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca dotdot", w("CAPATH", "../../../../etc/none.pem"), "input caPath"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", w("TIMEOUT", "-1"), "input timeout"},
		{"timeout huge", w("TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"api version", w("APIVERSION", "v1.47"), "input apiVersion"},
		{"debug 1", w("DEBUG", "1"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, invalidCase{"name " + p, w("NAME", p), "input name"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, v := range c.in {
				if strings.ContainsRune(v, 0) {
					return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
				}
			}
			f := fake("")
			_, err := try(t, f, c.in)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one holding %q", err, c.want)
			}
			if len(f.Calls) != 0 {
				t.Errorf("calls %q", f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic; an invalid name never reaches the CLI, and nothing is ever changed.
func FuzzInputs(f *testing.F) {
	f.Add("web", "", "")
	f.Add("k2l7", "", "")
	f.Add("other", "tcp://h:2376", "true")
	f.Add("a", "ssh://x", "yes")
	for _, p := range injections {
		f.Add(p, p, p)
	}
	f.Fuzz(func(t *testing.T, name, host, tls string) {
		in := map[string]string{"NAME": name, "DOCKERHOST": host, "TLS": tls}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return
			}
		}
		d := fake("")
		log, err := try(t, d, in)
		if len(d.Changes) > 0 || strings.Contains(log, "s3cr3t") {
			t.Fatalf("changes %q or env value in the log", d.Changes)
		}
		if !serviceName.MatchString(strings.TrimSpace(name)) && (err == nil || len(d.Calls) > 0) {
			t.Fatalf("invalid name %q: %v, calls %q", name, err, d.Calls)
		}
	})
}
