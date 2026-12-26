// SPDX-License-Identifier: Apache-2.0

// DockerContainerFacts tells whether the agent runs inside a container, and which one, from files the
// container engine leaves (Linux) or the container's built-in user account (Windows). It needs no
// docker CLI and changes nothing.
package main

import (
	"io/fs"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
)

func main() {
	infoout.Main(func() error {
		f := detectWindows(os.Getenv("USERNAME"))
		if runtime.GOOS != "windows" { // on Windows / would be the current drive, so it is never read there
			f = detectLinux(os.DirFS("/"))
		}
		f.set()
		return nil
	})
}

type facts struct {
	in       bool
	id, kind string
}

func (f facts) set() {
	task.SetOutput("inContainer", strconv.FormatBool(f.in))
	task.SetOutput("containerId", f.id)
	task.SetOutput("containerType", f.kind)
	if f.in {
		task.Log("The agent runs in a %s container %s", f.kind, f.id)
	} else {
		task.Log("The agent does not run in a container that this task can detect")
	}
}

var (
	// A cgroup path of a Docker container: /docker/<id>, docker-<id>.scope, or a job container of GitHub Actions.
	cgroupDocker  = regexp.MustCompile(`(?:/docker/|/docker-)([0-9a-f]{64})(?:\.scope)?(?:/|$)`)
	cgroupActions = regexp.MustCompile(`/actions_job/([0-9a-f]{64})(?:/|$)`)
	cgroupPodman  = regexp.MustCompile(`/libpod-([0-9a-f]{64})(?:\.scope)?(?:/|$)`)
	// The source of a file mounted into a container (such as /etc/hostname), as mountinfo's root field.
	mountDocker = regexp.MustCompile(`/containers/([0-9a-f]{64})/(?:hostname|hosts|resolv\.conf)$`)
	mountPodman = regexp.MustCompile(`/overlay-containers/([0-9a-f]{64})/userdata/`)
)

// detectLinux reads root (the agent's /) for the signs: /.dockerenv, /run/.containerenv, the cgroup
// paths of the agent's own process, and the files the engine mounts into the container.
func detectLinux(root fs.FS) facts {
	read := func(name string) string { b, _ := fs.ReadFile(root, name); return string(b) }
	exists := func(name string) bool { _, err := fs.Stat(root, name); return err == nil }
	var f facts
	for _, line := range strings.Split(read("proc/self/cgroup"), "\n") {
		if m := cgroupActions.FindStringSubmatch(line); m != nil {
			return facts{true, m[1], "github_actions"}
		}
		if m := cgroupDocker.FindStringSubmatch(line); m != nil {
			f = facts{true, m[1], "docker"}
			break
		}
		if m := cgroupPodman.FindStringSubmatch(line); m != nil {
			f = facts{true, m[1], "podman"}
			break
		}
	}
	// With cgroup v2 and a private cgroup namespace the path is only "/", so take the id from mountinfo.
	if f.id == "" {
		for _, line := range strings.Split(read("proc/self/mountinfo"), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 5 || fields[4] != "/etc/hostname" && fields[4] != "/etc/hosts" && fields[4] != "/etc/resolv.conf" && fields[4] != "/run/.containerenv" {
				continue
			}
			if m := mountDocker.FindStringSubmatch(fields[3]); m != nil {
				f = facts{true, m[1], "docker"}
				break
			}
			if m := mountPodman.FindStringSubmatch(fields[3]); m != nil {
				f = facts{true, m[1], "podman"}
				break
			}
		}
	}
	switch {
	case exists(".dockerenv"):
		f.in, f.kind = true, "docker"
	case exists("run/.containerenv"):
		f.in, f.kind = true, "podman"
	}
	return f
}

// detectWindows takes the built-in accounts that only exist in Windows containers as the one clear sign.
func detectWindows(user string) facts {
	if strings.EqualFold(user, "ContainerAdministrator") || strings.EqualFold(user, "ContainerUser") {
		return facts{in: true, kind: "windows"}
	}
	return facts{}
}
