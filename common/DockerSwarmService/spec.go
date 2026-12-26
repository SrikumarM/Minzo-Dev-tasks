// SPDX-License-Identifier: Apache-2.0

package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// spec is the part of `docker service inspect` (its Spec) the task compares.
type spec struct {
	Name         string
	Labels       map[string]string
	TaskTemplate struct {
		ContainerSpec containerSpec
		Resources     struct {
			Limits, Reservations struct{ NanoCPUs, MemoryBytes int64 }
		}
		RestartPolicy struct {
			Condition     string
			Delay, Window *int64
			MaxAttempts   *uint64
		}
		Placement struct {
			Constraints []string
			Preferences []struct {
				Spread struct{ SpreadDescriptor string }
			}
			MaxReplicas uint64
		}
		Networks  []specNet
		LogDriver struct {
			Name    string
			Options map[string]string
		}
	}
	Networks []specNet // where older daemons keep them
	Mode     struct {
		Replicated    *struct{ Replicas *uint64 }
		Global        *struct{}
		ReplicatedJob *struct{ TotalCompletions *uint64 }
		GlobalJob     *struct{}
	}
	UpdateConfig, RollbackConfig specUpdate
	EndpointSpec                 struct {
		Mode  string
		Ports []struct {
			Protocol, PublishMode     string
			TargetPort, PublishedPort uint32
		}
	}
}

type specMount struct {
	Type, Source, Target string
	ReadOnly             bool
	BindOptions          struct{ Propagation string }
	VolumeOptions        struct {
		NoCopy       bool
		Labels       map[string]string
		DriverConfig struct {
			Name    string
			Options map[string]string
		}
	}
	TmpfsOptions struct {
		SizeBytes int64
		Mode      uint32
	}
}

type specRef struct {
	SecretName, ConfigName string
	File                   struct {
		Name, UID, GID string
		Mode           uint32
	}
}

type specNet struct {
	Target     string
	Aliases    []string
	DriverOpts map[string]string
}

type specUpdate struct {
	Parallelism          uint64
	Delay, Monitor       int64
	FailureAction, Order string
	MaxFailureRatio      float32
}

func (s *spec) cs() *containerSpec {
	return &s.TaskTemplate.ContainerSpec
}

func (s *spec) mode() string {
	switch {
	case s.Mode.Global != nil:
		return "global"
	case s.Mode.ReplicatedJob != nil:
		return "replicated-job"
	case s.Mode.GlobalJob != nil:
		return "global-job"
	}
	return "replicated"
}

func (s *spec) replicas() string {
	switch {
	case s.Mode.Replicated != nil && s.Mode.Replicated.Replicas != nil:
		return strconv.FormatUint(*s.Mode.Replicated.Replicas, 10)
	case s.Mode.ReplicatedJob != nil && s.Mode.ReplicatedJob.TotalCompletions != nil:
		return strconv.FormatUint(*s.Mode.ReplicatedJob.TotalCompletions, 10)
	}
	return ""
}

// item is one option given: its wanted value and the service's as comparable text, the docker service
// create flags that set it, and the docker service update flags that change it in place (update nil, or
// returning nil: only removing and creating the service again can change it).
type item struct {
	name   string
	want   string
	cur    func(*spec) string
	create []string
	update func(*spec) []string
}

func flags(f ...string) func(*spec) []string { return func(*spec) []string { return f } }

// scalar is an option the flag sets whole, on create and update alike.
func scalar(name, want, flag, value string, cur func(*spec) string) item {
	f := flag + "=" + value
	return item{name: name, want: want, cur: cur, create: []string{f}, update: flags(f)}
}

// entry is one element of a list option: its key, its comparable text, its value for the create and add
// flags, and its value for the rm flag.
type entry struct{ key, text, flag, rm string }

// strategy is how a list option is changed in place, as `docker service update` applies its flags.
type strategy int

