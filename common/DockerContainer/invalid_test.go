// SPDX-License-Identifier: Apache-2.0

package main

import (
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

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	w := func(kv ...string) map[string]string { return in(append([]string{"LABELS", "app=web"}, kv...)...) }
	cases := []badCase{
		{"name missing", w("NAME", ""), "name is required"},
		{"env value not UTF-8", w("ENV", "K=a\xffb"), "not valid UTF-8"},
		{"env name not UTF-8", w("ENV", "K\xff=ab"), "not valid UTF-8"},
		{"command list does not parse", w("COMMAND", `["sh", "-c", "mysql -p"hunter2 app"]`), "check line 1"},
		{"name spaces", w("NAME", "   "), "name is required"},
		{"name newline only", w("NAME", "\n"), "name is required"},
		{"name one character", w("NAME", "a"), "input name"},
		{"name with a slash", w("NAME", "../etc"), "input name"},
		{"name too long", w("NAME", strings.Repeat("a", 256)), "input name"},
		{"state unknown", w("STATE", "running"), "input state"},
		{"image space", w("IMAGE", "nginx latest"), "input image"},
		{"image dash", w("IMAGE", "-nginx"), "input image"},
		{"image double slash", w("IMAGE", "a//b"), "input image"},
		{"pull unknown", w("PULL", "sometimes"), "input pull"},
		{"pull check unknown", w("PULLCHECKMODEBEHAVIOR", "x"), "pullCheckModeBehavior"},
		{"image comparison", w("IMAGECOMPARISON", "x"), "imageComparison"},
		{"label mismatch", w("IMAGELABELMISMATCH", "x"), "imageLabelMismatch"},
		{"name mismatch", w("IMAGENAMEMISMATCH", "x"), "imageNameMismatch"},
		{"platform one part", w("PLATFORM", "linux"), "input platform"},
		{"platform empty part", w("PLATFORM", "linux//"), "input platform"},
		{"recreate yes", w("RECREATE", "yes"), "input recreate"},
		{"paused 1", w("PAUSED", "1"), "input paused"},
		{"detach with stopped", w("DETACH", "false", "STATE", "stopped"), "input detach"},
		{"cleanup with detach", w("CLEANUP", "true"), "input cleanup"},
		{"paused stopped", w("PAUSED", "true", "STATE", "stopped"), "input paused"},
		{"kill signal", w("KILLSIGNAL", "SIG KILL"), "killSignal"},
		{"kill signal bad char", w("KILLSIGNAL", "KILL;x"), "killSignal"},
		{"healthy wait word", w("HEALTHYWAITTIMEOUT", "abc"), "healthyWaitTimeout"},
		{"removal wait negative", w("REMOVALWAITTIMEOUT", "-1"), "removalWaitTimeout"},
		{"removal wait huge", w("REMOVALWAITTIMEOUT", strings.Repeat("9", 25)), "removalWaitTimeout"},
		{"comparisons unknown option", w("COMPARISONS", "colour=strict"), "input comparisons"},
		{"comparisons unknown mode", w("COMPARISONS", "labels=loose"), "input comparisons"},
		{"comparisons no =", w("COMPARISONS", "labels"), "comparisons line 1"},
		{"memory word", w("MEMORY", "lots"), "input memory"},
		{"memory negative", w("MEMORY", "-1"), "input memory"},
		{"memory swap word", w("MEMORYSWAP", "x"), "input memorySwap"},
		{"cpus word", w("CPUS", "two"), "input cpus"},
		{"cpus negative", w("CPUS", "-1"), "input cpus"},
		{"cpus NaN", w("CPUS", "NaN"), "input cpus"},
		{"cpu shares huge", w("CPUSHARES", "999999999"), "input cpuShares"},
		{"oom score", w("OOMSCOREADJ", "1001"), "input oomScoreAdj"},
		{"swappiness", w("MEMORYSWAPPINESS", "101"), "input memorySwappiness"},
		{"blkio", w("BLKIOWEIGHT", "abc"), "input blkioWeight"},
		{"pids", w("PIDSLIMIT", "-2"), "input pidsLimit"},
		{"stop timeout", w("STOPTIMEOUT", "1.5"), "input stopTimeout"},
		{"stop signal", w("STOPSIGNAL", "$(x)"), "stopSignal"},
		{"cgroupns", w("CGROUPNSMODE", "shared"), "cgroupnsMode"},
		{"hostname newline", w("HOSTNAME", "a\nb"), "input hostname"},
		{"user control", w("USER", "a\x01b"), "input user"},
		{"privileged yes", w("PRIVILEGED", "yes"), "input privileged"},
		{"env name a comment", w("ENV", "#DEBUG=1"), "input env"},
		{"capability dash", w("CAPABILITIES", "-x"), "input capabilities"},
		{"capability space", w("CAPABILITIES", "NET ADMIN"), "input capabilities"},
		{"dns not an ip", w("DNSSERVERS", "dns.example"), "dnsServers"},
		{"volumes from dash", w("VOLUMESFROM", "--privileged"), "volumesFrom"},
		{"label no =", w("LABELS", "app"), "labels line 1"},
		{"label dash key", w("LABELS", "-x=1"), "labels line 1"},
		{"label twice", w("LABELS", "a=1\na=2"), "key a twice"},
		{"sysctl control", w("SYSCTLS", "a=\x01"), "control character"},
		{"env no =", w("ENV", "TOKEN"), "env line 1"},
		{"env space in name", w("ENV", "MY VAR=1"), "input env"},
		{"env CR in value", w("ENV", "A=b\rc"), "control character"},
		{"env file missing", w("ENVFILE", "/nonexistent/app.env"), "input envFile"},
		{"env file relative missing", w("ENVFILE", "../../app.env"), "input envFile"},
		{"env file root", w("ENVFILE", "/"), "input envFile"},
		{"command open quote", w("COMMAND", `echo "hi`), "input command"},
		{"command lone backslash", w("COMMAND", `echo \`), "input command"},
		{"command bad list", w("COMMAND", "[a, {b: c}]"), "input command"},
		{"entrypoint bad list", w("ENTRYPOINT", "[a"), "input entrypoint"},
		{"restart policy", w("RESTARTPOLICY", "sometimes"), "restartPolicy"},
		{"retries without on-failure", w("RESTARTRETRIES", "3"), "restartRetries"},
		{"retries word", w("RESTARTPOLICY", "on-failure", "RESTARTRETRIES", "x"), "restartRetries"},
		{"port zero", w("PUBLISHEDPORTS", "0:80"), "publishedPorts"},
		{"port big", w("PUBLISHEDPORTS", "70000"), "publishedPorts"},
		{"port proto", w("PUBLISHEDPORTS", "80/icmp"), "publishedPorts"},
		{"port bad ip", w("PUBLISHEDPORTS", "1.2.3:80:80"), "publishedPorts"},
		{"port v6 no brackets", w("PUBLISHEDPORTS", "::1:80:80"), "publishedPorts"},
		{"port ranges differ", w("PUBLISHEDPORTS", "8000-8002:80-81"), "publishedPorts"},
		{"port range backwards", w("PUBLISHEDPORTS", "90-80"), "publishedPorts"},
		{"default host ip", w("DEFAULTHOSTIP", "localhost"), "defaultHostIp"},
		{"expose word", w("EXPOSEDPORTS", "http"), "exposedPorts"},
		{"volume empty part", w("VOLUMES", "/a::ro"), "input volumes"},
		{"volume too many parts", w("VOLUMES", "/a:/b:ro:x"), "input volumes"},
		{"volume dash", w("VOLUMES", "-v"), "input volumes"},
		{"mounts not a list", w("MOUNTS", "{target: /a}"), "input mounts"},
		{"mounts bad yaml", w("MOUNTS", "- [a"), "input mounts"},
		{"mount unknown key", w("MOUNTS", "- {target: /a, colour: red}"), "unknown key"},
		{"mount relative target", w("MOUNTS", "- {target: data}"), "absolute target"},
		{"mount bad type", w("MOUNTS", "- {type: nfs, target: /a}"), "type"},
		{"mount bind without source", w("MOUNTS", "- {type: bind, target: /a}"), "needs a source"},
		{"mount tmpfs with source", w("MOUNTS", "- {type: tmpfs, source: x, target: /a}"), "takes no source"},
		{"mount propagation on volume", w("MOUNTS", "- {target: /a, propagation: shared}"), "does not fit"},
		{"mount bad propagation", w("MOUNTS", "- {type: bind, source: /x, target: /a, propagation: odd}"), "propagation"},
		{"mount two recursive", w("MOUNTS", "- {type: bind, source: /x, target: /a, readOnly: true, nonRecursive: true, readOnlyForceRecursive: true}"), "exclude"},
		{"mount ro recursive without ro", w("MOUNTS", "- {type: bind, source: /x, target: /a, readOnlyNonRecursive: true}"), "need readOnly"},
		{"mount tmpfs mode", w("MOUNTS", "- {type: tmpfs, target: /a, tmpfsMode: 999}"), "tmpfsMode"},
		{"mount tmpfs options", w("MOUNTS", "- {type: tmpfs, target: /a, tmpfsOptions: [[noexec]]}"), "tmpfsOptions"},
		{"mount readOnly text", w("MOUNTS", "- {target: /a, readOnly: yes}"), "true or false"},
		{"mount target twice", w("MOUNTS", "- {target: /a}\n- {target: /a}"), "given twice"},
		{"networks not a list", w("NETWORKS", "app"), "input networks"},
		{"network name dash", w("NETWORKS", "- -x"), "needs a name"},
		{"network bad ip", w("NETWORKS", "- {name: app, ipv4Address: 10.0.0}"), "ipv4Address"},
		{"network v6 as v4", w("NETWORKS", "- {name: app, ipv4Address: '::1'}"), "ipv4Address"},
		{"network bad mac", w("NETWORKS", "- {name: app, macAddress: zz}"), "macAddress"},
		{"network alias comma", w("NETWORKS", "- {name: app, aliases: ['a,b']}"), "alias"},
		{"network twice", w("NETWORKS", "- app\n- app"), "given twice"},
		{"network with host mode", w("NETWORKMODE", "host", "NETWORKS", "- app"), "networkMode host"},
		{"mac on a later network", w("NETWORKS", "- app\n- {name: b, macAddress: '02:42:ac:11:00:02'}"), "macAddress works only"},
		{"network mode dash", w("NETWORKMODE", "-x"), "networkMode"},
		{"mac address", w("MACADDRESS", "nope"), "macAddress"},
		{"healthcheck not a map", w("HEALTHCHECK", "- a"), "input healthcheck"},
		{"healthcheck no test", w("HEALTHCHECK", "{interval: 5s}"), "no test"},
		{"healthcheck bad time", w("HEALTHCHECK", "{test: x, interval: soon}"), "healthcheck interval"},
		{"healthcheck negative", w("HEALTHCHECK", "{test: x, timeout: -5s}"), "healthcheck timeout"},
		{"healthcheck none with more", w("HEALTHCHECK", "{test: NONE, retries: 3}"), "NONE"},
		{"healthcheck bad list", w("HEALTHCHECK", "{test: [RUN, x]}"), "healthcheck test"},
		{"healthcheck retries", w("HEALTHCHECK", "{test: x, retries: many}"), "retries"},
		{"device relative", w("DEVICES", "sda"), "input devices"},
		{"device perms", w("DEVICES", "/dev/sda:/dev/sda:rwx"), "input devices"},
		{"ulimit form", w("ULIMITS", "nofile"), "input ulimits"},
		{"ulimit soft over hard", w("ULIMITS", "nofile=10:5"), "input ulimits"},
		{"bps form", w("DEVICEREADBPS", "/dev/sda"), "deviceReadBps"},
		{"bps rate", w("DEVICEWRITEBPS", "/dev/sda:fast"), "deviceWriteBps"},
		{"iops rate", w("DEVICEREADIOPS", "/dev/sda:1m"), "deviceReadIops"},
		{"gpu options", w("DEVICEREQUESTS", "- {count: 1, options: {a: b}}"), "driver options"},
		{"gpu no count", w("DEVICEREQUESTS", "- {driver: nvidia}"), "count or deviceIds"},
		{"gpu both", w("DEVICEREQUESTS", "- {count: 1, deviceIds: [0]}"), "exclude"},
		{"gpu two cap sets", w("DEVICEREQUESTS", "- {count: 1, capabilities: [[gpu], [compute]]}"), "one set"},
		{"link dash", w("LINKS", "-db"), "input links"},
		{"etc hosts colon", w("ETCHOSTS", "a:b=1.2.3.4"), "etcHosts"},
		{"etc hosts ip", w("ETCHOSTS", "db=nowhere"), "etcHosts"},
		{"tmpfs relative", w("TMPFS", "run"), "input tmpfs"},
		{"tmpfs twice", w("TMPFS", "/run\n/run:size=1m"), "twice"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls yes", w("TLS", "yes"), "input tls"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", w("TIMEOUT", "-1"), "input timeout"},
		{"api version", w("APIVERSION", "v1.47"), "input apiVersion"},
		{"diff yes", w("DIFF", "yes"), "input diff"},
	}
	for _, p := range injections {
		cases = append(cases, badCase{"name " + p, w("NAME", p), "input name"},
			badCase{"image " + p, w("IMAGE", p), "input image"},
			badCase{"network " + p, w("NETWORKS", "- {name: '"+strings.ReplaceAll(p, "'", "''")+"'}"), "networks"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				if strings.ContainsRune(strings.Join(mapValues(c.in), ""), 0) {
					return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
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
