// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/yamlite"
)

var (
	networkName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	containerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	driverName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,254}$`)
	auxName       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
)

// flags are the tri-state boolean inputs: unset leaves the network's value as it is and passes no flag.
var flags = []struct{ input, cli string }{
	{"internal", "--internal"}, {"attachable", "--attachable"}, {"ingress", "--ingress"},
	{"enableIpv4", "--ipv4"}, {"enableIpv6", "--ipv6"}, {"configOnly", "--config-only"},
}

// inputs are the checked inputs of the task.
type inputs struct {
	name, state, driver, scope, configFrom, ipamDriver string
	opts, labels, ipamOpts                             map[string]string
	flags                                              map[string]bool // only the flags given
	ipam                                               []ipamEntry     // nil: not given
	connected                                          []string
	appends, force, diff                               bool
	onArgv                                             []string // inputs with a credential-like value, which docker network create takes on its command line
}

// ipamEntry is one address range, as docker network inspect gives it (in IPAM.Config).
type ipamEntry struct {
	Subnet             string
	IPRange            string            `json:",omitempty"`
	Gateway            string            `json:",omitempty"`
	AuxiliaryAddresses map[string]string `json:",omitempty"`
}

func readInputs() (in inputs, err error) {
	if in.name, err = task.Required("name"); err != nil {
		return in, err
	}
	if !networkName.MatchString(in.name) {
		return in, fmt.Errorf("the input name %q is not a network name: use letters, digits and _ . -, starting with a letter or digit", in.name)
	}
	if in.state, err = task.Choice("state", "present", "absent"); err != nil {
		return in, err
	}
	if in.state == "" {
		in.state = "present"
	}
	for _, s := range []struct {
		input string
		v     *string
		re    *regexp.Regexp
	}{{"driver", &in.driver, driverName}, {"ipamDriver", &in.ipamDriver, driverName}, {"configFrom", &in.configFrom, networkName}} {
		*s.v = task.Input(s.input)
		if *s.v != "" && !s.re.MatchString(*s.v) {
			return in, fmt.Errorf("the input %s %q is not a valid name", s.input, *s.v)
		}
	}
	if in.scope, err = task.Choice("scope", "local", "global", "swarm"); err != nil {
		return in, err
	}
	for _, p := range []struct {
		input string
		m     *map[string]string
	}{{"driverOptions", &in.opts}, {"labels", &in.labels}, {"ipamDriverOptions", &in.ipamOpts}} {
		if *p.m, err = pairs(p.input); err != nil {
			return in, err
		}
	}
	for _, p := range []struct {
		input string
		m     map[string]string
	}{{"driverOptions", in.opts}, {"labels", in.labels}, {"ipamDriverOptions", in.ipamOpts}} {
		found := false
		for _, k := range slices.Sorted(maps.Keys(p.m)) {
			if sensitive(k, p.m[k]) {
				docker.Secret(p.m[k])
				found = true
			}
		}
		if found {
			in.onArgv = append(in.onArgv, p.input)
		}
	}
	in.flags = map[string]bool{}
	for _, f := range flags {
		v, set, err := task.Bool(f.input)
		if err != nil {
			return in, err
		}
		if set {
			in.flags[f.input] = v
		}
	}
	for _, b := range []struct {
		input string
		v     *bool
	}{{"appends", &in.appends}, {"force", &in.force}, {"diff", &in.diff}} {
		if *b.v, _, err = task.Bool(b.input); err != nil {
			return in, err
		}
	}
	seen := map[string]bool{}
	for _, c := range task.List("connected") {
		if !containerName.MatchString(c) {
			return in, fmt.Errorf("the input connected holds %q, which is not a container name or ID", c)
		}
		if !seen[c] {
			in.connected = append(in.connected, c)
		}
		seen[c] = true
	}
	if in.ipam, err = readIpam(task.Input("ipamConfig")); err != nil {
		return in, err
	}
	return in, nil
}

// readIpam reads the ipamConfig input: a YAML or JSON list of mappings with subnet, iprange, gateway and
// auxAddresses (a mapping of host name to address). Every address must lie in its entry's subnet.
func readIpam(v string) ([]ipamEntry, error) {
	if v == "" {
		return nil, nil
	}
	bad := func(format string, a ...any) ([]ipamEntry, error) {
		return nil, fmt.Errorf("the input ipamConfig: "+format, a...)
	}
	doc, err := yamlite.Parse([]byte(v))
	var e *yamlite.Error
	switch { // only the line: the parser quotes the text there
	case errors.As(err, &e):
		return bad("not a YAML or JSON list: check line %d", e.Line)
	case err != nil:
		return bad("not a YAML or JSON list")
	}
	items, ok := doc.([]any)
	if !ok || len(items) == 0 || len(items) > 32 {
		return bad("give a list of 1 to 32 mappings, such as [{subnet: 172.20.0.0/16, gateway: 172.20.0.1}]")
	}
	out := []ipamEntry{}
	subnets := map[netip.Prefix]bool{}
	for i, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			return bad("item %d is not a mapping", i+1)
		}
		var e ipamEntry
		var sub netip.Prefix
		for k, raw := range m {
			if k == "auxAddresses" {
				aux, ok := raw.(map[string]any)
				if !ok || len(aux) == 0 {
					return bad("item %d: auxAddresses must be a mapping of host name to address", i+1)
				}
				e.AuxiliaryAddresses = map[string]string{}
				for h, a := range aux {
					s, ok := a.(string)
					if !ok || !auxName.MatchString(h) {
						return bad("item %d: auxAddresses %q needs a host name of letters, digits and _ . - and an address", i+1, h)
					}
					e.AuxiliaryAddresses[h] = s
				}
				continue
			}
			s, ok := raw.(string)
			if !ok {
				return bad("item %d: %s must be text", i+1, k)
			}
			switch k {
			case "subnet":
				e.Subnet = s
			case "iprange":
				e.IPRange = s
			case "gateway":
				e.Gateway = s
			default:
				return bad("item %d has the key %q; use subnet, iprange, gateway or auxAddresses", i+1, k)
			}
		}
		if sub, err = netip.ParsePrefix(e.Subnet); err != nil || sub != sub.Masked() {
			return bad("item %d needs a subnet such as 172.20.0.0/16 (the network address, not a host in it), not %q", i+1, e.Subnet)
		}
		if subnets[sub] {
			return bad("the subnet %s is given twice", sub)
		}
		subnets[sub] = true
		if e.IPRange != "" {
			r, err := netip.ParsePrefix(e.IPRange)
			if err != nil || r != r.Masked() || r.Bits() < sub.Bits() || !sub.Contains(r.Addr()) {
				return bad("item %d: iprange %q is not a range inside the subnet %s", i+1, e.IPRange, sub)
			}
		}
		addrs := map[string]string{"gateway": e.Gateway}
		for h, a := range e.AuxiliaryAddresses {
			addrs["auxAddresses "+h] = a
		}
		for what, a := range addrs {
			if a == "" && what == "gateway" {
				continue
			}
			if ip, err := netip.ParseAddr(a); err != nil || !sub.Contains(ip) {
				return bad("item %d: %s %q is not an address inside the subnet %s", i+1, what, a, sub)
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// pairs reads a multiLine input of key=value lines. Not task.List: a value may hold commas.
func pairs(name string) (map[string]string, error) {
	m := map[string]string{}
	for n, line := range strings.Split(task.Input(name), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		switch {
		case !ok || k == "":
			return nil, fmt.Errorf("the input %s line %d needs the form key=value", name, n+1)
		case strings.ContainsFunc(line, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }):
			return nil, fmt.Errorf("the input %s line %d holds a control character", name, n+1)
		case strings.HasPrefix(k, "-"):
			return nil, fmt.Errorf("the input %s line %d: the key %q starts with -", name, n+1, k)
		}
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("the input %s gives the key %s twice", name, k)
		}
		m[k] = v
	}
	return m, nil
}
