// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every bad input fails with an error naming it, before anything is written, and never shows a secret.
func TestInvalid(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config")
	base := map[string]string{"PATH": p, "CLUSTERS": clusters, "USERS": users, "CONTEXTS": contexts}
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
	cl := func(body string) string { return "- name: c\n  cluster: " + body }
	us := func(body string) string { return "- name: u\n  user: " + body }
	type tcase = struct {
		name string
		in   map[string]string
		want string
	}
	cases := []tcase{
		{"path missing", w("PATH", ""), "path is required"},
		{"path spaces", w("PATH", "   "), "path is required"},
		{"path newline only", w("PATH", "\n"), "path is required"},
		{"path relative", w("PATH", "config"), "input path"},
		{"path dot relative", w("PATH", "./config"), "input path"},
		{"path dotdot", w("PATH", dir+"/../x/config"), "input path"},
		{"path dotdot end", w("PATH", dir+"/a/.."), "input path"},
		{"path folder", w("PATH", dir), "input path"},
		{"path root", w("PATH", "/"), "input path"},
		{"path tilde user", w("PATH", "~root/config"), "input path"},
		{"path newline", w("PATH", p+"\nx"), "input path"},
		{"dest relative", w("DEST", "out/config"), "input dest"},
		{"dest folder", w("DEST", dir), "input dest"},
		{"dest injection", w("DEST", "$(echo INJECTED)"), "input dest"},
		{"currentContext newline", w("CURRENTCONTEXT", "a\nb"), "input currentContext"},
		{"currentContext unknown", w("CURRENTCONTEXT", "nope"), "input currentContext"},
		{"preferences list", w("PREFERENCES", "[a]"), "input preferences"},
		{"preferences bad yaml", w("PREFERENCES", "{a: 1"), "input preferences"},
		{"clusters mapping", w("CLUSTERS", "name: c"), "input clusters"},
		{"clusters bad yaml", w("CLUSTERS", "- name: c\n\tcluster: {}"), "input clusters"},
		{"clusters anchor", w("CLUSTERS", "- &a {name: c}"), "input clusters"},
		{"entry not mapping", w("CLUSTERS", "- c"), "input clusters entry 1"},
		{"entry no name", w("CLUSTERS", "- cluster: {server: 'https://h'}"), "has no name"},
		{"entry name number", w("CLUSTERS", "- name: 5\n  cluster: {server: 'https://h'}"), "name must be one line of text"},
		{"entry name empty", w("CLUSTERS", "- name: ''\n  cluster: {server: 'https://h'}"), "name must be one line"},
		{"entry name newline", w("CLUSTERS", "- name: \"a\\nb\"\n  cluster: {server: 'https://h'}"), "name must be one line"},
		{"entry twice", w("CLUSTERS", clusters+clusters), "given twice"},
		{"entry unknown key", w("CLUSTERS", "- name: c\n  server: https://h"), "has the key \"server\""},
		{"behavior unknown", w("CLUSTERS", "- name: c\n  behavior: delete"), "behavior must be"},
		{"no body", w("CLUSTERS", "- name: c"), "needs cluster"},
		{"body not mapping", w("CLUSTERS", cl("https://h")), "cluster must be a mapping"},
		{"cluster unknown key", w("CLUSTERS", cl("{server: 'https://h', insecure: true}")), "does not know"},
		{"cluster no server", w("CLUSTERS", cl("{tls-server-name: h}")), "needs cluster.server"},
		{"server not URL", w("CLUSTERS", cl("{server: h:6443}")), "cluster.server must be"},
		{"server ftp", w("CLUSTERS", cl("{server: 'ftp://h'}")), "cluster.server must be"},
		{"server with password", w("CLUSTERS", cl("{server: 'https://u:pw@h'}")), "cluster.server must be"},
		{"server injection", w("CLUSTERS", cl("{server: 'https://h $(echo INJECTED)'}")), "cluster.server must be"},
		{"ca data not base64", w("CLUSTERS", cl("{server: 'https://h', certificate-authority-data: 'not base64!'}")), "must be base64"},
		{"insecure text", w("CLUSTERS", cl("{server: 'https://h', insecure-skip-tls-verify: 'yes'}")), "must be true or false"},
		{"proxy-url bad", w("CLUSTERS", cl("{server: 'https://h', proxy-url: proxy}")), "proxy-url must be"},
		{"token number", w("USERS", us("{token: 0123}")), "user.token must be one line of text"},
		{"token newline", w("USERS", us("{token: \"a\\nb\"}")), "user.token must be"},
		{"token empty", w("USERS", us("{token: ''}")), "user.token must be"},
		{"exec text", w("USERS", us("{exec: aws}")), "user.exec must be a mapping"},
		{"user unknown key", w("USERS", us("{tokenFile: /x}")), "does not know"},
		{"token without space", w("USERS", us("{token:s3cret-token}")), "(not shown, as it may hold a secret), which this task does not know"},
		{"token without space, block", w("USERS", "- name: u\n  token:s3cret-token: 1"), "has the key (not shown"},
		{"context no user", w("CONTEXTS", "- name: x\n  context: {cluster: k3s}"), "needs context.user"},
		{"context replace no cluster", w("CONTEXTS", "- name: x\n  behavior: replace\n  context: {user: admin}"), "needs context.cluster"},
		{"context bool", w("CONTEXTS", "- name: x\n  context: {cluster: k3s, user: true}"), "context.user must be"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, log, err := try(t, c.in, false)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one holding %q", err, c.want)
			}
			if err != nil && strings.Contains(err.Error(), "s3cret-token") {
				t.Errorf("the error shows the token: %v", err)
			}
			if entries, _ := os.ReadDir(dir); len(entries) != 0 {
				t.Errorf("wrote %v\n%s", entries, log)
			}
		})
	}
	// A bad entry after a token: the token is masked before the error.
	_, log, err := try(t, w("USERS", "- name: a\n  user: {token: tok-1}\n- name: b\n  user: {bad: 1}"), false)
	if err == nil || !strings.Contains(log, "##mz[task.setsecret]tok-1\n") || strings.Contains(err.Error(), "tok-1") {
		t.Errorf("mask before error: %v\n%s", err, log)
	}
}