const (
	// replaceAll removes every current element, then adds every wanted one (the CLI removes first).
	replaceAll strategy = iota
	// ordered is replaceAll for a list whose order counts.
	ordered
	// diffOnly removes the elements not wanted and adds the missing ones. For lists where an add equal
	// to a current element is skipped, or where the CLI sorts.
	diffOnly
	// byKey removes the keys not wanted and adds the changed or missing elements: an add replaces the
	// element of its key, and a remove of the same key would win.
	byKey
)

func texts(es []entry, st strategy) string {
	t := make([]string, len(es))
	for i, e := range es {
		t[i] = e.text
	}
	if st != ordered { // a set: the CLI drops duplicates of some lists, so they never count
		slices.Sort(t)
		t = slices.Compact(t)
	}
	return strings.Join(t, "\n")
}

// listItem is a list option; createFlag "" means the option is not set by a create flag.
func listItem(name string, want []entry, cur func(*spec) []entry, st strategy, createFlag, addFlag, rmFlag string) item {
	it := item{name: name, want: texts(want, st), cur: func(s *spec) string { return texts(cur(s), st) }}
	for _, e := range want {
		if createFlag != "" {
			it.create = append(it.create, createFlag+"="+e.flag)
		}
	}
	it.update = func(s *spec) []string {
		have := cur(s)
		rm, add := []string{}, []string{} // never nil: nil means "only a new service can take it"
		hasText := func(es []entry, e entry) bool {
			return slices.ContainsFunc(es, func(x entry) bool { return x.text == e.text })
		}
		for _, h := range have {
			drop := st == replaceAll || st == ordered || st == diffOnly && !hasText(want, h) ||
				st == byKey && !slices.ContainsFunc(want, func(x entry) bool { return x.key == h.key })
			if drop && !slices.Contains(rm, rmFlag+"="+h.rm) {
				rm = append(rm, rmFlag+"="+h.rm)
			}
		}
		for _, w := range want {
			if (st == replaceAll || st == ordered || !hasText(have, w)) && !slices.Contains(add, addFlag+"="+w.flag) {
				add = append(add, addFlag+"="+w.flag)
			}
		}
		return append(rm, add...)
	}
	return it
}

func strEntries(vs []string) []entry {
	es := make([]entry, len(vs))
	for i, v := range vs {
		es[i] = entry{key: v, text: v, flag: v, rm: v}
	}
	return es
}

func mapEntries(m map[string]string) []entry {
	var es []entry
	for _, k := range slices.Sorted(maps.Keys(m)) {
		es = append(es, entry{key: k, text: k + "=" + m[k], flag: k + "=" + m[k], rm: k})
	}
	return es
}

// kv is a map as sorted k=v joined by commas, for comparable text. Values that look like credentials
// are written hidden, as the text shows in the diff.
func kv(m map[string]string) string {
	var s []string
	for _, k := range slices.Sorted(maps.Keys(m)) {
		v := m[k]
		if sensitive(k, v) {
			v = hidden(v)
		}
		s = append(s, k+"="+v)
	}
	return strings.Join(s, ",")
}

// mnt is one mount, from the inputs or the service.
type mnt struct {
	typ, source, target, propagation, driver string
	readonly, nocopy                         bool
	labels, opts                             map[string]string
	size                                     int64
	mode                                     uint32
}

