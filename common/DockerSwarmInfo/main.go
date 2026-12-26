// SPDX-License-Identifier: Apache-2.0

// DockerSwarmInfo reads the state of the Docker swarm the agent's Docker daemon is in, and optionally its
// nodes, services and tasks, and changes nothing.
package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
)

func main() { infoout.Main(func() error { return run(nil) }) }

var filterKey = regexp.MustCompile(`^[a-z][a-z.-]{0,63}$`)

// filter is one key=value of a filters input.
type filter struct{ key, value string }

// list is one of the lists the task can read.
type list struct {
	input, object string // the boolean input; the docker object (node, service, task)
	filters       []filter
}

// run does the task; exec nil is the real docker CLI.
func run(exec docker.ExecFunc) error {
	lists := []*list{{input: "nodes", object: "node"}, {input: "services", object: "service"}, {input: "tasks", object: "task"}}
	var want []*list
	for _, l := range lists {
		on, _, err := task.Bool(l.input)
		if err != nil {
			return err
		}
		if l.filters, err = filters(l.input + "Filters"); err != nil {
			return err
		}
		if on {
			want = append(want, l)
		}
	}
	unlock, _, err := task.Bool("unlockKey")
	if err != nil {
		return err
	}
	verbose, _, err := task.Bool("verboseOutput")
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	res, err := c.Read(cmdrun.Cmd{Argv: []string{"info", "--format", "{{json .Swarm}}"}})
	var info struct {
		LocalNodeState   string
		ControlAvailable bool
		Cluster          json.RawMessage
	}
	if err == nil {
		if err = json.Unmarshal([]byte(res.Stdout), &info); err != nil {
			err = fmt.Errorf("read the swarm state from docker info: %w", err)
		} else if info.LocalNodeState == "" { // an older CLI renders the template empty and exits 0 when the daemon is down
			err = fmt.Errorf("docker info gave no swarm state: %s", strings.TrimSpace(res.Stderr))
		}
	}
	task.SetOutput("canTalkToDocker", strconv.FormatBool(err == nil))
	if err != nil {
		return err
	}
	active := info.LocalNodeState == "active"
	manager := active && info.ControlAvailable
	result := map[string]any{}
	if manager {
		result["swarmFacts"] = redact(info.Cluster)
		for _, l := range want {
			if result[l.input], err = read(c, l, verbose); err != nil {
				return err
			}
		}
		if unlock {
			key := ""
			var cl struct {
				Spec struct {
					EncryptionConfig struct{ AutoLockManagers bool }
				}
			}
			if json.Unmarshal(info.Cluster, &cl) == nil && cl.Spec.EncryptionConfig.AutoLockManagers {
				res, err := c.Read(cmdrun.Cmd{Argv: []string{"swarm", "unlock-key", "--quiet"}})
				if err != nil {
					return err
				}
				key = strings.TrimSpace(res.Stdout)
			}
			// Only as a secret output: never in the result file or the json output.
			docker.Secret(key)
			fmt.Fprintf(task.Out, "##mz[task.setvariable variable=swarmUnlockKey;isOutput=true;isSecret=true]%s\n", task.Escape(key))
		}
	} else if len(want) > 0 || unlock {
		task.Warning(fmt.Sprintf("The node's swarm state is %q and it is not a manager: no nodes, services, tasks or unlock key read", info.LocalNodeState))
	}
	return infoout.Write("swarm", result, map[string]string{
		"dockerSwarmActive":  strconv.FormatBool(active),
		"dockerSwarmManager": strconv.FormatBool(manager),
	})
}

