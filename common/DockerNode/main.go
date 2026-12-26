// SPDX-License-Identifier: Apache-2.0

// DockerNode sets the labels, availability and role of a Docker swarm node through the docker CLI.
package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	nodeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	labelKey = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./-]{0,254}$`)
)

// node is what docker node inspect gives that the task compares.
type node struct {
	ID          string
	Description struct{ Hostname string }
	Spec        struct {
		Labels             map[string]string
		Role, Availability string
	}
}

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	name, err := task.Required("hostname")
	if err != nil {
		return err
	}
	if !nodeName.MatchString(name) {
		return fmt.Errorf("the input hostname %q is not a node ID or hostname", name)
	}
	labels, err := pairs("labels")
	if err != nil {
		return err
	}
	labelsState, err := task.Choice("labelsState", "merge", "replace")
	if err != nil {
		return err
	}
	toRemove := task.List("labelsToRemove")
	for _, k := range toRemove {
		if !labelKey.MatchString(k) {
			return fmt.Errorf("the input labelsToRemove holds %q, not a label key", k)
		}
	}
	availability, err := task.Choice("availability", "active", "pause", "drain")
	if err != nil {
		return err
	}
	role, err := task.Choice("role", "manager", "worker")
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	id, err := resolve(c, name, role == "manager")
	if err != nil {
		return err
	}
	raw, found, err := docker.Inspect[json.RawMessage](c, "node", id)
	if err != nil {
		return err
	}
	var cur node
	if found {
		if err := json.Unmarshal(raw, &cur); err != nil {
			return fmt.Errorf("read the node %s: %w", name, err)
		}
	}
	if !found || cur.ID != id {
		return fmt.Errorf("the node %s is not in the swarm", name)
	}
	var flags, what []string
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		if v, ok := cur.Spec.Labels[k]; !ok || v != labels[k] {
			flags, what = append(flags, "--label-add="+k+"="+labels[k]), append(what, "set label "+k)
		}
	}
	// replace drops every label not given (all of them when labels is empty); merge drops only those named,
	// and a key that labels also gives stays.
	drop := toRemove
	if labelsState == "replace" {
		drop = slices.Collect(maps.Keys(cur.Spec.Labels))
	}
	for _, k := range slices.Compact(slices.Sorted(slices.Values(drop))) {
		if _, has := cur.Spec.Labels[k]; has {
			if _, keep := labels[k]; !keep {
				flags, what = append(flags, "--label-rm="+k), append(what, "remove label "+k)
			}
		}
	}
	if availability != "" && availability != cur.Spec.Availability {
		flags, what = append(flags, "--availability="+availability), append(what, "availability "+cur.Spec.Availability+" to "+availability)
	}
	if role != "" && role != cur.Spec.Role {
		flags, what = append(flags, "--role="+role), append(what, "role "+cur.Spec.Role+" to "+role)
	}
	if len(flags) > 0 {
		argv := append(append([]string{"node", "update"}, flags...), "--", cur.ID)
		if _, err := c.Run(r, "update the node "+name+" ("+strings.Join(what, ", ")+")", cmdrun.Cmd{Argv: argv}); err != nil {
			return err
		}
		if !r.CheckOnly {
			if raw, _, err = docker.Inspect[json.RawMessage](c, "node", cur.ID); err != nil {
				if role != "worker" || cur.Spec.Role != "manager" {
					return err
				}
				// The node demoted itself: as a worker it can no longer read the swarm, and the change is made.
				task.Warning(fmt.Sprintf("The node %s cannot be read after the update, so the output node is empty: %v", name, err))
				raw = nil
			}
		}
	}
	task.SetOutput("node", redact(raw))
	return nil
}

// redact is the node's inspect JSON, compact, with what can hold a credential hidden (see clean); "" when
// there is none.
func redact(raw []byte) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	clean(v)
	b, _ := json.Marshal(v)
	return string(b)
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

// resolve finds the full ID of the node named by its full ID or exact hostname (never an ID prefix). Each
// node reports its own hostname, so a hostile node can claim another's: a hostname must match exactly one
// node, and making a manager needs the full ID.
func resolve(c *docker.Client, name string, manager bool) (string, error) {
	res, err := c.Read(cmdrun.Cmd{Argv: []string{"node", "ls", "--format", "{{json .}}"}})
	if err != nil {
		return "", err
	}
	var hosts []string
	for _, line := range strings.Split(res.Stdout, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var n struct{ ID, Hostname string }
		if err := json.Unmarshal([]byte(line), &n); err != nil {
			return "", fmt.Errorf("read the node list: %w", err)
		}
		if n.ID == name {
			return n.ID, nil
		}
		if n.Hostname == name {
			hosts = append(hosts, n.ID)
		}
	}
	switch {
	case len(hosts) == 0:
		return "", fmt.Errorf("the node %s is not in the swarm", name)
	case manager:
		return "", fmt.Errorf("role manager needs the node named by its full ID (see docker node ls), not the hostname %s, which the node reports itself", name)
	case len(hosts) > 1:
		return "", fmt.Errorf("%d nodes report the hostname %s: name the node by its ID", len(hosts), name)
	}
	return hosts[0], nil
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
		case !labelKey.MatchString(k):
			return nil, fmt.Errorf("the input %s line %d: %q is not a label key (letters, digits and _ . / -, starting with a letter or digit)", name, n+1, k)
		}
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("the input %s gives the key %s twice", name, k)
		}
		m[k] = v
	}
	return m, nil
}
