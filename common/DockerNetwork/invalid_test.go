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
		m := map[string]string{"NAME": "app", "STATE": "present", "LABELS": "team=web"}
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
		{"name space inside", w("NAME", "my net"), "input name"},
		{"name too long", w("NAME", strings.Repeat("a", 256)), "input name"},
		{"state unknown", w("STATE", "started"), "input state"},
		{"scope unknown", w("SCOPE", "cluster"), "input scope"},
		{"driver dash", w("DRIVER", "-x"), "input driver"},
		{"driver space", w("DRIVER", "my driver"), "input driver"},
		{"ipamDriver injection", w("IPAMDRIVER", "default;echo INJECTED"), "input ipamDriver"},
		{"configFrom slash", w("CONFIGFROM", "a/b"), "input configFrom"},
		{"option without =", w("DRIVEROPTIONS", "mtu"), "driverOptions line 1"},
		{"option dash key", w("DRIVEROPTIONS", "mtu=1500\n--rm=x"), "driverOptions line 2"},
		{"label twice", w("LABELS", "a=1\na=2"), "key a twice"},
		{"ipam option control char", w("IPAMDRIVEROPTIONS", "a=b\x01"), "control character"},
		{"internal yes", w("INTERNAL", "yes"), "input internal"},
		{"attachable 1", w("ATTACHABLE", "1"), "input attachable"},
		{"ingress on", w("INGRESS", "on"), "input ingress"},
		{"ipv4 word", w("ENABLEIPV4", "abc"), "input enableIpv4"},
		{"ipv6 -1", w("ENABLEIPV6", "-1"), "input enableIpv6"},
		{"configOnly no", w("CONFIGONLY", "no"), "input configOnly"},
		{"appends yes", w("APPENDS", "yes"), "input appends"},
		{"force 1", w("FORCE", "1"), "input force"},
		{"diff yes", w("DIFF", "yes"), "input diff"},
		{"connected slash", w("CONNECTED", "web\n../db"), "input connected"},
		{"connected space", w("CONNECTED", "my web"), "input connected"},
		{"ipam not a list", w("IPAMCONFIG", "subnet: 172.20.0.0/16"), "input ipamConfig"},
		{"ipam bad yaml", w("IPAMCONFIG", "[{subnet: "), "input ipamConfig"},
		{"ipam empty list", w("IPAMCONFIG", "[]"), "input ipamConfig"},
		{"ipam no subnet", w("IPAMCONFIG", "[{gateway: 172.20.0.1}]"), "needs a subnet"},
		{"ipam host subnet", w("IPAMCONFIG", "[{subnet: 172.20.0.5/16}]"), "needs a subnet"},
		{"ipam subnet word", w("IPAMCONFIG", "[{subnet: everything}]"), "needs a subnet"},
		{"ipam subnet twice", w("IPAMCONFIG", "[{subnet: 172.20.0.0/16}, {subnet: 172.20.0.0/16}]"), "given twice"},
		{"ipam range outside", w("IPAMCONFIG", "[{subnet: 172.20.0.0/16, iprange: 10.0.0.0/24}]"), "iprange"},
		{"ipam range wider", w("IPAMCONFIG", "[{subnet: 172.20.0.0/16, iprange: 172.0.0.0/8}]"), "iprange"},
		{"ipam gateway outside", w("IPAMCONFIG", "[{subnet: 172.20.0.0/16, gateway: 10.0.0.1}]"), "gateway"},
		{"ipam gateway word", w("IPAMCONFIG", "[{subnet: 172.20.0.0/16, gateway: \"$(echo INJECTED)\"}]"), "gateway"},
		{"ipam aux outside", w("IPAMCONFIG", "[{subnet: 172.20.0.0/16, auxAddresses: {r: 10.0.0.2}}]"), "auxAddresses r"},
		{"ipam aux bad name", w("IPAMCONFIG", "[{subnet: 172.20.0.0/16, auxAddresses: {\"-x\": 172.20.0.2}}]"), "auxAddresses"},
		{"ipam aux not a map", w("IPAMCONFIG", "[{subnet: 172.20.0.0/16, auxAddresses: [a]}]"), "auxAddresses"},
		{"ipam unknown key", w("IPAMCONFIG", "[{subnet: 172.20.0.0/16, mtu: \"1500\"}]"), "use subnet"},
		{"ipam number", w("IPAMCONFIG", "[{subnet: 5}]"), "must be text"},
		{"ipam too many", w("IPAMCONFIG", "["+strings.Repeat("{subnet: 10.0.0.0/8},", 33)+"]"), "1 to 32"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"ca dotdot", w("CAPATH", "../../../../etc/none.pem"), "input caPath"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout huge", w("TIMEOUT", strings.Repeat("9", 25)), "input timeout"},
		{"api version", w("APIVERSION", "v1.47"), "input apiVersion"},
	}
	for _, p := range injections {
		cases = append(cases, invalidCase{"name " + p, w("NAME", p), "input name"}, invalidCase{"driver " + p, w("DRIVER", p), "input driver"})
		if !strings.ContainsAny(p, ",\n") {
			cases = append(cases, invalidCase{"connected " + p, w("CONNECTED", p), "input connected"})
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
// and an invalid name never reaches the CLI.
func FuzzInputs(f *testing.F) {
	for _, s := range [][6]string{
		{"app", "present", "bridge", "team=web", "web,db", "[{subnet: 172.30.0.0/16, gateway: 172.30.0.1}]"},
		{"app", "absent", "", "", "", ""},
		{"app", "", "overlay", "a=1\na=2", "ghost", "[{subnet: 172.20.0.5/16}]"},
		{"-x", "started", "-x", "=x", "../db", "{"},
		{"x;echo INJECTED", "$(echo INJECTED)", "`x`", "--rm=x", "web\n-x", "[{subnet: 10.0.0.0/8, auxAddresses: {r: 11.0.0.1}}]"},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], "", false, true)
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], "true", true, false)
	}
	f.Fuzz(func(t *testing.T, name, state, driver, labels, connected, ipam, force string, checkOnly, exists bool) {
		in := map[string]string{"NAME": name, "STATE": state, "DRIVER": driver, "LABELS": labels, "CONNECTED": connected, "IPAMCONFIG": ipam, "FORCE": force}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		d := newDaemon()
		if exists {
			d.add(strings.TrimSpace(name), "--label=team=db")
			d.members[strings.TrimSpace(name)][idWeb] = true
		}
		_, _, err := try(t, d, in, checkOnly)
		if checkOnly && len(d.f.Changes) > 0 {
			t.Fatalf("a check-only run changed %q", d.f.Changes)
		}
		if err != nil && strings.HasPrefix(err.Error(), "the input") && len(d.f.Calls) > 0 {
			t.Fatalf("input error %v after calls %q", err, d.f.Calls)
		}
		if !networkName.MatchString(strings.TrimSpace(name)) && len(d.f.Calls) > 0 {
			t.Fatalf("invalid name %q reached the CLI: %q", name, d.f.Calls)
		}
	})
}
