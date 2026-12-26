// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
)

// daemon is a fake swarm manager. Its service create and update apply the flags the task sends as the
// docker CLI 27.5 does, with the order of adds and removes of each list, so a second run can be checked.
type daemon struct {
	svcs    map[string]*spec
	raw     map[string]string // a service given as inspect JSON, returned as is
	nets    map[string]string // network name -> ID
	ids     map[string]string // "secret <name>" -> ID
	envFile string            // the env file the last create read
	digest  string            // the registry's digest of every tag; "" makes buildx missing
	f       docker.Fake
}

// resolved is the image as the CLI stores it: with the registry's digest unless --no-resolve-image.
func (d *daemon) resolved(image string, fl []flagKV) string {
	if slices.Contains(fl, flagKV{"no-resolve-image", ""}) || d.digest == "" || strings.Contains(image, "@") {
		return image
	}
	return image + "@" + d.digest
}

func newDaemon() *daemon {
	d := &daemon{svcs: map[string]*spec{}, raw: map[string]string{},
		nets: map[string]string{"web": "netweb000001", "backend": "netback00002"},
		ids:  map[string]string{"secret db-pass": "sec000001", "secret api-key": "sec000002", "config app-conf": "cfg000001"}}
	d.f.Reply = d.reply
	return d
}

func fail(msg string) (cmdrun.Result, error) {
	return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
}

type flagKV struct{ k, v string }

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	last := args[len(args)-1]
	var fl []flagKV
	var rest []string
	for i, a := range args[2:] {
		if a == "--" {
			rest = args[2+i+1:]
			break
		}
		k, v, _ := strings.Cut(strings.TrimPrefix(a, "--"), "=")
		fl = append(fl, flagKV{k, v})
	}
	switch args[0] + " " + args[1] {
	case "buildx imagetools":
		if d.digest == "" {
			return fail("docker: 'buildx' is not a docker command.\nSee 'docker --help'")
		}
		return cmdrun.Result{Stdout: `{"mediaType":"application/vnd.oci.image.index.v1+json","digest":"` + d.digest + `","size":10229}`}, nil
	case "service inspect":
		if r, ok := d.raw[last]; ok {
			return cmdrun.Result{Stdout: r}, nil
		}
		s := d.svcs[last]
		if s == nil {
			return fail("Error: no such service: " + last)
		}
		b, _ := json.Marshal([]any{map[string]any{"ID": "svcid-" + last, "Spec": s, "PreviousSpec": s}})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "network inspect":
		for name, id := range d.nets {
			if last == name || last == id {
				return cmdrun.Result{Stdout: `[{"Name":"` + name + `","Id":"` + id + `"}]`}, nil
			}
		}
		return fail("Error response from daemon: network " + last + " not found")
	case "secret inspect", "config inspect":
		id, ok := d.ids[args[0]+" "+last]
		if !ok {
			return fail("Error response from daemon: no such " + args[0] + ": " + last)
		}
		if args[2] == "--format={{.ID}}" {
			return cmdrun.Result{Stdout: id}, nil
		}
		// A big config: cmdrun keeps only the first 1 MiB of its full inspect, data included.
		return cmdrun.Result{Stdout: `[{"ID":"` + id + `","Spec":{"Data":"aGVsbG8`}, nil
	case "service rm":
		if d.svcs[last] == nil && d.raw[last] == "" {
			return fail("Error: no such service: " + last)
		}
		delete(d.svcs, last)
		delete(d.raw, last)
		return cmdrun.Result{Stdout: last}, nil
	case "service create":
		s := &spec{}
		if err := d.apply(s, fl, true); err != nil {
			return fail(err.Error())
		}
		for _, f := range fl {
			if f.k == "name" {
				s.Name = f.v
			}
		}
		if d.svcs[s.Name] != nil {
			return fail("Error response from daemon: rpc error: code = AlreadyExists desc = name conflicts with an existing object")
		}
		s.cs().Image = d.resolved(rest[0], fl)
		if len(rest) > 1 {
			s.cs().Args = rest[1:]
		}
		if s.mode() == "replicated" && s.Mode.Replicated == nil {
			one := uint64(1)
			s.Mode.Replicated = &struct{ Replicas *uint64 }{&one}
		}
		d.svcs[s.Name] = s
		return cmdrun.Result{Stdout: "svcid-" + s.Name}, nil
	case "service update":
		old := d.svcs[last]
		if old == nil {
			return fail("Error: no such service: " + last)
		}
		b, _ := json.Marshal(old)
		s := &spec{}
		_ = json.Unmarshal(b, s)
		if err := d.apply(s, fl, false); err != nil {
			return fail(err.Error())
		}
		d.svcs[last] = s
		return cmdrun.Result{Stdout: last}, nil
	}
	return fail("unknown command " + strings.Join(args, " "))
}

