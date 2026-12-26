// SPDX-License-Identifier: Apache-2.0

// DockerNetwork creates, recreates or removes a Docker network through the docker CLI, and connects
// containers to it. A network whose settings differ from the inputs given is removed and created again
// (its containers are disconnected first and connected again after).
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textdiff"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

// network is what docker network inspect gives that the task compares.
type network struct {
	Name, Id, Driver, Scope                   string
	EnableIPv4                                *bool // missing before Docker 28
	EnableIPv6, Internal, Attachable, Ingress bool
	ConfigOnly                                bool
	ConfigFrom                                struct{ Network string }
	Options, Labels                           map[string]string
	IPAM                                      struct {
		Driver  string
		Options map[string]string
		Config  []ipamEntry
	}
}

// flag gives the value of a tri-state flag input on n.
func (n network) flag(input string) bool {
	switch input {
	case "internal":
		return n.Internal
	case "attachable":
		return n.Attachable
	case "ingress":
		return n.Ingress
	case "enableIpv4":
		return n.EnableIPv4 == nil || *n.EnableIPv4
	case "enableIpv6":
		return n.EnableIPv6
	}
	return n.ConfigOnly
}

// predefined networks are made by Docker itself and cannot be removed.
var predefined = []string{"bridge", "host", "none"}

