// SPDX-License-Identifier: Apache-2.0

// DockerNode sets the labels, availability and role of a Docker swarm node through the docker CLI.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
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

	raw, found, err := docker.Inspect[json.RawMessage](c, "node", name)
	if err != nil {
		return err
	}
	var cur node
	if found {
		if err := json.Unmarshal(raw, &cur); err != nil {
			return fmt.Errorf("read the node %s: %w", name, err)
		}
	}
	// Docker also matches an ID prefix: a node found by one counts as missing, so the wrong node is never changed.
	if !found || cur.ID != name && cur.Description.Hostname != name {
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
	out := ""
	var b bytes.Buffer
	if json.Compact(&b, raw) == nil {
		out = b.String()
	}
	task.SetOutput("node", out)
	return nil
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
