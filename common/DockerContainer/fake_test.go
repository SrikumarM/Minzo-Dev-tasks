// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

// daemon is a fake Docker daemon: containers and images as inspect JSON objects. Its create understands the
// flags the tests use, written from how the real daemon stores them; any other flag fails the test command.
type daemon struct {
	ctrs     map[string]map[string]any
	images   map[string]map[string]any
	pulled   map[string]map[string]any // what a pull of a ref brings
	down     bool
	exitCode int
	health   []string // health statuses given by successive container inspects
	envFile  string   // the env file content docker create read
	envMode  os.FileMode
	f        docker.Fake
}

func newDaemon() *daemon {
	d := &daemon{ctrs: map[string]map[string]any{}, images: map[string]map[string]any{}, pulled: map[string]map[string]any{}}
	d.addImage("nginx:1.27", "sha256:aaa", map[string]any{"Env": []any{"PATH=/usr/bin", "NGINX_VERSION=1.27"},
		"Labels": map[string]any{"maintainer": "x"}, "ExposedPorts": map[string]any{"80/tcp": map[string]any{}},
		"Cmd": []any{"nginx", "-g", "daemon off;"}})
	d.f.Reply = d.reply
	return d
}

func (d *daemon) addImage(ref, id string, cfg map[string]any) {
	d.images[ref] = map[string]any{"Id": id, "RepoTags": []any{ref}, "Os": "linux", "Architecture": "amd64", "Config": cfg}
}

func (d *daemon) image(ref string) map[string]any {
	if img, ok := d.images[ref]; ok {
		return img
	}
	for _, img := range d.images {
		if img["Id"] == ref {
			return img
		}
	}
	return nil
}

func fail(msg string) (cmdrun.Result, error) {
	return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
}

