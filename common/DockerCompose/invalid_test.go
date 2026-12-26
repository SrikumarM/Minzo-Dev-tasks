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
	"x'y", `x"y`, "x\x00y", "-x", "--x"}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	dir := projectDir(t)
	empty := t.TempDir()
	file := filepath.Join(dir, "compose.yaml")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	base := map[string]string{"PROJECTSRC": dir, "STATE": "present", "SERVICES": "web"}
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
	type tc struct {
		name string
		in   map[string]string
		want string
	}
	cases := []tc{
		{"no project", w("PROJECTSRC", ""), "projectSrc is required"},
		{"project spaces", w("PROJECTSRC", "   "), "projectSrc is required"},
		{"project newline only", w("PROJECTSRC", "\n"), "projectSrc is required"},
		{"project missing", w("PROJECTSRC", filepath.Join(dir, "none")), "projectSrc"},
		{"project relative missing", w("PROJECTSRC", "no/such/folder"), "projectSrc"},
		{"project dotdot missing", w("PROJECTSRC", "../../../../no-such-folder"), "projectSrc"},
		{"project is a file", w("PROJECTSRC", file), "not an existing folder"},
		{"project root has no compose file", w("PROJECTSRC", "/"), "holds no compose.yaml"},
		{"project without compose file", w("PROJECTSRC", empty), "holds no compose.yaml"},
		{"project dir named compose.yaml", w("PROJECTSRC", filepath.Join(dir, "sub")), "holds no compose.yaml"},
		{"project dash", w("PROJECTSRC", "-x"), "projectSrc"},
		{"project line break", w("PROJECTSRC", dir+"\nx"), "projectSrc holds a control character"},
		{"check files yes", w("CHECKFILESEXISTING", "yes"), "input checkFilesExisting"},
		{"definition and src", w("DEFINITION", "services: {}", "PROJECTNAME", "p"), "definition goes without projectSrc"},
		{"definition and files", w("PROJECTSRC", "", "DEFINITION", "services: {}", "PROJECTNAME", "p", "FILES", "a.yml"), "definition goes without"},
		{"definition without name", w("PROJECTSRC", "", "DEFINITION", "services: {}"), "projectName is required"},
		{"name upper case", w("PROJECTNAME", "Proj"), "input projectName"},
		{"name dash first", w("PROJECTNAME", "-p"), "input projectName"},
		{"name space", w("PROJECTNAME", "my proj"), "input projectName"},
		{"name too long", w("PROJECTNAME", strings.Repeat("p", 256)), "input projectName"},
		{"file dash", w("FILES", "-f"), "input files"},
		{"file control char", w("FILES", "a\x01.yml"), "input files"},
		{"env file dash", w("ENVFILES", "--env"), "input envFiles"},
		{"env file CR", w("ENVFILES", "a\r.env"), "input envFiles"},
		{"service space", w("SERVICES", "my web"), "input services"},
		{"service dash", w("SERVICES", "-d"), "input services"},
		{"service slash", w("SERVICES", "../web"), "input services"},
		{"profile injection", w("PROFILES", "dev;echo INJECTED"), "input profiles"},
		{"scale without =", w("SCALE", "web"), "scale line 1"},
		{"scale word", w("SCALE", "web=abc"), "scale line 1"},
		{"scale negative", w("SCALE", "web=-1"), "scale line 1"},
		{"scale huge", w("SCALE", "web="+strings.Repeat("9", 25)), "scale line 1"},
		{"scale too many", w("SCALE", "web=10001"), "scale line 1"},
		{"scale bad service", w("SCALE", "db=1\n-web=1"), "scale line 2"},
		{"scale twice", w("SCALE", "web=1\nweb=2"), "service web twice"},
		{"state unknown", w("STATE", "started"), "input state"},
		{"state injection", w("STATE", "present;echo INJECTED"), "input state"},
		{"recreate unknown", w("RECREATE", "sometimes"), "input recreate"},
		{"pull unknown", w("PULL", "if-not-present"), "input pull"},
		{"build unknown", w("BUILD", "yes"), "input build"},
		{"remove images unknown", w("REMOVEIMAGES", "some"), "input removeImages"},
		{"dependencies yes", w("DEPENDENCIES", "yes"), "input dependencies"},
		{"renew 1", w("RENEWANONVOLUMES", "1"), "input renewAnonVolumes"},
		{"orphans on", w("REMOVEORPHANS", "on"), "input removeOrphans"},
		{"volumes y", w("REMOVEVOLUMES", "y"), "input removeVolumes"},
		{"wait yes", w("WAIT", "yes"), "input wait"},
		{"assume yes word", w("ASSUMEYES", "yes"), "input assumeYes"},
		{"ignore build yes", w("IGNOREBUILDEVENTS", "yes"), "input ignoreBuildEvents"},
		{"stop timeout word", w("STOPTIMEOUT", "abc"), "input stopTimeout"},
		{"stop timeout negative", w("STOPTIMEOUT", "-1"), "input stopTimeout"},
		{"stop timeout huge", w("STOPTIMEOUT", "86401"), "input stopTimeout"},
		{"wait timeout without wait", w("WAITTIMEOUT", "10"), "waitTimeout needs wait"},
		{"wait timeout word", w("WAIT", "true", "WAITTIMEOUT", "1m"), "input waitTimeout"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls on a socket", w("DOCKERHOST", "unix:///var/run/docker.sock", "VALIDATECERTS", "true"), "tcp://"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca missing", w("CAPATH", "../none.pem", "VALIDATECERTS", "true"), "input caPath"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout huge", w("TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"api version", w("APIVERSION", "v1.47"), "input apiVersion"},
		{"debug 1", w("DEBUG", "1"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, tc{"service " + p, w("SERVICES", p), "input services"},
			tc{"name " + p, w("PROJECTNAME", p), "input projectName"})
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

// The checkFilesExisting check can be turned off, and files replaces it.
func TestCheckFilesExisting(t *testing.T) {
	empty := t.TempDir()
	for _, in := range []map[string]string{{"PROJECTSRC": empty, "CHECKFILESEXISTING": "false"}, {"PROJECTSRC": empty, "FILES": "other.yml"}} {
		if _, _, err := try(t, newDaemon(), in, true); err != nil {
			t.Errorf("%v: %v", in, err)
		}
	}
}