// wait is the pause between checks that a swarm network is gone; a variable so tests need not wait.
var wait = time.Second

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	in, err := readInputs()
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	cur, found, err := inspect(c, in.name)
	if err != nil {
		return err
	}
	// members are the containers on the network now, stopped ones too: ID -> name.
	members := map[string]string{}
	if found {
		// By ID and by name: a container never started has no network ID yet. The name filter also matches
		// other networks (by part of the name or an ID start), so only rows listing the exact name count.
		res, err := c.Read(cmdrun.Cmd{Argv: []string{"container", "ls", "--all", "--no-trunc", "--filter=network=" + cur.Id, "--filter=network=" + in.name,
			"--format", "{{.ID}} {{.Names}} {{.Networks}}"}})
		if err != nil {
			return err
		}
		for _, line := range strings.Split(res.Stdout, "\n") {
			if f := strings.Fields(line); len(f) == 3 && slices.Contains(strings.Split(f[2], ","), in.name) {
				members[f[0]] = f[1]
			}
		}
	}
	before := ""
	if found {
		before = describe(cur, members)
	}

	if in.state == "absent" {
		if !found {
			task.SetOutput("network", "")
			return nil
		}
		if slices.Contains(predefined, in.name) {
			return fmt.Errorf("the network %s is made by Docker itself and cannot be removed", in.name)
		}
		if in.force {
			if _, err := disconnect(c, r, in.name, members, nil); err != nil {
				return err
			}
		} else if len(members) > 0 {
			// Docker refuses to remove a network with containers on it: say so before any change, also in checkOnly.
			return fmt.Errorf("the network %s still has containers on it (%s): set force to disconnect them first",
				in.name, strings.Join(slices.Sorted(maps.Values(members)), ", "))
		}
		if err := remove(c, r, cur); err != nil {
			return err
		}
		if in.diff {
			textdiff.Log("network "+in.name, []byte(before), nil)
		}
		task.SetOutput("network", "")
		return nil
	}

	// The containers wanted on the network, by ID; every name in connected must be a container.
	want := map[string]string{}
	if len(in.connected) == 0 || in.appends {
		maps.Copy(want, members)
	}
	for _, name := range in.connected {
		id := member(members, name)
		if id != "" {
			name = members[id]
		} else {
			ctr, ok, err := docker.Inspect[struct{ Id, Name string }](c, "container", name)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("the container %s in connected does not exist", name)
			}
			id = ctr.Id
		}
		want[id] = name
	}

	var diffs []string
	if found {
		if _, set := in.flags["enableIpv4"]; set && cur.EnableIPv4 == nil {
			return fmt.Errorf("the input enableIpv4 needs Docker 28 or later: this daemon does not report it for the network %s", in.name)
		}
		diffs = differences(cur, in)
	}
	recreate := found && (in.force || len(diffs) > 0)
	if recreate && slices.Contains(predefined, in.name) {
		return fmt.Errorf("the network %s is made by Docker itself and cannot be recreated (%s)", in.name, why(in.force, diffs))
	}
	after := describe(cur, want)
	if !found || recreate {
		after = describe(wanted(in), want)
	}

	if recreate {
		task.Log("The network %s is recreated: %s", in.name, why(in.force, diffs))
		done, err := disconnect(c, r, in.name, members, nil)
		if err == nil {
			err = remove(c, r, cur)
		}
		if err != nil {
			// Put the containers back: a later run would no longer see them as members.
			for _, id := range done {
				if _, cerr := c.Run(r, "connect the container "+members[id]+" to the network "+in.name+" again", cmdrun.Cmd{Argv: []string{"network", "connect", "--", in.name, id}}); cerr != nil {
					err = errors.Join(err, cerr)
				}
			}
			return err
		}
	}
	if !found || recreate {
		for _, input := range in.onArgv {
			if !r.CheckOnly {
				task.Warning(input + ": the value is on the docker command line, where other local users can see it in the process list")
			}
		}
		if _, err := c.Run(r, "create the network "+in.name, cmdrun.Cmd{Argv: createArgs(in)}); err != nil {
			if recreate {
				// shortcut: the old network is not made again; the error says what is gone instead.
				names := strings.Join(slices.Sorted(maps.Values(members)), ", ")
				if names == "" {
					names = "none"
				}
				err = fmt.Errorf("%w; the old network %s was removed to recreate it and is gone now; containers disconnected from it: %s", err, in.name, names)
			}
			return err
		}
	}
	if recreate {
		members = map[string]string{}
	}
	var errs []error // every container is tried, so the error names each one left off
	for _, id := range slices.Sorted(maps.Keys(want)) {
		if _, ok := members[id]; !ok {
			if _, err := c.Run(r, "connect the container "+want[id]+" to the network "+in.name, cmdrun.Cmd{Argv: []string{"network", "connect", "--", in.name, id}}); err != nil {
				errs = append(errs, err)
			}
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if _, err := disconnect(c, r, in.name, members, want); err != nil {
		return err
	}
	if in.diff {
		textdiff.Log("network "+in.name, []byte(before), []byte(after))
	}

	out := ""
	if r.Changed && !r.CheckOnly || found {
		raw, ok, err := docker.Inspect[json.RawMessage](c, "network", in.name)
		if err != nil {
			return err
		}
		if ok {
			out = redact(raw)
		}
	}
	if len(task.Escape(out)) > infoout.JSONMax {
		task.Log("The network is %d bytes as JSON, over the %d bytes of an output, so the output network is empty", len(out), infoout.JSONMax)
		out = ""
	}
	task.SetOutput("network", out)
	return nil
}

var userinfo = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/?#\s]*@`)

// sensitive says whether a driver option or label looks like a credential (its key or value names a
// password, token, secret, key or auth, or holds a URL with a user part), as DockerContainer judges it: such
// options are masked, and such values hidden in the diff and output.
func sensitive(k, v string) bool {
	s := strings.ToLower(k + "=" + v)
	for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return userinfo.MatchString(s)
}

// hidden is the option value as the diff shows it.
func hidden(k, v string) string {
	if sensitive(k, v) {
		return "(hidden)"
	}
	return v
}

// redact is the inspect JSON, compact, with every driver and IPAM driver option value and the
// credential-like label values hidden: the output is readable by every later step.
func redact(raw json.RawMessage) string {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	ipam, _ := v["IPAM"].(map[string]any)
	hid := false
	for _, m := range []any{v["Options"], ipam["Options"]} {
		opts, _ := m.(map[string]any)
		for k := range opts {
			opts[k], hid = "(hidden)", true
		}
	}
	labels, _ := v["Labels"].(map[string]any)
	for k, o := range labels {
		if s, _ := o.(string); sensitive(k, s) {
			labels[k], hid = "(hidden)", true
		}
	}
	var b bytes.Buffer
	if !hid { // as docker gives it, in its field order
		if json.Compact(&b, raw) != nil {
			return ""
		}
		return b.String()
	}
	out, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return string(out)
}

// inspect reads the network named name. A network found by an ID that starts with name, or another
// network than the one named, counts as missing: the task must never remove the wrong one.
func inspect(c *docker.Client, name string) (network, bool, error) {
	n, found, err := docker.Inspect[network](c, "network", name)
	if err != nil || !found || n.Name != name {
		return network{}, false, err
	}
	return n, true, nil
}

// member returns the ID of the member that name names (its name, ID or an ID start of 12 or more), or "".
func member(members map[string]string, name string) string {
	for id, n := range members {
		if n == name || id == name || len(name) >= 12 && strings.HasPrefix(id, name) {
			return id
		}
	}
	return ""
}

// disconnect disconnects each member not in keep (nil keeps none) and returns the IDs it disconnected.
func disconnect(c *docker.Client, r *task.Run, net string, members, keep map[string]string) (done []string, err error) {
	for _, id := range slices.Sorted(maps.Keys(members)) {
		if _, ok := keep[id]; ok {
			continue
		}
		if _, err := c.Run(r, "disconnect the container "+members[id]+" from the network "+net, cmdrun.Cmd{Argv: []string{"network", "disconnect", "--", net, id}}); err != nil {
			return done, err
		}
		done = append(done, id)
	}
	return done, nil
}

// remove removes the network; a swarm network goes away in the background, so wait until it has.
func remove(c *docker.Client, r *task.Run, n network) error {
	cmd := cmdrun.Cmd{Argv: []string{"network", "rm", "--", n.Name}}
	if n.Ingress {
		cmd.Stdin = "y\n" // the CLI asks before it removes the routing-mesh network
	}
	if _, err := c.Run(r, "remove the network "+n.Name, cmd); err != nil || r.CheckOnly || n.Scope != "swarm" {
		return err
	}
	for range 30 {
		if _, found, err := inspect(c, n.Name); err != nil || !found {
			return err
		}
		time.Sleep(wait)
	}
	return fmt.Errorf("the swarm network %s was still there 30 seconds after it was removed", n.Name)
}

func why(force bool, diffs []string) string {
	if len(diffs) > 0 {
		return strings.Join(diffs, ", ")
	}
	return "force is true"
}

// differences lists what the existing network has other than the inputs given.
func differences(cur network, in inputs) []string {
	var d []string
	driver := in.driver
	if cur.ConfigOnly { // docker reports no driver for a configuration-only network
		driver = ""
	}
	for _, s := range []struct{ what, want, has string }{
		{"driver", driver, cur.Driver}, {"scope", in.scope, cur.Scope}, {"configFrom", in.configFrom, cur.ConfigFrom.Network}, {"ipamDriver", in.ipamDriver, cur.IPAM.Driver},
	} {
		if s.want != "" && s.want != s.has {
			d = append(d, fmt.Sprintf("%s %s, not %s", s.what, s.has, s.want))
		}
	}
	for _, f := range flags {
		if v, set := in.flags[f.input]; set && cur.flag(f.input) != v {
			d = append(d, fmt.Sprintf("%s %v, not %v", f.input, cur.flag(f.input), v))
		}
	}
	for _, m := range []struct {
		what      string
		want, has map[string]string
	}{{"option", in.opts, cur.Options}, {"label", in.labels, cur.Labels}, {"ipam option", in.ipamOpts, cur.IPAM.Options}} {
		for _, k := range slices.Sorted(maps.Keys(m.want)) {
			if v, ok := m.has[k]; !ok || v != m.want[k] {
				d = append(d, m.what+" "+k)
			}
		}
	}
	if in.ipam != nil && !sameIpam(cur.IPAM.Config, in.ipam) {
		d = append(d, "ipamConfig")
	}
	return d
}

// sameIpam tells whether the network has the subnets given, each with the range, gateway and aux
// addresses given (a part not given is not compared). Addresses are compared parsed. An extra subnet
// counts only in an address family (IPv4, IPv6) the inputs give: docker adds one of the other itself.
func sameIpam(has, want []ipamEntry) bool {
	families := map[bool]bool{}
	for _, w := range want {
		p, _ := netip.ParsePrefix(w.Subnet)
		families[p.Addr().Is4()] = true
	}
	n := 0
	for _, h := range has {
		if p, err := netip.ParsePrefix(h.Subnet); err == nil && families[p.Addr().Is4()] {
			n++
		}
	}
	if n != len(want) {
		return false
	}
	eqPrefix := func(a, b string) bool {
		pa, ea := netip.ParsePrefix(a)
		pb, eb := netip.ParsePrefix(b)
		return ea == nil && eb == nil && pa == pb
	}
	eqAddr := func(a, b string) bool {
		a, _, _ = strings.Cut(a, "/") // docker may give a gateway with its prefix length
		pa, ea := netip.ParseAddr(a)
		pb, eb := netip.ParseAddr(b)
		return ea == nil && eb == nil && pa == pb
	}
	for _, w := range want {
		i := slices.IndexFunc(has, func(h ipamEntry) bool { return eqPrefix(h.Subnet, w.Subnet) })
		if i < 0 {
			return false
		}
		h := has[i]
		if w.IPRange != "" && !eqPrefix(h.IPRange, w.IPRange) || w.Gateway != "" && !eqAddr(h.Gateway, w.Gateway) {
			return false
		}
		for k, a := range w.AuxiliaryAddresses {
			if !eqAddr(h.AuxiliaryAddresses[k], a) {
				return false
			}
		}
	}
	return true
}

// createArgs are the docker arguments that create the network from the inputs.
func createArgs(in inputs) []string {
	a := []string{"network", "create"}
	for _, s := range []struct{ flag, v string }{{"--driver", in.driver}, {"--scope", in.scope}, {"--config-from", in.configFrom}, {"--ipam-driver", in.ipamDriver}} {
		if s.v != "" {
			a = append(a, s.flag+"="+s.v)
		}
	}
	for _, f := range flags {
		if v, set := in.flags[f.input]; set {
			a = append(a, f.cli+"="+strconv.FormatBool(v))
		}
	}
	for _, m := range []struct {
		flag string
		m    map[string]string
	}{{"--opt", in.opts}, {"--label", in.labels}, {"--ipam-opt", in.ipamOpts}} {
		for _, k := range slices.Sorted(maps.Keys(m.m)) {
			a = append(a, m.flag+"="+k+"="+m.m[k])
		}
	}
	for _, e := range in.ipam {
		a = append(a, "--subnet="+e.Subnet)
		if e.IPRange != "" {
			a = append(a, "--ip-range="+e.IPRange)
		}
		if e.Gateway != "" {
			a = append(a, "--gateway="+e.Gateway)
		}
		for _, h := range slices.Sorted(maps.Keys(e.AuxiliaryAddresses)) {
			a = append(a, "--aux-address="+h+"="+e.AuxiliaryAddresses[h])
		}
	}
	return append(a, "--", in.name)
}

// wanted is the network a create from the inputs makes, for the diff.
func wanted(in inputs) network {
	n := network{Name: in.name, Driver: in.driver, Scope: in.scope, Options: in.opts, Labels: in.labels}
	if n.Driver == "" {
		n.Driver = "bridge"
	}
	n.ConfigFrom.Network = in.configFrom
	n.IPAM.Driver, n.IPAM.Options, n.IPAM.Config = in.ipamDriver, in.ipamOpts, in.ipam
	n.Internal, n.Attachable, n.Ingress, n.EnableIPv6, n.ConfigOnly = in.flags["internal"], in.flags["attachable"], in.flags["ingress"], in.flags["enableIpv6"], in.flags["configOnly"]
	if v, set := in.flags["enableIpv4"]; set {
		n.EnableIPv4 = &v
	}
	return n
}

// describe is a network and its containers as text lines, for the diff.
func describe(n network, members map[string]string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "driver %s\nscope %s\n", n.Driver, n.Scope)
	for _, f := range flags {
		fmt.Fprintf(&b, "%s %v\n", f.input, n.flag(f.input))
	}
	if n.ConfigFrom.Network != "" {
		fmt.Fprintf(&b, "configFrom %s\n", n.ConfigFrom.Network)
	}
	for _, m := range []struct {
		what string
		m    map[string]string
	}{{"option", n.Options}, {"label", n.Labels}, {"ipam option", n.IPAM.Options}} {
		for _, k := range slices.Sorted(maps.Keys(m.m)) {
			fmt.Fprintf(&b, "%s %s=%s\n", m.what, k, hidden(k, m.m[k]))
		}
	}
	for _, e := range n.IPAM.Config {
		fmt.Fprintf(&b, "subnet %s iprange %s gateway %s", e.Subnet, e.IPRange, e.Gateway)
		for _, h := range slices.Sorted(maps.Keys(e.AuxiliaryAddresses)) {
			fmt.Fprintf(&b, " aux %s=%s", h, e.AuxiliaryAddresses[h])
		}
		b.WriteString("\n")
	}
	names := slices.Sorted(maps.Values(members))
	for _, name := range names {
		fmt.Fprintf(&b, "container %s\n", name)
	}
	return b.String()
}
