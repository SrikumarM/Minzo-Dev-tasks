// SPDX-License-Identifier: Apache-2.0

// DockerStackInfo lists the Docker swarm stacks through the docker CLI and changes nothing.
package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
)

func main() { infoout.Main(func() error { return run(nil) }) }

// run lists the stacks; exec nil is the real docker CLI. json is a list of the stacks as
// `docker stack ls` gives them (Name, Namespace, Orchestrator, Services).
func run(exec docker.ExecFunc) error {
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	res, err := c.Read(cmdrun.Cmd{Argv: []string{"stack", "ls", "--format={{json .}}"}})
	if err != nil {
		return err
	}
	list := []json.RawMessage{}
	for _, l := range strings.Split(res.Stdout, "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if !json.Valid([]byte(l)) {
			return fmt.Errorf("read docker stack ls: a line is not JSON")
		}
		list = append(list, json.RawMessage(l))
	}
	return infoout.Write("DockerStackInfo", list, map[string]string{"count": strconv.Itoa(len(list))})
}