// shlexSplit splits as github.com/google/shlex does, for the quoting the task writes.
func shlexSplit(s string) []string {
	var out []string
	var cur strings.Builder
	in, quote := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote:
			if c == '\'' {
				quote = false
			} else {
				cur.WriteByte(c)
			}
		case c == '\'':
			quote, in = true, true
		case c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
			in = true
		case c == ' ':
			if in {
				out = append(out, cur.String())
				cur.Reset()
				in = false
			}
		default:
			cur.WriteByte(c)
			in = true
		}
	}
	if in {
		out = append(out, cur.String())
	}
	return out
}

func csvMap(v string) map[string]string {
	fields, _ := csv.NewReader(strings.NewReader(v)).Read()
	m := map[string]string{}
	for _, f := range fields {
		k, val, _ := strings.Cut(f, "=")
		if _, dup := m[k]; dup {
			m[k] += "\x00" + val
		} else {
			m[k] = val
		}
	}
	return m
}

func multi(m map[string]string, k string) []string {
	if m[k] == "" {
		return nil
	}
	return strings.Split(m[k], "\x00")
}

func kvMap(vs []string) map[string]string {
	if len(vs) == 0 {
		return nil
	}
	m := map[string]string{}
	for _, v := range vs {
		k, val, _ := strings.Cut(v, "=")
		m[k] = val
	}
	return m
}

func pref(v string) (p struct {
	Spread struct{ SpreadDescriptor string }
}) {
	p.Spread.SpreadDescriptor = strings.TrimPrefix(v, "spread=")
	return p
}

func durNS(v string) int64 { d, _ := time.ParseDuration(v); return int64(d) }

func capNorm(c string) string {
	c = strings.ToUpper(c)
	if c == "ALL" || c == "RESET" || strings.HasPrefix(c, "CAP_") {
		return c
	}
	return "CAP_" + c
}

