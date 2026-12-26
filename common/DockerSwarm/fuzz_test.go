// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a check-only run never reaches the CLI with a change; a failed run made no change
// unless the CLI itself failed; a bad state or token never reaches the CLI.
func FuzzInputs(f *testing.F) {
	for _, s := range [][7]string{
		{"present", "10.0.0.1", "", "10.20.0.0/16", "5", "", ""},
		{"join", "eth0", goodToken, "", "", "mgr1:2377,bad:2377", ""},
		{"remove", "", "", "", "", "", "w1"},
		{"absent", "", "", "", "", "", ""},
		{"started", "-x", "SWMTKN-1-x;echo", "10.0.0.0", "-1", "$(echo INJECTED)", "a/b"},
		{"join", "x\ny", "`x`", "x|y", "abc", "--x", "-x"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], s[6], false, true)
	}
	f.Fuzz(func(t *testing.T, state, addr, token, pool, history, remotes, node string, checkOnly, manager bool) {
		in := map[string]string{"STATE": state, "ADVERTISEADDR": addr, "JOINTOKEN": token, "DEFAULTADDRPOOL": pool,
			"TASKHISTORYRETENTIONLIMIT": history, "REMOTEADDRS": remotes, "NODEID": node}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		d := newDaemon("inactive", false)
		if manager {
			d = newDaemon("active", true)
		}
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "docker ") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
		st := strings.ToLower(strings.TrimSpace(state))
		if st != "" && st != "present" && st != "join" && st != "absent" && st != "remove" && st != "inspect" && len(d.f.Calls) > 0 {
			t.Fatalf("bad state %q reached the CLI: %q", state, d.f.Calls)
		}
		if st == "join" && !joinToken.MatchString(strings.TrimSpace(token)) && len(d.f.Calls) > 0 {
			t.Fatalf("bad token reached the CLI: %q", d.f.Calls)
		}
	})
}
