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
	base := map[string]string{"VOLUMENAME": "data", "STATE": "present", "RECREATE": "options-changed", "LABELS": "app=web"}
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
		{"name missing", w("VOLUMENAME", ""), "volumeName is required"},
		{"name spaces", w("VOLUMENAME", "   "), "volumeName is required"},
		{"name newline only", w("VOLUMENAME", "\n"), "volumeName is required"},
		{"name one character", w("VOLUMENAME", "a"), "volumeName"},
		{"name with a slash", w("VOLUMENAME", "../etc"), "volumeName"},
		{"name with a space", w("VOLUMENAME", "my data"), "volumeName"},
		{"name too long", w("VOLUMENAME", strings.Repeat("a", 256)), "volumeName"},
		{"state unknown", w("STATE", "started"), "input state"},
		{"state injection", w("STATE", "present;echo INJECTED"), "input state"},
		{"recreate unknown", w("RECREATE", "sometimes"), "input recreate"},
		{"diff yes", w("DIFF", "yes"), "input diff"},
		{"driver with a space", w("DRIVER", "my driver"), "input driver"},
		{"driver dash", w("DRIVER", "-x"), "input driver"},
		{"driver injection", w("DRIVER", "local;echo INJECTED"), "input driver"},
		{"option without =", w("DRIVEROPTIONS", "type"), "driverOptions line 1"},
		{"option empty key", w("DRIVEROPTIONS", "=nfs"), "driverOptions line 1"},
		{"option dash key", w("DRIVEROPTIONS", "type=nfs\n--rm=x"), "driverOptions line 2"},
		{"option twice", w("DRIVEROPTIONS", "type=nfs\ntype=tmpfs"), "key type twice"},
		{"option control char", w("DRIVEROPTIONS", "type=nf\x01s"), "control character"},
		{"label CR inside", w("LABELS", "a=b\rc"), "control character"},
		{"label without =", w("LABELS", "app"), "labels line 1"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls on a socket", w("DOCKERHOST", "unix:///var/run/docker.sock", "VALIDATECERTS", "true"), "tcp://"},
		{"tls yes", w("TLS", "yes"), "input tls"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca relative missing", w("CAPATH", "ca.pem"), "input caPath"},
		{"ca dotdot", w("CAPATH", "../../../../etc/none.pem"), "input caPath"},
		{"ca root", w("CAPATH", "/"), "input caPath"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", w("TIMEOUT", "-1"), "input timeout"},
		{"timeout huge", w("TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"api version", w("APIVERSION", "v1.47"), "input apiVersion"},
		{"debug 1", w("DEBUG", "1"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, struct {
			name string
			in   map[string]string
			want string
		}{"name " + p, w("VOLUMENAME", p), "volumeName"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				if strings.ContainsRune(strings.Join(mapValues(c.in), ""), 0) {
					return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
				}
				d := newDaemon(nil)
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

func mapValues(m map[string]string) []string {
	var v []string
	for _, s := range m {
		v = append(v, s)
	}
	return v
}
