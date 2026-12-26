// SPDX-License-Identifier: Apache-2.0

package main

import (
	"path/filepath"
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
	dir := t.TempDir()
	p := filepath.Join(dir, "images.tar")
	writeTar(t, p, false, []entry{{Config: id("a")[7:] + ".json", RepoTags: []string{"app:1"}}})
	base := map[string]string{"PATH": p}
	cases := []invalidCase{
		{"path missing", with(base, "PATH", ""), "path is required"},
		{"path spaces", with(base, "PATH", "   "), "path is required"},
		{"path newline only", with(base, "PATH", "\n"), "path is required"},
		{"path no such file", with(base, "PATH", filepath.Join(dir, "none.tar")), "input path"},
		{"path relative missing", with(base, "PATH", "images.tar"), "input path"},
		{"path dotdot missing", with(base, "PATH", "../../../../none.tar"), "input path"},
		{"path a folder", with(base, "PATH", dir), "not a file"},
		{"path root", with(base, "PATH", "/"), "not a file"},
		{"path device", with(base, "PATH", "/dev/null"), "not a file"},
		{"path newline inside", with(base, "PATH", p+"\nx"), "input path"},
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
	for _, x := range injections {
		cases = append(cases, invalidCase{"path " + x, with(base, "PATH", x), "input path"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				d := newDaemon(nil, map[string][]entry{p: {{Config: id("a"), RepoTags: []string{"app:1"}}}})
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
