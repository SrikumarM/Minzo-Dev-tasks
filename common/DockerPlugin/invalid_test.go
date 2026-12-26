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
	base := map[string]string{"PLUGINNAME": "vieux/sshfs", "STATE": "present", "PLUGINOPTIONS": "DEBUG=1"}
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
		{"name missing", w("PLUGINNAME", ""), "pluginName is required"},
		{"name spaces", w("PLUGINNAME", "   "), "pluginName is required"},
		{"name newline only", w("PLUGINNAME", "\n"), "pluginName is required"},
		{"name with a space", w("PLUGINNAME", "vieux sshfs"), "input pluginName"},
		{"name too long", w("PLUGINNAME", strings.Repeat("a", 256)), "input pluginName"},
		{"name relative path", w("PLUGINNAME", "../x"), "input pluginName"},
		{"name root", w("PLUGINNAME", "/"), "input pluginName"},
		{"alias with a space", w("ALIAS", "my plugin"), "input alias"},
		{"alias digest", w("ALIAS", "x@sha256:ab"), "input alias"},
		{"digest without alias", w("PLUGINNAME", "vieux/sshfs@sha256:ab"), "give an alias"},
		{"state unknown", w("STATE", "started"), "input state"},
		{"state injection", w("STATE", "enable;echo INJECTED"), "input state"},
		{"option without =", w("PLUGINOPTIONS", "DEBUG"), "pluginOptions line 1"},
		{"option empty key", w("PLUGINOPTIONS", "=1"), "pluginOptions line 1"},
		{"option dash key", w("PLUGINOPTIONS", "A=1\n--rm=x"), "pluginOptions line 2"},
		{"option twice", w("PLUGINOPTIONS", "A=1\nA=2"), "key A twice"},
		{"option control char", w("PLUGINOPTIONS", "A=1\x01"), "control character"},
		{"option not UTF-8", w("PLUGINOPTIONS", "A=x\xffy"), "sets A to a value that is not valid UTF-8"},
		{"option mount source", w("PLUGINOPTIONS", "mymount.source=/data"), "not a setting name"},
		{"option digit key", w("PLUGINOPTIONS", "1A=x"), "not a setting name"},
		{"forceRemove yes", w("FORCEREMOVE", "yes"), "input forceRemove"},
		{"grant 1", w("GRANTALLPERMISSIONS", "1"), "input grantAllPermissions"},
		{"diff yes", w("DIFF", "yes"), "input diff"},
		{"enableTimeout word", w("ENABLETIMEOUT", "abc"), "input enableTimeout"},
		{"enableTimeout negative", w("ENABLETIMEOUT", "-1"), "input enableTimeout"},
		{"enableTimeout too big", w("ENABLETIMEOUT", "86401"), "input enableTimeout"},
		{"enableTimeout huge", w("ENABLETIMEOUT", strings.Repeat("9", 25)), "input enableTimeout"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls on a socket", w("DOCKERHOST", "unix:///var/run/docker.sock", "VALIDATECERTS", "true"), "tcp://"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca relative missing", w("CAPATH", "ca.pem"), "input caPath"},
		{"timeout negative", w("TIMEOUT", "-1"), "input timeout"},
		{"api version", w("APIVERSION", "v1.47"), "input apiVersion"},
		{"debug 1", w("DEBUG", "1"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, struct {
			name string
			in   map[string]string
			want string
		}{"name " + p, w("PLUGINNAME", p), "input pluginName"}, struct {
			name string
			in   map[string]string
			want string
		}{"alias " + p, w("ALIAS", p), "input alias"})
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
