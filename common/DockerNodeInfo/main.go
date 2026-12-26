// SPDX-License-Identifier: Apache-2.0

// DockerNodeInfo reads the nodes of the Docker swarm the agent's Docker daemon manages and changes nothing.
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

var nodeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)

// run does the task; exec nil is the real docker CLI.
func run(exec docker.ExecFunc) error {
	names := task.List("name")
	for _, n := range names {
		if !nodeName.MatchString(n) {
			return fmt.Errorf("the input name holds %q, not a node ID or hostname", n)
		}
	}
	self, _, err := task.Bool("self")
	if err != nil {
		return err
	}
	if self { // as the module does: self wins over name
		names = []string{"self"}
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	nodes := []json.RawMessage{}
	if len(names) == 0 {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{"node", "ls", "--quiet"}})
		if err != nil {
			return err
		}
		if ids := strings.Fields(res.Stdout); len(ids) > 0 {
			res, err := c.Read(cmdrun.Cmd{Argv: append([]string{"node", "inspect", "--"}, ids...)})
			if err != nil {
				return err
			}
			if err := json.Unmarshal([]byte(res.Stdout), &nodes); err != nil {
				return fmt.Errorf("read docker node inspect (is the output over 1 MiB?): %w", err)
			}
		}
	}
	seen := map[string]bool{}
	for _, n := range names {
		v, found, err := docker.Inspect[json.RawMessage](c, "node", n)
		if err != nil {
			return err
		}
		var node struct {
			ID          string
			Description struct{ Hostname string }
		}
		_ = json.Unmarshal(v, &node)
		// Docker also matches an ID prefix: that is another node, not the one named.
		if found && n != "self" && node.ID != n && !strings.EqualFold(node.Description.Hostname, n) {
			found = false
		}
		if !found {
			task.Log("The node %s is not in the swarm", n)
			continue
		}
		if !seen[node.ID] { // a node named twice (or by hostname and by ID) is listed once
			seen[node.ID] = true
			nodes = append(nodes, v)
		}
	}
	for i := range nodes {
		nodes[i] = redact(nodes[i])
	}
	return infoout.Write("nodes", nodes, map[string]string{"count": strconv.Itoa(len(nodes))})
}

// redact hides, in a node's inspect object, what can hold a credential (see clean): the json output and
// result file are readable by every later step.
func redact(raw json.RawMessage) json.RawMessage {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return json.RawMessage("null")
	}
	clean(v)
	b, _ := json.Marshal(v)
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

// clean hides, anywhere in v: every driver option value (Options and DriverOpts mappings), every Env
// value, every word of Args, Command and Healthcheck Test but a first one that is a plain program name,
// label values that look like credentials or hold a URL user; and it drops the user and query of every
// other URL. The same rule as the other Docker tasks' outputs.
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
