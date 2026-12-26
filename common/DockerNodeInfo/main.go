// SPDX-License-Identifier: Apache-2.0

// DockerNodeInfo reads the nodes of the Docker swarm the agent's Docker daemon manages and changes nothing.
package main

import (
	"encoding/json"

	"fmt"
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
	for _, n := range names {
		v, found, err := docker.Inspect[json.RawMessage](c, "node", n)
		if err != nil {
			return err
		}
		if !found {
			task.Log("The node %s is not in the swarm", n)
			continue
		}
		nodes = append(nodes, v)
	}
	return infoout.Write("nodes", nodes, map[string]string{"count": strconv.Itoa(len(nodes))})
}
