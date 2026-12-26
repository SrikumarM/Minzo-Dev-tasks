// SPDX-License-Identifier: Apache-2.0

// DockerImageTag gives an image on the agent's Docker daemon new names through the docker CLI.
package main

import (
	"fmt"
	"slices"
	"strings"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textdiff"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	name, err := task.Required("name")
	if err != nil {
		return err
	}
	tag := task.Input("tag")
	src, err := imageref.Full("name", name, tag)
	if err != nil {
		return err
	}
	list := task.List("repository")
	if len(list) == 0 {
		return fmt.Errorf("the input repository is required")
	}
	var targets []string
	for _, t := range list {
		full, err := imageref.Target("repository", t, tag)
		if err != nil {
			return err
		}
		if !slices.Contains(targets, full) {
			targets = append(targets, full)
		}
	}
	existing, err := task.Choice("existingImages", "overwrite", "keep")
	if err != nil {
		return err
	}
	showDiff, _, err := task.Bool("diff")
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	img, raw, found, err := imageref.Inspect(c, src)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the image %s is not on the Docker daemon", src)
	}
	tagged := []string{}
	var before, after strings.Builder
	for _, t := range targets {
		cur, _, has, err := imageref.Inspect(c, t)
		if err != nil {
			return err
		}
		was := "absent"
		if has {
			was = cur.ID
		}
		now := was
		switch {
		case has && cur.ID == img.ID:
		case has && existing == "keep":
			task.Log("The name %s belongs to the image %s and existingImages is keep, so it is left as it is", t, cur.ID)
		default:
			now = img.ID
			if _, err := c.Run(r, "tag the image "+src+" as "+t, cmdrun.Cmd{Argv: []string{"image", "tag", "--", img.ID, t}}); err != nil {
				return err
			}
			tagged = append(tagged, t)
		}
		fmt.Fprintf(&before, "%s %s\n", t, was)
		fmt.Fprintf(&after, "%s %s\n", t, now)
	}
	if showDiff {
		textdiff.Log("names of "+src, []byte(before.String()), []byte(after.String()))
	}
	if r.Changed && !r.CheckOnly {
		if _, raw, _, err = imageref.Inspect(c, img.ID); err != nil {
			return err
		}
	}
	return infoout.Write("image-tag", map[string]any{"image": raw, "taggedImages": tagged},
		map[string]string{"imageId": img.ID, "taggedImages": strings.Join(tagged, ",")})
}
