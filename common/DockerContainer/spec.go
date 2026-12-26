// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

// spec is every input, checked, before any command runs.
type spec struct {
	name, state, image, platform string
	pull                         string // never, missing or always
	pullCheckAlways              bool
	imageCurrent                 bool // imageComparison current-image
	labelFail, nameIgnore        bool
	items                        []*item
	modes                        map[string]string // from comparisons; "*" is the default
	env                          map[string]string // env file content, nil when none is given
	entrypoint                   string            // --entrypoint, the first word of the entrypoint input
	args                         []string          // after the image: the rest of the entrypoint, then the command
	nets                         []netWant
	createNet                    string // the --network value of docker create
	connect                      []netWant
	networkMode                  string
	recreate, restart            bool
	forceKill, keepVolumes       bool
	detach, cleanup, outputLogs  bool
	testCli                      bool
	paused                       *bool
	killSignal                   string
	stopTimeout                  string
	removalWait, healthyWait     time.Duration
	showDiff                     bool
	argv, warned                 map[string]bool // inputs with a credential-like value on the command line; warned of
}

// onArgv notes that the input has a credential-like value that goes on the docker command line.
func (s *spec) onArgv(input string) {
	if s.argv == nil {
		s.argv = map[string]bool{}
	}
	s.argv[input] = true
}

// warnArgv warns, once per input, of the inputs given (noted by onArgv) whose credential-like value goes on
// the command line of a docker command that runs now: the CLI has no other way to take them.
func (s *spec) warnArgv(inputs ...string) {
	for _, in := range inputs {
		if s.argv[in] && !s.warned[in] {
			if s.warned == nil {
				s.warned = map[string]bool{}
			}
			s.warned[in] = true
			task.Warning(in + ": the value is on the docker command line, where other local users can see it in the process list")
		}
	}
}

// comparable are the comparisons keys: every input compared with the container, plus image and *.
var comparable = []string{"image", "platform", "command", "entrypoint", "env", "labels", "publishedPorts", "exposedPorts",
	"volumes", "mounts", "networks", "networkMode", "healthcheck", "restartPolicy", "macAddress", "links", "devices", "ulimits",
	"deviceReadBps", "deviceReadIops", "deviceWriteBps", "deviceWriteIops", "deviceRequests", "tmpfs", "etcHosts",
	"capabilities", "capDrop", "dnsServers", "dnsOpts", "dnsSearchDomains", "groups", "securityOpts", "deviceCgroupRules",
	"volumesFrom", "sysctls", "storageOpts", "logOptions", "hostname", "domainname", "user", "workingDir", "stopSignal",
	"ipcMode", "pidMode", "uts", "usernsMode", "cgroupnsMode", "cgroupParent", "runtime", "volumeDriver", "logDriver",
	"cpusetCpus", "cpusetMems", "memory", "memoryReservation", "memorySwap", "shmSize", "cpuPeriod", "cpuQuota", "cpuShares",
	"blkioWeight", "oomScoreAdj", "memorySwappiness", "pidsLimit", "stopTimeout", "cpus", "autoRemove", "init", "interactive",
	"tty", "privileged", "publishAllPorts", "readOnly", "oomKiller"}

// mode is the comparison mode for key.
func (s *spec) mode(key string) string {
	if m, ok := s.modes[key]; ok {
		return m
	}
	if m, ok := s.modes["*"]; ok {
		return m
	}
	if key == "networks" {
		return "allow_more_present"
	}
	return "strict"
}

func choice(name, def string, options ...string) (string, error) {
	v, err := task.Choice(name, options...)
	if v == "" {
		v = def
	}
	return v, err
}

func boolean(name string, def bool) (bool, error) {
	v, set, err := task.Bool(name)
	if !set {
		v = def
	}
	return v, err
}

