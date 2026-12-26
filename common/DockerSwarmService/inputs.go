// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

var (
	serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,62}$`)
	userName    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(:[A-Za-z0-9_][A-Za-z0-9_.-]*)?$`)
	signalName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9+]{0,31}$`)
	capName     = regexp.MustCompile(`^[A-Za-z_]{1,64}$`)
	objectID    = regexp.MustCompile(`^[a-z0-9]{1,64}$`)
	numericID   = regexp.MustCompile(`^[0-9]{1,10}$`)
)

// inputs are the checked inputs of the task.
type inputs struct {
	name, state, image, mode string
	args                     []string          // the positional args of a create
	env                      map[string]string // nil: not given
	nets                     []netWant         // turned into an item once the network IDs are known
	ids                      map[string]string // "secret <name>" or "config <name>" -> the ID given, "" to check it exists
	items                    []item
	resolve, force, diff     bool
	registryAuth             bool
	argvSecrets              map[string][]string // input -> the flag values that put one of its credentials on the CLI's command line
}

type netWant struct {
	name    string
	aliases []string
	opts    map[string]string
}

type res = struct{ NanoCPUs, MemoryBytes int64 }

func readInputs() (in inputs, err error) {
	if in.name, err = task.Required("name"); err != nil {
		return in, err
	}
	if !serviceName.MatchString(in.name) {
		return in, fmt.Errorf("the input name %q is not a service name: use up to 63 letters, digits and _ . -, starting with a letter or digit", in.name)
	}
	if in.state, err = task.Choice("state", "present", "absent"); err != nil {
		return in, err
	}
	if in.state == "" {
		in.state = "present"
	}
	var asArgs bool
	for _, b := range []struct {
		input string
		v     *bool
	}{{"forceUpdate", &in.force}, {"resolveImage", &in.resolve}, {"diff", &in.diff}, {"commandAsArgs", &asArgs}, {"withRegistryAuth", &in.registryAuth}} {
		if *b.v, _, err = task.Bool(b.input); err != nil {
			return in, err
		}
	}
	add := func(it item) { in.items = append(in.items, it) }

	if in.image = task.Input("image"); in.image != "" {
		if !imageRef.MatchString(in.image) {
			return in, fmt.Errorf("the input image %q is not an image reference such as nginx:1.27", in.image)
		}
		want, digest := normImage(in.image), strings.Contains(in.image, "@")
		add(item{name: "image", want: want, update: flags("--image=" + in.image), cur: func(s *spec) string {
			im := s.cs().Image
			if !digest { // the CLI may have added the registry's digest; only a digest given is compared
				im, _, _ = strings.Cut(im, "@")
			}
			return normImage(im)
		}})
	}
	if in.mode, err = task.Choice("mode", "replicated", "global", "replicated-job"); err != nil {
		return in, err
	}
	if in.mode != "" {
		add(item{name: "mode", want: in.mode, cur: (*spec).mode, create: []string{"--mode=" + in.mode}})
	}
	if v := task.Input("replicas"); v != "" && v != "-1" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 0 || n > math.MaxInt32 {
			return in, fmt.Errorf("the input replicas is %q, not -1 or a whole number from 0", v)
		}
		if in.mode == "global" {
			return in, fmt.Errorf("the input replicas does not apply to a global service")
		}
		it := scalar("replicas", v, "--replicas", v, (*spec).replicas)
		it.update = func(s *spec) []string {
			if s.Mode.ReplicatedJob != nil {
				return nil // the CLI cannot change the runs of a job in place
			}
			return []string{"--replicas=" + v}
		}
		add(it)
	}

	cmd, err := words("command")
	if err != nil {
		return in, err
	}
	args, err := words("args")
	if err != nil {
		return in, err
	}
	if asArgs {
		if cmd != nil && args != nil {
			return in, fmt.Errorf("the inputs command and args cannot both be given when commandAsArgs is true")
		}
		if cmd != nil {
			args, cmd = cmd, nil
		}
	}
	if cmd != nil {
		f := "--entrypoint=" + shellQuote(cmd)
		add(item{name: "command", want: strings.Join(cmd, "\n"), cur: func(s *spec) string { return strings.Join(s.cs().Command, "\n") }, create: []string{f}, update: flags(f)})
	}
	if args != nil {
		in.args = args
		add(item{name: "args", want: strings.Join(args, "\n"), cur: func(s *spec) string { return strings.Join(s.cs().Args, "\n") }, update: flags("--args=" + shellQuote(args))})
	}

	if in.env, err = readEnv(); err != nil {
		return in, err
	}
	if in.env != nil {
		add(listItem("env", envEntries(in.env), curEnv, byKey, "", "--env-add", "--env-rm"))
	}

	in.argvSecrets = map[string][]string{}
	if err := readMounts(add, in.argvSecrets); err != nil {
		return in, err
	}
	if err := readPublish(add); err != nil {
		return in, err
	}
	if in.nets, err = readNetworks(); err != nil {
		return in, err
	}

	for _, p := range []struct {
		input, create, add, rm string
		cur                    func(*spec) map[string]string
	}{
		{"labels", "--label", "--label-add", "--label-rm", func(s *spec) map[string]string { return s.Labels }},
		{"containerLabels", "--container-label", "--container-label-add", "--container-label-rm", func(s *spec) map[string]string { return s.cs().Labels }},
		{"sysctls", "--sysctl", "--sysctl-add", "--sysctl-rm", func(s *spec) map[string]string { return s.cs().Sysctls }},
	} {
		m, err := pairs(p.input)
		if err != nil {
			return in, err
		}
		if m != nil {
			add(listItem(p.input, mapEntries(m), func(s *spec) []entry { return mapEntries(p.cur(s)) }, byKey, p.create, p.add, p.rm))
		}
	}
	hosts, err := pairs("hosts")
	if err != nil {
		return in, err
	}
	if hosts != nil {
		var es []entry
		for _, h := range slices.Sorted(maps.Keys(hosts)) {
			ip := strings.TrimSpace(hosts[h])
			if _, err := netip.ParseAddr(ip); err != nil || strings.ContainsAny(h, ":") {
				return in, fmt.Errorf("the input hosts line %s=%s needs a host name and an IP address", h, ip)
			}
			es = append(es, hostEntry(h, ip))
		}
		add(listItem("hosts", es, curHosts, replaceAll, "--host", "--host-add", "--host-rm"))
	}
	for _, l := range []struct {
		input, create string
		cur           func(*spec) []string
	}{
		{"dns", "--dns", func(s *spec) []string { return s.cs().DNSConfig.Nameservers }},
		{"dnsSearch", "--dns-search", func(s *spec) []string { return s.cs().DNSConfig.Search }},
		{"dnsOptions", "--dns-option", func(s *spec) []string { return s.cs().DNSConfig.Options }},
		{"groups", "--group", func(s *spec) []string { return s.cs().Groups }},
	} {
		vs, err := lines(l.input)
		if err != nil {
			return in, err
		}
		for _, v := range vs {
			if _, err := netip.ParseAddr(v); err != nil && l.input == "dns" {
				return in, fmt.Errorf("the input dns holds %q, not an IP address", v)
			}
		}
		if vs != nil {
			add(listItem(l.input, strEntries(slices.Compact(slices.Sorted(slices.Values(vs)))), func(s *spec) []entry { return strEntries(l.cur(s)) },
				diffOnly, l.create, l.create+"-add", l.create+"-rm"))
		}
	}
	if err := readCaps(add); err != nil {
		return in, err
	}
	if err := readPlacement(add); err != nil {
		return in, err
	}
	if err := readResources(add); err != nil {
		return in, err
	}
	if err := readPolicies(add, in.mode); err != nil {
		return in, err
	}
	if err := readHealth(add); err != nil {
		return in, err
	}
	if err := readLogging(add, in.argvSecrets); err != nil {
		return in, err
	}
	if in.ids, err = readRefs(add); err != nil {
		return in, err
	}
	return in, readScalars(add)
}

// readEnv reads envFiles then env into one map (env wins); nil when neither is given. Values are masked.
func readEnv() (map[string]string, error) {
	env, err := pairs("env")
	if err != nil {
		return nil, err
	}
	for k, v := range env {
		// The CLI's env-file error would print a bad line as its bytes, which no mask matches.
		if !utf8.ValidString(k) || !utf8.ValidString(v) {
			return nil, fmt.Errorf("the input env has a name or value that is not valid UTF-8")
		}
		if !envKey.MatchString(k) {
			return nil, fmt.Errorf("the input env has the name %q, which holds a space or =", k)
		}
	}
	files := strings.FieldsFunc(task.Input("envFiles"), func(r rune) bool { return r == '\n' || r == '\r' })
	if env == nil && len(files) == 0 {
		return nil, nil
	}
	all := map[string]string{}
	for _, file := range files {
		if file = strings.TrimSpace(file); file == "" {
			continue
		}
		if err := oneLine("envFiles", file); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("the input envFiles: cannot read the file %q", file)
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(nil, 1<<20)
		for n := 1; sc.Scan(); n++ {
			line := strings.TrimLeft(strings.TrimSuffix(sc.Text(), "\r"), " \t")
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			switch {
			case !utf8.ValidString(line):
				return nil, fmt.Errorf("the input envFiles: %s line %d is not valid UTF-8", file, n)
			case !ok:
				// The docker CLI would copy that variable from the agent's own environment.
				return nil, fmt.Errorf("the input envFiles: %s line %d has no =: give each variable a value", file, n)
			case !envKey.MatchString(k):
				return nil, fmt.Errorf("the input envFiles: %s line %d has a name with a space, or no name", file, n)
			case hasCtl(v):
				return nil, fmt.Errorf("the input envFiles: %s line %d holds a control character", file, n)
			}
			all[k] = v
		}
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("the input envFiles: %s cannot be read: %v", file, err)
		}
	}
	maps.Copy(all, env)
	for _, k := range slices.Sorted(maps.Keys(all)) {
		// Any value may come from a secret; masking 1 to 3 characters would hide them everywhere in the log. A value
		// over the agent's 32 KiB logging command is not masked (the agent would refuse the line with an error
		// issue): it never reaches the log, only the env file or the CLI's environment.
		if len(all[k]) >= 4 && len(task.Escape(all[k])) <= 32<<10-len("##mz[task.setsecret]\n") {
			docker.Secret(all[k])
		}
	}
	return all, nil
}

func readMounts(add func(item), argvSecrets map[string][]string) error {
	list, err := yamlList("mounts")
	if list == nil || err != nil {
		return err
	}
	var es []entry
	for i, x := range list {
		f, err := asFields(fmt.Sprintf("the input mounts item %d", i+1), x, "source", "target", "type", "readonly", "labels", "propagation", "noCopy", "driverConfig", "tmpfsSize", "tmpfsMode")
		if err != nil {
			return err
		}
		var m mnt
		onArgv := false // a credential among the driver options
		if m.typ, err = f.choice("type", "bind", "volume", "tmpfs", "npipe"); err != nil {
			return err
		}
		if m.typ == "" {
			m.typ = "bind"
		}
		if m.source, err = f.str("source"); err != nil {
			return err
		}
		if m.target, err = f.str("target"); err != nil {
			return err
		}
		if m.target == "" || strings.HasPrefix(m.target, "-") || strings.HasPrefix(m.source, "-") {
			return fmt.Errorf("%s needs a target path, and neither path may start with -", f.what)
		}
		if m.readonly, _, err = f.flag("readonly"); err != nil {
			return err
		}
		if m.nocopy, _, err = f.flag("noCopy"); err != nil {
			return err
		}
		if m.labels, err = f.dict("labels"); err != nil {
			return err
		}
		if m.propagation, err = f.choice("propagation", "shared", "slave", "private", "rshared", "rslave", "rprivate"); err != nil {
			return err
		}
		if dc := f.m["driverConfig"]; dc != nil {
			d, err := asFields(f.what+" driverConfig", dc, "name", "options")
			if err != nil {
				return err
			}
			if m.driver, err = d.word("name"); err != nil {
				return err
			}
			if m.opts, err = d.dict("options"); err != nil {
				return err
			}
			// shortcut: the CLI takes volume options only as --mount text, so a credential among them is on its
			// argv (seen in ps) while it runs, with a warning; pass it through a file option of the driver if one has it.
			for k, v := range m.opts {
				if sensitive(k, v) { // such as a CIFS password: it goes on the command line, but never in the log
					docker.Secret(v)
					onArgv = onArgv || strings.TrimSpace(v) != ""
				}
			}
		}
		if s, err := f.str("tmpfsSize"); err != nil {
			return err
		} else if s != "" {
			if m.size, err = bytesOf(f.what+" tmpfsSize", s); err != nil {
				return err
			}
		}
		if s, err := f.str("tmpfsMode"); err != nil {
			return err
		} else if s != "" {
			if m.mode, err = octal(f.what+" tmpfsMode", s); err != nil {
				return err
			}
		}
		switch {
		case (m.typ == "bind" || m.typ == "npipe") && m.source == "":
			return fmt.Errorf("%s of type %s needs a source", f.what, m.typ)
		case m.typ == "tmpfs" && m.source != "":
			return fmt.Errorf("%s of type tmpfs takes no source", f.what)
		case m.typ != "volume" && (m.nocopy || m.labels != nil || f.has("driverConfig")):
			return fmt.Errorf("%s: labels, noCopy and driverConfig are only for a volume mount", f.what)
		case m.typ != "bind" && m.propagation != "":
			return fmt.Errorf("%s: propagation is only for a bind mount", f.what)
		case m.typ != "tmpfs" && (f.has("tmpfsSize") || f.has("tmpfsMode")):
			return fmt.Errorf("%s: tmpfsSize and tmpfsMode are only for a tmpfs mount", f.what)
		case slices.ContainsFunc(es, func(e entry) bool { return e.key == m.target }):
			return fmt.Errorf("the input mounts gives the target %s twice", m.target)
		}
		es = append(es, m.entry())
		if onArgv {
			argvSecrets["mounts"] = append(argvSecrets["mounts"], es[len(es)-1].flag)
		}
	}
	add(listItem("mounts", es, curMounts, byKey, "--mount", "--mount-add", "--mount-rm"))
	return nil
}

func readPublish(add func(item)) error {
	list, err := yamlList("publish")
	if list == nil || err != nil {
		return err
	}
	var es []entry
	for i, x := range list {
		f, err := asFields(fmt.Sprintf("the input publish item %d", i+1), x, "publishedPort", "targetPort", "protocol", "mode")
		if err != nil {
			return err
		}
		target, err := f.num("targetPort", 1, 65535)
		if err != nil {
			return err
		}
		if target == "" {
			return fmt.Errorf("%s needs targetPort", f.what)
		}
		published, err := f.num("publishedPort", 0, 65535)
		if err != nil {
			return err
		}
		proto, err := f.choice("protocol", "tcp", "udp", "sctp")
		if err != nil {
			return err
		}
		mode, err := f.choice("mode", "ingress", "host")
		if err != nil {
			return err
		}
		t, _ := strconv.ParseUint(target, 10, 32)
		p, _ := strconv.ParseUint("0"+published, 10, 32)
		e := portEntry(uint32(p), uint32(t), proto, mode)
		if slices.ContainsFunc(es, func(x entry) bool { return x.text == e.text }) {
			return fmt.Errorf("the input publish gives the port %s twice", e.text)
		}
		es = append(es, e)
	}
	// The CLI removes ports by target, protocol and mode, and skips an add equal to a port the service had:
	// a wanted port that shares those three with a removed one is put back by run's second update.
	add(listItem("publish", es, curPorts, diffOnly, "--publish", "--publish-add", "--publish-rm"))
	return nil
}

func readNetworks() ([]netWant, error) {
	list, err := yamlList("networks")
	if list == nil || err != nil {
		return nil, err
	}
	out := []netWant{} // given, even when empty: then every network is removed
	for i, x := range list {
		var n netWant
		if s, ok := x.(string); ok {
			n.name = strings.TrimSpace(s)
		} else {
			f, err := asFields(fmt.Sprintf("the input networks item %d", i+1), x, "name", "aliases", "options")
			if err != nil {
				return nil, err
			}
			if n.name, err = f.str("name"); err != nil {
				return nil, err
			}
			if n.aliases, err = f.list("aliases"); err != nil {
				return nil, err
			}
			for _, a := range n.aliases {
				if !objName.MatchString(a) {
					return nil, fmt.Errorf("%s has the alias %q, not a name of letters, digits and _ . -", f.what, a)
				}
			}
			if n.opts, err = f.dict("options"); err != nil {
				return nil, err
			}
			for k, v := range n.opts {
				if sensitive(k, v) { // the CLI lowercases every --network field
					docker.Secret(v)
					if l := strings.ToLower(v); l != v {
						docker.Secret(l)
					}
				}
			}
		}
		if !objName.MatchString(n.name) {
			return nil, fmt.Errorf("the input networks item %d has the name %q, not a network name or ID", i+1, n.name)
		}
		if slices.ContainsFunc(out, func(o netWant) bool { return o.name == n.name }) {
			return nil, fmt.Errorf("the input networks gives the network %s twice", n.name)
		}
		out = append(out, n)
	}
	return out, nil
}

func readCaps(add func(item)) error {
	var given [2][]string
	for i, input := range []string{"capAdd", "capDrop"} {
		vs, err := lines(input)
		if err != nil {
			return err
		}
		for _, v := range vs {
			if !capName.MatchString(v) || strings.EqualFold(v, "RESET") {
				return fmt.Errorf("the input %s holds %q, not a capability such as NET_ADMIN", input, v)
			}
		}
		given[i] = vs
	}
	if given[0] == nil && given[1] == nil {
		return nil
	}
	wa, wd := normCaps(given[0]), normCaps(given[1])
	for _, c := range wa {
		if slices.Contains(wd, c) {
			return fmt.Errorf("the inputs capAdd and capDrop both give %s", c)
		}
	}
	var names []string
	text := func(a, d []string) string {
		var s []string
		if given[0] != nil {
			s = append(s, "add "+strings.Join(a, ","))
		}
		if given[1] != nil {
			s = append(s, "drop "+strings.Join(d, ","))
		}
		return strings.Join(s, "\n")
	}
	it := item{want: text(wa, wd), cur: func(s *spec) string { return text(normCaps(s.cs().CapabilityAdd), normCaps(s.cs().CapabilityDrop)) }}
	if given[0] != nil {
		names = append(names, "capAdd")
	}
	if given[1] != nil {
		names = append(names, "capDrop")
	}
	it.name = strings.Join(names, ", ")
	for _, c := range wa {
		it.create = append(it.create, "--cap-add="+c)
	}
	for _, c := range wd {
		it.create = append(it.create, "--cap-drop="+c)
	}
	// RESET empties a list before the others apply, so both lists end up exactly as sent.
	it.update = func(s *spec) []string {
		a, d := wa, wd
		if given[0] == nil { // keep the adds, but an add would win over a wanted drop
			a = slices.DeleteFunc(normCaps(s.cs().CapabilityAdd), func(c string) bool { return slices.Contains(wd, c) })
		}
		if given[1] == nil {
			d = slices.DeleteFunc(normCaps(s.cs().CapabilityDrop), func(c string) bool { return slices.Contains(a, c) })
		}
		f := []string{"--cap-add=RESET"}
		for _, c := range a {
			f = append(f, "--cap-add="+c)
		}
		f = append(f, "--cap-drop=RESET")
		for _, c := range d {
			f = append(f, "--cap-drop="+c)
		}
		return f
	}
	add(it)
	return nil
}

func readPlacement(add func(item)) error {
	doc, err := yamlInput("placement")
	if doc == nil || err != nil {
		return err
	}
	f, err := asFields("the input placement", doc, "constraints", "preferences", "replicasMaxPerNode")
	if err != nil {
		return err
	}
	cons, err := f.list("constraints")
	if err != nil {
		return err
	}
	for _, c := range cons {
		if !strings.Contains(c, "==") && !strings.Contains(c, "!=") || strings.HasPrefix(c, "-") {
			return fmt.Errorf("the input placement constraint %q needs the form node.role==manager or node.labels.x!=y", c)
		}
	}
	if f.has("constraints") {
		add(listItem("placement.constraints", strEntries(cons), func(s *spec) []entry { return strEntries(s.TaskTemplate.Placement.Constraints) },
			diffOnly, "--constraint", "--constraint-add", "--constraint-rm"))
	}
	if p := f.m["preferences"]; p != nil {
		list, ok := p.([]any)
		if !ok {
			return fmt.Errorf("the input placement preferences must be a list such as [{spread: node.labels.zone}]")
		}
		var es []entry
		for i, x := range list {
			pf, err := asFields(fmt.Sprintf("the input placement preferences item %d", i+1), x, "spread")
			if err != nil {
				return err
			}
			v, err := pf.word("spread")
			if err != nil {
				return err
			}
			if v == "" {
				return fmt.Errorf("%s needs spread", pf.what)
			}
			es = append(es, entry{key: v, text: "spread=" + v, flag: "spread=" + v, rm: "spread=" + v})
		}
		add(listItem("placement.preferences", es, func(s *spec) []entry {
			var es []entry
			for _, p := range s.TaskTemplate.Placement.Preferences {
				v := p.Spread.SpreadDescriptor
				es = append(es, entry{key: v, text: "spread=" + v, flag: "spread=" + v, rm: "spread=" + v})
			}
			return es
		}, ordered, "--placement-pref", "--placement-pref-add", "--placement-pref-rm"))
	}
	if n, err := f.num("replicasMaxPerNode", 0, math.MaxInt32); err != nil {
		return err
	} else if n != "" {
		add(scalar("placement.replicasMaxPerNode", n, "--replicas-max-per-node", n, func(s *spec) string { return strconv.FormatUint(s.TaskTemplate.Placement.MaxReplicas, 10) }))
	}
	return nil
}

func readResources(add func(item)) error {
	for _, r := range []struct {
		input, flag string
		pick        func(*spec) *res
	}{
		{"limits", "--limit", func(s *spec) *res { return &s.TaskTemplate.Resources.Limits }},
		{"reservations", "--reserve", func(s *spec) *res { return &s.TaskTemplate.Resources.Reservations }},
	} {
		doc, err := yamlInput(r.input)
		if err != nil {
			return err
		}
		if doc == nil {
			continue
		}
		f, err := asFields("the input "+r.input, doc, "cpus", "memory")
		if err != nil {
			return err
		}
		if s, err := f.str("cpus"); err != nil {
			return err
		} else if s != "" {
			c, err := strconv.ParseFloat(s, 64)
			if err != nil || !(c > 0 && c <= 1e6) {
				return fmt.Errorf("the input %s cpus is %q, not a number of CPUs such as 0.5", r.input, s)
			}
			nano := int64(math.Round(c * 1e9))
			add(scalar(r.input+".cpus", strconv.FormatInt(nano, 10), r.flag+"-cpu", strconv.FormatFloat(float64(nano)/1e9, 'f', -1, 64),
				func(s *spec) string { return strconv.FormatInt(r.pick(s).NanoCPUs, 10) }))
		}
		if s, err := f.str("memory"); err != nil {
			return err
		} else if s != "" {
			b, err := bytesOf("the input "+r.input+" memory", s)
			if err != nil {
				return err
			}
			v := strconv.FormatInt(b, 10)
			add(scalar(r.input+".memory", v, r.flag+"-memory", v, func(s *spec) string { return strconv.FormatInt(r.pick(s).MemoryBytes, 10) }))
		}
	}
	return nil
}

// readPolicies reads restartConfig, updateConfig and rollbackConfig.
func readPolicies(add func(item), mode string) error {
	doc, err := yamlInput("restartConfig")
	if err != nil {
		return err
	}
	if doc != nil {
		f, err := asFields("the input restartConfig", doc, "condition", "delay", "maxAttempts", "window")
		if err != nil {
			return err
		}
		rp := func(s *spec) *struct {
			Condition     string
			Delay, Window *int64
			MaxAttempts   *uint64
		} {
			return &s.TaskTemplate.RestartPolicy
		}
		if v, err := f.choice("condition", "none", "on-failure", "any"); err != nil {
			return err
		} else if v != "" {
			add(scalar("restartConfig.condition", v, "--restart-condition", v, func(s *spec) string { return rp(s).Condition }))
		}
		for _, d := range []struct {
			key, flag string
			cur       func(*spec) *int64
		}{{"delay", "--restart-delay", func(s *spec) *int64 { return rp(s).Delay }}, {"window", "--restart-window", func(s *spec) *int64 { return rp(s).Window }}} {
			if v, err := f.dur(d.key); err != nil {
				return err
			} else if v != "" {
				add(scalar("restartConfig."+d.key, v, d.flag, v, func(s *spec) string { return durPtr(d.cur(s)) }))
			}
		}
		if v, err := f.num("maxAttempts", 0, math.MaxInt32); err != nil {
			return err
		} else if v != "" {
			add(scalar("restartConfig.maxAttempts", v, "--restart-max-attempts", v, func(s *spec) string {
				if p := rp(s).MaxAttempts; p != nil {
					return strconv.FormatUint(*p, 10)
				}
				return ""
			}))
		}
	}
	for _, u := range []struct {
		input, prefix string
		actions       []string
		pick          func(*spec) *specUpdate
	}{
		{"updateConfig", "--update-", []string{"continue", "pause", "rollback"}, func(s *spec) *specUpdate { return &s.UpdateConfig }},
		{"rollbackConfig", "--rollback-", []string{"continue", "pause"}, func(s *spec) *specUpdate { return &s.RollbackConfig }},
	} {
		doc, err := yamlInput(u.input)
		if err != nil {
			return err
		}
		if doc == nil {
			continue
		}
		if mode == "replicated-job" {
			return fmt.Errorf("the input %s does not apply to a replicated-job service", u.input)
		}
		f, err := asFields("the input "+u.input, doc, "parallelism", "delay", "failureAction", "monitor", "maxFailureRatio", "order")
		if err != nil {
			return err
		}
		if v, err := f.num("parallelism", 0, math.MaxInt32); err != nil {
			return err
		} else if v != "" {
			add(scalar(u.input+".parallelism", v, u.prefix+"parallelism", v, func(s *spec) string { return strconv.FormatUint(u.pick(s).Parallelism, 10) }))
		}
		for _, d := range []struct {
			key, flag string
			cur       func(*specUpdate) int64
		}{{"delay", "delay", func(c *specUpdate) int64 { return c.Delay }}, {"monitor", "monitor", func(c *specUpdate) int64 { return c.Monitor }}} {
			if v, err := f.dur(d.key); err != nil {
				return err
			} else if v != "" {
				add(scalar(u.input+"."+d.key, v, u.prefix+d.flag, v, func(s *spec) string { return durText(d.cur(u.pick(s))) }))
			}
		}
		if v, err := f.choice("failureAction", u.actions...); err != nil {
			return err
		} else if v != "" {
			add(scalar(u.input+".failureAction", v, u.prefix+"failure-action", v, func(s *spec) string { return u.pick(s).FailureAction }))
		}
		if v, err := f.choice("order", "stop-first", "start-first"); err != nil {
			return err
		} else if v != "" {
			add(scalar(u.input+".order", v, u.prefix+"order", v, func(s *spec) string { return u.pick(s).Order }))
		}
		if s, err := f.str("maxFailureRatio"); err != nil {
			return err
		} else if s != "" {
			r, err := strconv.ParseFloat(s, 32)
			if err != nil || r < 0 || r > 1 {
				return fmt.Errorf("the input %s maxFailureRatio is %q, not a number from 0 to 1", u.input, s)
			}
			v := strconv.FormatFloat(float64(float32(r)), 'f', -1, 32)
			add(scalar(u.input+".maxFailureRatio", v, u.prefix+"max-failure-ratio", v, func(s *spec) string {
				return strconv.FormatFloat(float64(u.pick(s).MaxFailureRatio), 'f', -1, 32)
			}))
		}
	}
	return nil
}

func readHealth(add func(item)) error {
	doc, err := yamlInput("healthcheck")
	if doc == nil || err != nil {
		return err
	}
	f, err := asFields("the input healthcheck", doc, "test", "interval", "timeout", "retries", "startPeriod")
	if err != nil {
		return err
	}
	hc := func(s *spec) string { return strings.Join(s.cs().Healthcheck.Test, "\n") }
	none, cmd := false, ""
	switch t := f.m["test"].(type) {
	case nil:
	case string:
		cmd, none = strings.TrimSpace(t), strings.TrimSpace(t) == "NONE"
	case []any:
		first := ""
		if len(t) > 0 {
			first = fmt.Sprint(t[0])
		}
		switch {
		case first == "NONE" && len(t) == 1:
			none = true
		case first == "CMD-SHELL" && len(t) == 2:
			cmd = strings.TrimSpace(fmt.Sprint(t[1]))
		default:
			return fmt.Errorf("the input healthcheck test must be one command line (run by the image's shell), [CMD-SHELL, <command line>] or NONE: the docker CLI cannot set a [CMD, ...] list")
		}
	default:
		return fmt.Errorf("the input healthcheck test must be a command line or a list")
	}
	if none {
		if len(f.m) > 1 {
			return fmt.Errorf("the input healthcheck test NONE turns the check off and takes no other keys")
		}
		add(item{name: "healthcheck.test", want: "NONE", cur: hc, create: []string{"--no-healthcheck"}, update: flags("--no-healthcheck")})
		return nil
	}
	if f.has("test") {
		if cmd == "" || hasCtl(cmd) {
			return fmt.Errorf("the input healthcheck test is empty or holds a control character")
		}
		add(scalar("healthcheck.test", "CMD-SHELL\n"+cmd, "--health-cmd", cmd, hc))
	}
	for _, d := range []struct {
		key, flag string
		cur       func(*spec) int64
	}{
		{"interval", "--health-interval", func(s *spec) int64 { return s.cs().Healthcheck.Interval }},
		{"timeout", "--health-timeout", func(s *spec) int64 { return s.cs().Healthcheck.Timeout }},
		{"startPeriod", "--health-start-period", func(s *spec) int64 { return s.cs().Healthcheck.StartPeriod }},
	} {
		if v, err := f.dur(d.key); err != nil {
			return err
		} else if v != "" {
			add(scalar("healthcheck."+d.key, v, d.flag, v, func(s *spec) string { return durText(d.cur(s)) }))
		}
	}
	if v, err := f.num("retries", 0, math.MaxInt32); err != nil {
		return err
	} else if v != "" {
		add(scalar("healthcheck.retries", v, "--health-retries", v, func(s *spec) string { return strconv.Itoa(s.cs().Healthcheck.Retries) }))
	}
	return nil
}

func readLogging(add func(item), argvSecrets map[string][]string) error {
	doc, err := yamlInput("logging")
	if doc == nil || err != nil {
		return err
	}
	f, err := asFields("the input logging", doc, "driver", "options")
	if err != nil {
		return err
	}
	driver, err := f.word("driver")
	if err != nil {
		return err
	}
	opts, err := f.dict("options")
	if err != nil {
		return err
	}
	if driver == "" {
		return fmt.Errorf("the input logging needs driver (the CLI sets log options only with the driver)")
	}
	text := func(name string, o map[string]string) string {
		if !f.has("options") {
			return name
		}
		return name + "\n" + kv(o)
	}
	fl := []string{"--log-driver=" + driver}
	// shortcut: the CLI takes log options only as --log-opt, so a credential (a splunk-token) is on its argv
	// (seen in ps) while it runs, with a warning; masked in the log only. Move to a file option of the driver if one has it.
	for _, k := range slices.Sorted(maps.Keys(opts)) {
		if sensitive(k, opts[k]) {
			docker.Secret(opts[k])
			if strings.TrimSpace(opts[k]) != "" {
				argvSecrets["logging"] = append(argvSecrets["logging"], k+"="+opts[k])
			}
		}
		fl = append(fl, "--log-opt="+k+"="+opts[k])
	}
	add(item{name: "logging", want: text(driver, opts), cur: func(s *spec) string { return text(s.TaskTemplate.LogDriver.Name, s.TaskTemplate.LogDriver.Options) },
		create: fl, update: flags(fl...)})
	return nil
}

// readRefs reads secrets and configs; it returns every name with the ID given ("" when none), checked
// once the CLI can look them up.
func readRefs(add func(item)) (map[string]string, error) {
	ids := map[string]string{}
	for _, r := range []struct {
		input, kind, nameKey, idKey, flag string
	}{{"secrets", "secret", "secretName", "secretId", "--secret"}, {"configs", "config", "configName", "configId", "--config"}} {
		list, err := yamlList(r.input)
		if err != nil {
			return nil, err
		}
		if list == nil {
			continue
		}
		var es []entry
		for i, x := range list {
			f, err := asFields(fmt.Sprintf("the input %s item %d", r.input, i+1), x, r.nameKey, r.idKey, "filename", "uid", "gid", "mode")
			if err != nil {
				return nil, err
			}
			name, err := f.str(r.nameKey)
			if err != nil {
				return nil, err
			}
			if !objName.MatchString(name) {
				return nil, fmt.Errorf("%s needs %s, a name of letters, digits and _ . -, not %q", f.what, r.nameKey, name)
			}
			id, err := f.str(r.idKey)
			if err != nil {
				return nil, err
			}
			if id != "" && !objectID.MatchString(id) {
				return nil, fmt.Errorf("%s has %s %q, not an ID", f.what, r.idKey, id)
			}
			ids[r.kind+" "+name] = id // every name is looked up: a rebuild must not remove the service and then fail to create it
			file, err := f.str("filename")
			if err != nil {
				return nil, err
			}
			if file == "" {
				file = name
			}
			if strings.HasPrefix(file, "-") || strings.ContainsAny(file, ",\"") {
				return nil, fmt.Errorf("%s has the filename %q, which starts with - or holds a comma or a quote", f.what, file)
			}
			ug := map[string]string{"uid": "0", "gid": "0"}
			for _, k := range []string{"uid", "gid"} {
				if v, err := f.str(k); err != nil {
					return nil, err
				} else if v != "" {
					if !numericID.MatchString(v) {
						return nil, fmt.Errorf("%s has %s %q, not a number", f.what, k, v)
					}
					ug[k] = v
				}
			}
			mode := uint32(0o444)
			if v, err := f.str("mode"); err != nil {
				return nil, err
			} else if v != "" {
				if mode, err = octal(f.what+" mode", v); err != nil {
					return nil, err
				}
			}
			es = append(es, refEntry(name, file, ug["uid"], ug["gid"], mode))
		}
		add(listItem(r.input, es, curRefs(r.kind == "secret"), replaceAll, r.flag, r.flag+"-add", r.flag+"-rm"))
	}
	return ids, nil
}

// readScalars reads the plain one-value options.
func readScalars(add func(item)) error {
	absPath := regexp.MustCompile(`^(/|[A-Za-z]:[\\/])`)
	for _, s := range []struct {
		input, flag string
		ok          func(string) bool
		cur         func(*spec) string
	}{
		{"hostname", "--hostname", func(v string) bool { return !strings.HasPrefix(v, "-") }, func(s *spec) string { return s.cs().Hostname }},
		{"user", "--user", userName.MatchString, func(s *spec) string { return s.cs().User }},
		{"workingDir", "--workdir", absPath.MatchString, func(s *spec) string { return s.cs().Dir }},
		{"stopSignal", "--stop-signal", signalName.MatchString, func(s *spec) string { return s.cs().StopSignal }},
	} {
		v := task.Input(s.input)
		if v == "" {
			continue
		}
		if err := oneLine(s.input, v); err != nil {
			return err
		}
		if !s.ok(v) {
			return fmt.Errorf("the input %s value %q is not valid here", s.input, v)
		}
		add(scalar(s.input, v, s.flag, v, s.cur))
	}
	if v := task.Input("stopGracePeriod"); v != "" {
		d, err := duration("the input stopGracePeriod", v)
		if err != nil {
			return err
		}
		add(scalar("stopGracePeriod", d.String(), "--stop-grace-period", d.String(), func(s *spec) string { return durPtr(s.cs().StopGracePeriod) }))
	}
	if v, err := task.Choice("endpointMode", "vip", "dnsrr"); err != nil {
		return err
	} else if v != "" {
		add(scalar("endpointMode", v, "--endpoint-mode", v, func(s *spec) string { return cmp(s.EndpointSpec.Mode, "vip") }))
	}
	for _, b := range []struct {
		input, flag string
		cur         func(*spec) string
	}{
		{"init", "--init", func(s *spec) string {
			if p := s.cs().Init; p != nil {
				return strconv.FormatBool(*p)
			}
			return ""
		}},
		{"readOnly", "--read-only", func(s *spec) string { return strconv.FormatBool(s.cs().ReadOnly) }},
		{"tty", "--tty", func(s *spec) string { return strconv.FormatBool(s.cs().TTY) }},
	} {
		v, set, err := task.Bool(b.input)
		if err != nil {
			return err
		}
		if set {
			add(scalar(b.input, strconv.FormatBool(v), b.flag, strconv.FormatBool(v), b.cur))
		}
	}
	return nil
}

// cmp is v, or def when v is empty.
func cmp(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
