// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x"}

// Every bad input fails with an error naming it, before helm runs at all.
func TestInvalid(t *testing.T) {
	base := map[string]string{"REPONAME": "stable", "REPOURL": "https://charts.example.com"}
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
	type tcase = struct {
		name string
		in   map[string]string
		want string
	}
	cases := []tcase{
		{"name missing", w("REPONAME", ""), "repoName is required"},
		{"name spaces", w("REPONAME", "  "), "repoName is required"},
		{"name newline only", w("REPONAME", "\n"), "repoName is required"},
		{"name slash", w("REPONAME", "a/b"), "input repoName"},
		{"name dotdot", w("REPONAME", ".."), "input repoName"},
		{"name too long", w("REPONAME", strings.Repeat("a", 101)), "input repoName"},
		{"url missing", w("REPOURL", ""), "repoUrl is required"},
		{"url whitespace", w("REPOURL", " \n "), "repoUrl is required"},
		{"url relative", w("REPOURL", "charts/x"), "input repoUrl"},
		{"url oci", w("REPOURL", "oci://r.example.com/charts"), "input repoUrl"},
		{"url file", w("REPOURL", "file:///etc"), "input repoUrl"},
		{"url with login", w("REPOURL", "https://bob:pw@charts.example.com"), "repoUrl holds a user name"},
		{"url ftp with login", w("REPOURL", "ftp://bob:pw@charts.example.com"), "repoUrl holds a user name"}, // the password is not shown
		{"url login not parsed", w("REPOURL", "https://bob:hunter2%zz@h"), "repoUrl holds a user name"},
		{"url login with ^", w("REPOURL", "https://bob:hunter2^@h"), "repoUrl holds a user name"},
		{"url login after #", w("REPOURL", "https://bob:hunter2#@h"), "repoUrl holds a user name"},
		{"url with space", w("REPOURL", "https://charts.example.com/a b"), "input repoUrl"},
		{"url not UTF-8", w("REPOURL", "http://\xa1"), "input repoUrl"}, // helm would list it changed, so no second run would match
		{"url injection", w("REPOURL", "https://h/$(echo INJECTED)\nx"), "input repoUrl"},
		{"state unknown", w("REPOSTATE", "latest"), "input repoState"},
		{"user without password", w("REPOUSERNAME", "bob"), "go together"},
		{"password without user", w("REPOPASSWORD", "pw"), "go together"},
		{"password newline", w("REPOUSERNAME", "bob", "REPOPASSWORD", "a\nb"), "repoPassword holds a control"},
		{"user newline", w("REPOUSERNAME", "b\nob", "REPOPASSWORD", "pw"), "repoUsername holds a control"},
		{"login over http", w("REPOURL", "http://charts.example.com", "REPOUSERNAME", "bob", "REPOPASSWORD", "pw"), "need an https repoUrl"},
		{"login over HTTP", w("REPOURL", "HTTP://127.0.0.2.example.com", "REPOUSERNAME", "bob", "REPOPASSWORD", "pw"), "need an https repoUrl"},
		{"forceUpdate yes", w("FORCEUPDATE", "yes"), "input forceUpdate"},
		{"passCredentials 1", w("PASSCREDENTIALS", "1"), "input passCredentials"},
		{"insecure maybe", w("INSECURESKIPTLSVERIFY", "maybe"), "input insecureSkipTlsVerify"},
	}
	for _, p := range injections {
		cases = append(cases, tcase{"name " + p, w("REPONAME", p), "input repoName"}, tcase{"url " + p, w("REPOURL", p), "input repoUrl"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				h := newHelm()
				r, _, err := try(t, h, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if r.Changed || len(h.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, h.f.Calls)
				}
			})
		}
	}
}
