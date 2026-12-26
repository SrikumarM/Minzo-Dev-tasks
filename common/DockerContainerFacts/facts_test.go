// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"testing/fstest"

	"minzo.dev/plugins/internal/task"
)

var (
	id  = strings.Repeat("3f2a", 16)
	id2 = strings.Repeat("b7c1", 16)
)

func files(kv ...string) fstest.MapFS {
	m := fstest.MapFS{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = &fstest.MapFile{Data: []byte(kv[i+1])}
	}
	return m
}

const hostMountinfo = `22 1 8:1 / / rw,relatime shared:1 - ext4 /dev/sda1 rw
25 22 0:5 / /dev rw,nosuid shared:2 - devtmpfs udev rw
`

func TestDetectLinux(t *testing.T) {
	tests := []struct {
		name string
		fs   fstest.MapFS
		want facts
	}{
		{"host", files("proc/self/cgroup", "0::/user.slice/user-1000.slice/session-2.scope\n", "proc/self/mountinfo", hostMountinfo), facts{}},
		{"nothing readable", files(), facts{}},
		{"cgroup v1 docker", files(".dockerenv", "", "proc/self/cgroup", "12:cpuset:/docker/"+id+"\n11:memory:/docker/"+id+"\n"), facts{true, id, "docker"}},
		{"cgroup v2 systemd docker", files("proc/self/cgroup", "0::/system.slice/docker-"+id+".scope\n"), facts{true, id, "docker"}},
		{"cgroup v2 private namespace", files(".dockerenv", "", "proc/self/cgroup", "0::/\n", "proc/self/mountinfo",
			hostMountinfo+"612 590 254:1 /docker/containers/"+id+"/resolv.conf /etc/resolv.conf rw,relatime - ext4 /dev/vda1 rw\n"+
				"613 590 254:1 /docker/containers/"+id+"/hostname /etc/hostname rw,relatime - ext4 /dev/vda1 rw\n"), facts{true, id, "docker"}},
		{"dockerenv only", files(".dockerenv", "", "proc/self/cgroup", "0::/\n"), facts{true, "", "docker"}},
		{"podman", files("run/.containerenv", "engine=\"podman-5.2\"\n", "proc/self/cgroup", "0::/\n", "proc/self/mountinfo",
			"700 680 0:44 /containers/storage/overlay-containers/"+id2+"/userdata/hostname /etc/hostname rw - tmpfs tmpfs rw\n"), facts{true, id2, "podman"}},
		{"podman cgroup", files("run/.containerenv", "", "proc/self/cgroup", "0::/machine.slice/libpod-"+id2+".scope/container\n"), facts{true, id2, "podman"}},
		{"github actions", files(".dockerenv", "", "proc/self/cgroup", "12:cpuset:/actions_job/"+id+"\n"), facts{true, id, "github_actions"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := detectLinux(tc.fs); got != tc.want {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestDetectWindows(t *testing.T) {
	for user, in := range map[string]bool{"ContainerAdministrator": true, "containeruser": true, "Administrator": false, "": false, "ContainerAdministrator2": false} {
		if f := detectWindows(user); f.in != in || in && f.kind != "windows" || f.id != "" {
			t.Errorf("%q: %+v", user, f)
		}
	}
}

func TestOutputs(t *testing.T) {
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	facts{true, id, "docker"}.set()
	facts{}.set()
	for _, want := range []string{"variable=inContainer;isOutput=true]true", "variable=containerId;isOutput=true]" + id, "variable=containerType;isOutput=true]docker",
		"variable=inContainer;isOutput=true]false", "variable=containerType;isOutput=true]\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in\n%s", want, out.String())
		}
	}
}
