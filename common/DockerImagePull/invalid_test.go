// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x"}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	base := map[string]string{"NAME": "alpine", "TAG": "3.22", "PULL": "always"}
	conn := with(base, "NAME", "registry.example.com/app", "REGISTRY", "corp", "MZ_CONNECTION_REGISTRY_URL", "https://registry.example.com",
		"MZ_CONNECTION_REGISTRY_SCHEME", "basic", "MZ_CONNECTION_REGISTRY_DATA_USERNAME", "ci", "MZ_CONNECTION_REGISTRY_AUTH_PASSWORD", "s3cret")
	cases := []struct {
		name string
		in   map[string]string
		want string
	}{
		{"name missing", with(base, "NAME", ""), "name is required"},
		{"name spaces", with(base, "NAME", "   "), "name is required"},
		{"name newline only", with(base, "NAME", "\n"), "name is required"},
		{"name upper case", with(base, "NAME", "Alpine"), "input name"},
		{"name dotdot", with(base, "NAME", "../etc/passwd"), "input name"},
		{"name absolute path", with(base, "NAME", "/etc/passwd"), "input name"},
		{"name with a space", with(base, "NAME", "my image"), "input name"},
		{"name too long", with(base, "NAME", strings.Repeat("a", 256)), "input name"},
		{"name is an ID", with(base, "NAME", id("a")), "input name"},
		{"name bad digest", with(base, "NAME", "alpine@sha256:abc"), "input name"},
		{"tag dash", with(base, "TAG", "-x"), "input tag"},
		{"tag injection", with(base, "TAG", "1;echo INJECTED"), "input tag"},
		{"tag too long", with(base, "TAG", strings.Repeat("t", 129)), "input tag"},
		{"platform dash", with(base, "PLATFORM", "--rm"), "input platform"},
		{"platform space", with(base, "PLATFORM", "linux amd64"), "input platform"},
		{"platform four parts", with(base, "PLATFORM", "linux/arm/v7/x"), "input platform"},
		{"pull unknown", with(base, "PULL", "never"), "input pull"},
		{"pull injection", with(base, "PULL", "always;echo INJECTED"), "input pull"},
		{"diff yes", with(base, "DIFF", "yes"), "input diff"},
		{"connection without URL", with(conn, "MZ_CONNECTION_REGISTRY_URL", ""), "connection's URL"},
		{"connection URL with user", with(conn, "MZ_CONNECTION_REGISTRY_URL", "https://u:p@registry.example.com"), "connection's URL"},
		{"connection without username", with(conn, "MZ_CONNECTION_REGISTRY_DATA_USERNAME", ""), "no username and password"},
		{"connection without password", with(conn, "MZ_CONNECTION_REGISTRY_AUTH_PASSWORD", ""), "no username and password"},
		{"connection token scheme without token", with(conn, "MZ_CONNECTION_REGISTRY_SCHEME", "token"), "no username and password"},
		{"connection username newline", with(conn, "MZ_CONNECTION_REGISTRY_DATA_USERNAME", "ci\x01x"), "control character"},
		{"image on another registry", with(conn, "NAME", "alpine"), "not on registry.example.com"},
		{"registry over plain tcp", with(conn, "DOCKERHOST", "tcp://10.0.0.5:2375"), "input dockerHost names a network daemon without TLS"},
		{"registry over inherited plain tcp", with(conn, "DOCKER_HOST", "tcp://build-host:2375"), "DOCKER_HOST on the agent names a network daemon"},
		{"registry over inherited bare host", with(conn, "DOCKER_HOST", "build-host:2375"), "clear text"},
		{"host ssh", with(base, "DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", with(base, "DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"inherited ssh host", with(base, "DOCKER_HOST", "ssh://root@db"), "ssh://"},
		{"tls on a socket", with(base, "DOCKERHOST", "unix:///var/run/docker.sock", "VALIDATECERTS", "true"), "tcp://"},
		{"tls yes", with(base, "TLS", "yes"), "input tls"},
		{"cert without key", with(base, "CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca missing file", with(base, "CAPATH", "ca.pem"), "input caPath"},
		{"ca dotdot", with(base, "CAPATH", "../../../../etc/none.pem"), "input caPath"},
		{"ca root", with(base, "CAPATH", "/"), "input caPath"},
		{"timeout word", with(base, "TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", with(base, "TIMEOUT", "-1"), "input timeout"},
		{"timeout huge", with(base, "TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"api version", with(base, "APIVERSION", "v1.47"), "input apiVersion"},
		{"debug 1", with(base, "DEBUG", "1"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, struct {
			name string
			in   map[string]string
			want string
		}{"name " + p, with(base, "NAME", p), "input name"}, struct {
			name string
			in   map[string]string
			want string
		}{"platform " + p, with(base, "PLATFORM", p), "input platform"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				d := newDaemon(nil, map[string]imageref.Image{"alpine:3.22": amd})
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
