// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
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
	base := map[string]string{"NAMES": "app:1.0", "TAG": "1.0", "PATH": filepath.Join(dir, "a.tar"), "FORCE": "false"}
	cases := []invalidCase{
		{"names missing", with(base, "NAMES", ""), "names is required"},
		{"names spaces", with(base, "NAMES", "   "), "names is required"},
		{"names newline only", with(base, "NAMES", "\n\n"), "names is required"},
		{"names commas only", with(base, "NAMES", " , ,"), "names is required"},
		{"names second bad", with(base, "NAMES", "app\nApp"), "input names"},
		{"names dotdot", with(base, "NAMES", "../app"), "input names"},
		{"names bad digest", with(base, "NAMES", "app@sha256:1"), "input names"},
		{"tag dash", with(base, "TAG", "-x"), "input tag"},
		{"path missing", with(base, "PATH", ""), "path is required"},
		{"path spaces", with(base, "PATH", "  "), "path is required"},
		{"path stdout", with(base, "PATH", "-"), "input path"},
		{"path a folder", with(base, "PATH", dir), "is a folder"},
		{"path root", with(base, "PATH", "/"), "is a folder"},
		{"path dotdot folder", with(base, "PATH", dir+"/.."), "is a folder"},
		{"path folder missing", with(base, "PATH", filepath.Join(dir, "none", "a.tar")), "does not exist"},
		{"path relative folder missing", with(base, "PATH", "none/a.tar"), "does not exist"},
		{"path device", with(base, "PATH", "/dev/null"), "not a plain file"},
		{"path newline", with(base, "PATH", "a\nb.tar"), "input path"},
		{"path control char", with(base, "PATH", "a\x01.tar"), "input path"},
		{"force yes", with(base, "FORCE", "yes"), "input force"},
		{"platform dash", with(base, "PLATFORM", "-x"), "input platform"},
		{"platform space", with(base, "PLATFORM", "linux amd64"), "input platform"},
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
		cases = append(cases, invalidCase{"names " + p, with(base, "NAMES", "app,"+p), "input names"},
			invalidCase{"platform " + p, with(base, "PLATFORM", p), "input platform"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				d := newDaemon(t, images())
				r, _, err := try(t, d, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if r.Changed || len(d.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, d.f.Calls)
				}
				if _, err := os.Stat(base["PATH"]); err == nil {
					t.Error("an archive was written")
				}
			})
		}
	}
}
