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

type invalidCase struct {
	name string
	in   map[string]string
	want string
}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	base := map[string]string{"NAME": "app", "TAG": "1.0", "REPOSITORY": "web", "EXISTINGIMAGES": "overwrite"}
	cases := []invalidCase{
		{"name missing", with(base, "NAME", ""), "name is required"},
		{"name spaces", with(base, "NAME", "   "), "name is required"},
		{"name newline only", with(base, "NAME", "\n"), "name is required"},
		{"name upper case", with(base, "NAME", "App"), "input name"},
		{"name dotdot", with(base, "NAME", "../app"), "input name"},
		{"name absolute", with(base, "NAME", "/app"), "input name"},
		{"name bad digest", with(base, "NAME", "app@sha256:abc"), "input name"},
		{"tag dash", with(base, "TAG", "-x"), "input tag"},
		{"tag huge", with(base, "TAG", strings.Repeat("t", 200)), "input tag"},
		{"repository missing", with(base, "REPOSITORY", ""), "repository is required"},
		{"repository only commas", with(base, "REPOSITORY", " , \n,"), "repository is required"},
		{"repository digest", with(base, "REPOSITORY", "web@"+id("c")), "input repository"},
		{"repository ID", with(base, "REPOSITORY", id("c")), "input repository"},
		{"repository second bad", with(base, "REPOSITORY", "web\nWeb"), "input repository"},
		{"repository space", with(base, "REPOSITORY", "my web"), "input repository"},
		{"repository bad tag", with(base, "REPOSITORY", "web:-x"), "input repository"},
		{"existingImages unknown", with(base, "EXISTINGIMAGES", "replace"), "input existingImages"},
		{"diff yes", with(base, "DIFF", "yes"), "input diff"},
		{"host ssh", with(base, "DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", with(base, "DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls on a socket", with(base, "DOCKERHOST", "unix:///var/run/docker.sock", "VALIDATECERTS", "true"), "tcp://"},
		{"tls yes", with(base, "TLS", "yes"), "input tls"},
		{"cert without key", with(base, "CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca missing file", with(base, "CAPATH", "ca.pem", "VALIDATECERTS", "true"), "input caPath"},
		{"ca root", with(base, "CAPATH", "/", "VALIDATECERTS", "true"), "input caPath"},
		{"timeout word", with(base, "TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", with(base, "TIMEOUT", "-1"), "input timeout"},
		{"timeout huge", with(base, "TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"api version", with(base, "APIVERSION", "v1.47"), "input apiVersion"},
		{"debug 1", with(base, "DEBUG", "1"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, invalidCase{"name " + p, with(base, "NAME", p), "input name"},
			invalidCase{"repository " + p, with(base, "REPOSITORY", "ok,"+p), "input repository"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				d := newDaemon(map[string]imageref.Image{"app:1.0": app})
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