func jsonList(v any) (cmdrun.Result, error) {
	b, _ := json.Marshal([]any{v})
	return cmdrun.Result{Stdout: string(b)}, nil
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	if d.down {
		return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	last := args[len(args)-1]
	c := d.ctrs[last]
	op := args[0]
	if op == "container" || op == "image" || op == "network" {
		op += " " + args[1]
	}
	switch op {
	case "container inspect":
		if c == nil {
			return fail("Error: No such container: " + last)
		}
		if len(d.health) > 0 {
			c["State"].(map[string]any)["Health"] = map[string]any{"Status": d.health[0]}
			d.health = d.health[1:]
		}
		return jsonList(c)
	case "image inspect":
		if img := d.image(last); img != nil {
			return jsonList(img)
		}
		return fail("Error: No such image: " + last)
	case "network inspect": // every network is there but those named missing* or not in lower case (Bridge)
		if strings.HasPrefix(last, "missing") || last != strings.ToLower(last) {
			return fail("Error response from daemon: network " + last + " not found")
		}
		return jsonList(map[string]any{"Id": "net-" + last, "Name": last})
	case "pull":
		if img, ok := d.pulled[last]; ok {
			d.images[last] = img
		} else if d.images[last] == nil {
			return fail("Error response from daemon: pull access denied for " + last)
		}
		return cmdrun.Result{Stdout: "Status: Downloaded"}, nil
	case "create":
		return d.create(args[1:])
	case "rename":
		from := d.ctrs[args[2]]
		if from == nil || d.ctrs[last] != nil {
			return fail("Error response from daemon: No such container, or the name " + last + " is in use")
		}
		delete(d.ctrs, args[2])
		from["Name"], d.ctrs[last] = "/"+last, from
		return cmdrun.Result{}, nil
	}
	if c == nil {
		return fail("Error response from daemon: No such container: " + last)
	}
	state := c["State"].(map[string]any)
	switch op {
	case "start":
		state["Running"], state["Status"] = true, "running"
		if args[1] == "--attach" {
			state["Running"], state["Status"], state["ExitCode"] = false, "exited", d.exitCode
			if d.exitCode != 0 {
				return cmdrun.Result{RC: d.exitCode, Stdout: "boom"}, fmt.Errorf("the command exited with code %d", d.exitCode)
			}
			return cmdrun.Result{Stdout: "hello from the container"}, nil
		}
	case "stop", "kill":
		state["Running"], state["Paused"], state["Status"] = false, false, "exited"
	case "restart":
		state["Running"], state["Status"] = true, "running"
	case "pause":
		state["Paused"], state["Status"] = true, "paused"
	case "unpause":
		state["Paused"], state["Status"] = false, "running"
	case "rm":
		if state["Running"] == true && args[1] != "--force" {
			return fail("Error response from daemon: cannot remove container: container is running")
		}
		delete(d.ctrs, last)
	case "update":
		hc := c["HostConfig"].(map[string]any)
		flags := strings.Join(args, " ")
		swap, _ := hc["MemorySwap"].(int64)
		// As the daemon: memory above the current swap value (0 without limits, or -1) needs swap in the same update.
		if _, m, ok := strings.Cut(flags, "--memory="); ok && !strings.Contains(flags, "--memory-swap=") &&
			mustBytes(strings.Fields(m)[0]) > swap {
			return fail("Error response from daemon: Memory limit should be smaller than already set memoryswap limit")
		}
		for _, a := range args[1 : len(args)-2] {
			k, v, _ := strings.Cut(a, "=")
			switch k {
			case "--memory":
				hc["Memory"] = mustBytes(v)
			case "--memory-swap":
				hc["MemorySwap"] = mustBytes(v)
			case "--cpuset-cpus":
				hc["CpusetCpus"] = v
			case "--cpus", "--cpu-quota":
				// As the daemon: no switch between cpus and a CFS quota in place.
				if other := map[string]string{"--cpus": "CpuQuota", "--cpu-quota": "NanoCpus"}[k]; hc[other] != nil && hc[other] != int64(0) {
					return fail("Error response from daemon: Conflicting options: " + k + " cannot be updated")
				}
				hc[map[string]string{"--cpus": "NanoCpus", "--cpu-quota": "CpuQuota"}[k]] = cpuValue(k, v)
			case "--restart":
				n, r, _ := strings.Cut(v, ":")
				hc["RestartPolicy"] = map[string]any{"Name": n, "MaximumRetryCount": atoi(r)}
			default:
				return fail("fake update: unknown flag " + k)
			}
		}
	case "network connect":
		nets := c["NetworkSettings"].(map[string]any)["Networks"].(map[string]any)
		ep := map[string]any{}
		for _, a := range args[2 : len(args)-3] {
			k, v, _ := strings.Cut(a, "=")
			switch k {
			case "--alias":
				al, _ := ep["Aliases"].([]any)
				ep["Aliases"] = append(al, v)
			case "--ip":
				ep["IPAMConfig"] = map[string]any{"IPv4Address": v}
			default:
				return fail("fake connect: unknown flag " + k)
			}
		}
		nets[args[len(args)-2]] = ep
	case "network disconnect":
		delete(c["NetworkSettings"].(map[string]any)["Networks"].(map[string]any), args[len(args)-2])
	default:
		return fail("fake: unknown command " + op)
	}
	return cmdrun.Result{Stdout: last}, nil
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

func mustBytes(v string) int64 {
	n, err := strconv.ParseInt(v, 10, 64)
	if err == nil {
		return n
	}
	units := map[byte]int64{'k': 1 << 10, 'm': 1 << 20, 'g': 1 << 30}
	n, _ = strconv.ParseInt(v[:len(v)-1], 10, 64)
	return n * units[v[len(v)-1]]
}

// cpuValue is --cpus (in nano CPUs) or --cpu-quota as the daemon keeps it.
func cpuValue(flag, v string) int64 {
	if flag == "--cpus" {
		f, _ := strconv.ParseFloat(v, 64)
		return int64(f * 1e9)
	}
	return int64(atoi(v))
}

// peerID keeps a namespace mode container:<name> as Docker does: container:<id>.
func (d *daemon) peerID(mode string) string {
	if n, ok := strings.CutPrefix(mode, "container:"); ok && d.ctrs[n] != nil {
		return "container:" + text(d.ctrs[n]["Id"])
	}
	return mode
}

// create stores a container as docker create would, for the flags the tests use.
func (d *daemon) create(args []string) (cmdrun.Result, error) {
	cfg := map[string]any{"Labels": map[string]any{}, "Env": []any{}}
	hc := map[string]any{"NetworkMode": "bridge", "RestartPolicy": map[string]any{"Name": "no", "MaximumRetryCount": 0}}
	nets := map[string]any{"bridge": map[string]any{}}
	name := ""
	i := 0
	for ; i < len(args) && args[i] != "--"; i++ {
		k, v, _ := strings.Cut(args[i], "=")
		switch k {
		case "--name":
			name = v
		case "--pull", "--platform":
		case "--log-opt":
			lc, _ := hc["LogConfig"].(map[string]any)
			if lc == nil {
				lc = map[string]any{"Type": "json-file", "Config": map[string]any{}}
			}
			lk, lv, _ := strings.Cut(v, "=")
			lc["Config"].(map[string]any)[lk] = lv
			hc["LogConfig"] = lc
		case "--security-opt":
			if strings.HasPrefix(v, "seccomp=/") {
				v = `seccomp={"defaultAction":"SCMP_ACT_ALLOW"}`
			}
			l, _ := hc["SecurityOpt"].([]any)
			hc["SecurityOpt"] = append(l, v, "label=disable")
		case "--link":
			l, _ := hc["Links"].([]any)
			hc["Links"] = append(l, v)
		case "--gpus":
			f, _ := csv.NewReader(strings.NewReader(v)).Read()
			req := map[string]any{"Driver": "", "Count": 0, "DeviceIDs": nil, "Options": map[string]any{}}
			caps := []any{}
			for _, x := range f {
				fk, fv, _ := strings.Cut(x, "=")
				switch fk {
				case "driver":
					req["Driver"] = fv
				case "count":
					req["Count"] = map[bool]int{true: -1, false: atoi(fv)}[fv == "all"]
				case "capabilities":
					for _, c := range strings.Split(fv, ",") {
						caps = append(caps, c)
					}
				}
			}
			req["Capabilities"] = []any{append(caps, "gpu")}
			l, _ := hc["DeviceRequests"].([]any)
			hc["DeviceRequests"] = append(l, req)
		case "--label":
			lk, lv, _ := strings.Cut(v, "=")
			cfg["Labels"].(map[string]any)[lk] = lv
		case "--hostname":
			cfg["Hostname"] = v
		case "--cpus":
			hc["NanoCpus"] = cpuValue(k, v)
		case "--cpu-quota":
			hc["CpuQuota"] = cpuValue(k, v)
		case "--ipc":
			hc["IpcMode"] = d.peerID(v)
		case "--pid":
			hc["PidMode"] = d.peerID(v)
		case "--stop-timeout":
			cfg["StopTimeout"] = atoi(v)
		case "--user":
			cfg["User"] = v
		case "--memory":
			hc["Memory"] = mustBytes(v)
		case "--restart":
			n, r, _ := strings.Cut(v, ":")
			hc["RestartPolicy"] = map[string]any{"Name": n, "MaximumRetryCount": atoi(r)}
		case "--cap-add":
			l, _ := hc["CapAdd"].([]any)
			hc["CapAdd"] = append(l, "CAP_"+strings.ToUpper(v))
		case "--rm":
			hc["AutoRemove"] = v == "true"
		case "--privileged":
			hc["Privileged"] = v == "true"
		case "--entrypoint":
			cfg["Entrypoint"] = []any{v}
		case "--env-file":
			b, err := os.ReadFile(v)
			if err != nil {
				return fail("open " + v + ": no such file or directory")
			}
			fi, _ := os.Stat(v)
			d.envFile, d.envMode = string(b), fi.Mode().Perm()
			env, _ := cfg["Env"].([]any)
			for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
				env = append(env, l)
			}
			cfg["Env"] = env
		case "--publish":
			pb, _ := hc["PortBindings"].(map[string]any)
			if pb == nil {
				pb = map[string]any{}
			}
			parts := strings.Split(v, ":")
			ip, hp, cp := "", "", parts[len(parts)-1]
			if len(parts) == 3 {
				ip, hp = parts[0], parts[1]
			} else if len(parts) == 2 {
				hp = parts[0]
			}
			l, _ := pb[cp].([]any)
			pb[cp] = append(l, map[string]any{"HostIp": ip, "HostPort": hp})
			hc["PortBindings"] = pb
		case "--volume":
			l, _ := hc["Binds"].([]any)
			hc["Binds"] = append(l, v)
		case "--network":
			n := v
			ep := map[string]any{}
			if strings.Contains(v, "=") {
				f, _ := csv.NewReader(strings.NewReader(v)).Read()
				for _, x := range f {
					fk, fv, _ := strings.Cut(x, "=")
					switch fk {
					case "name":
						n = fv
					case "alias":
						al, _ := ep["Aliases"].([]any)
						ep["Aliases"] = append(al, fv)
					case "ip":
						ep["IPAMConfig"] = map[string]any{"IPv4Address": fv}
					}
				}
			}
			hc["NetworkMode"] = d.peerID(n)
			nets = map[string]any{n: ep}
			if links, ok := hc["Links"].([]any); ok && n != "bridge" {
				// Links on a user-defined network go to its endpoint.
				ep["Links"], hc["Links"] = links, nil
			}
		case "--mount":
			f, _ := csv.NewReader(strings.NewReader(v)).Read()
			m := map[string]any{}
			for _, x := range f {
				fk, fv, _ := strings.Cut(x, "=")
				switch fk {
				case "type":
					m["Type"] = fv
				case "source":
					m["Source"] = fv
				case "target":
					m["Target"] = fv
				case "readonly":
					m["ReadOnly"] = fv == "true"
				case "tmpfs-size":
					m["TmpfsOptions"] = map[string]any{"SizeBytes": mustBytes(fv)}
				default:
					return fail("fake mount: unknown key " + fk)
				}
			}
			l, _ := hc["Mounts"].([]any)
			hc["Mounts"] = append(l, m)
		case "--health-cmd":
			h, _ := cfg["Healthcheck"].(map[string]any)
			if h == nil {
				h = map[string]any{}
			}
			h["Test"] = []any{"CMD-SHELL", v}
			cfg["Healthcheck"] = h
		case "--health-interval", "--health-retries":
			h, _ := cfg["Healthcheck"].(map[string]any)
			if h == nil {
				h = map[string]any{}
			}
			if k == "--health-retries" {
				h["Retries"] = atoi(v)
			} else {
				dur, _ := time.ParseDuration(v)
				h["Interval"] = int64(dur)
			}
			cfg["Healthcheck"] = h
		default:
			return fail("unknown flag: " + k)
		}
	}
	ref := args[i+1]
	img := d.image(ref)
	if img == nil {
		return fail("Unable to find image '" + ref + "' locally")
	}
	if name == "" || d.ctrs[name] != nil {
		return fail("Conflict. The container name is already in use")
	}
	icfg := img["Config"].(map[string]any)
	for k, v := range icfg["Labels"].(map[string]any) {
		if _, ok := cfg["Labels"].(map[string]any)[k]; !ok {
			cfg["Labels"].(map[string]any)[k] = v
		}
	}
	cfg["Env"] = append(append([]any{}, icfg["Env"].([]any)...), cfg["Env"].([]any)...)
	cfg["ExposedPorts"] = icfg["ExposedPorts"]
	if cmd := args[i+2:]; len(cmd) > 0 {
		var l []any
		for _, a := range cmd {
			l = append(l, a)
		}
		cfg["Cmd"] = l
	} else if cfg["Entrypoint"] == nil {
		cfg["Cmd"] = icfg["Cmd"]
	}
	cfg["Image"] = ref
	d.ctrs[name] = map[string]any{"Id": "c0ffee" + name, "Name": "/" + name, "Image": img["Id"],
		"State":  map[string]any{"Status": "created", "Running": false, "Paused": false, "ExitCode": 0},
		"Config": cfg, "HostConfig": hc, "NetworkSettings": map[string]any{"Networks": nets}}
	return cmdrun.Result{Stdout: "c0ffee" + name}, nil
}

// inputs every test may set; the rest are cleared.
var allInputs = []string{"NAME", "STATE", "IMAGE", "PULL", "PULLCHECKMODEBEHAVIOR", "PLATFORM", "IMAGECOMPARISON",
	"IMAGELABELMISMATCH", "IMAGENAMEMISMATCH", "COMMAND", "ENTRYPOINT", "ENV", "ENVFILE", "LABELS", "PUBLISHEDPORTS",
	"PUBLISHALLPORTS", "DEFAULTHOSTIP", "EXPOSEDPORTS", "VOLUMES", "MOUNTS", "VOLUMEDRIVER", "VOLUMESFROM", "TMPFS",
	"NETWORKMODE", "NETWORKS", "MACADDRESS", "LINKS", "ETCHOSTS", "DNSSERVERS", "DNSSEARCHDOMAINS", "DNSOPTS", "HOSTNAME",
	"DOMAINNAME", "USER", "GROUPS", "WORKINGDIR", "INTERACTIVE", "TTY", "INIT", "HEALTHCHECK", "HEALTHYWAITTIMEOUT",
	"RESTARTPOLICY", "RESTARTRETRIES", "STOPSIGNAL", "STOPTIMEOUT", "KILLSIGNAL", "FORCEKILL", "AUTOREMOVE",
	"REMOVALWAITTIMEOUT", "KEEPVOLUMES", "RECREATE", "RESTART", "PAUSED", "DETACH", "OUTPUTLOGS", "CLEANUP", "PRIVILEGED",
	"CAPABILITIES", "CAPDROP", "SECURITYOPTS", "READONLY", "USERNSMODE", "IPCMODE", "PIDMODE", "UTS", "CGROUPNSMODE",
	"CGROUPPARENT", "RUNTIME", "SYSCTLS", "ULIMITS", "DEVICES", "DEVICECGROUPRULES", "DEVICEREQUESTS", "MEMORY",
	"MEMORYRESERVATION", "MEMORYSWAP", "MEMORYSWAPPINESS", "OOMKILLER", "OOMSCOREADJ", "SHMSIZE", "CPUS", "CPUSHARES",
	"CPUPERIOD", "CPUQUOTA", "CPUSETCPUS", "CPUSETMEMS", "BLKIOWEIGHT", "DEVICEREADBPS", "DEVICEWRITEBPS", "DEVICEREADIOPS",
	"DEVICEWRITEIOPS", "PIDSLIMIT", "STORAGEOPTS", "LOGDRIVER", "LOGOPTIONS", "COMPARISONS", "DOCKERHOST", "TLS",
	"VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG", "DIFF"}

// try runs the task once with the inputs on d and returns the log.
func try(t testing.TB, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range allInputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	sleep = func(time.Duration) {}
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, d.f.Exec)
	return r, out.String(), err
}

func mapValues(m map[string]string) []string {
	var v []string
	for _, s := range m {
		v = append(v, s)
	}
	return v
}
