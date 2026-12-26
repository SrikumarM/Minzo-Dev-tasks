// SPDX-License-Identifier: Apache-2.0

// DockerImageRemove removes an image name or an image from the agent's Docker daemon through the docker CLI.
package main

import (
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
	ref, err := imageref.Full("name", name, task.Input("tag"))
	if err != nil {
		return err
	}
	force, _, err := task.Bool("force")
	if err != nil {
		return err
	}
	prune, set, err := task.Bool("prune")
	if err != nil {
		return err
	}
	prune = prune || !set
	showDiff, _, err := task.Bool("diff")
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	img, raw, found, err := imageref.Inspect(c, ref)
	if err != nil {
		return err
	}
	deleted, untagged := []string{}, []string{}
	before, after := "", ""
	if found {
		before = describe(img.ID, img.RepoTags)
		args := []string{"image", "rm"}
		if force {
			args = append(args, "--force")
		}
		if !prune {
			args = append(args, "--no-prune")
		}
		res, err := c.Run(r, "remove the image "+ref, cmdrun.Cmd{Argv: append(args, "--", ref)})
		if err != nil {
			return err
		}
		for _, line := range strings.Split(res.Stdout, "\n") {
			if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Untagged: "); ok {
				untagged = append(untagged, v)
			} else if v, ok := strings.CutPrefix(strings.TrimSpace(line), "Deleted: "); ok {
				deleted = append(deleted, v)
			}
		}
		if r.CheckOnly {
			// A name goes alone while the image has other names; an ID or the last name takes the image.
			left := slices.DeleteFunc(slices.Clone(img.RepoTags), func(t string) bool { return imageref.Normal(t) == imageref.Normal(ref) })
			if !imageref.IsID(ref) && len(left) > 0 {
				after = describe(img.ID, left)
			}
		} else if now, _, still, err := imageref.Inspect(c, img.ID); err != nil {
			return err
		} else if still {
			after = describe(now.ID, now.RepoTags)
		}
	} else {
		task.Log("The image %s is not on the Docker daemon", ref)
	}
	if showDiff {
		textdiff.Log("image "+ref, []byte(before), []byte(after))
	}
	return infoout.Write("image-remove", map[string]any{"image": raw, "deleted": deleted, "untagged": untagged},
		map[string]string{"imageId": img.ID, "deleted": strings.Join(deleted, ","), "untagged": strings.Join(untagged, ",")})
}

// describe is an image as text lines, for the diff.
func describe(id string, tags []string) string {
	s := "id " + id + "\n"
	for _, t := range slices.Sorted(slices.Values(tags)) {
		s += "name " + t + "\n"
	}
	return s
}
