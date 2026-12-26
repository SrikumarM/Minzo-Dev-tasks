// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/task"
)

// netWant is one entry of the networks input.
type netWant struct {
	name, ipv4, ipv6, mac, gwPriority string
	aliases, links                    []string
	driverOpts                        map[string]string
}

// special reads the options that need more than one flag or a structured value.
func (s *spec) special() error {
	for _, f := range []func() error{s.envAndCommand, s.restartPolicy, s.ports, s.volumes, s.mounts, s.networks,
		s.healthcheck, s.devices, s.deviceRequests, s.hosts} {
		if err := f(); err != nil {
			return err
		}
	}
	if s.platform != "" {
		// Compared with the container's own image: os/arch, and the variant when one is given.
		want := normPlatform(s.platform)
		n := len(strings.Split(want, "/"))
		s.add(&item{key: "platform", want: want, cur: func(st *view) any {
			p := []string{text(at(st.cim, "Os")), text(at(st.cim, "Architecture")), text(at(st.cim, "Variant"))}
			return normPlatform(strings.Join(p[:n], "/"))
		}})
	}
	return nil
}

func normPlatform(p string) string {
	parts := strings.Split(strings.ToLower(p), "/")
	if len(parts) > 1 {
		if a, ok := map[string]string{"x86_64": "amd64", "x86-64": "amd64", "aarch64": "arm64"}[parts[1]]; ok {
			parts[1] = a
		}
	}
	// v8 is arm64's only variant, and images often leave it out.
	if len(parts) == 3 && parts[1] == "arm64" && parts[2] == "v8" {
		parts = parts[:2]
	}
	return strings.Join(parts, "/")
}

func (s *spec) add(it *item) { s.items = append(s.items, it) }

func (s *spec) envAndCommand() error {
	env, err := readEnv()
	if err != nil {
		return err
	}
	if env != nil {
		s.env = env
		s.add(&item{key: "env", want: env, hidden: true, cur: func(st *view) any { return envMap(at(st.c, "Config.Env")) },
			extra: func(st *view) any {
				// The docker CLI adds the proxies of the agent user's ~/.docker/config.json to every new container.
				m := envMap(at(st.img, "Config.Env"))
				for k, v := range envMap(at(st.c, "Config.Env")) {
					switch strings.ToUpper(k) {
					case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "FTP_PROXY", "ALL_PROXY":
						m[k] = v
					}
				}
				return m
			}})
	}
	cmd, err := words("command")
	if err != nil {
		return err
	}
	ep, err := words("entrypoint")
	if err != nil {
		return err
	}
	for _, w := range append(slices.Clone(cmd), ep...) {
		if strings.ContainsRune(w, 0) {
			return fmt.Errorf("the input command or entrypoint holds a NUL byte")
		}
	}
	switch {
	case len(ep) > 0:
		// The docker CLI takes one program as --entrypoint; the rest goes before the command, so the
		// container runs the same words. Compare both together.
		s.entrypoint, s.args = ep[0], append(ep[1:], cmd...)
		want := jsonText(append(slices.Clone(ep), cmd...))
		s.add(&item{key: "entrypoint", want: want, cur: func(st *view) any {
			return jsonText(append(textList(at(st.c, "Config.Entrypoint")), textList(at(st.c, "Config.Cmd"))...))
		}})
	case len(cmd) > 0:
		s.args = cmd
		s.add(&item{key: "command", want: jsonText(cmd), cur: func(st *view) any { return jsonText(textList(at(st.c, "Config.Cmd"))) }})
	}
	return nil
}

func envMap(v any) map[string]string {
	out := map[string]string{}
	for _, e := range textList(v) {
		k, val, _ := strings.Cut(e, "=")
		out[k] = val
	}
	return out
}

func (s *spec) restartPolicy() error {
	p, err := task.Choice("restartPolicy", "no", "on-failure", "always", "unless-stopped")
	if err != nil {
		return err
	}
	retries := task.Input("restartRetries")
	if retries != "" {
		if p != "on-failure" {
			return fmt.Errorf("the input restartRetries needs restartPolicy on-failure")
		}
		n, err := intOf("restartRetries", retries, 0, 1<<31-1)
		if err != nil {
			return err
		}
		if n > 0 {
			p += ":" + strconv.FormatInt(n, 10)
		}
	}
	if p == "" {
		return nil
	}
	f := []string{"--restart=" + p}
	s.add(&item{key: "restartPolicy", flags: f, update: f, want: p, cur: func(st *view) any {
		name := text(at(st.c, "HostConfig.RestartPolicy.Name"))
		if name == "" {
			name = "no"
		}
		if n := text(at(st.c, "HostConfig.RestartPolicy.MaximumRetryCount")); n != "" && n != "0" {
			name += ":" + n
		}
		return name
	}})
	return nil
}

// portRange reads a port or a range a-b.
func portRange(what, v string) (lo, hi int, err error) {
	a, b, isRange := strings.Cut(v, "-")
	if lo, err = strconv.Atoi(a); err != nil || lo < 1 || lo > 65535 {
		return 0, 0, fmt.Errorf("%s has %q, not a port from 1 to 65535", what, v)
	}
	hi = lo
	if isRange {
		if hi, err = strconv.Atoi(b); err != nil || hi < lo || hi > 65535 {
			return 0, 0, fmt.Errorf("%s has %q, not a port range such as 8000-8010", what, v)
		}
	}
	return lo, hi, nil
}