func (d *daemon) apply(s *spec, fl []flagKV, create bool) error {
	cs := s.cs()
	vals := func(k string) []string {
		var out []string
		for _, f := range fl {
			if f.k == k {
				out = append(out, f.v)
			}
		}
		return out
	}
	has := func(k string) bool { return len(vals(k)) > 0 }
	tt := &s.TaskTemplate
	for _, f := range fl {
		v := f.v
		u64, _ := strconv.ParseUint(v, 10, 64)
		switch f.k {
		case "mode":
			s.Mode = spec{}.Mode
			switch v {
			case "global":
				s.Mode.Global = &struct{}{}
			case "replicated-job":
				one := uint64(1)
				s.Mode.ReplicatedJob = &struct{ TotalCompletions *uint64 }{&one}
			}
		case "replicas":
			switch {
			case s.Mode.ReplicatedJob != nil:
				s.Mode.ReplicatedJob.TotalCompletions = &u64
			case s.Mode.Global != nil:
				return errors.New("replicas can only be used with replicated or replicated-job mode")
			default:
				s.Mode.Replicated = &struct{ Replicas *uint64 }{&u64}
			}
		case "entrypoint":
			cs.Command = shlexSplit(v)
		case "args":
			cs.Args = shlexSplit(v)
		case "image":
			cs.Image = d.resolved(v, fl)
		case "env-file":
			b, err := os.ReadFile(v)
			if err != nil {
				return err
			}
			d.envFile = string(b)
			cs.Env = strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		case "hostname":
			cs.Hostname = v
		case "user":
			cs.User = v
		case "workdir":
			cs.Dir = v
		case "stop-signal":
			cs.StopSignal = v
		case "stop-grace-period":
			n := durNS(v)
			cs.StopGracePeriod = &n
		case "endpoint-mode":
			s.EndpointSpec.Mode = v
		case "init":
			b := v == "true"
			cs.Init = &b
		case "read-only":
			cs.ReadOnly = v == "true"
		case "tty":
			cs.TTY = v == "true"
		case "limit-cpu", "reserve-cpu", "limit-memory", "reserve-memory":
			r := &tt.Resources.Limits
			if strings.HasPrefix(f.k, "reserve") {
				r = &tt.Resources.Reservations
			}
			if strings.HasSuffix(f.k, "cpu") {
				c, _ := strconv.ParseFloat(v, 64)
				r.NanoCPUs = int64(math.Round(c * 1e9))
			} else {
				r.MemoryBytes, _ = strconv.ParseInt(v, 10, 64)
			}
		case "restart-condition":
			tt.RestartPolicy.Condition = v
		case "restart-delay":
			n := durNS(v)
			tt.RestartPolicy.Delay = &n
		case "restart-window":
			n := durNS(v)
			tt.RestartPolicy.Window = &n
		case "restart-max-attempts":
			tt.RestartPolicy.MaxAttempts = &u64
		case "health-cmd":
			cs.Healthcheck.Test = []string{"CMD-SHELL", v}
		case "no-healthcheck":
			if has("health-cmd") || has("health-interval") || has("health-retries") {
				return errors.New("--no-healthcheck conflicts with --health-* options")
			}
			cs.Healthcheck = containerSpec{}.Healthcheck
			cs.Healthcheck.Test = []string{"NONE"}
		case "health-interval":
			cs.Healthcheck.Interval = durNS(v)
		case "health-timeout":
			cs.Healthcheck.Timeout = durNS(v)
		case "health-start-period":
			cs.Healthcheck.StartPeriod = durNS(v)
		case "health-retries":
			cs.Healthcheck.Retries, _ = strconv.Atoi(v)
		case "replicas-max-per-node":
			tt.Placement.MaxReplicas = u64
		case "log-driver":
			tt.LogDriver.Name, tt.LogDriver.Options = v, kvMap(vals("log-opt"))
		}
		for _, p := range []struct {
			prefix string
			c      *specUpdate
		}{{"update-", &s.UpdateConfig}, {"rollback-", &s.RollbackConfig}} {
			switch strings.TrimPrefix(f.k, p.prefix) {
			case f.k:
			case "parallelism":
				p.c.Parallelism = u64
			case "delay":
				p.c.Delay = durNS(v)
			case "monitor":
				p.c.Monitor = durNS(v)
			case "failure-action":
				p.c.FailureAction = v
			case "order":
				p.c.Order = v
			case "max-failure-ratio":
				r, _ := strconv.ParseFloat(v, 32)
				p.c.MaxFailureRatio = float32(r)
			}
		}
	}
	// Lists. A create sets each from its flag; an update applies -add and -rm in the CLI's order.
	sfx := func(k, kind string) string {
		if create {
			return k
		}
		return k + "-" + kind
	}
	mount := func(v string) specMount {
		m := csvMap(v)
		var o specMount
		o.Type, o.Source, o.Target, o.ReadOnly = m["type"], m["source"], m["target"], m["readonly"] == "true"
		o.BindOptions.Propagation = m["bind-propagation"]
		o.VolumeOptions.NoCopy = m["volume-nocopy"] == "true"
		o.VolumeOptions.Labels = kvMap(multi(m, "volume-label"))
		o.VolumeOptions.DriverConfig.Name = m["volume-driver"]
		o.VolumeOptions.DriverConfig.Options = kvMap(multi(m, "volume-opt"))
		o.TmpfsOptions.SizeBytes, _ = strconv.ParseInt(m["tmpfs-size"], 10, 64)
		md, _ := strconv.ParseUint(m["tmpfs-mode"], 8, 32)
		o.TmpfsOptions.Mode = uint32(md)
		return o
	}
	type port = struct {
		Protocol, PublishMode     string
		TargetPort, PublishedPort uint32
	}
	parsePort := func(v string) port {
		m := csvMap(v)
		p, _ := strconv.ParseUint(m["published"], 10, 32)
		t, _ := strconv.ParseUint(m["target"], 10, 32)
		return port{Protocol: m["protocol"], PublishMode: m["mode"], TargetPort: uint32(t), PublishedPort: uint32(p)}
	}
	netOf := func(v string) (specNet, error) {
		m := csvMap(strings.ToLower(v)) // as the CLI reads --network: every field in lower case
		id := ""
		for name, nid := range d.nets {
			if m["name"] == name || m["name"] == nid {
				id = nid
			}
		}
		if id == "" {
			return specNet{}, fmt.Errorf("network %s not found", m["name"])
		}
		return specNet{Target: id, Aliases: multi(m, "alias"), DriverOpts: kvMap(multi(m, "driver-opt"))}, nil
	}
	ref := func(kind, v string) specRef {
		m := csvMap(v)
		var r specRef
		if kind == "secret" {
			r.SecretName = m["source"]
		} else {
			r.ConfigName = m["source"]
		}
		r.File.Name, r.File.UID, r.File.GID = m["target"], m["uid"], m["gid"]
		md, _ := strconv.ParseUint(m["mode"], 0, 32)
		r.File.Mode = uint32(md)
		return r
	}
	sortedSet := func(old []string, add, rm []string) []string {
		l := append(append([]string{}, old...), add...)
		var out []string
		for _, x := range l {
			if !slices.Contains(out, x) && !slices.Contains(rm, x) {
				out = append(out, x)
			}
		}
		sort.Strings(out)
		return out
	}
	if create {
		cs.Labels, s.Labels, cs.Sysctls = kvMap(vals("container-label")), kvMap(vals("label")), kvMap(vals("sysctl"))
		for _, v := range vals("mount") {
			cs.Mounts = append(cs.Mounts, mount(v))
		}
		for _, v := range vals("publish") {
			s.EndpointSpec.Ports = append(s.EndpointSpec.Ports, parsePort(v))
		}
		for _, v := range vals("network") {
			n, err := netOf(v)
			if err != nil {
				return err
			}
			tt.Networks = append(tt.Networks, n)
		}
		for _, v := range vals("host") {
			h, ip, _ := strings.Cut(v, ":")
			cs.Hosts = append(cs.Hosts, ip+" "+h)
		}
		cs.DNSConfig.Nameservers, cs.DNSConfig.Search, cs.DNSConfig.Options = vals("dns"), vals("dns-search"), vals("dns-option")
		cs.Groups, tt.Placement.Constraints = vals("group"), vals("constraint")
		for _, v := range vals("placement-pref") {
			tt.Placement.Preferences = append(tt.Placement.Preferences, pref(v))
		}
		for _, c := range vals("cap-add") {
			cs.CapabilityAdd = append(cs.CapabilityAdd, capNorm(c))
		}
		for _, c := range vals("cap-drop") {
			cs.CapabilityDrop = append(cs.CapabilityDrop, capNorm(c))
		}
	} else {
		// env: remove, then add (a bare NAME takes its value from the CLI's environment)
		env := map[string]string{}
		for _, e := range cs.Env {
			k, v, _ := strings.Cut(e, "=")
			env[k] = v
		}
		for _, k := range vals("env-rm") {
			delete(env, k)
		}
		for _, a := range vals("env-add") {
			k, v, ok := strings.Cut(a, "=")
			if !ok {
				for _, e := range d.f.Last.Env {
					if ek, ev, _ := strings.Cut(e, "="); ek == k {
						v = ev
					}
				}
			}
			env[k] = v
		}
		cs.Env = nil
		for _, k := range slices.Sorted(func(y func(string) bool) {
			for k := range env {
				if !y(k) {
					return
				}
			}
		}) {
			cs.Env = append(cs.Env, k+"="+env[k])
		}
		// labels and container labels: add, then remove; sysctls: remove, then add
		for _, l := range []struct {
			flag  string
			m     *map[string]string
			rmFst bool
		}{{"label", &s.Labels, false}, {"container-label", &cs.Labels, false}, {"sysctl", &cs.Sysctls, true}} {
			if *l.m == nil {
				*l.m = map[string]string{}
			}
			if l.rmFst {
				for _, k := range vals(l.flag + "-rm") {
					delete(*l.m, k)
				}
			}
			for k, v := range kvMap(vals(l.flag + "-add")) {
				(*l.m)[k] = v
			}
			if !l.rmFst {
				for _, k := range vals(l.flag + "-rm") {
					delete(*l.m, k)
				}
			}
		}
		// mounts: an add replaces the mount of its target; a remove of the target wins
		by := map[string]specMount{}
		for _, v := range vals("mount-add") {
			m := mount(v)
			if _, dup := by[m.Target]; dup {
				return errors.New("duplicate mount target")
			}
			by[m.Target] = m
		}
		for _, m := range cs.Mounts {
			if _, ok := by[m.Target]; !ok {
				by[m.Target] = m
			}
		}
		cs.Mounts = nil
		for _, t := range slices.Sorted(func(y func(string) bool) {
			for k := range by {
				if !y(k) {
					return
				}
			}
		}) {
			if !slices.Contains(vals("mount-rm"), t) {
				cs.Mounts = append(cs.Mounts, by[t])
			}
		}
		// ports: remove from the old ones by target, protocol and mode; an add equal to an old port is skipped
		str := func(p port) string {
			return fmt.Sprintf("%d:%d/%s/%s", p.PublishedPort, p.TargetPort, p.Protocol, p.PublishMode)
		}
		var oldPorts []string
		var ports []port
		for _, p := range s.EndpointSpec.Ports {
			oldPorts = append(oldPorts, str(p))
			if !slices.ContainsFunc(vals("publish-rm"), func(v string) bool {
				r := parsePort(v)
				return r.TargetPort == p.TargetPort && r.Protocol == p.Protocol && r.PublishMode == p.PublishMode
			}) {
				ports = append(ports, p)
			}
		}
		for _, v := range vals("publish-add") {
			if p := parsePort(v); !slices.Contains(oldPorts, str(p)) {
				ports = append(ports, p)
			}
		}
		s.EndpointSpec.Ports = ports
		// networks: remove, then add; adding one still attached is an error
		var nets []specNet
		for _, n := range tt.Networks {
			if !slices.ContainsFunc(vals("network-rm"), func(v string) bool { return v == n.Target || d.nets[v] == n.Target }) {
				nets = append(nets, n)
			}
		}
		for _, v := range vals("network-add") {
			n, err := netOf(v)
			if err != nil {
				return err
			}
			if slices.ContainsFunc(nets, func(x specNet) bool { return x.Target == n.Target }) {
				return fmt.Errorf("service is already attached to network %s", n.Target)
			}
			nets = append(nets, n)
		}
		tt.Networks = nets
		// hosts: remove host names (with the IP when given), then append, without duplicates
		var hosts []string
		for _, e := range cs.Hosts {
			f := strings.Fields(e)
			names := f[1:]
			for _, rm := range vals("host-rm") {
				h, ip, _ := strings.Cut(rm, ":")
				if ip != "" && ip != f[0] {
					continue
				}
				names = slices.DeleteFunc(names, func(n string) bool { return n == h })
			}
			if len(names) > 0 {
				hosts = append(hosts, f[0]+" "+strings.Join(names, " "))
			}
		}
		for _, v := range vals("host-add") {
			h, ip, _ := strings.Cut(v, ":")
			if !slices.Contains(hosts, ip+" "+h) {
				hosts = append(hosts, ip+" "+h)
			}
		}
		cs.Hosts = hosts
		// DNS, groups and constraints: add, drop duplicates, remove, sort
		cs.DNSConfig.Nameservers = sortedSet(cs.DNSConfig.Nameservers, vals("dns-add"), vals("dns-rm"))
		cs.DNSConfig.Search = sortedSet(cs.DNSConfig.Search, vals("dns-search-add"), vals("dns-search-rm"))
		cs.DNSConfig.Options = sortedSet(cs.DNSConfig.Options, vals("dns-option-add"), vals("dns-option-rm"))
		cs.Groups = sortedSet(cs.Groups, vals("group-add"), vals("group-rm"))
		tt.Placement.Constraints = sortedSet(tt.Placement.Constraints, vals("constraint-add"), vals("constraint-rm"))
		// placement preferences: remove, then append
		prefs := tt.Placement.Preferences[:0:0]
		for _, p := range tt.Placement.Preferences {
			if !slices.Contains(vals("placement-pref-rm"), "spread="+p.Spread.SpreadDescriptor) {
				prefs = append(prefs, p)
			}
		}
		for _, v := range vals("placement-pref-add") {
			prefs = append(prefs, pref(v))
		}
		tt.Placement.Preferences = prefs
		// capabilities: RESET empties a list; an add un-drops, a drop un-adds
		toAdd, toDrop := map[string]bool{}, map[string]bool{}
		for _, c := range vals("cap-add") {
			toAdd[capNorm(c)] = true
		}
		for _, c := range vals("cap-drop") {
			toDrop[capNorm(c)] = true
		}
		capAdd, capDrop := map[string]bool{}, map[string]bool{}
		for _, c := range cs.CapabilityAdd {
			capAdd[c] = true
		}
		for _, c := range cs.CapabilityDrop {
			capDrop[c] = true
		}
		if toAdd["RESET"] {
			capAdd = map[string]bool{}
			delete(toAdd, "RESET")
		}
		if toDrop["RESET"] {
			capDrop = map[string]bool{}
			delete(toDrop, "RESET")
		}
		for c := range toDrop {
			if !toAdd[c] {
				if capAdd[c] {
					delete(capAdd, c)
				} else {
					capDrop[c] = true
				}
			}
		}
		for c := range toAdd {
			if capDrop[c] {
				delete(capDrop, c)
			} else {
				capAdd[c] = true
			}
		}
		list := func(m map[string]bool) []string {
			var out []string
			for c := range m {
				out = append(out, c)
			}
			sort.Strings(out)
			if slices.Contains(out, "ALL") {
				return []string{"ALL"}
			}
			return out
		}
		cs.CapabilityAdd, cs.CapabilityDrop = list(capAdd), list(capDrop)
	}
	// secrets and configs: a create sets them; an update removes by name, then appends
	for _, r := range []struct {
		kind string
		refs *[]specRef
	}{{"secret", &cs.Secrets}, {"config", &cs.Configs}} {
		var refs []specRef
		if !create {
			for _, x := range *r.refs {
				if !slices.Contains(vals(r.kind+"-rm"), x.SecretName+x.ConfigName) {
					refs = append(refs, x)
				}
			}
		}
		for _, v := range vals(sfx(r.kind, "add")) {
			refs = append(refs, ref(r.kind, v))
		}
		*r.refs = refs
	}
	return nil
}
