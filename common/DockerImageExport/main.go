// SPDX-License-Identifier: Apache-2.0

// DockerImageExport saves images of the agent's Docker daemon to a tar archive through the docker CLI.
package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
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
	list := task.List("names")
	if len(list) == 0 {
		return fmt.Errorf("the input names is required")
	}
	tag := task.Input("tag")
	var refs []string
	for _, n := range list {
		ref, err := imageref.Full("names", n, tag)
		if err != nil {
			return err
		}
		if !slices.Contains(refs, ref) {
			refs = append(refs, ref)
		}
	}
	path, err := archivePath("path")
	if err != nil {
		return err
	}
	force, _, err := task.Bool("force")
	if err != nil {
		return err
	}
	platform := task.Input("platform")
	if err := imageref.Platform("platform", platform); err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	ids := map[string]imageref.Image{}   // every image to save, by ID
	names := map[string]imageref.Image{} // every name to save and its image
	var raws []json.RawMessage
	for _, ref := range refs {
		img, raw, found, err := imageref.Inspect(c, ref)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the image %s is not on the Docker daemon", ref)
		}
		if _, ok := ids[img.ID]; !ok {
			raws = append(raws, raw)
		}
		ids[img.ID] = img
		if !imageref.IsID(ref) && !strings.Contains(ref, "@") {
			names[imageref.Normal(ref)] = img
		}
	}
	idList := slices.Sorted(maps.Keys(ids))

	why := "it does not exist"
	if _, err := os.Stat(path); err == nil {
		why = "force is true"
		if !force {
			a, err := readArchive(path)
			switch {
			case err != nil:
				why = err.Error()
			case a.holds(ids, names, platform):
				task.Log("The archive %s already holds %s", path, strings.Join(refs, ", "))
				return output(idList, raws)
			default:
				why = "it holds other images or names"
			}
		}
	}
	args := []string{"image", "save", "--output=" + path}
	if platform != "" {
		args = append(args, "--platform="+platform)
	}
	if _, err := c.Run(r, fmt.Sprintf("save %s to %s (%s)", strings.Join(refs, ", "), path, why), cmdrun.Cmd{Argv: append(append(args, "--"), refs...)}); err != nil {
		return err
	}
	return output(idList, raws)
}

func output(ids []string, raws []json.RawMessage) error {
	return infoout.Write("image-export", map[string]any{"images": raws}, map[string]string{"imageIds": strings.Join(ids, ",")})
}

// archivePath checks the path input: a file to write, whose folder exists.
func archivePath(input string) (string, error) {
	p, err := task.Required(input)
	if err != nil {
		return "", err
	}
	if p == "-" || strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return "", fmt.Errorf("the input %s %q is not a file path", input, p)
	}
	if st, err := os.Stat(p); err == nil && !st.Mode().IsRegular() {
		return "", fmt.Errorf("the input %s %q is a folder or not a plain file: give the archive's file name", input, p)
	}
	if st, err := os.Stat(filepath.Dir(p)); err != nil || !st.IsDir() {
		return "", fmt.Errorf("the input %s %q: its folder %s does not exist", input, p, filepath.Dir(p))
	}
	return p, nil
}

// holds says whether the archive has exactly these images and names, each name on its own image. With a
// platform, only a config digest counts, of an image for that platform: under the containerd store every
// platform of an image has the same ID.
func (a archive) holds(ids, names map[string]imageref.Image, platform string) bool {
	if a.entries != len(ids) || len(a.names) != len(names) {
		return false
	}
	match := func(d digests, img imageref.Image) bool {
		if platform != "" {
			return d.config == img.ID && imageref.Matches(platform, img)
		}
		return d.is(img.ID)
	}
	named := map[string]bool{}
	for n, img := range names {
		d, ok := a.names[n]
		if !ok || !match(d, img) {
			return false
		}
		named[img.ID] = true
	}
	// The images asked for by ID alone are the archive's unnamed ones, each matching one of them.
	left := slices.Clone(a.unnamed)
	for id, img := range ids {
		if named[id] {
			continue
		}
		i := slices.IndexFunc(left, func(d digests) bool { return match(d, img) })
		if i < 0 {
			return false
		}
		left = slices.Delete(left, i, i+1)
	}
	return len(left) == 0
}
