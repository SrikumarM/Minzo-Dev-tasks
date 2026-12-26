// SPDX-License-Identifier: Apache-2.0

// DockerImageLoad loads the images of an archive into the agent's Docker daemon through the docker CLI.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	path, err := task.Required("path")
	if err != nil {
		return err
	}
	if strings.ContainsFunc(path, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return fmt.Errorf("the input path %q is not a file path", path)
	}
	st, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("the input path %q: %v", path, errors.Unwrap(err))
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("the input path %q is not a file", path)
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	a, aerr := readArchive(path)
	if errors.Is(aerr, errBadName) { // such a name would reach imageNames, which later steps may paste into a script
		return fmt.Errorf("the input path %q: %v", path, aerr)
	}
	// The archive's names, then its images without a name by ID: the same output whether it loads or not.
	names := slices.Sorted(maps.Keys(a.names))
	for _, d := range a.unnamed {
		names = append(names, d.config)
	}
	why := "the daemon lacks some of its images or names"
	if aerr != nil {
		why = "its images cannot be listed: " + aerr.Error()
	} else if done, raws, err := loaded(c, a, names); err != nil {
		return err
	} else if done {
		task.Log("The daemon already has every image of %s under its names", path)
		return output(names, raws)
	}
	res, err := c.Run(r, "load the images of "+path+" ("+why+")", cmdrun.Cmd{Argv: []string{"image", "load", "--quiet", "--input=" + path}})
	if err != nil {
		return err
	}
	if r.CheckOnly {
		return output(names, nil)
	}
	if aerr != nil { // what the CLI says it loaded: names, or IDs for images without one
		names = nil
		for _, line := range strings.Split(res.Stdout, "\n") {
			line = strings.TrimSpace(line)
			v, ok := strings.CutPrefix(line, "Loaded image ID: ")
			if !ok {
				v, ok = strings.CutPrefix(line, "Loaded image: ")
			}
			if !ok {
				continue
			}
			if _, err := imageref.Full("name", v, ""); err != nil {
				return fmt.Errorf("docker image load reported the image %q, which is not an image name or ID", v)
			}
			names = append(names, v)
		}
	}
	var raws []json.RawMessage
	seen := map[string]bool{}
	for _, n := range names {
		if img, raw, found, err := inspect(c, a, n); err != nil {
			return err
		} else if found && !seen[img.ID] {
			seen[img.ID] = true
			raws = append(raws, raw)
		}
	}
	return output(names, raws)
}

// loaded says whether every name of the archive points to the archive's own image for it, and the
// archive's images without a name exist; it gives their inspect data.
func loaded(c *docker.Client, a archive, names []string) (bool, []json.RawMessage, error) {
	var raws []json.RawMessage
	seen := map[string]bool{}
	for _, n := range names {
		img, raw, found, err := inspect(c, a, n)
		d, named := a.names[n]
		if err != nil || !found || named && !d.is(img.ID) {
			return false, nil, err
		}
		if !seen[img.ID] {
			seen[img.ID] = true
			raws = append(raws, raw)
		}
	}
	return true, raws, nil
}

// inspect reads an image of the archive by its name, or one without a name by its config digest, else
// by its manifest digest: its ID under the containerd store.
func inspect(c *docker.Client, a archive, n string) (imageref.Image, json.RawMessage, bool, error) {
	img, raw, found, err := imageref.Inspect(c, n)
	if err != nil || found {
		return img, raw, found, err
	}
	for _, d := range a.unnamed {
		if d.config == n && d.index != "" {
			return imageref.Inspect(c, d.index)
		}
	}
	return img, raw, false, nil
}

func output(names []string, raws []json.RawMessage) error {
	if names == nil {
		names = []string{}
	}
	// The names come from the archive: too many would pass the agent's limits on outputs.
	list := strings.Join(names, ",")
	if len(task.Escape(list)) > infoout.JSONMax {
		task.Log("The %d image names are over the %d bytes of an output, so the output imageNames is empty: they are in resultFile", len(names), infoout.JSONMax)
		list = ""
	}
	return infoout.Write("image-load", map[string]any{"imageNames": names, "images": raws}, map[string]string{"imageNames": list})
}
