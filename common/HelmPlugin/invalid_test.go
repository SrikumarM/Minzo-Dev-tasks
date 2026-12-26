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

// Every bad input fails with an error naming it, before helm runs at all.
func TestInvalid(t *testing.T) {
	keyring := filepath.Join(t.TempDir(), "keys.gpg")
	os.WriteFile(keyring, []byte("keys"), 0o600)
	archive := filepath.Join(t.TempDir(), "mzhello.tgz")
	os.WriteFile(archive, []byte("tgz"), 0o600)
	base := map[string]string{"PLUGINPATH": diffURL, "PLUGINNAME": "diff"}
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
		{"path missing", w("PLUGINPATH", ""), "pluginPath is required"},
		{"path spaces", w("PLUGINPATH", "  "), "pluginPath is required"},
		{"path newline only", w("PLUGINPATH", "\n"), "pluginPath is required"},
		{"path relative", w("PLUGINPATH", "plugins/diff"), "input pluginPath"},
		{"path dotdot", w("PLUGINPATH", "../../etc"), "input pluginPath"},
		{"path missing folder", w("PLUGINPATH", "/no/such/plugin"), "input pluginPath"},
		{"path ftp", w("PLUGINPATH", "ftp://h/x"), "input pluginPath"},
		{"path archive file", w("PLUGINPATH", archive), "path of a plugin folder"},
		{"path login", w("PLUGINPATH", "https://bob:pw@github.com/x/y"), "pluginPath holds a user name"},
		{"path url space", w("PLUGINPATH", "https://h/a b"), "input pluginPath"},
		{"path plain http", w("PLUGINPATH", "http://plugins.example.com/diff.tgz"), "is a plain http URL"},
		{"path plain HTTP", w("PLUGINPATH", "HTTP://github.com/x/y"), "is a plain http URL"},
		{"path http loopback-like name", w("PLUGINPATH", "http://127.0.0.1.example.com/x"), "is a plain http URL"},
		{"path ftp login", w("PLUGINPATH", "ftp://bob:pw@h/x"), "pluginPath holds a user name"}, // the password is not shown
		{"path login not parsed", w("PLUGINPATH", "https://bob:hunter2%zz@h/x"), "pluginPath holds a user name"},
		{"path login with ^", w("PLUGINPATH", "https://bob:hunter2^@h/x"), "pluginPath holds a user name"},
		{"path login after #", w("PLUGINPATH", "https://bob:hunter2#@h/x"), "pluginPath holds a user name"},
		{"name missing for absent", w("STATE", "absent", "PLUGINNAME", ""), "pluginName is required"},
		{"name missing for latest", w("STATE", "latest", "PLUGINNAME", " \n"), "pluginName is required"},
		{"name slash", w("PLUGINNAME", "a/b"), "input pluginName"},
		{"name too long", w("PLUGINNAME", strings.Repeat("a", 101)), "input pluginName"},
		{"version space", w("PLUGINVERSION", "1 2"), "input pluginVersion"},
		{"version dash", w("PLUGINVERSION", "-1"), "input pluginVersion"},
		{"state unknown", w("STATE", "installed"), "input state"},
		{"verify yes", w("VERIFY", "yes"), "input verify"},
		{"keyring with absent", w("STATE", "absent", "KEYRING", keyring), "keyring applies only when state is present"},
		{"version of a URL without name", w("PLUGINNAME", "", "PLUGINVERSION", "1.0.0"), "needs pluginName"},
		{"keyring missing", w("KEYRING", "/no/such/keyring"), "input keyring"},
		{"keyring folder", w("KEYRING", "/"), "input keyring"},
	}
	for _, p := range injections {
		cases = append(cases, tcase{"name " + p, w("PLUGINNAME", p), "input pluginName"},
			tcase{"path " + p, w("PLUGINPATH", p), "input pluginPath"},
			tcase{"version " + p, w("PLUGINVERSION", p), "input pluginVersion"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				h := newHelm(nil)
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
