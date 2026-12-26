// SPDX-License-Identifier: Apache-2.0

// KubeCp copies a file or folder between the agent and a container of a Kubernetes pod with kubectl cp.
// Every copy reports changed: like the module it copies, it does not compare the two sides.
package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textfile"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	dnsLabel     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	dnsSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
)

type pod struct {
	Spec struct {
		Containers []struct {
			Name string `json:"name"`
		} `json:"containers"`
	} `json:"spec"`
}

func control(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// run does the task; exec nil is the real kubectl.
func run(r *task.Run, exec kube.ExecFunc) error {
	ns, err := task.Required("namespace")
	if err != nil {
		return err
	}
	if !dnsLabel.MatchString(ns) {
		return fmt.Errorf("the input namespace %q is not a namespace name: lower-case letters, digits and -, at most 63", ns)
	}
	podName, err := task.Required("pod")
	if err != nil {
		return err
	}
	if !dnsSubdomain.MatchString(podName) {
		return fmt.Errorf("the input pod %q is not a pod name: lower-case letters, digits, - and ., at most 253", podName)
	}
	container := task.Input("container")
	if container != "" && !dnsLabel.MatchString(container) {
		return fmt.Errorf("the input container %q is not a container name: lower-case letters, digits and -, at most 63", container)
	}
	remote, err := task.Required("remotePath")
	if err != nil {
		return err
	}
	if control(remote) || strings.HasPrefix(remote, "-") {
		return fmt.Errorf("the input remotePath %q holds a control character or starts with -", remote)
	}
	state, err := task.Choice("state", "to_pod", "from_pod")
	if err != nil {
		return err
	}
	if state == "" {
		state = "to_pod"
	}
	noPreserve, _, err := task.Bool("noPreserve")
	if err != nil {
		return err
	}
	timeout, err := task.Int("copyTimeout", 300)
	if err != nil {
		return err
	}
	if timeout < 0 || timeout > 31536000 {
		return fmt.Errorf("the input copyTimeout %d must be 0 (no limit) to 31536000 seconds", timeout)
	}
	content := os.Getenv("INPUT_CONTENT") // as given: every space and line break is part of the file
	local := task.Input("localPath")
	switch {
	case content != "" && local != "":
		return errors.New("the input content cannot go with localPath")
	case content != "" && state == "from_pod":
		return errors.New("the input content works only with state to_pod")
	case content != "" && strings.HasSuffix(remote, "/"):
		// kubectl would write the file without the /, and the chmod of remotePath after it would fail.
		return fmt.Errorf("the input remotePath %q ends with /: with content give the path of the file", remote)
	case local == "" && state == "from_pod":
		return errors.New("the input localPath is required when state is from_pod")
	case local == "" && content == "":
		return errors.New("the input localPath or content is required")
	}
	// kubectl reads a colon in a path as pod:path, so it gets the local side as ./<name> from its folder.
	var dir, base string
	if local != "" {
		if control(local) {
			return fmt.Errorf("the input localPath %q holds a control character", local)
		}
		abs, err := filepath.Abs(local)
		if err != nil {
			return fmt.Errorf("the input localPath %q: %v", local, err)
		}
		dir, base = filepath.Dir(abs), filepath.Base(abs)
		if dir == abs {
			return fmt.Errorf("the input localPath %q is the root of a drive", local)
		}
		if strings.Contains(base, ":") {
			return fmt.Errorf("the input localPath %q has a name with a colon, which kubectl reads as pod:path", local)
		}
		if state == "to_pod" && strings.ContainsAny(base, "*?[") {
			return fmt.Errorf("the input localPath %q has a name with * ? or [, which kubectl cp reads as a pattern", local)
		}
		if state == "to_pod" {
			fi, err := os.Stat(abs)
			if err != nil {
				return fmt.Errorf("the input localPath %q is not a file or folder on this machine", local)
			}
			if fi.IsDir() { // "." copies the folder's contents, so a second run does not nest it in remotePath
				dir, base = abs, "."
			} else if li, err := os.Lstat(abs); err == nil && li.Mode()&os.ModeSymlink != 0 {
				// kubectl sends the link itself, which would point nowhere in the container.
				return fmt.Errorf("the input localPath %q is a link: give the path it points to", local)
			}
		} else if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
			return fmt.Errorf("the input localPath %q: its folder %s does not exist", local, dir)
		}
	}

	c, err := kube.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	p, found, err := kube.Get[pod](c, "pod", podName, "--namespace="+ns)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the pod %s was not found in the namespace %s", podName, ns)
	}
	var names []string
	for _, k := range p.Spec.Containers {
		names = append(names, k.Name)
	}
	switch {
	case container == "" && len(names) != 1:
		return fmt.Errorf("the pod %s has the containers %s: name one in the input container", podName, strings.Join(names, ", "))
	case container == "":
		container = names[0]
	case !slices.Contains(names, container):
		return fmt.Errorf("the pod %s has no container %s, only %s", podName, container, strings.Join(names, ", "))
	}
	// test checks a path in the container: kubectl says this when test itself answers no.
	test := func(flag string) (bool, error) {
		res, err := c.Kubectl(cmdrun.Cmd{Argv: []string{"exec", "--namespace=" + ns, podName, "--container=" + container, "--", "test", flag, remote}})
		if err != nil && res.RC == 1 && strings.Contains(res.Stderr, "command terminated with exit code 1") {
			return false, nil
		}
		return err == nil, err
	}

	target := ns + "/" + podName + ":" + remote
	cmd := cmdrun.Cmd{Argv: []string{"cp", "--namespace=" + ns, "--container=" + container}, Dir: dir}
	if kc := task.Input("kubeconfig"); kc != "" && !filepath.IsAbs(kc) {
		abs, _ := filepath.Abs(kc) // Dir moves kubectl, so a relative kubeconfig needs its full path; a later pair wins
		cmd.Env = []string{"KUBECONFIG=" + abs}
	}
	var what, staged string // staged: where kubectl writes a from_pod copy before it is moved to localPath
	switch {
	case state == "from_pod":
		ok, err := test("-e")
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("the input remotePath %s is not in the container %s of the pod %s", remote, container, podName)
		}
		// kubectl cp skips a link and still succeeds, so it would copy nothing (ConfigMap files are links).
		link, err := test("-L")
		if err != nil {
			return err
		}
		if link {
			return fmt.Errorf("the input remotePath %s is a link in the container: give the path it points to", remote)
		}
		cmd.Argv = append(cmd.Argv, podName+":"+remote, "."+string(filepath.Separator)+base)
		what = "copy " + target + " to " + local
		// A failed or timed-out copy must not leave a cut file at localPath: kubectl writes into a temp folder
		// beside it, and the copy is moved in after. Not for an existing folder, which kubectl merges into:
		// replacing it would remove the files the pod does not have.
		if fi, err := os.Stat(filepath.Join(dir, base)); !r.CheckOnly && (err != nil || !fi.IsDir()) {
			tmp, err := os.MkdirTemp(dir, ".mz-kubecp-*")
			if err != nil {
				return fmt.Errorf("make a temp folder beside localPath: %w", err)
			}
			defer os.RemoveAll(tmp)
			cmd.Dir, staged = tmp, filepath.Join(tmp, base)
		}
	case content != "":
		isDir, err := test("-d")
		if err != nil {
			return err
		}
		if isDir {
			return fmt.Errorf("the input remotePath %s is a folder in the container: with content give the path of the file", remote)
		}
		f, err := c.TempFile("content", []byte(content))
		if err != nil {
			return err
		}
		// The temp file is 0600, owned in the container by the container's user, not the agent's uid.
		cmd.Dir = filepath.Dir(f)
		cmd.Argv = append(cmd.Argv, "--no-preserve=true", "."+string(filepath.Separator)+"content", podName+":"+remote)
		what = fmt.Sprintf("write %d bytes of content to %s", len(content), target)
	default:
		src := base
		if base != "." {
			src = "." + string(filepath.Separator) + base
		}
		if noPreserve {
			cmd.Argv = append(cmd.Argv, "--no-preserve=true")
		}
		cmd.Argv = append(cmd.Argv, src, podName+":"+remote)
		what = "copy " + local + " to " + target
	}
	// Also from_pod: a hostile container could stream data until the agent's disk is full.
	cmd.Timeout = time.Duration(timeout) * time.Second
	if _, err := c.KubectlRun(r, what, cmd); err != nil {
		return err
	}
	if staged != "" {
		if err := place(staged, filepath.Join(dir, base)); err != nil {
			return fmt.Errorf("the copy from the pod is done, but it cannot be put at localPath %s: %w", local, err)
		}
	}
	if content != "" {
		// On Windows the temp file's 0600 does not reach the tar header, so the mode is set in the container.
		chmod := cmdrun.Cmd{Argv: []string{"exec", "--namespace=" + ns, podName, "--container=" + container, "--", "chmod", "600", remote}}
		if _, err := c.KubectlRun(r, "make "+target+" readable by its owner only", chmod); err != nil {
			return fmt.Errorf("the content was written, but its mode was not set to 0600: %w", err)
		}
	}
	task.SetOutput("result", what)
	return nil
}

// place moves the copy to path when nothing is there (keeping the mode kubectl gave it, umask included) or
// it is a folder; else it writes the copied file's content to path through textfile, so an existing file
// (or the file a link names, even a missing one) keeps its mode, owner and permissions.
func place(staged, path string) error {
	fi, err := os.Lstat(staged)
	if err != nil {
		return fmt.Errorf("kubectl wrote nothing: %w", err)
	}
	if _, err := os.Lstat(path); fi.IsDir() || errors.Is(err, fs.ErrNotExist) {
		return os.Rename(staged, path)
	}
	f, err := os.Open(staged)
	if err != nil {
		return err
	}
	defer f.Close()
	return textfile.WriteFrom(path, f)
}
