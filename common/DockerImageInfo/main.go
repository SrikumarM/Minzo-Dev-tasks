// SPDX-License-Identifier: Apache-2.0

// DockerImageInfo reads images of the agent's Docker daemon through the docker CLI and changes nothing.
package main

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
)

func main() { infoout.Main(func() error { return run(nil) }) }

// run does the task; exec nil is the real docker CLI.
func run(exec docker.ExecFunc) error {
	var refs []string
	for _, n := range task.List("name") {
		ref, err := imageref.Full("name", n, "")
		if err != nil {
			return err
		}
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	if len(refs) == 0 {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{"image", "ls", "--quiet", "--no-trunc"}})
		if err != nil {
			return err
		}
		for _, id := range strings.Fields(res.Stdout) {
			if imageref.IsID(id) && !slices.Contains(refs, id) {
				refs = append(refs, id)
			}
		}
	}
	// One inspect per image: a single inspect of many could pass the 1 MiB the CLI's output is kept to.
	images, seen := []json.RawMessage{}, map[string]bool{}
	for _, ref := range refs {
		img, raw, found, err := imageref.Inspect(c, ref)
		if err != nil {
			return err
		}
		if found && !seen[img.ID] {
			seen[img.ID] = true
			images = append(images, raw)
		}
	}
	return infoout.Write("image-info", map[string]any{"images": images}, map[string]string{"count": strconv.Itoa(len(images))})
}