// FuzzInputs: no panic; an error writes nothing; a check-only run writes nothing; a real run that worked
// changes nothing the second time.
func FuzzInputs(f *testing.F) {
	for _, s := range [][5]string{
		{clusters, users, contexts, "k3s", ""},
		{"- {name: c, behavior: remove}", "- name: u\n  user: {exec: {command: x, env: [{name: A, value: b}]}}", "", "", "{colors: true}"},
		{"- name: c\n  cluster: {server: 'https://u:p@h'}", "- name: 5", "- x", "a\nb", "[1]"},
		{"{a: 1", "- &a b", "- name: x\n  context: {cluster: 1}", "$(echo INJECTED)", "x;y"},
		{"- name: a\n  behavior: replace\n  cluster: {server: 'https://h', ratio: 1.5}", "", "- name: a\n  context: {cluster: a, user: b}", "a", "{r: .inf}"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], false)
	}
	f.Fuzz(func(t *testing.T, cl, us, ctx, current, prefs string, checkOnly bool) {
		in := map[string]string{"CLUSTERS": cl, "USERS": us, "CONTEXTS": ctx, "CURRENTCONTEXT": current, "PREFERENCES": prefs}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		dir := t.TempDir()
		in["PATH"] = filepath.Join(dir, "config")
		r, _, err := try(t, in, checkOnly)
		entries, _ := os.ReadDir(dir)
		if (err != nil || checkOnly) && len(entries) != 0 {
			t.Fatalf("error %v / checkOnly %v, yet wrote %v", err, checkOnly, entries)
		}
		if err == nil && !checkOnly && r.Changed {
			if r, _, err := try(t, in, false); err != nil || r.Changed {
				t.Fatalf("second run: %v changed %v", err, r.Changed)
			}
		}
	})
}
