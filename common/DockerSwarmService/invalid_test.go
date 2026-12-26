// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x"}

type invalidCase struct {
	name string
	in   map[string]string
	want string
}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	w := func(kv ...string) map[string]string {
		m := map[string]string{"NAME": "app", "IMAGE": "nginx:1.27", "LABELS": "team=web"}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	cases := []invalidCase{
		{"name missing", w("NAME", ""), "name is required"},
		{"name spaces", w("NAME", "   "), "name is required"},
		{"name newline only", w("NAME", "\n"), "name is required"},
		{"name path", w("NAME", "../etc"), "input name"},
		{"name root", w("NAME", "/"), "input name"},
		{"name too long", w("NAME", strings.Repeat("a", 64)), "input name"},
		{"state unknown", w("STATE", "started"), "input state"},
		{"mode unknown", w("MODE", "global-job"), "input mode"},
		{"image space", w("IMAGE", "nginx latest"), "input image"},
		{"image dash", w("IMAGE", "-x"), "input image"},
		{"replicas word", w("REPLICAS", "abc"), "input replicas"},
		{"replicas -2", w("REPLICAS", "-2"), "input replicas"},
		{"replicas huge", w("REPLICAS", strings.Repeat("9", 25)), "input replicas"},
		{"replicas global", w("REPLICAS", "2", "MODE", "global"), "input replicas"},
		{"force yes", w("FORCEUPDATE", "yes"), "input forceUpdate"},
		{"resolve 1", w("RESOLVEIMAGE", "1"), "input resolveImage"},
		{"diff on", w("DIFF", "on"), "input diff"},
		{"init yes", w("INIT", "yes"), "input init"},
		{"tty 1", w("TTY", "1"), "input tty"},
		{"readOnly no", w("READONLY", "no"), "input readOnly"},
		{"command open quote", w("COMMAND", `sh -c "x`), "input command"},
		{"command not a list", w("COMMAND", "[a, {b: c}]"), "input command"},
		{"command control char", w("COMMAND", "[\"a\\u0001\"]"), "input command"},
		{"command and args as args", w("COMMAND", "a", "ARGS", "b", "COMMANDASARGS", "true"), "commandAsArgs"},
		{"env without =", w("ENV", "A"), "input env line 1"},
		{"env dash key", w("ENV", "-A=1"), "input env line 1"},
		{"env twice", w("ENV", "A=1\nA=2"), "key A twice"},
		{"env file missing", w("ENVFILES", "/nonexistent/x.env"), "input envFiles"},
		{"env file relative dotdot", w("ENVFILES", "../../../nonexistent.env"), "input envFiles"},
		{"labels control", w("LABELS", "a=b\x01"), "control character"},
		{"sysctl no value", w("SYSCTLS", "net.x"), "input sysctls"},
		{"hosts bad ip", w("HOSTS", "db=10.0.0"), "input hosts"},
		{"hosts injection", w("HOSTS", "db=$(echo INJECTED)"), "input hosts"},
		{"dns not ip", w("DNS", "dns.example"), "input dns"},
		{"dns dash", w("DNS", "-x"), "input dns"},
		{"groups space", w("GROUPS", "a b"), "input groups"},
		{"dnsSearch dash", w("DNSSEARCH", "--rm"), "input dnsSearch"},
		{"cap bad", w("CAPADD", "net admin"), "input capAdd"},
		{"cap reset", w("CAPDROP", "RESET"), "input capDrop"},
		{"cap both", w("CAPADD", "NET_ADMIN", "CAPDROP", "cap_net_admin"), "capAdd and capDrop"},
		{"mounts not yaml", w("MOUNTS", "[{target: "), "input mounts"},
		{"mounts no target", w("MOUNTS", "[{source: /x}]"), "input mounts item 1"},
		{"mounts bind without source", w("MOUNTS", "[{target: /x}]"), "needs a source"},
		{"mounts tmpfs source", w("MOUNTS", "[{source: a, target: /x, type: tmpfs}]"), "takes no source"},
		{"mounts unknown key", w("MOUNTS", "[{target: /x, size: 1}]"), "unknown key"},
		{"mounts bad type", w("MOUNTS", "[{source: a, target: /x, type: nfs}]"), "key type"},
		{"mounts labels on bind", w("MOUNTS", "[{source: a, target: /x, labels: {a: b}}]"), "only for a volume"},
		{"mounts propagation on volume", w("MOUNTS", "[{source: a, target: /x, type: volume, propagation: shared}]"), "only for a bind"},
		{"mounts size on bind", w("MOUNTS", "[{source: a, target: /x, tmpfsSize: 1m}]"), "only for a tmpfs"},
		{"mounts bad size", w("MOUNTS", "[{target: /x, type: tmpfs, tmpfsSize: lots}]"), "tmpfsSize"},
		{"mounts bad mode", w("MOUNTS", "[{target: /x, type: tmpfs, tmpfsMode: 999}]"), "tmpfsMode"},
		{"mounts target twice", w("MOUNTS", "[{source: a, target: /x}, {source: b, target: /x}]"), "twice"},
		{"mounts dash target", w("MOUNTS", "[{source: a, target: -x}]"), "start with -"},
		{"mounts readonly yes", w("MOUNTS", "[{source: a, target: /x, readonly: yes}]"), "readonly"},
		{"publish no target", w("PUBLISH", "[{publishedPort: 80}]"), "needs targetPort"},
		{"publish port 0", w("PUBLISH", "[{targetPort: 0}]"), "targetPort"},
		{"publish port huge", w("PUBLISH", "[{targetPort: 70000}]"), "targetPort"},
		{"publish bad protocol", w("PUBLISH", "[{targetPort: 80, protocol: icmp}]"), "protocol"},
		{"publish twice", w("PUBLISH", "[{targetPort: 80}, {targetPort: 80}]"), "twice"},
		{"networks bad name", w("NETWORKS", "[a b]"), "input networks"},
		{"networks dash", w("NETWORKS", "[-x]"), "input networks"},
		{"networks alias bad", w("NETWORKS", "[{name: web, aliases: [\"x;y\"]}]"), "alias"},
		{"networks twice", w("NETWORKS", "[web, web]"), "twice"},
		{"placement not a map", w("PLACEMENT", "[a]"), "input placement"},
		{"placement bad constraint", w("PLACEMENT", "{constraints: [node.role]}"), "constraint"},
		{"placement pref no spread", w("PLACEMENT", "{preferences: [{}]}"), "needs spread"},
		{"placement max -1", w("PLACEMENT", "{replicasMaxPerNode: -1}"), "replicasMaxPerNode"},
		{"limits cpus word", w("LIMITS", "{cpus: many}"), "input limits cpus"},
		{"limits cpus 0", w("LIMITS", "{cpus: 0}"), "input limits cpus"},
		{"reservations memory", w("RESERVATIONS", "{memory: 1x}"), "reservations memory"},
		{"limits unknown", w("LIMITS", "{pids: 3}"), "unknown key"},
		{"restart condition", w("RESTARTCONFIG", "{condition: always}"), "condition"},
		{"restart delay", w("RESTARTCONFIG", "{delay: soon}"), "delay"},
		{"update action", w("UPDATECONFIG", "{failureAction: stop}"), "failureAction"},
		{"rollback rollback", w("ROLLBACKCONFIG", "{failureAction: rollback}"), "failureAction"},
		{"update ratio", w("UPDATECONFIG", "{maxFailureRatio: 2}"), "maxFailureRatio"},
		{"update order", w("UPDATECONFIG", "{order: random}"), "order"},
		{"update on job", w("UPDATECONFIG", "{parallelism: 1}", "MODE", "replicated-job"), "replicated-job"},
		{"health CMD list", w("HEALTHCHECK", "{test: [CMD, curl, x]}"), "input healthcheck test"},
		{"health none with more", w("HEALTHCHECK", "{test: NONE, retries: 3}"), "NONE"},
		{"health retries word", w("HEALTHCHECK", "{retries: many}"), "retries"},
		{"health map test", w("HEALTHCHECK", "{test: {a: b}}"), "healthcheck test"},
		{"logging no driver", w("LOGGING", "{options: {a: b}}"), "needs driver"},
		{"logging driver dash", w("LOGGING", "{driver: --x}"), "driver"},
		{"logging option dash", w("LOGGING", "{driver: x, options: {-a: b}}"), "bad entry"},
		{"secrets no name", w("SECRETS", "[{filename: x}]"), "needs secretName"},
		{"secrets bad id", w("SECRETS", "[{secretName: a, secretId: \"x;y\"}]"), "secretId"},
		{"secrets bad mode", w("SECRETS", "[{secretName: a, mode: 0999}]"), "mode"},
		{"secrets bad uid", w("SECRETS", "[{secretName: a, uid: root}]"), "uid"},
		{"secrets file dash", w("SECRETS", "[{secretName: a, filename: -x}]"), "filename"},
		{"configs no name", w("CONFIGS", "[{}]"), "needs configName"},
		{"configs secret key", w("CONFIGS", "[{secretName: a}]"), "unknown key"},
		{"user bad", w("USER", "a b"), "input user"},
		{"user dash", w("USER", "-u"), "input user"},
		{"workdir relative", w("WORKINGDIR", "srv"), "input workingDir"},
		{"workdir dotdot", w("WORKINGDIR", "../srv"), "input workingDir"},
		{"hostname dash", w("HOSTNAME", "-h"), "input hostname"},
		{"stopSignal bad", w("STOPSIGNAL", "SIG TERM"), "input stopSignal"},
		{"stopGracePeriod bad", w("STOPGRACEPERIOD", "abc"), "input stopGracePeriod"},
		{"stopGracePeriod negative", w("STOPGRACEPERIOD", "-5s"), "input stopGracePeriod"},
		{"endpointMode bad", w("ENDPOINTMODE", "lb"), "input endpointMode"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca dotdot", w("CAPATH", "../../../../etc/none.pem"), "input caPath"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"api version", w("APIVERSION", "v1.47"), "input apiVersion"},
	}
	for _, p := range injections {
		cases = append(cases, invalidCase{"name " + p, w("NAME", p), "input name"}, invalidCase{"image " + p, w("IMAGE", p), "input image"},
			invalidCase{"user " + p, w("USER", p), "input user"}, invalidCase{"stopSignal " + p, w("STOPSIGNAL", p), "input stopSignal"})
		if !strings.ContainsAny(p, ",\n") {
			cases = append(cases, invalidCase{"groups " + p, w("GROUPS", p+" x"), "input groups"}, invalidCase{"dns " + p, w("DNS", p), "input dns"})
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

// FuzzInputs: no panic; a check-only run never changes anything, an input error comes before any call,
// and no value reaches the CLI as a separate option.
func FuzzInputs(f *testing.F) {
	for _, s := range [][6]string{
		{"app", "nginx:1.27", "A=1", "[{source: d, target: /d, type: volume}]", "[{targetPort: 80}]", "sh -c 'x'"},
		{"app", "", "", "", "", ""},
		{"-x", "-x", "A", "[{target: -x}]", "[{targetPort: 0}]", `sh "x`},
		{"x;echo INJECTED", "$(echo INJECTED)", "PATH=/x", "[{source: 'a,b', target: '/x,y'}]", "[{targetPort: 80, protocol: icmp}]", "[a, {b: c}]"},
		{"app", "a@b", "-A=1", "{", "[{targetPort: 80}, {targetPort: 80}]", "--rm"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], false, true)
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], true, false)
	}
	f.Fuzz(func(t *testing.T, name, image, env, mounts, publish, command string, checkOnly, exists bool) {
		in := map[string]string{"NAME": name, "IMAGE": image, "ENV": env, "MOUNTS": mounts, "PUBLISH": publish, "COMMAND": command}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		d := newDaemon()
		if exists {
			s := &spec{Name: strings.TrimSpace(name)}
			s.cs().Image = "nginx:1.26"
			d.svcs[s.Name] = s
		}
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if err != nil && strings.HasPrefix(err.Error(), "the input") && len(d.f.Calls) > 0 && !strings.Contains(err.Error(), "required to create") {
			t.Fatalf("input error %v after calls %q", err, d.f.Calls)
		}
		if !serviceName.MatchString(strings.TrimSpace(name)) && len(d.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.f.Calls)
		}
		for _, c := range d.f.Changes {
			if i := strings.Index(c, " -- "); i >= 0 && strings.HasPrefix(c[i+4:], "-") {
				t.Fatalf("a value after -- starts with -: %q", c)
			}
		}
	})
}
