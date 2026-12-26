// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\x00y", "-x", "--x", "../etc", "/", "x y"}

type invalidCase struct {
	name string
	in   map[string]string
	want string
}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	base := map[string]string{"CONTAINERS": "true", "IMAGES": "true", "NETWORKS": "true", "VOLUMES": "true", "BUILDERCACHE": "true"}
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
		{"containers yes", w("CONTAINERS", "yes"), "input containers"},
		{"images 1", w("IMAGES", "1"), "input images"},
		{"networks on", w("NETWORKS", "on"), "input networks"},
		{"volumes injection", w("VOLUMES", "true;echo INJECTED"), "input volumes"},
		{"builderCache y", w("BUILDERCACHE", "y"), "input builderCache"},
		{"builderCacheAll yes", w("BUILDERCACHEALL", "yes"), "input builderCacheAll"},
		{"filter without =", w("CONTAINERSFILTERS", "until"), "containersFilters line 1"},
		{"filter empty value", w("CONTAINERSFILTERS", "label="), "containersFilters line 1"},
		{"filter empty key", w("NETWORKSFILTERS", "=x"), "networksFilters line 1"},
		{"filter unknown key", w("CONTAINERSFILTERS", "label=a\nstatus=running"), "containersFilters line 2"},
		{"filter dash key", w("IMAGESFILTERS", "--all=true"), "imagesFilters line 1"},
		{"filter until on volumes", w("VOLUMESFILTERS", "until=24h"), "volumesFilters line 1"},
		{"filter dangling yes", w("IMAGESFILTERS", "dangling=yes"), "imagesFilters line 1"},
		{"filter all 1", w("VOLUMESFILTERS", "all=1"), "volumesFilters line 1"},
		{"filter inuse maybe", w("BUILDERCACHEFILTERS", "inuse=maybe"), "builderCacheFilters line 1"},
		{"filter until word", w("CONTAINERSFILTERS", "until=yesterday"), "containersFilters line 1"},
		{"filter until negative", w("NETWORKSFILTERS", "until=-24h"), "networksFilters line 1"},
		{"filter until huge", w("CONTAINERSFILTERS", "until="+strings.Repeat("9", 30)), "containersFilters line 1"},
		{"filter value dash", w("CONTAINERSFILTERS", "label=-x"), "containersFilters line 1"},
		{"filter control char", w("IMAGESFILTERS", "label=a\x01b"), "control character"},
		{"filter until twice", w("CONTAINERSFILTERS", "until=24h\nuntil=48h"), "containersFilters line 2"},
		{"filter dangling twice", w("IMAGESFILTERS", "dangling=true\ndangling=false"), "imagesFilters line 2"},
		{"filter all twice", w("VOLUMESFILTERS", "all=true\nall=true"), "volumesFilters line 2"},
		{"builder until timestamp", w("BUILDERCACHEFILTERS", "until=2026-01-02"), "builderCacheFilters line 1"},
		{"filter CR inside", w("NETWORKSFILTERS", "label=a\rb"), "control character"},
		{"keep storage word", w("BUILDERCACHEKEEPSTORAGE", "lots"), "input builderCacheKeepStorage"},
		{"keep storage negative", w("BUILDERCACHEKEEPSTORAGE", "-1GB"), "input builderCacheKeepStorage"},
		{"keep storage injection", w("BUILDERCACHEKEEPSTORAGE", "1GB;echo INJECTED"), "input builderCacheKeepStorage"},
		{"keep storage unit", w("BUILDERCACHEKEEPSTORAGE", "10XB"), "input builderCacheKeepStorage"},
		{"nothing selected", map[string]string{"CONTAINERSFILTERS": "until=1h"}, "select at least one"},
		{"all false", map[string]string{"CONTAINERS": "false", "VOLUMES": "false"}, "select at least one"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", w("TIMEOUT", "-1"), "input timeout"},
		{"timeout huge", w("TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"api version", w("APIVERSION", "x"), "input apiVersion"},
		{"debug yes", w("DEBUG", "yes"), "input debug"},
	}
	for _, p := range injections {
		cases = append(cases, invalidCase{"filter key " + p, w("CONTAINERSFILTERS", p+"=x"), "containersFilters"})
		cases = append(cases, invalidCase{"keep storage " + p, w("BUILDERCACHEKEEPSTORAGE", p), "builderCacheKeepStorage"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				h := newHost()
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
