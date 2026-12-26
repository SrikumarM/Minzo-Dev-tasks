// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// FuzzInputs: no panic; a check-only run never reaches the CLI with a change, an error after changes is a
// CLI error, and an invalid name never reaches the CLI at all.
func FuzzInputs(f *testing.F) {
	for _, s := range [][8]string{
		{"web", "started", "nginx:1.27", "app=web", "8080:80", "- {name: app, aliases: [web]}", "- {type: bind, source: /srv, target: /d}", "{test: x, interval: 5s}"},
		{"web", "absent", "", "", "", "", "", ""},
		{"web", "stopped", "nginx:1.27", "a=b\na=c", "[::1]:53:53/udp", "- app\n- app", "- {target: rel}", "{test: NONE, retries: 1}"},
		{"a", "running", "-x", "=x", "0:80", "app", "{target: /a}", "- a"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", "--rm=x", "80-90:1-2", "- {name: '-x'}", "- {type: nfs}", "{test: [CMD]}"},
		{"web", "healthy", "nginx:1.27", "k=v", "127.0.0.1::80", "- {name: b, macAddress: zz}", "- {type: tmpfs, target: /t, tmpfsMode: 1777}", "{test: [CMD-SHELL, 'curl x']}"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], s[6], s[7], "", false, true)
	}
	f.Fuzz(func(t *testing.T, name, state, image, labels, ports, nets, mounts, health, command string, checkOnly, exists bool) {
		m := map[string]string{"NAME": name, "STATE": state, "IMAGE": image, "LABELS": labels, "PUBLISHEDPORTS": ports,
			"NETWORKS": nets, "MOUNTS": mounts, "HEALTHCHECK": health, "COMMAND": command}
		for _, v := range m {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		d := newDaemon()
		if exists {
			if _, err := d.create([]string{"--name=" + strings.TrimSpace(name), "--pull=never", "--", "nginx:1.27"}); err == nil {
				d.ctrs[strings.TrimSpace(name)]["State"].(map[string]any)["Running"] = true
			}
		}
		_, _, err := try(t, d, m, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if err != nil && len(d.f.Changes) > 0 && !strings.Contains(err.Error(), "docker ") && !strings.Contains(err.Error(), "exit code") {
			t.Fatalf("error %v after changes %q", err, d.f.Changes)
		}
		if !containerName.MatchString(strings.TrimSpace(name)) && len(d.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.f.Calls)
		}
	})
}
