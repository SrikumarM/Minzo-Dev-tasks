// SPDX-License-Identifier: Apache-2.0

// DockerStackTaskInfo lists the tasks of one Docker swarm stack through the docker CLI and changes nothing.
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

// stackName is what swarm takes as a service name part: the stack name starts every service name.
var stackName = regexp.MustCompile(`^[A-Za-z0-9](?:[-_]*[A-Za-z0-9]+)*$`)

// run lists the stack's tasks; exec nil is the real docker CLI. json is a list of the tasks as
// `docker stack ps` gives them (ID, Name, Image, Node, DesiredState, CurrentState, Error, Ports).
func run(exec docker.ExecFunc) error {
	name, err := task.Required("name")
	if err != nil {
		return err
	}
	if len(name) > 63 || !stackName.MatchString(name) {
		return fmt.Errorf("the input name %q is not a stack name: use up to 63 letters, digits, - and _, starting and ending with a letter or digit", name)
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	list := []json.RawMessage{}
	res, err := c.Read(cmdrun.Cmd{Argv: []string{"stack", "ps", "--no-trunc", "--format={{json .}}", "--", name}})
	exists := err == nil
	if err != nil && !strings.Contains(strings.ToLower(res.Stderr), "nothing found in stack") {
		return err
	}
	for _, l := range strings.Split(res.Stdout, "\n") {
		if l = strings.TrimSpace(l); exists && l != "" {
			if !json.Valid([]byte(l)) {
				return fmt.Errorf("read docker stack ps: a line is not JSON")
			}
			list = append(list, json.RawMessage(l))
		}
	}
	return infoout.Write("DockerStackTaskInfo", list, map[string]string{"exists": strconv.FormatBool(exists), "count": strconv.Itoa(len(list))})
}
