// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\x00y", "-x", "--x"}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]string
		want string
	}{
		{"containers yes", map[string]string{"CONTAINERS": "yes"}, "input containers"},
		{"images 1", map[string]string{"IMAGES": "1"}, "input images"},
		{"containersAll on", map[string]string{"CONTAINERSALL": "on"}, "input containersAll"},
		{"diskUsage word", map[string]string{"DISKUSAGE": "abc"}, "input diskUsage"},
		{"verboseOutput -1", map[string]string{"VERBOSEOUTPUT": "-1"}, "input verboseOutput"},
		{"filter without =", map[string]string{"CONTAINERS": "true", "CONTAINERSFILTERS": "running"}, "containersFilters line 1"},
		{"filter empty value", map[string]string{"IMAGESFILTERS": "dangling="}, "imagesFilters line 1"},
		{"filter empty key", map[string]string{"NETWORKSFILTERS": "=bridge"}, "networksFilters line 1"},
		{"filter dash key", map[string]string{"VOLUMESFILTERS": "dangling=true\n--all=x"}, "volumesFilters line 2"},
		{"filter key with space", map[string]string{"VOLUMESFILTERS": "dan gling=true"}, "volumesFilters line 1"},
		{"filter control char", map[string]string{"CONTAINERSFILTERS": "name=we\x01b"}, "control character"},
		{"filter CR inside", map[string]string{"CONTAINERSFILTERS": "name=a\rb"}, "control character"},
		{"host ssh", map[string]string{"DOCKERHOST": "ssh://root@db"}, "ssh://"},
		{"host http", map[string]string{"DOCKERHOST": "http://db:2375"}, "dockerHost"},
		{"ca dotdot", map[string]string{"VALIDATECERTS": "true", "CAPATH": "../../../../etc/none.pem"}, "input caPath"},
		{"timeout word", map[string]string{"TIMEOUT": "abc"}, "input timeout"},
		{"timeout huge", map[string]string{"TIMEOUT": strings.Repeat("9", 25)}, "input timeout"},
		{"api version", map[string]string{"APIVERSION": "v1.47"}, "input apiVersion"},
	}
	for _, p := range injections {
		cases = append(cases, struct {
			name string
			in   map[string]string
			want string
		}{"filter key " + p, map[string]string{"CONTAINERSFILTERS": p + "=x"}, "containersFilters"}, struct {
			name string
			in   map[string]string
			want string
		}{"bool " + p, map[string]string{"VOLUMES": p}, "input volumes"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, v := range c.in {
				if strings.ContainsRune(v, 0) {
					return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
				}
			}
			f := fake(infoJSON, psJSON)
			_, _, err := try(t, f, c.in)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one holding %q", err, c.want)
			}
			if len(f.Calls) != 0 {
				t.Errorf("calls %q", f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic, nothing changed; a filter reaches the CLI only as one --filter= argument.
func FuzzInputs(f *testing.F) {
	f.Add("true", "status=running\nlabel=app=web", "true", "dangling=true", "false")
	f.Add("yes", "running", "", "=x", "1")
	f.Add("true", "name=x;echo INJECTED", "true", "label=$(echo INJECTED)", "true")
	for _, p := range injections {
		f.Add(p, p+"="+p, p, p, p)
	}
	f.Fuzz(func(t *testing.T, containers, cFilters, volumes, vFilters, verbose string) {
		in := map[string]string{"CONTAINERS": containers, "CONTAINERSFILTERS": cFilters, "VOLUMES": volumes, "VOLUMESFILTERS": vFilters, "VERBOSEOUTPUT": verbose, "DISKUSAGE": "true"}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return
			}
		}
		d := fake(infoJSON, psJSON)
		_, _, err := try(t, d, in)
		if len(d.Changes) > 0 {
			t.Fatalf("changes %q", d.Changes)
		}
		if err != nil && len(d.Calls) > 0 && !strings.Contains(err.Error(), "docker") {
			t.Fatalf("input error %v after calls %q", err, d.Calls)
		}
		for _, a := range d.Last.Argv { // every filter is one --filter=key=value argument
			if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--filter=") && a != "--format" && a != "--no-trunc" && a != "--all" && a != "--verbose" {
				t.Fatalf("unexpected argument %q in %q", a, d.Last.Argv)
			}
		}
	})
}
