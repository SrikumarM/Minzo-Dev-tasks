// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "-x", "--x"}

// Every bad daemon input fails with an error naming it, before the docker CLI runs at all. The task has
// no input of its own: these are the shared daemon inputs.
func TestInvalid(t *testing.T) {
	type tc struct {
		in   map[string]string
		want string
	}
	cases := []tc{
		{map[string]string{"DOCKERHOST": "ssh://root@db"}, "ssh://"},
		{map[string]string{"DOCKERHOST": "http://db:2375"}, "dockerHost"},
		{map[string]string{"DOCKERHOST": "unix:///var/run/docker.sock", "VALIDATECERTS": "true"}, "tcp://"},
		{map[string]string{"TLS": "yes"}, "input tls"},
		{map[string]string{"VALIDATECERTS": "1"}, "input validateCerts"},
		{map[string]string{"CAPATH": "ca.pem"}, "input caPath"},
		{map[string]string{"CAPATH": "/"}, "input caPath"},
		{map[string]string{"CLIENTCERT": "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"}, "go together"},
		{map[string]string{"TIMEOUT": "abc"}, "input timeout"},
		{map[string]string{"TIMEOUT": "-1"}, "input timeout"},
		{map[string]string{"TIMEOUT": "86401"}, "input timeout"},
		{map[string]string{"APIVERSION": "v1.47"}, "input apiVersion"},
		{map[string]string{"DEBUG": "yes"}, "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, tc{map[string]string{"DOCKERHOST": p}, "dockerHost"}, tc{map[string]string{"APIVERSION": p}, "input apiVersion"})
	}
	for _, c := range cases {
		t.Run(c.want, func(t *testing.T) {
			f := fake("", stacks)
			_, err := try(t, f, c.in)
			if err == nil || !strings.Contains(err.Error(), c.want) || len(f.Calls) != 0 {
				t.Errorf("%q: error %v, want %q; calls %q", c.in, err, c.want, f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic and never a change, whatever the daemon inputs.
func FuzzInputs(f *testing.F) {
	for _, s := range append(injections, "", "tcp://h:2376", "unix:///var/run/docker.sock", "ssh://h") {
		f.Add(s, "auto", "60", "false")
	}
	f.Add("tcp://h:2376", "1.47", "abc", "true")
	f.Fuzz(func(t *testing.T, host, api, timeout, tls string) {
		if strings.ContainsRune(host+api+timeout+tls, 0) {
			return // an environment variable cannot hold a NUL byte
		}
		fk := fake("", stacks)
		try(t, fk, map[string]string{"DOCKERHOST": host, "APIVERSION": api, "TIMEOUT": timeout, "TLS": tls})
		if len(fk.Changes) != 0 {
			t.Fatalf("changes %q", fk.Changes)
		}
	})
}