func protoOf(what, v string) (string, string, error) {
	v, proto, ok := strings.Cut(v, "/")
	if !ok {
		return v, "tcp", nil
	}
	if proto = strings.ToLower(proto); proto != "tcp" && proto != "udp" && proto != "sctp" {
		return "", "", fmt.Errorf("%s has the protocol %q, not tcp, udp or sctp", what, proto)
	}
	return v, proto, nil
}

func (s *spec) ports() error {
	defIP := task.Input("defaultHostIp")
	if defIP != "" {
		if e1, e2 := ip("the input defaultHostIp", defIP, false), ip("", defIP, true); e1 != nil && e2 != nil {
			return e1
		}
	}
	pub, err := lines("publishedPorts", true)
	if err != nil {
		return err
	}
	var published []string // container ports, which Docker also exposes
	if len(pub) > 0 {
		it := &item{key: "publishedPorts"}
		var want []string
		for _, p := range pub {
			what := "the input publishedPorts"
			if err := word("publishedPorts", p); err != nil {
				return err
			}
			rest, proto, err := protoOf(what, p)
			if err != nil {
				return err
			}
			hostIP := ""
			if strings.HasPrefix(rest, "[") {
				end := strings.Index(rest, "]:")
				if end < 0 {
					return fmt.Errorf("%s has %q: write an IPv6 address as [::1]:8080:80", what, p)
				}
				hostIP, rest = rest[1:end], rest[end+2:]
				if err := ip(what+" address", hostIP, true); err != nil {
					return err
				}
			}
			parts := strings.Split(rest, ":")
			if hostIP == "" && len(parts) == 3 {
				hostIP, parts = parts[0], parts[1:]
				if err := ip(what+" address", hostIP, false); err != nil {
					return err
				}
			} else if len(parts) > 2 || hostIP != "" && len(parts) != 2 {
				return fmt.Errorf("%s has %q, not [ip:][hostPort:]containerPort[/protocol]", what, p)
			}
			hostPort, cport := "", parts[len(parts)-1]
			if len(parts) == 2 {
				hostPort = parts[0]
			}
			if hostIP == "" {
				hostIP = defIP
			}
			clo, chi, err := portRange(what, cport)
			if err != nil {
				return err
			}
			hlo, hhi := 0, 0
			if hostPort != "" {
				if hlo, hhi, err = portRange(what, hostPort); err != nil {
					return err
				}
				if chi > clo && hhi-hlo != chi-clo {
					return fmt.Errorf("%s has %q: the host and container ranges differ in size", what, p)
				}
			}
			for c := clo; c <= chi; c++ {
				hp := hostPort
				if chi > clo && hostPort != "" {
					hp = strconv.Itoa(hlo + c - clo)
				}
				key := strconv.Itoa(c) + "/" + proto
				want = append(want, key+"="+bracket(hostIP)+":"+hp)
				published = append(published, key)
			}
			flag := cport + "/" + proto
			if hostPort != "" || hostIP != "" {
				flag = hostPort + ":" + flag
			}
			if hostIP != "" {
				flag = bracket(hostIP) + ":" + flag
			}
			it.flags = append(it.flags, "--publish="+flag)
		}
		it.want = want
		it.cur = func(st *view) any {
			var out []string
			b, _ := at(st.c, "HostConfig.PortBindings").(map[string]any)
			for k, v := range b {
				l, _ := v.([]any)
				for _, x := range l {
					m, _ := x.(map[string]any)
					out = append(out, k+"="+bracket(text(m["HostIp"]))+":"+text(m["HostPort"]))
				}
			}
			return out
		}
		s.add(it)
	}
	exp, err := lines("exposedPorts", true)
	if err != nil {
		return err
	}
	if len(exp) > 0 {
		it := &item{key: "exposedPorts", cur: func(st *view) any { return keysOf(at(st.c, "Config.ExposedPorts")) }}
		var want []string
		for _, e := range exp {
			what := "the input exposedPorts"
			if err := word("exposedPorts", e); err != nil {
				return err
			}
			rest, proto, err := protoOf(what, e)
			if err != nil {
				return err
			}
			lo, hi, err := portRange(what, rest)
			if err != nil {
				return err
			}
			for p := lo; p <= hi; p++ {
				want = append(want, strconv.Itoa(p)+"/"+proto)
			}
			it.flags = append(it.flags, "--expose="+rest+"/"+proto)
		}
		it.want = want
		it.extra = func(st *view) any { return append(keysOf(at(st.img, "Config.ExposedPorts")), published...) }
		s.add(it)
	}
	return nil
}

func bracket(ip string) string {
	if strings.Contains(ip, ":") {
		return "[" + ip + "]"
	}
	return ip
}