func (m mnt) entry() entry {
	text := fmt.Sprintf("%s type=%s source=%s readonly=%t propagation=%s nocopy=%t labels=%s driver=%s opts=%s size=%d mode=%o",
		m.target, m.typ, m.source, m.readonly, m.propagation, m.nocopy, kv(m.labels), m.driver, kv(m.opts), m.size, m.mode)
	f := []string{"type=" + m.typ}
	if m.source != "" {
		f = append(f, "source="+m.source)
	}
	f = append(f, "target="+m.target)
	if m.readonly {
		f = append(f, "readonly=true")
	}
	if m.propagation != "" {
		f = append(f, "bind-propagation="+m.propagation)
	}
	if m.nocopy {
		f = append(f, "volume-nocopy=true")
	}
	for _, k := range slices.Sorted(maps.Keys(m.labels)) {
		f = append(f, "volume-label="+k+"="+m.labels[k])
	}
	if m.driver != "" {
		f = append(f, "volume-driver="+m.driver)
	}
	for _, k := range slices.Sorted(maps.Keys(m.opts)) {
		f = append(f, "volume-opt="+k+"="+m.opts[k])
	}
	if m.size != 0 {
		f = append(f, "tmpfs-size="+strconv.FormatInt(m.size, 10))
	}
	if m.mode != 0 {
		f = append(f, "tmpfs-mode="+strconv.FormatUint(uint64(m.mode), 8))
	}
	return entry{key: m.target, text: text, flag: csvField(f...), rm: m.target}
}

func curMounts(s *spec) []entry {
	var es []entry
	for _, m := range s.cs().Mounts {
		v := m.VolumeOptions
		es = append(es, mnt{typ: m.Type, source: m.Source, target: m.Target, readonly: m.ReadOnly, propagation: m.BindOptions.Propagation,
			nocopy: v.NoCopy, labels: v.Labels, driver: v.DriverConfig.Name, opts: v.DriverConfig.Options, size: m.TmpfsOptions.SizeBytes, mode: m.TmpfsOptions.Mode}.entry())
	}
	return es
}

func portEntry(published, target uint32, proto, mode string) entry {
	if proto == "" {
		proto = "tcp"
	}
	if mode == "" {
		mode = "ingress"
	}
	f := []string{}
	if published != 0 {
		f = append(f, fmt.Sprintf("published=%d", published))
	}
	t := []string{fmt.Sprintf("target=%d", target), "protocol=" + proto, "mode=" + mode}
	return entry{key: fmt.Sprint(target, proto, mode), text: fmt.Sprintf("%d:%d/%s/%s", published, target, proto, mode),
		flag: csvField(append(f, t...)...), rm: csvField(t...)}
}

func curPorts(s *spec) []entry {
	var es []entry
	for _, p := range s.EndpointSpec.Ports {
		es = append(es, portEntry(p.PublishedPort, p.TargetPort, p.Protocol, p.PublishMode))
	}
	return es
}

func refEntry(name, file, uid, gid string, mode uint32) entry {
	return entry{key: name, text: fmt.Sprintf("%s target=%s uid=%s gid=%s mode=%04o", name, file, uid, gid, mode),
		flag: csvField("source="+name, "target="+file, "uid="+uid, "gid="+gid, fmt.Sprintf("mode=%04o", mode)), rm: name}
}

func curRefs(secrets bool) func(*spec) []entry {
	return func(s *spec) []entry {
		refs, es := s.cs().Configs, []entry(nil)
		if secrets {
			refs = s.cs().Secrets
		}
		for _, r := range refs {
			name := r.ConfigName
			if secrets {
				name = r.SecretName
			}
			es = append(es, refEntry(name, r.File.Name, r.File.UID, r.File.GID, r.File.Mode))
		}
		return es
	}
}

func hostEntry(host, ip string) entry {
	return entry{key: host, text: host + " " + ip, flag: host + ":" + ip, rm: host + ":" + ip}
}

// curHosts reads the hosts entries, kept as "IP name [alias...]".
func curHosts(s *spec) []entry {
	var es []entry
	for _, h := range s.cs().Hosts {
		f := strings.Fields(h)
		for _, name := range f[min(1, len(f)):] {
			es = append(es, hostEntry(name, f[0]))
		}
	}
	return es
}