// read reads and checks every input; nothing runs.
func read() (*spec, error) {
	s := &spec{}
	var err error
	if s.name, err = task.Required("name"); err != nil {
		return nil, err
	}
	if !containerName.MatchString(s.name) {
		return nil, fmt.Errorf("the input name %q is not a container name: use letters, digits and _ . -, at least two, starting with a letter or digit", s.name)
	}
	if s.state, err = choice("state", "started", "absent", "present", "stopped", "started", "healthy"); err != nil {
		return nil, err
	}
	if s.image = task.Input("image"); s.image != "" && (!imageRef.MatchString(s.image) || strings.Contains(s.image, "//")) {
		return nil, fmt.Errorf("the input image %q is not an image name such as nginx:1.27 or registry.example.com/app@sha256:...", s.image)
	}
	pull, err := choice("pull", "missing", "missing", "always", "never", "true", "false")
	if err != nil {
		return nil, err
	}
	s.pull = map[string]string{"true": "always", "false": "missing"}[pull]
	if s.pull == "" {
		s.pull = pull
	}
	pcb, err := choice("pullCheckModeBehavior", "image_not_present", "image_not_present", "always")
	if err != nil {
		return nil, err
	}
	s.pullCheckAlways = pcb == "always"
	ic, err := choice("imageComparison", "desired-image", "desired-image", "current-image")
	if err != nil {
		return nil, err
	}
	s.imageCurrent = ic == "current-image"
	ilm, err := choice("imageLabelMismatch", "ignore", "ignore", "fail")
	if err != nil {
		return nil, err
	}
	s.labelFail = ilm == "fail"
	inm, err := choice("imageNameMismatch", "recreate", "recreate", "ignore")
	if err != nil {
		return nil, err
	}
	s.nameIgnore = inm == "ignore"
	if s.platform = strings.ToLower(task.Input("platform")); s.platform != "" {
		if err := word("platform", s.platform); err != nil {
			return nil, err
		}
		if p := strings.Split(s.platform, "/"); len(p) < 2 || len(p) > 3 || slices.Contains(p, "") {
			return nil, fmt.Errorf("the input platform %q is not os/arch or os/arch/variant, such as linux/amd64", s.platform)
		}
	}
	for _, b := range []struct {
		name string
		def  bool
		to   *bool
	}{{"recreate", false, &s.recreate}, {"restart", false, &s.restart}, {"forceKill", false, &s.forceKill},
		{"keepVolumes", true, &s.keepVolumes}, {"detach", true, &s.detach}, {"cleanup", false, &s.cleanup},
		{"outputLogs", false, &s.outputLogs}, {"diff", false, &s.showDiff}} {
		if *b.to, err = boolean(b.name, b.def); err != nil {
			return nil, err
		}
	}
	if p, set, err := task.Bool("paused"); err != nil {
		return nil, err
	} else if set {
		s.paused = &p
	}
	if !s.detach && s.state != "started" {
		return nil, fmt.Errorf("the input detach is false, which needs state started, not %s", s.state)
	}
	if s.cleanup && s.detach {
		return nil, fmt.Errorf("the input cleanup works only with detach false")
	}
	if s.paused != nil && *s.paused && s.state != "started" && s.state != "healthy" && s.state != "present" {
		return nil, fmt.Errorf("the input paused is true, which needs state started, healthy or present")
	}
	if s.killSignal = task.Input("killSignal"); s.killSignal != "" {
		if err := signal("killSignal", s.killSignal); err != nil {
			return nil, err
		}
	}
	for _, w := range []struct {
		name string
		def  int
		to   *time.Duration
	}{{"removalWaitTimeout", 60, &s.removalWait}, {"healthyWaitTimeout", 300, &s.healthyWait}} {
		n, err := task.Int(w.name, w.def)
		if err != nil {
			return nil, err
		}
		if n < 0 || n > 86400 {
			return nil, fmt.Errorf("the input %s is %d, not 0 to 86400 seconds", w.name, n)
		}
		*w.to = time.Duration(n) * time.Second
	}
	if s.modes, err = pairs("comparisons"); err != nil {
		return nil, err
	}
	for k, m := range s.modes {
		if k != "*" && !slices.Contains(comparable, k) {
			return nil, fmt.Errorf("the input comparisons names %q, which is not an option compared with the container", k)
		}
		if m = strings.TrimSpace(m); m != "strict" && m != "ignore" && m != "allow_more_present" {
			return nil, fmt.Errorf("the input comparisons gives %s %q, not strict, ignore or allow_more_present", k, m)
		}
		s.modes[k] = m
	}
	if err := s.options(); err != nil {
		return nil, err
	}
	if err := s.special(); err != nil {
		return nil, err
	}
	return s, nil
}

func signal(name, v string) error {
	if err := word(name, v); err != nil {
		return err
	}
	for _, r := range v {
		if !('A' <= r && r <= 'Z' || 'a' <= r && r <= 'z' || '0' <= r && r <= '9' || r == '+' || r == '-') {
			return fmt.Errorf("the input %s %q is not a signal such as SIGTERM or 15", name, v)
		}
	}
	return nil
}

