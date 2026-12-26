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

type badCase struct {
	name string
	in   map[string]string
	want string
}

// badCases are the invalid inputs, each with what its error must hold.
func badCases(t testing.TB) []badCase {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	os.WriteFile(empty, nil, 0o600)
	big := filepath.Join(dir, "big")
	os.WriteFile(big, make([]byte, maxData), 0o600)
	base := map[string]string{"NAME": "db", "STATE": "present", "DATA": "pw", "LABELS": "app=web"}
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
	cases := []badCase{
		{"name missing", w("NAME", ""), "name is required"},
		{"name spaces", w("NAME", "   "), "name is required"},
		{"name newline only", w("NAME", "\n"), "name is required"},
		{"name ends with a dot", w("NAME", "db."), "input name"},
		{"name with a slash", w("NAME", "../etc"), "input name"},
		{"name with a space", w("NAME", "my db"), "input name"},
		{"name too long", w("NAME", strings.Repeat("a", 65)), "input name"},
		{"state unknown", w("STATE", "started"), "input state"},
		{"state injection", w("STATE", "present;echo INJECTED"), "input state"},
		{"no data", w("DATA", ""), "data or the input dataSrc is required"},
		{"data spaces only", w("DATA", "  \n "), "data or the input dataSrc is required"},
		{"data and dataSrc", w("DATASRC", "/etc/hostname"), "not both"},
		{"bad base64", w("DATAISB64", "true", "DATA", "not base64!"), "not valid base64"},
		{"base64 of nothing", w("DATAISB64", "true", "DATA", "===="), "input data"},
		{"base64 with dataSrc", w("DATA", "", "DATAISB64", "true", "DATASRC", empty), "dataIsB64 applies"},
		{"dataIsB64 yes", w("DATAISB64", "yes"), "input dataIsB64"},
		{"data too big", w("DATA", strings.Repeat("x", maxData)), "input data gives"},
		{"dataSrc relative", w("DATA", "", "DATASRC", "secret.txt"), "absolute path"},
		{"dataSrc dotdot", w("DATA", "", "DATASRC", "../../etc/passwd"), "absolute path"},
		{"dataSrc root", w("DATA", "", "DATASRC", "/"), "input dataSrc"},
		{"dataSrc missing", w("DATA", "", "DATASRC", filepath.Join(dir, "none")), "input dataSrc"},
		{"dataSrc newline", w("DATA", "", "DATASRC", "/etc/x\n/etc/y"), "one line"},
		{"dataSrc empty file", w("DATA", "", "DATASRC", empty), "dataSrc gives no data"},
		{"dataSrc too big", w("DATA", "", "DATASRC", big), "dataSrc gives"},
		{"label without =", w("LABELS", "app"), "labels line 1"},
		{"label dash key", w("LABELS", "a=b\n--rm=x"), "labels line 2"},
		{"label twice", w("LABELS", "a=b\na=c"), "key a twice"},
		{"label control char", w("LABELS", "a=b\rc"), "control character"},
		{"label hash key", w("LABELS", hashKey+"=x"), "task keeps itself"},
		{"label version key", w("LABELS", verKey+"=3"), "task keeps itself"},
		{"force yes", w("FORCE", "yes"), "input force"},
		{"rolling 1", w("ROLLINGVERSIONS", "1"), "input rollingVersions"},
		{"keep word", w("VERSIONSTOKEEP", "abc"), "input versionsToKeep"},
		{"keep -2", w("VERSIONSTOKEEP", "-2"), "input versionsToKeep"},
		{"keep huge", w("VERSIONSTOKEEP", strings.Repeat("9", 25)), "input versionsToKeep"},
		{"template unknown", w("TEMPLATEDRIVER", "jinja"), "input templateDriver"},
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
		cases = append(cases, badCase{"name " + p, w("NAME", p), "input name"},
			badCase{"template " + p, w("TEMPLATEDRIVER", p), "input templateDriver"})
	}
	return cases
}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	for _, c := range badCases(t) {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				s := newSwarm()
				r, _, err := try(t, s, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if r.Changed || len(s.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, s.f.Calls)
				}
			})
		}
	}
}