// netEntry is one network attachment. The CLI lowercases every field of --network (values too), so the
// network goes by its ID and aliases and options are compared in lower case.
func netEntry(id string, aliases []string, opts map[string]string) entry {
	aliases = slices.Sorted(slices.Values(aliases))
	for i := range aliases {
		aliases[i] = strings.ToLower(aliases[i])
	}
	low := map[string]string{}
	for k, v := range opts {
		low[strings.ToLower(k)] = strings.ToLower(v)
	}
	opts = low
	f := []string{"name=" + id}
	for _, a := range aliases {
		f = append(f, "alias="+a)
	}
	for _, k := range slices.Sorted(maps.Keys(opts)) {
		f = append(f, "driver-opt="+k+"="+opts[k])
	}
	return entry{key: id, text: fmt.Sprintf("%s aliases=%s options=%s", id, strings.Join(aliases, ","), kv(opts)), flag: csvField(f...), rm: id}
}

func curNets(s *spec) []entry {
	nets := s.TaskTemplate.Networks
	if len(nets) == 0 {
		nets = s.Networks
	}
	var es []entry
	for _, n := range nets {
		es = append(es, netEntry(n.Target, n.Aliases, n.DriverOpts))
	}
	return es
}

// normCaps writes capabilities as the CLI stores them: upper case with CAP_, sorted; ALL alone.
func normCaps(cs []string) []string {
	var out []string
	for _, c := range cs {
		c = strings.ToUpper(c)
		if c == "ALL" {
			return []string{"ALL"}
		}
		if !strings.HasPrefix(c, "CAP_") {
			c = "CAP_" + c
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return out
}

func durText(ns int64) string { return time.Duration(ns).String() }

func durPtr(p *int64) string {
	if p == nil {
		return ""
	}
	return durText(*p)
}

// normImage writes an image reference the short way, so docker.io/library/nginx and nginx:latest match nginx.
func normImage(s string) string {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "docker.io/"), "library/")
	name, digest, _ := strings.Cut(s, "@")
	if i := strings.LastIndex(name, ":"); i < 0 || strings.Contains(name[i:], "/") {
		name += ":latest"
	}
	if digest != "" {
		return name + "@" + digest
	}
	return name
}

// envKeyHMAC makes env values comparable and shown in the diff without showing them: the same value gives
// the same text within one run, and the text cannot be turned back into the value.
var envKeyHMAC = func() []byte {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return b
}()

func hidden(v string) string {
	h := hmac.New(sha256.New, envKeyHMAC)
	h.Write([]byte(v))
	return "(hidden " + hex.EncodeToString(h.Sum(nil))[:16] + ")"
}

func envEntries(env map[string]string) []entry {
	var es []entry
	for _, k := range slices.Sorted(maps.Keys(env)) {
		es = append(es, entry{key: k, text: k + "=" + hidden(env[k]), flag: k, rm: k})
	}
	return es
}

func curEnv(s *spec) []entry {
	m := map[string]string{}
	for _, e := range s.cs().Env {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return envEntries(m)
}

// risky are variable names that would change the docker CLI itself when set in its environment.
func risky(name string) bool {
	n := strings.ToUpper(name)
	for _, p := range []string{"DOCKER_", "LD_", "DYLD_"} {
		if strings.HasPrefix(n, p) {
			return true
		}
	}
	return strings.HasSuffix(n, "_PROXY") || slices.Contains([]string{"PATH", "HOME", "USERPROFILE", "APPDATA", "LOCALAPPDATA",
		"TMP", "TEMP", "TMPDIR", "SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "GODEBUG", "GOTRACEBACK", "GOMAXPROCS", "GOMEMLIMIT", "GOGC", "GOCOVERDIR"}, n)
}

type containerSpec struct {
	Image                             string
	Labels                            map[string]string
	Command, Args, Env, Groups, Hosts []string
	CapabilityAdd, CapabilityDrop     []string
	Hostname, Dir, User, StopSignal   string
	Init                              *bool
	TTY, ReadOnly                     bool
	Mounts                            []specMount
	StopGracePeriod                   *int64
	Healthcheck                       struct {
		Test                           []string
		Interval, Timeout, StartPeriod int64
		Retries                        int
	}
	DNSConfig        struct{ Nameservers, Search, Options []string }
	Secrets, Configs []specRef
	Sysctls          map[string]string
}