func normSignal(s string) string { return strings.TrimPrefix(strings.ToUpper(s), "SIG") }

func normCap(s string) string { return strings.TrimPrefix(strings.ToUpper(s), "CAP_") }

// options reads the plain options: text, numbers, booleans, lists and key=value maps.
func (s *spec) options() error {
	type conv func(name, v string) (string, error)
	plain := func(name, v string) (string, error) { return v, oneLine(name, v) }
	size := func(lo int64) conv {
		return func(name, v string) (string, error) {
			if v == "-1" && lo < 0 {
				return v, nil
			}
			n, err := bytesOf(name, v)
			return strconv.FormatInt(n, 10), err
		}
	}
	num := func(lo, hi int64) conv {
		return func(name, v string) (string, error) {
			n, err := intOf(name, v, lo, hi)
			return strconv.FormatInt(n, 10), err
		}
	}
	pick := func(options ...string) conv {
		return func(name, v string) (string, error) { return task.Choice(name, options...) }
	}
	sig := func(name, v string) (string, error) { return normSignal(v), signal(name, v) }
	cpus := func(name, v string) (string, error) {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !(f >= 0 && f <= 1<<20) {
			return "", fmt.Errorf("the input %s is %q, not a number of CPUs such as 1.5", name, v)
		}
		return strconv.FormatInt(int64(f*1e9+0.5), 10), nil
	}
	pids := func(name, v string) (string, error) {
		n, err := intOf(name, v, -1, 1<<62)
		if n <= 0 {
			return "0", err
		}
		return strconv.FormatInt(n, 10), err
	}
	for _, o := range []struct {
		name, flag, path string
		conv             conv
		update, mayDrop  bool
	}{
		{"hostname", "--hostname", "Config.Hostname", plain, false, false},
		{"domainname", "--domainname", "Config.Domainname", plain, false, false},
		{"user", "--user", "Config.User", plain, false, false},
		{"workingDir", "--workdir", "Config.WorkingDir", plain, false, false},
		{"stopSignal", "--stop-signal", "Config.StopSignal", sig, false, false},
		{"stopTimeout", "--stop-timeout", "Config.StopTimeout", num(-1, 86400), false, false},
		{"ipcMode", "--ipc", "HostConfig.IpcMode", plain, false, false},
		{"pidMode", "--pid", "HostConfig.PidMode", plain, false, false},
		{"uts", "--uts", "HostConfig.UTSMode", plain, false, false},
		{"usernsMode", "--userns", "HostConfig.UsernsMode", plain, false, false},
		{"cgroupnsMode", "--cgroupns", "HostConfig.CgroupnsMode", pick("host", "private"), false, false},
		{"cgroupParent", "--cgroup-parent", "HostConfig.CgroupParent", plain, false, false},
		{"runtime", "--runtime", "HostConfig.Runtime", plain, false, false},
		{"volumeDriver", "--volume-driver", "HostConfig.VolumeDriver", plain, false, false},
		{"logDriver", "--log-driver", "HostConfig.LogConfig.Type", plain, false, false},
		{"cpusetCpus", "--cpuset-cpus", "HostConfig.CpusetCpus", plain, true, false},
		{"cpusetMems", "--cpuset-mems", "HostConfig.CpusetMems", plain, true, false},
		{"memory", "--memory", "HostConfig.Memory", size(0), true, false},
		{"memoryReservation", "--memory-reservation", "HostConfig.MemoryReservation", size(0), true, false},
		{"memorySwap", "--memory-swap", "HostConfig.MemorySwap", size(-1), true, false},
		{"shmSize", "--shm-size", "HostConfig.ShmSize", size(0), false, false},
		{"cpuPeriod", "--cpu-period", "HostConfig.CpuPeriod", num(0, 1000000), true, false},
		{"cpuQuota", "--cpu-quota", "HostConfig.CpuQuota", num(-1, 1<<40), true, false},
		{"cpuShares", "--cpu-shares", "HostConfig.CpuShares", num(0, 262144), true, false},
		{"cpus", "--cpus", "HostConfig.NanoCpus", cpus, true, false},
		{"blkioWeight", "--blkio-weight", "HostConfig.BlkioWeight", num(0, 1000), true, true},
		{"oomScoreAdj", "--oom-score-adj", "HostConfig.OomScoreAdj", num(-1000, 1000), false, false},
		{"memorySwappiness", "--memory-swappiness", "HostConfig.MemorySwappiness", num(0, 100), false, true},
		{"pidsLimit", "--pids-limit", "HostConfig.PidsLimit", pids, true, false},
	} {
		v := task.Input(o.name)
		if v == "" {
			continue
		}
		want, err := o.conv(o.name, v)
		if err != nil {
			return err
		}
		it := &item{key: o.name, flags: []string{o.flag + "=" + v}, want: want, cur: atPath(o.path), mayDrop: o.mayDrop}
		switch o.name {
		case "stopSignal":
			it.cur = func(st *view) any { return normSignal(text(at(st.c, "Config.StopSignal"))) }
		case "pidsLimit":
			it.cur = func(st *view) any {
				if n, _ := strconv.ParseInt(text(at(st.c, "HostConfig.PidsLimit")), 10, 64); n > 0 {
					return strconv.FormatInt(n, 10)
				}
				return "0"
			}
		case "stopTimeout":
			s.stopTimeout = want
		case "ipcMode", "pidMode":
			it.cur = func(st *view) any { return st.peer(text(at(st.c, o.path))) }
		}
		// docker update reads 0 as "leave it", so a 0 is only reached by a recreate; a cpuset 0 is CPU or node 0.
		if o.update && (want != "0" || strings.HasPrefix(o.name, "cpuset")) {
			it.update = it.flags
		}
		s.items = append(s.items, it)
	}
	for _, o := range []struct{ name, flag, path string }{
		{"autoRemove", "--rm", "HostConfig.AutoRemove"}, {"init", "--init", "HostConfig.Init"},
		{"interactive", "--interactive", "Config.OpenStdin"}, {"tty", "--tty", "Config.Tty"},
		{"privileged", "--privileged", "HostConfig.Privileged"}, {"publishAllPorts", "--publish-all", "HostConfig.PublishAllPorts"},
		{"readOnly", "--read-only", "HostConfig.ReadonlyRootfs"}, {"oomKiller", "--oom-kill-disable", "HostConfig.OomKillDisable"},
	} {
		v, set, err := task.Bool(o.name)
		if err != nil {
			return err
		}
		if set {
			b := strconv.FormatBool(v)
			s.items = append(s.items, &item{key: o.name, flags: []string{o.flag + "=" + b}, want: b, cur: pathBool(o.path), mayDrop: o.name == "oomKiller"})
		}
	}
	for _, o := range []struct {
		name, flag, path string
		commas           bool
		norm             func(string) string
	}{
		{"capabilities", "--cap-add", "HostConfig.CapAdd", true, normCap},
		{"capDrop", "--cap-drop", "HostConfig.CapDrop", true, normCap},
		{"dnsServers", "--dns", "HostConfig.Dns", true, same},
		{"dnsOpts", "--dns-option", "HostConfig.DnsOptions", true, same},
		{"dnsSearchDomains", "--dns-search", "HostConfig.DnsSearch", true, same},
		{"groups", "--group-add", "HostConfig.GroupAdd", true, same},
		{"securityOpts", "--security-opt", "HostConfig.SecurityOpt", false, same},
		{"deviceCgroupRules", "--device-cgroup-rule", "HostConfig.DeviceCgroupRules", false, same},
		{"volumesFrom", "--volumes-from", "HostConfig.VolumesFrom", true, same},
	} {
		l, err := lines(o.name, o.commas)
		if err != nil {
			return err
		}
		if len(l) == 0 {
			continue
		}
		it := &item{key: o.name, cur: pathList(o.path, o.norm)}
		var want []string
		for _, v := range l {
			if o.name == "securityOpts" {
				// The daemon adds options (label=disable) and the CLI rewrites some (a seccomp file becomes its
				// JSON, systempaths is not kept): compare only the others, and allow more.
				it.subset = true
				if k, val, _ := strings.Cut(v, "="); k == "systempaths" || k == "seccomp" && val != "unconfined" {
					it.flags = append(it.flags, o.flag+"="+v)
					continue
				}
			}
			if o.name == "dnsServers" {
				if e1, e2 := ip("the input dnsServers value", v, false), ip("", v, true); e1 != nil && e2 != nil {
					return e1
				}
			}
			if o.commas {
				if err := word(o.name, v); err != nil {
					return err
				}
			}
			it.flags = append(it.flags, o.flag+"="+v)
			want = append(want, o.norm(v))
		}
		it.want = want
		s.items = append(s.items, it)
	}
	for _, o := range []struct{ name, flag, path string }{
		{"labels", "--label", "Config.Labels"}, {"sysctls", "--sysctl", "HostConfig.Sysctls"},
		{"storageOpts", "--storage-opt", "HostConfig.StorageOpt"}, {"logOptions", "--log-opt", "HostConfig.LogConfig.Config"},
	} {
		m, err := pairs(o.name)
		if err != nil {
			return err
		}
		if len(m) == 0 {
			continue
		}
		it := &item{key: o.name, want: m, cur: pathMap(o.path)}
		if maskOpts(m) {
			s.onArgv(o.name)
		}
		for _, k := range slices.Sorted(maps.Keys(m)) {
			it.flags = append(it.flags, o.flag+"="+k+"="+m[k])
		}
		if o.name == "labels" {
			it.extra = func(st *view) any { return textMap(at(st.img, "Config.Labels")) }
		}
		// The daemon adds its own log-opts defaults (daemon.json) to a container of its default log driver.
		it.subset = o.name == "logOptions"
		s.items = append(s.items, it)
	}
	return nil
}

