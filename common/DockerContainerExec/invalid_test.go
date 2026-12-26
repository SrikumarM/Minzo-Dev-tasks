// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x", "../etc", "/", "x y"}

type invalidCase struct {
	name string
	in   map[string]string
	want string
}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	base := map[string]string{"CONTAINER": "web", "COMMAND": "id"}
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
	cases := []invalidCase{
		{"container missing", w("CONTAINER", ""), "container is required"},
		{"container spaces", w("CONTAINER", "  "), "container is required"},
		{"container newline", w("CONTAINER", "\n"), "container is required"},
		{"container too long", w("CONTAINER", strings.Repeat("a", 256)), "input container"},
		{"no command", w("COMMAND", ""), "argv or the input command is required"},
		{"command whitespace", w("COMMAND", " \n "), "argv or the input command is required"},
		{"both", w("ARGV", "id"), "not both"},
		{"command two lines", w("COMMAND", "id\nrm -rf /"), "input command must be one line"},
		{"command unclosed", w("COMMAND", "echo 'x"), "input command"},
		{"command dash", w("COMMAND", "-x id"), "input command"},
		{"command empty program", w("COMMAND", "'' id"), "input command"},
		{"argv dash", w("COMMAND", "", "ARGV", "--privileged\nid"), "input argv"},
		{"chdir relative", w("CHDIR", "srv"), "input chdir"},
		{"chdir dash", w("CHDIR", "-w"), "input chdir"},
		{"chdir newline", w("CHDIR", "/a\n/b"), "input chdir"},
		{"chdir tab", w("CHDIR", "/a\tb"), "input chdir"},
		{"user space", w("USER", "root x"), "input user"},
		{"user dash", w("USER", "-u"), "input user"},
		{"user two colons", w("USER", "a:b:c"), "input user"},
		{"env without =", w("ENV", "TOKEN"), "input env line 1"},
		{"env bad name", w("ENV", "A=1\n1X=2"), "input env line 2"},
		{"env dash name", w("ENV", "-e=1"), "input env line 1"},
		{"env space in name", w("ENV", "A B=1"), "input env line 1"},
		{"env CR in value", w("ENV", "A=x\ry"), "input env line 1 (A)"},
		{"env twice", w("ENV", "A=1\nA=2"), "A twice"},
		{"env value not UTF-8", w("ENV", "A=x\xffy"), "input env line 1 (A): the value is not valid UTF-8"},
		{"stdin with detach", w("STDIN", "x", "DETACH", "true"), "input stdin"},
		{"stdin with tty", w("STDIN", "x", "TTY", "true"), "input stdin"},
		{"tty yes", w("TTY", "yes"), "input tty"},
		{"detach 1", w("DETACH", "1"), "input detach"},
		{"stdinAddNewline no", w("STDINADDNEWLINE", "no"), "input stdinAddNewline"},
		{"stripEmptyEnds on", w("STRIPEMPTYENDS", "on"), "input stripEmptyEnds"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls on a socket", w("DOCKERHOST", "unix:///var/run/docker.sock", "VALIDATECERTS", "true"), "tcp://"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca dotdot", w("CAPATH", "../../none.pem"), "input caPath"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", w("TIMEOUT", "-1"), "input timeout"},
		{"timeout huge", w("TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"api version", w("APIVERSION", "latest"), "input apiVersion"},
		{"debug 1", w("DEBUG", "1"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, invalidCase{"container " + p, w("CONTAINER", p), "input container"})
		if strings.ContainsAny(p, "\n\x00") || strings.HasPrefix(p, "-") || strings.Contains(p, " ") {
			cases = append(cases, invalidCase{"user " + p, w("USER", p), "input user"})
		}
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

// Shell markers in a command or argv reach the program as plain words: no shell runs them.
func TestInjectionIsPlainText(t *testing.T) {
	d := newDaemon()
	if _, _, err := try(t, d, map[string]string{"CONTAINER": "web", "ARGV": "echo\nx;echo INJECTED\n$(echo INJECTED)"}, false); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Last.Argv[len(d.f.Last.Argv)-2:]; got[0] != "x;echo INJECTED" || got[1] != "$(echo INJECTED)" {
		t.Errorf("argv %q", d.f.Last.Argv)
	}
}