// read lists the objects of l: the CLI's one-line summaries, or their full inspect output when verbose.
func read(c *docker.Client, l *list, verbose bool) ([]json.RawMessage, error) {
	var flags, services []string
	for _, f := range l.filters {
		if l.object == "task" && f.key == "service" {
			services = append(services, f.value) // service ps takes the services as arguments, not as a filter
			continue
		}
		flags = append(flags, "--filter="+f.key+"="+f.value)
	}
	argv := append([]string{l.object, "ls", "--format", "{{json .}}"}, flags...)
	if l.object == "task" {
		if len(services) == 0 {
			res, err := c.Read(cmdrun.Cmd{Argv: []string{"service", "ls", "--quiet"}})
			if err != nil {
				return nil, err
			}
			services = strings.Fields(res.Stdout)
		}
		if len(services) == 0 {
			return []json.RawMessage{}, nil
		}
		argv = append(append(append([]string{"service", "ps", "--no-trunc", "--format", "{{json .}}"}, flags...), "--"), services...)
	}
	// KeepEnds: a list cut at cmdrun's 1 MiB cap is then exactly that long, so the cut is never missed.
	res, err := c.Read(cmdrun.Cmd{Argv: argv, KeepEnds: true})
	if err != nil {
		return nil, err
	}
	if len(res.Stdout) >= 1<<20 {
		return nil, fmt.Errorf("the %s list is over 1 MiB and would be cut: narrow it with filters", l.object)
	}
	out := []json.RawMessage{}
	var ids []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		var row struct{ ID string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("read the %s list (is the output over 1 MiB?): %w", l.object, err)
		}
		out, ids = append(out, json.RawMessage(line)), append(ids, row.ID)
	}
	if !verbose || len(ids) == 0 {
		return out, nil
	}
	if res, err = c.Read(cmdrun.Cmd{Argv: append([]string{"inspect", "--type", l.object, "--"}, ids...)}); err != nil {
		return nil, err
	}
	out = nil
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		return nil, fmt.Errorf("read the %s details (is the output over 1 MiB?): %w", l.object, err)
	}
	for i := range out {
		out[i] = redact(out[i])
	}
	return out, nil
}

// redact hides, in an inspect object or the swarm's cluster facts, what can hold a credential (see clean):
// the json output and result file are readable by every later step. The same rule as
// DockerSwarmServiceInfo's.
func redact(raw json.RawMessage) json.RawMessage {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return json.RawMessage("null")
	}
	clean(v)
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("null")
	}
	return b
}

// sensitive says whether a key or value names a password, token, secret, key or auth.
func sensitive(k, v string) bool {
	s := strings.ToLower(k + "=" + v)
	for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

var userinfoRe = regexp.MustCompile(`://[^/\s]*@`)

// userinfo says whether s holds a URL with a user (and maybe a password) before its host.
func userinfo(s string) bool { return userinfoRe.MatchString(s) }

// clean hides, anywhere in v: every driver option value (Options and DriverOpts mappings: log, volume,
// network and IPAM drivers), every Env value, every word of Args, Command and Healthcheck Test but a
// first one that is a plain program name, label values that look like credentials or hold a URL user;
// and it drops the user and query of every other URL.
func clean(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			m, isMap := c.(map[string]any)
			l, isList := c.([]any)
			switch {
			case isMap && (k == "Options" || k == "DriverOpts"):
				for mk := range m {
					m[mk] = "(hidden)"
				}
			case isMap && k == "Labels":
				for mk, mv := range m {
					if s := fmt.Sprint(mv); sensitive(mk, s) || userinfo(s) {
						m[mk] = "(hidden)"
					} else {
						m[mk] = cleanURL(mv)
					}
				}
			case isList && k == "Env":
				for i, e := range l {
					name, _, _ := strings.Cut(fmt.Sprint(e), "=")
					l[i] = name + "=(hidden)"
				}
			case isList && (k == "Args" || k == "Command" || k == "Test"):
				for i, w := range l {
					if s := fmt.Sprint(w); i > 0 || strings.HasPrefix(s, "-") || sensitive(s, "") || userinfo(s) {
						l[i] = "(hidden)"
					}
				}
			default:
				x[k] = cleanURL(c)
			}
		}
	case []any:
		for i, c := range x {
			x[i] = cleanURL(c)
		}
	}
}

// cleanURL is c without the user and query of a URL it is; any other value is cleaned in place.
func cleanURL(c any) any {
	s, ok := c.(string)
	if !ok {
		clean(c)
		return c
	}
	if !strings.Contains(s, "://") {
		return s
	}
	u, err := url.Parse(s)
	if err != nil {
		if userinfo(s) {
			return "(hidden)"
		}
		return s
	}
	if u.User == nil && u.RawQuery == "" && !u.ForceQuery {
		return s
	}
	u.User, u.RawQuery, u.ForceQuery = nil, "", false
	return u.String()
}

// filters reads a multiLine input of key=value lines; a key may come more than once.
func filters(name string) ([]filter, error) {
	var fs []filter
	for n, line := range strings.Split(task.Input(name), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case !ok || v == "":
			return nil, fmt.Errorf("the input %s line %d needs the form key=value", name, n+1)
		case !filterKey.MatchString(k):
			return nil, fmt.Errorf("the input %s line %d: %q is not a filter name such as role or desired-state", name, n+1, k)
		case strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == 0x7f }):
			return nil, fmt.Errorf("the input %s line %d holds a control character", name, n+1)
		case strings.HasPrefix(v, "-"):
			return nil, fmt.Errorf("the input %s line %d: the value starts with -", name, n+1)
		}
		fs = append(fs, filter{k, v})
	}
	return fs, nil
}