// readEnv reads env and envFile into one map (env wins); nil when neither is given. Every value is masked.
func readEnv() (map[string]string, error) {
	env, err := pairs("env")
	if err != nil {
		return nil, err
	}
	for k := range env {
		if !envKey.MatchString(k) || strings.HasPrefix(k, "#") {
			// The env file would read a name starting with # as a comment.
			return nil, fmt.Errorf("the input env has the name %q, which holds a space or = or starts with #", k)
		}
	}
	file := task.Input("envFile")
	if file == "" {
		if len(env) == 0 {
			return nil, nil
		}
		maskAll(env)
		return env, checkUTF8(env)
	}
	if err := oneLine("envFile", file); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("the input envFile: cannot read the file %q", file)
	}
	all := map[string]string{}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")) // a byte order mark, as Windows editors write
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 1<<20)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimLeft(strings.TrimSuffix(sc.Text(), "\r"), " \t")
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		switch {
		case !ok:
			// The docker CLI would copy that variable from the agent's own environment.
			return nil, fmt.Errorf("the input envFile line %d has no =: give each variable a value", n)
		case !envKey.MatchString(k):
			return nil, fmt.Errorf("the input envFile line %d has a name with a space, or no name", n)
		case strings.ContainsRune(v, 0):
			return nil, fmt.Errorf("the input envFile line %d holds a NUL byte", n)
		}
		all[k] = v
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("the input envFile cannot be read: %v", err)
	}
	maps.Copy(all, env)
	maskAll(all)
	return all, checkUTF8(all)
}

