// SPDX-License-Identifier: Apache-2.0

package main

import (
	"regexp"
	"strings"
	"testing"
)

// The task has no inputs to check, so its untrusted input is the files it reads: odd or hostile
// contents give no container, or only a well-formed 64-hex-digit id, never a crash.
func TestOddFiles(t *testing.T) {
	cases := map[string]string{
		"short id":         "12:cpuset:/docker/3f2a3f2a\n",
		"upper-case id":    "12:cpuset:/docker/" + strings.ToUpper(id) + "\n",
		"id too long":      "12:cpuset:/docker/" + id + "ab\n",
		"injection marker": "12:cpuset:/docker/$(echo INJECTED);x|y`z`\n",
		"path dots":        "0::/../../docker/../" + id + "x\n",
		"binary junk":      "\x00\xff\xfe\n\n\r\n",
		"huge line":        strings.Repeat("/docker/", 100000),
	}
	for name, cg := range cases {
		t.Run(name, func(t *testing.T) {
			if f := detectLinux(files("proc/self/cgroup", cg, "proc/self/mountinfo", cg)); f != (facts{}) {
				t.Errorf("got %+v", f)
			}
		})
	}
	// A mountinfo line with too few fields, or a container path on a mount that is not a container file.
	for _, mi := range []string{"1 2 3", "612 590 254:1 /docker/containers/" + id + "/hostname /mnt/hostname rw - ext4 /dev/vda1 rw"} {
		if f := detectLinux(files("proc/self/mountinfo", mi)); f != (facts{}) {
			t.Errorf("%q: %+v", mi, f)
		}
	}
}

var hexID = regexp.MustCompile(`^(|[0-9a-f]{64})$`)

// FuzzInputs: any file contents give no panic, an id only of 64 hex digits, and a type only with inContainer.
func FuzzInputs(f *testing.F) {
	f.Add("12:cpuset:/docker/"+id+"\n", "", true, false)
	f.Add("0::/\n", "613 590 254:1 /docker/containers/"+id+"/hostname /etc/hostname rw - ext4 /dev/vda1 rw\n", false, false)
	f.Add("0::/machine.slice/libpod-"+id2+".scope\n", "", false, true)
	f.Add("x;echo INJECTED", "$(echo INJECTED)", false, false)
	f.Fuzz(func(t *testing.T, cgroup, mountinfo string, dockerenv, containerenv bool) {
		fs := files("proc/self/cgroup", cgroup, "proc/self/mountinfo", mountinfo)
		if dockerenv {
			fs[".dockerenv"] = files("x", "")["x"]
		}
		if containerenv {
			fs["run/.containerenv"] = files("x", "")["x"]
		}
		got := detectLinux(fs)
		if !hexID.MatchString(got.id) || got.in != (got.kind != "") || got.id != "" && !got.in {
			t.Fatalf("got %+v", got)
		}
	})
}