func (s *spec) volumes() error {
	vols, err := lines("volumes", false)
	if err != nil {
		return err
	}
	var binds, anon, flags []string
	for _, v := range vols {
		if err := oneLine("volumes", v); err != nil {
			return err
		}
		parts := strings.Split(v, ":")
		// A Windows source such as C:\data holds a colon of its own.
		if len(parts) > 1 && len(parts[0]) == 1 && strings.HasPrefix(parts[1], `\`) {
			parts = append([]string{parts[0] + ":" + parts[1]}, parts[2:]...)
		}
		switch {
		case len(parts) > 3 || slices.Contains(parts, ""):
			return fmt.Errorf("the input volumes has %q, not source:target[:mode] or target", v)
		case strings.HasPrefix(v, "-"):
			return fmt.Errorf("the input volumes value %q starts with -", v)
		case len(parts) == 1:
			anon = append(anon, v)
		default:
			// The docker CLI turns a relative source (./data) into an absolute path: do the same first.
			if src := parts[0]; src == "." || strings.HasPrefix(src, "./") || strings.HasPrefix(src, "../") || strings.HasPrefix(src, `.\`) {
				abs, err := filepath.Abs(src)
				if err != nil {
					return fmt.Errorf("the input volumes source %q: %v", src, err)
				}
				v = strings.Join(append([]string{abs}, parts[1:]...), ":")
			}
			binds = append(binds, v)
		}
		flags = append(flags, "--volume="+v)
	}
	if len(binds) > 0 || len(anon) > 0 {
		s.add(&item{key: "volumes", flags: flags, want: binds, cur: pathList("HostConfig.Binds", same)})
		s.add(&item{key: "volumes", want: anon, cur: func(st *view) any { return keysOf(at(st.c, "Config.Volumes")) },
			extra: func(st *view) any {
				// A bind's target and the image's own volumes also show here.
				out := keysOf(at(st.img, "Config.Volumes"))
				for _, b := range textList(at(st.c, "HostConfig.Binds")) {
					if p := strings.Split(b, ":"); len(p) > 1 {
						out = append(out, p[1])
					}
				}
				return out
			}})
	}
	return nil
}

// flatten writes decoded JSON as sorted path=value lines, leaving out empty values, so two mounts (or
// device requests) compare by the settings they hold.
func flatten(prefix string, v any, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			flatten(prefix+"."+k, x[k], out)
		}
	case []any:
		var parts []string
		for _, e := range x {
			if inner, ok := e.([]any); ok {
				parts = append(parts, strings.Join(textList(inner), ","))
			} else {
				parts = append(parts, text(e))
			}
		}
		if len(parts) > 0 {
			*out = append(*out, prefix+"="+strings.Join(parts, ";"))
		}
	default:
		if t := text(x); t != "" && t != "false" && t != "0" {
			*out = append(*out, prefix+"="+t)
		}
	}
}

// canon is one object as a single comparable line.
func canon(v any) string {
	var l []string
	flatten("", v, &l)
	return strings.Join(l, " ")
}

// canonList reads a list of objects at p as canonical lines.
func canonList(p string) func(*view) any {
	return func(st *view) any {
		var out []string
		l, _ := at(st.c, p).([]any)
		for _, x := range l {
			out = append(out, canon(x))
		}
		return out
	}
}

// decoded turns a Go value into the generic JSON shape the inspect output has.
func decoded(v any) any {
	b, _ := json.Marshal(v)
	var out any
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.UseNumber()
	_ = d.Decode(&out)
	return out
}

func (s *spec) mounts() error {
	doc, err := yamlInput("mounts")
	if err != nil || doc == nil {
		return err
	}
	list, ok := doc.([]any)
	if !ok {
		return fmt.Errorf("the input mounts must be a YAML list of mounts")
	}
	it := &item{key: "mounts", cur: canonList("HostConfig.Mounts")}
	var want []string
	targets := map[string]bool{}
	for i, x := range list {
		what := fmt.Sprintf("the input mounts item %d", i+1)
		f, err := asFields(what, x, "type", "source", "target", "readOnly", "consistency", "propagation", "noCopy", "labels",
			"volumeDriver", "volumeOptions", "tmpfsSize", "tmpfsMode", "tmpfsOptions", "createMountpoint", "nonRecursive",
			"readOnlyNonRecursive", "readOnlyForceRecursive", "subpath")
		if err != nil {
			return err
		}
		str := map[string]string{}
		for _, k := range []string{"type", "source", "target", "consistency", "propagation", "volumeDriver", "tmpfsSize", "tmpfsMode", "subpath"} {
			if str[k], err = f.str(k); err != nil {
				return err
			}
		}
		flags := map[string]bool{}
		for _, k := range []string{"readOnly", "noCopy", "createMountpoint", "nonRecursive", "readOnlyNonRecursive", "readOnlyForceRecursive"} {
			if flags[k], _, err = f.flag(k); err != nil {
				return err
			}
		}
		labels, err := f.dict("labels")
		if err != nil {
			return err
		}
		vopts, err := f.dict("volumeOptions")
		if err != nil {
			return err
		}
		if maskOpts(vopts) {
			s.onArgv("mounts")
		}
		if _, ok := f.m["tmpfsOptions"]; ok {
			return fmt.Errorf("%s: the docker CLI cannot pass tmpfsOptions; use the tmpfs input (path:options) instead", what)
		}
		typ := str["type"]
		if typ == "" {
			typ = "volume"
		}
		if !slices.Contains([]string{"bind", "volume", "tmpfs", "npipe", "cluster", "image"}, typ) {
			return fmt.Errorf("%s has type %q, not bind, volume, tmpfs, npipe, cluster or image", what, typ)
		}
		tgt := str["target"]
		if tgt == "" || !(path.IsAbs(tgt) || len(tgt) > 2 && tgt[1] == ':') {
			return fmt.Errorf("%s needs an absolute target", what)
		}
		if targets[tgt] {
			return fmt.Errorf("%s: the target %s is given twice", what, tgt)
		}
		targets[tgt] = true
		if (typ == "bind" || typ == "npipe" || typ == "image") && str["source"] == "" {
			return fmt.Errorf("%s of type %s needs a source", what, typ)
		}
		if typ == "tmpfs" && str["source"] != "" {
			return fmt.Errorf("%s of type tmpfs takes no source", what)
		}
		if c := str["consistency"]; c != "" && !slices.Contains([]string{"cached", "consistent", "default", "delegated"}, c) {
			return fmt.Errorf("%s has consistency %q, not cached, consistent, default or delegated", what, c)
		}
		if p := str["propagation"]; p != "" && !slices.Contains([]string{"private", "rprivate", "shared", "rshared", "slave", "rslave"}, p) {
			return fmt.Errorf("%s has propagation %q, not private, rprivate, shared, rshared, slave or rslave", what, p)
		}
		bindOnly := str["propagation"] != "" || flags["createMountpoint"] || flags["nonRecursive"] || flags["readOnlyNonRecursive"] || flags["readOnlyForceRecursive"]
		volOnly := flags["noCopy"] || len(labels) > 0 || len(vopts) > 0 || str["volumeDriver"] != ""
		tmpOnly := str["tmpfsSize"] != "" || str["tmpfsMode"] != ""
		if bindOnly && typ != "bind" || volOnly && typ != "volume" || tmpOnly && typ != "tmpfs" || str["subpath"] != "" && typ != "volume" && typ != "image" {
			return fmt.Errorf("%s has a key that does not fit type %s", what, typ)
		}
		n := 0
		for _, k := range []string{"nonRecursive", "readOnlyNonRecursive", "readOnlyForceRecursive"} {
			if flags[k] {
				n++
			}
		}
		if n > 1 {
			return fmt.Errorf("%s: nonRecursive, readOnlyNonRecursive and readOnlyForceRecursive exclude each other", what)
		}
		if (flags["readOnlyNonRecursive"] || flags["readOnlyForceRecursive"]) && !flags["readOnly"] {
			return fmt.Errorf("%s: readOnlyNonRecursive and readOnlyForceRecursive need readOnly true", what)
		}
		// The CLI's --mount fields, and the same mount as the daemon keeps it in HostConfig.Mounts.
		csv := []string{"type=" + typ}
		m := map[string]any{"Type": typ, "Target": tgt}
		// As the docker CLI does: a relative source starting with . is taken from the working folder.
		if src := str["source"]; !filepath.IsAbs(src) && strings.HasPrefix(src, ".") {
			abs, err := filepath.Abs(src)
			if err != nil {
				return fmt.Errorf("%s source %q: %v", what, src, err)
			}
			str["source"] = abs
		}
		if src := str["source"]; src != "" {
			csv, m["Source"] = append(csv, "source="+src), src
		}
		csv = append(csv, "target="+tgt)
		if flags["readOnly"] {
			csv, m["ReadOnly"] = append(csv, "readonly=true"), true
		}
		if c := str["consistency"]; c != "" {
			csv, m["Consistency"] = append(csv, "consistency="+c), c
		}
		bind := map[string]any{}
		if p := str["propagation"]; p != "" {
			csv, bind["Propagation"] = append(csv, "bind-propagation="+p), p
		}
		for k, v := range map[string]string{"nonRecursive": "disabled", "readOnlyNonRecursive": "writable", "readOnlyForceRecursive": "readonly"} {
			if flags[k] {
				csv, bind[strings.ToUpper(k[:1])+k[1:]] = append(csv, "bind-recursive="+v), true
			}
		}
		if flags["createMountpoint"] {
			csv, bind["CreateMountpoint"] = append(csv, "bind-create-src=true"), true
		}
		vol, drv := map[string]any{}, map[string]any{}
		if flags["noCopy"] {
			csv, vol["NoCopy"] = append(csv, "volume-nocopy=true"), true
		}
		for _, k := range slices.Sorted(maps.Keys(labels)) {
			csv = append(csv, "volume-label="+k+"="+labels[k])
		}
		if len(labels) > 0 {
			vol["Labels"] = labels
		}
		if d := str["volumeDriver"]; d != "" {
			csv, drv["Name"] = append(csv, "volume-driver="+d), d
		}
		for _, k := range slices.Sorted(maps.Keys(vopts)) {
			csv = append(csv, "volume-opt="+k+"="+vopts[k])
		}
		if len(vopts) > 0 {
			drv["Options"] = vopts
		}
		if len(drv) > 0 {
			vol["DriverConfig"] = drv
		}
		if sp := str["subpath"]; sp != "" {
			if typ == "image" {
				csv, m["ImageOptions"] = append(csv, "image-subpath="+sp), map[string]any{"Subpath": sp}
			} else {
				csv, vol["Subpath"] = append(csv, "volume-subpath="+sp), sp
			}
		}
		tmp := map[string]any{}
		if v := str["tmpfsSize"]; v != "" {
			b, err := bytesOf("mounts tmpfsSize", v)
			if err != nil {
				return err
			}
			csv, tmp["SizeBytes"] = append(csv, "tmpfs-size="+strconv.FormatInt(b, 10)), b
		}
		if v := str["tmpfsMode"]; v != "" {
			mode, err := strconv.ParseUint(v, 8, 32)
			if err != nil || mode > 0o7777 {
				return fmt.Errorf("%s has tmpfsMode %q, not an octal mode such as 1777", what, v)
			}
			csv, tmp["Mode"] = append(csv, "tmpfs-mode="+strconv.FormatUint(mode, 8)), mode
		}
		for k, sub := range map[string]map[string]any{"BindOptions": bind, "VolumeOptions": vol, "TmpfsOptions": tmp} {
			if len(sub) > 0 {
				m[k] = sub
			}
		}
		it.flags = append(it.flags, "--mount="+csvField(csv))
		want = append(want, canon(decoded(m)))
	}
	it.want = want
	s.add(it)
	return nil
}

func (s *spec) networks() error {
	mode := task.Input("networkMode")
	if mode != "" {
		if err := word("networkMode", mode); err != nil {
			return err
		}
		norm := func(m string) string {
			if m == "default" {
				return "bridge"
			}
			return m
		}
		want := norm(mode)
		s.networkMode = mode
		s.add(&item{key: "networkMode", want: want, cur: func(st *view) any { return norm(st.peer(text(at(st.c, "HostConfig.NetworkMode")))) }})
	}
	mac := strings.ToLower(task.Input("macAddress"))
	if mac != "" {
		if _, err := net.ParseMAC(mac); err != nil || strings.ContainsAny(mac, " \n") {
			return fmt.Errorf("the input macAddress %q is not a MAC address", mac)
		}
		s.add(&item{key: "macAddress", flags: []string{"--mac-address=" + mac}, want: mac, cur: func(st *view) any {
			if m := strings.ToLower(text(at(st.c, "Config.MacAddress"))); m != "" {
				return m
			}
			nets, _ := at(st.c, "NetworkSettings.Networks").(map[string]any)
			for _, k := range slices.Sorted(maps.Keys(nets)) {
				if m := strings.ToLower(text(at(nets[k].(map[string]any), "MacAddress"))); m == mac {
					return m
				}
			}
			return ""
		}})
	}
	doc, err := yamlInput("networks")
	if err != nil {
		return err
	}
	if doc != nil {
		list, ok := doc.([]any)
		if !ok {
			return fmt.Errorf("the input networks must be a YAML list of networks")
		}
		seen := map[string]bool{}
		for i, x := range list {
			what := fmt.Sprintf("the input networks item %d", i+1)
			if name, isText := x.(string); isText {
				x = map[string]any{"name": name}
			}
			f, err := asFields(what, x, "name", "ipv4Address", "ipv6Address", "aliases", "links", "macAddress", "driverOpts", "gwPriority")
			if err != nil {
				return err
			}
			var n netWant
			for k, to := range map[string]*string{"name": &n.name, "ipv4Address": &n.ipv4, "ipv6Address": &n.ipv6, "macAddress": &n.mac, "gwPriority": &n.gwPriority} {
				if *to, err = f.str(k); err != nil {
					return err
				}
			}
			if !netName.MatchString(n.name) {
				return fmt.Errorf("%s needs a name of letters, digits and _ . -, starting with a letter or digit", what)
			}
			if seen[n.name] {
				return fmt.Errorf("%s: the network %s is given twice", what, n.name)
			}
			seen[n.name] = true
			if n.ipv4 != "" {
				if err := ip(what+" ipv4Address", n.ipv4, false); err != nil {
					return err
				}
			}
			if n.ipv6 != "" {
				if err := ip(what+" ipv6Address", n.ipv6, true); err != nil {
					return err
				}
			}
			if n.mac = strings.ToLower(n.mac); n.mac != "" {
				if _, err := net.ParseMAC(n.mac); err != nil {
					return fmt.Errorf("%s has macAddress %q, not a MAC address", what, n.mac)
				}
			}
			if n.gwPriority != "" {
				if _, err := intOf(what+" gwPriority", n.gwPriority, -1<<31, 1<<31-1); err != nil {
					return err
				}
			}
			if n.aliases, err = f.list("aliases"); err != nil {
				return err
			}
			if n.links, err = f.list("links"); err != nil {
				return err
			}
			for _, w := range append(slices.Clone(n.aliases), n.links...) {
				if strings.ContainsAny(w, " ,=") || strings.HasPrefix(w, "-") {
					return fmt.Errorf("%s has the alias or link %q, which holds a space, comma or = or starts with -", what, w)
				}
			}
			for i, l := range n.links {
				n.links[i] = normLink(l)
			}
			if n.driverOpts, err = f.dict("driverOpts"); err != nil {
				return err
			}
			if maskOpts(n.driverOpts) {
				s.onArgv("networks")
			}
			for k, v := range n.driverOpts {
				if strings.ContainsAny(k+v, ",\"") {
					return fmt.Errorf("%s has a driverOpts entry with a comma or quote", what)
				}
			}
			s.nets = append(s.nets, n)
		}
		if len(s.nets) > 0 {
			switch m := strings.ToLower(mode); {
			case m == "host" || m == "none" || strings.HasPrefix(m, "container:"):
				return fmt.Errorf("the input networks cannot be used with networkMode %s", mode)
			}
		}
	}
	// docker create joins one network: networkMode, else the first network. The rest are connected after.
	first := -1
	for i, n := range s.nets {
		if n.name == mode || mode == "" && i == 0 {
			first = i
		}
	}
	s.createNet = mode
	for i, n := range s.nets {
		if i == first {
			s.createNet = netFlag(n)
			continue
		}
		if n.mac != "" {
			return fmt.Errorf("the input networks: macAddress works only on the network the container is created with (%s)", s.nets[max(first, 0)].name)
		}
		s.connect = append(s.connect, n)
	}
	return nil
}

func normLink(l string) string {
	name, alias, ok := strings.Cut(strings.TrimPrefix(l, "/"), ":")
	if !ok {
		alias = name
	}
	return name + ":" + alias[strings.LastIndex(alias, "/")+1:]
}

// netFlag is the --network value of docker create for n: its name, or the CLI's key=value form.
func netFlag(n netWant) string {
	f := []string{"name=" + n.name}
	for _, a := range n.aliases {
		f = append(f, "alias="+a)
	}
	for k, v := range map[string]string{"ip": n.ipv4, "ip6": n.ipv6, "mac-address": n.mac, "gw-priority": n.gwPriority} {
		if v != "" {
			f = append(f, k+"="+v)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(n.driverOpts)) {
		f = append(f, "driver-opt="+k+"="+n.driverOpts[k])
	}
	if len(f) == 1 {
		return n.name
	}
	slices.Sort(f[1:])
	return csvField(f)
}

func (s *spec) healthcheck() error {
	doc, err := yamlInput("healthcheck")
	if err != nil || doc == nil {
		return err
	}
	f, err := asFields("the input healthcheck", doc, "test", "interval", "timeout", "retries", "startPeriod", "startInterval", "testCliCompatible")
	if err != nil {
		return err
	}
	if s.testCli, _, err = f.flag("testCliCompatible"); err != nil {
		return err
	}
	it := &item{key: "healthcheck", subset: true, want: map[string]string{}}
	want := it.want.(map[string]string)
	if t, ok := f.m["test"]; ok && t != nil {
		var test []string
		switch x := t.(type) {
		case []any:
			if test, err = f.list("test"); err != nil {
				return err
			}
		case string:
			test = []string{"CMD-SHELL", x}
			if strings.EqualFold(x, "NONE") {
				test = []string{"NONE"}
			}
		default:
			return fmt.Errorf("the input healthcheck test must be a command line or a list")
		}
		switch {
		case len(test) == 0:
			return fmt.Errorf("the input healthcheck test is empty")
		case strings.EqualFold(test[0], "NONE") && len(test) == 1:
			test = []string{"NONE"}
			it.flags = append(it.flags, "--no-healthcheck")
		case test[0] == "CMD-SHELL" && len(test) == 2:
			it.flags = append(it.flags, "--health-cmd="+test[1])
		case test[0] == "CMD" && len(test) > 1:
			// The docker CLI takes a shell command only: the words run through the image's shell.
			test = []string{"CMD-SHELL", shellQuote(test[1:])}
			it.flags = append(it.flags, "--health-cmd="+test[1])
		default:
			return fmt.Errorf("the input healthcheck test must be a command line, [CMD, ...], [CMD-SHELL, line] or NONE")
		}
		if strings.TrimSpace(test[len(test)-1]) == "" || strings.ContainsRune(test[len(test)-1], 0) {
			return fmt.Errorf("the input healthcheck test is empty or holds a NUL byte")
		}
		want["Test"] = jsonText(test)
	} else if !s.testCli {
		return fmt.Errorf("the input healthcheck has no test: give one, or set testCliCompatible true to keep the image's test")
	}
	for _, kf := range [][2]string{{"interval", "--health-interval"}, {"timeout", "--health-timeout"},
		{"startPeriod", "--health-start-period"}, {"startInterval", "--health-start-interval"}} {
		k, flag := kf[0], kf[1]
		v, ok := f.m[k]
		if !ok || v == nil {
			continue
		}
		ns, err := duration("healthcheck "+k, v)
		if err != nil {
			return err
		}
		if ns > 0 && ns < 1e6 {
			return fmt.Errorf("the input healthcheck %s must be at least 1ms", k)
		}
		it.flags = append(it.flags, flag+"="+strconv.FormatInt(ns/1e6, 10)+"ms")
		want[strings.ToUpper(k[:1])+k[1:]] = strconv.FormatInt(ns/1e6*1e6, 10)
	}
	if v, err := f.str("retries"); err != nil {
		return err
	} else if v != "" {
		n, err := intOf("healthcheck retries", v, 0, 1<<31-1)
		if err != nil {
			return err
		}
		it.flags = append(it.flags, "--health-retries="+v)
		want["Retries"] = strconv.FormatInt(n, 10)
	}
	if want["Test"] == `["NONE"]` && len(want) > 1 {
		return fmt.Errorf("the input healthcheck test NONE turns the check off and takes no other key")
	}
	it.cur = func(st *view) any {
		h, _ := at(st.c, "Config.Healthcheck").(map[string]any)
		out := map[string]string{"Test": jsonText(textList(h["Test"]))}
		for _, k := range []string{"Interval", "Timeout", "StartPeriod", "StartInterval", "Retries"} {
			if out[k] = text(h[k]); out[k] == "" {
				out[k] = "0"
			}
		}
		return out
	}
	s.add(it)
	return nil
}

// devices reads devices, ulimits and the four block IO limits: each a list compared as canonical lines.
func (s *spec) devices() error {
	devs, err := lines("devices", true)
	if err != nil {
		return err
	}
	if len(devs) > 0 {
		it := &item{key: "devices"}
		var want []string
		for _, d := range devs {
			p := strings.Split(d, ":")
			if len(p) == 2 && strings.Trim(p[1], "rwm") == "" {
				p = []string{p[0], p[0], p[1]}
			}
			for len(p) < 3 {
				p = append(p, map[int]string{1: p[0], 2: "rwm"}[len(p)])
			}
			if len(p) > 3 || !path.IsAbs(p[0]) || !path.IsAbs(p[1]) || p[2] == "" || strings.Trim(p[2], "rwm") != "" || strings.ContainsAny(d, " ,") {
				return fmt.Errorf("the input devices has %q, not /dev/host[:/dev/container[:rwm]]", d)
			}
			it.flags = append(it.flags, "--device="+strings.Join(p, ":"))
			want = append(want, strings.Join(p, ":"))
		}
		it.want = want
		it.cur = func(st *view) any {
			var out []string
			l, _ := at(st.c, "HostConfig.Devices").([]any)
			for _, x := range l {
				m, _ := x.(map[string]any)
				out = append(out, text(m["PathOnHost"])+":"+text(m["PathInContainer"])+":"+text(m["CgroupPermissions"]))
			}
			return out
		}
		s.add(it)
	}
	uls, err := lines("ulimits", true)
	if err != nil {
		return err
	}
	if len(uls) > 0 {
		it := &item{key: "ulimits"}
		var want []string
		for _, u := range uls {
			name, lim, ok := strings.Cut(u, "=")
			soft, hard, two := strings.Cut(lim, ":")
			if !two {
				hard = soft
			}
			a, e1 := strconv.ParseInt(soft, 10, 64)
			b, e2 := strconv.ParseInt(hard, 10, 64)
			if !ok || !ulimitName.MatchString(name) || e1 != nil || e2 != nil || a < -1 || b < -1 || (b != -1 && a > b) {
				return fmt.Errorf("the input ulimits has %q, not name=soft[:hard] such as nofile=1024:2048", u)
			}
			v := fmt.Sprintf("%s=%d:%d", name, a, b)
			it.flags = append(it.flags, "--ulimit="+v)
			want = append(want, v)
		}
		it.want = want
		it.cur = func(st *view) any {
			var out []string
			l, _ := at(st.c, "HostConfig.Ulimits").([]any)
			for _, x := range l {
				m, _ := x.(map[string]any)
				out = append(out, text(m["Name"])+"="+text(m["Soft"])+":"+text(m["Hard"]))
			}
			return out
		}
		s.add(it)
	}
	for _, o := range []struct{ name, flag, path string }{
		{"deviceReadBps", "--device-read-bps", "HostConfig.BlkioDeviceReadBps"},
		{"deviceWriteBps", "--device-write-bps", "HostConfig.BlkioDeviceWriteBps"},
		{"deviceReadIops", "--device-read-iops", "HostConfig.BlkioDeviceReadIOps"},
		{"deviceWriteIops", "--device-write-iops", "HostConfig.BlkioDeviceWriteIOps"},
	} {
		l, err := lines(o.name, true)
		if err != nil {
			return err
		}
		if len(l) == 0 {
			continue
		}
		it := &item{key: o.name, mayDrop: true}
		var want []string
		for _, e := range l {
			dev, rate, ok := strings.Cut(e, ":")
			if !ok || !path.IsAbs(dev) || strings.ContainsAny(dev, " :") {
				return fmt.Errorf("the input %s has %q, not /dev/name:rate", o.name, e)
			}
			var n int64
			if strings.HasSuffix(o.name, "Bps") {
				n, err = bytesOf(o.name, rate)
			} else {
				n, err = intOf(o.name, rate, 0, 1<<40)
			}
			if err != nil {
				return err
			}
			v := dev + ":" + strconv.FormatInt(n, 10)
			it.flags = append(it.flags, o.flag+"="+v)
			want = append(want, v)
		}
		it.want = want
		p := o.path
		it.cur = func(st *view) any {
			var out []string
			l, _ := at(st.c, p).([]any)
			for _, x := range l {
				m, _ := x.(map[string]any)
				out = append(out, text(m["Path"])+":"+text(m["Rate"]))
			}
			return out
		}
		s.add(it)
	}
	return nil
}

func (s *spec) deviceRequests() error {
	doc, err := yamlInput("deviceRequests")
	if err != nil || doc == nil {
		return err
	}
	list, ok := doc.([]any)
	if !ok {
		return fmt.Errorf("the input deviceRequests must be a YAML list")
	}
	it := &item{key: "deviceRequests", cur: func(st *view) any {
		var out []string
		l, _ := at(st.c, "HostConfig.DeviceRequests").([]any)
		for _, x := range l {
			out = append(out, canon(normRequest(x)))
		}
		return out
	}}
	var want []string
	for i, x := range list {
		what := fmt.Sprintf("the input deviceRequests item %d", i+1)
		f, err := asFields(what, x, "driver", "count", "deviceIds", "capabilities", "options")
		if err != nil {
			return err
		}
		if _, ok := f.m["options"]; ok {
			return fmt.Errorf("%s: the docker CLI cannot pass driver options of a device request", what)
		}
		driver, err := f.str("driver")
		if err != nil {
			return err
		}
		count, err := f.str("count")
		if err != nil {
			return err
		}
		ids, err := f.list("deviceIds")
		if err != nil {
			return err
		}
		var caps []string
		if c, ok := f.m["capabilities"].([]any); ok && len(c) == 1 {
			if inner, isList := c[0].([]any); isList {
				f.m["capabilities"] = inner
			}
		} else if ok && len(c) > 1 {
			if _, nested := c[0].([]any); nested {
				return fmt.Errorf("%s: the docker CLI passes one set of capabilities per request", what)
			}
		}
		if caps, err = f.list("capabilities"); err != nil {
			return err
		}
		if len(caps) == 0 {
			caps = []string{"gpu"}
		}
		for _, w := range append(append([]string{driver}, ids...), caps...) {
			if strings.ContainsAny(w, " ,=\"") || strings.HasPrefix(w, "-") {
				return fmt.Errorf("%s has the value %q, which holds a space, comma, = or quote or starts with -", what, w)
			}
		}
		m := map[string]any{"Capabilities": []any{caps}}
		csv := []string{}
		if driver != "" {
			csv, m["Driver"] = append(csv, "driver="+driver), driver
		}
		switch {
		case count == "all" || count == "-1":
			csv, m["Count"] = append(csv, "count=all"), -1
		case count != "":
			n, err := intOf(what+" count", count, 1, 1<<20)
			if err != nil {
				return err
			}
			csv, m["Count"] = append(csv, "count="+count), n
		case len(ids) == 0:
			return fmt.Errorf("%s needs count or deviceIds", what)
		}
		if len(ids) > 0 {
			if count != "" {
				return fmt.Errorf("%s: count and deviceIds exclude each other", what)
			}
			csv, m["DeviceIDs"] = append(csv, "device="+strings.Join(ids, ",")), ids
		}
		csv = append(csv, "capabilities="+strings.Join(caps, ","))
		it.flags = append(it.flags, "--gpus="+csvField(csv))
		want = append(want, canon(normRequest(decoded(m))))
	}
	it.want = want
	s.add(it)
	return nil
}

// normRequest sorts a device request's capabilities and drops repeats: the CLI may add gpu to those given.
func normRequest(v any) any {
	m, ok := v.(map[string]any)
	if !ok {
		return v
	}
	var caps []string
	sets, _ := m["Capabilities"].([]any)
	for _, c := range sets {
		caps = append(caps, textList(c)...)
	}
	slices.Sort(caps)
	out := maps.Clone(m)
	out["Capabilities"] = decoded([][]string{slices.Compact(caps)})
	return out
}

// hosts reads links, etcHosts and tmpfs.
func (s *spec) hosts() error {
	links, err := lines("links", true)
	if err != nil {
		return err
	}
	if len(links) > 0 {
		// On a user-defined network the links show on its endpoint, not in HostConfig.
		it := &item{key: "links", cur: func(st *view) any {
			out := pathList("HostConfig.Links", normLink)(st).([]string)
			nets, _ := at(st.c, "NetworkSettings.Networks").(map[string]any)
			for _, ep := range nets {
				for _, l := range textList(at(ep.(map[string]any), "Links")) {
					out = append(out, normLink(l))
				}
			}
			return out
		}, extra: func(*view) any {
			var out []string // the links networks gives show here too
			for _, n := range s.nets {
				out = append(out, n.links...)
			}
			return out
		}}
		var want []string
		for _, l := range links {
			if err := word("links", l); err != nil {
				return err
			}
			it.flags = append(it.flags, "--link="+l)
			want = append(want, normLink(l))
		}
		it.want = want
		s.add(it)
	}
	hosts, err := pairs("etcHosts")
	if err != nil {
		return err
	}
	if len(hosts) > 0 {
		it := &item{key: "etcHosts", cur: pathList("HostConfig.ExtraHosts", func(h string) string {
			name, addr, _ := strings.Cut(h, ":")
			if n, a, ok := strings.Cut(h, "="); ok && !strings.Contains(n, ":") {
				name, addr = n, a
			}
			return name + ":" + strings.Trim(addr, "[]")
		})}
		var want []string
		for _, h := range slices.Sorted(maps.Keys(hosts)) {
			addr := strings.TrimSpace(hosts[h])
			if strings.ContainsAny(h, " :") {
				return fmt.Errorf("the input etcHosts has the host name %q, which holds a space or :", h)
			}
			if addr != "host-gateway" {
				if e1, e2 := ip("the input etcHosts address of "+h, addr, false), ip("", addr, true); e1 != nil && e2 != nil {
					return e1
				}
			}
			it.flags = append(it.flags, "--add-host="+h+":"+addr)
			want = append(want, h+":"+addr)
		}
		it.want = want
		s.add(it)
	}
	tmpfs, err := lines("tmpfs", false)
	if err != nil {
		return err
	}
	if len(tmpfs) > 0 {
		want := map[string]string{}
		it := &item{key: "tmpfs", want: want, cur: pathMap("HostConfig.Tmpfs")}
		for _, t := range tmpfs {
			p, opts, _ := strings.Cut(t, ":")
			if !path.IsAbs(p) || strings.ContainsRune(p, ' ') {
				return fmt.Errorf("the input tmpfs has %q, not /path[:options]", t)
			}
			if _, dup := want[p]; dup {
				return fmt.Errorf("the input tmpfs gives %s twice", p)
			}
			want[p] = opts
			it.flags = append(it.flags, "--tmpfs="+t)
		}
		s.add(it)
	}
	return nil
}