// checkUTF8 refuses an env name or value that is not valid UTF-8: the docker CLI would refuse the env file
// with an error that spells the value out.
func checkUTF8(env map[string]string) error {
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if !utf8.ValidString(k + env[k]) {
			return fmt.Errorf("the input env or envFile has the variable %q, whose name or value is not valid UTF-8", k)
		}
	}
	return nil
}

// maskAll masks every env value of 4 or more characters in the step log: any of them may come from a secret
// variable, but masking a value such as 1 or true would hide it everywhere in the log.
func maskAll(env map[string]string) {
	for _, k := range slices.Sorted(maps.Keys(env)) {
		if len(env[k]) >= 4 {
			docker.Secret(env[k])
		}
	}
}

// envFileText is the env file the docker CLI reads with --env-file: one NAME=value per line, sorted.
func envFileText(env map[string]string) []byte {
	var b bytes.Buffer
	for _, k := range slices.Sorted(maps.Keys(env)) {
		b.WriteString(k + "=" + env[k] + "\n")
	}
	return b.Bytes()
}

var userinfo = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/?#\s]*@`)

// sensitive says whether an option value looks like a credential (a key or value naming a password,
// token, secret, key or auth, or a URL with a user part): such values are masked, and hidden in the diff
// and the container output.
func sensitive(k, v string) bool {
	s := strings.ToLower(k + "=" + v)
	for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return userinfo.MatchString(s)
}

// maskOpts masks the credential-like values of a driver or log option map in the step log, and says
// whether there was one.
func maskOpts(m map[string]string) bool {
	found := false
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if sensitive(k, m[k]) {
			docker.Secret(m[k])
			found = true
		}
	}
	return found
}
