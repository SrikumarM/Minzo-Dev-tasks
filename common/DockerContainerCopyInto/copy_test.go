// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

var allInputs = []string{"CONTAINER", "PATH", "CONTENT", "CONTENTISB64", "CONTAINERPATH", "MODE", "OWNERID", "GROUPID", "FORCE", "FOLLOW", "LOCALFOLLOW", "DIFF",
	"DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// file is one path in the fake container.
type file struct {
	typ      byte
	data     string
	mode     int64
	uid, gid int
	link     string
}

// box fakes a container (web) with its files; folders are files of type TypeDir.
type box struct {
	files   map[string]file
	user    string
	running bool
	limit   int // bytes of docker cp output kept, as cmdrun keeps 1 MiB
	f       docker.Fake
}

func newBox() *box {
	b := &box{files: map[string]file{"/etc": {typ: tar.TypeDir, mode: 0o755}, "/data": {typ: tar.TypeDir, mode: 0o755}}, running: true, limit: 1 << 20}
	b.f.Reply = b.reply
	return b
}

func fail(msg string) (cmdrun.Result, error) {
	return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
}

func (b *box) reply(args []string) (cmdrun.Result, error) {
	for len(args) > 0 && strings.HasPrefix(args[0], "--") && args[0] != "--" {
		args = args[1:]
	}
	j := strings.Join(args, " ")
	switch {
	case j == "container inspect -- web":
		run := "false"
		if b.running {
			run = "true"
		}
		return cmdrun.Result{Stdout: `[{"Config":{"User":"` + b.user + `"},"State":{"Running":` + run + `}}]`}, nil
	case strings.HasPrefix(j, "container inspect -- "):
		return fail("Error: No such container: " + args[len(args)-1])
	case j == "exec -- web id -u":
		return cmdrun.Result{Stdout: "1000"}, nil
	case j == "exec -- web id -g":
		return cmdrun.Result{Stdout: "1001"}, nil
	case len(args) == 4 && args[0] == "cp" && args[2] == "-": // write: a tar on stdin
		dir := strings.TrimPrefix(args[3], "web:")
		if d, ok := b.files[dir]; !ok || d.typ != tar.TypeDir {
			return fail("Error response from daemon: Could not find the file " + dir + " in container web")
		}
		tr := tar.NewReader(strings.NewReader(b.f.Last.Stdin))
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return cmdrun.Result{}, nil
			}
			if err != nil {
				return fail("bad tar: " + err.Error())
			}
			data, _ := io.ReadAll(tr)
			b.files[path.Join(dir, h.Name)] = file{typ: h.Typeflag, data: string(data), mode: h.Mode, uid: h.Uid, gid: h.Gid, link: h.Linkname}
		}
	case len(args) == 4 && args[0] == "cp": // read: to stdout as tar, or to a local file
		p := strings.TrimPrefix(args[2], "web:")
		f, ok := b.files[p]
		if !ok {
			return fail("Error response from daemon: Could not find the file " + p + " in container web")
		}
		if args[3] != "-" {
			return cmdrun.Result{}, os.WriteFile(args[3], []byte(f.data), 0o644)
		}
		var out bytes.Buffer
		tw := tar.NewWriter(&out)
		tw.WriteHeader(&tar.Header{Name: path.Base(p), Typeflag: f.typ, Size: int64(len(f.data)), Mode: f.mode, Uid: f.uid, Gid: f.gid, Linkname: f.link})
		tw.Write([]byte(f.data))
		tw.Close()
		s := out.String()
		if len(s) > b.limit {
			s = s[:b.limit]
		}
		return cmdrun.Result{Stdout: s}, nil
	}
	return fail("unknown command " + j)
}

func try(t *testing.T, b *box, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range allInputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, b.f.Exec)
	return r, out.String(), err
}

// twice runs the inputs once, expecting a change, and again, expecting none.
func twice(t *testing.T, b *box, in map[string]string) string {
	t.Helper()
	r, log, err := try(t, b, in, false)
	if err != nil || !r.Changed || len(b.f.Changes) != 1 {
		t.Fatalf("first run: %v changed %v changes %q\n%s", err, r.Changed, b.f.Changes, log)
	}
	b.f.Changes = nil
	r, log2, err := try(t, b, in, false)
	if err != nil || r.Changed || len(b.f.Changes) != 0 {
		t.Fatalf("second run: %v changed %v changes %q\n%s", err, r.Changed, b.f.Changes, log2)
	}
	return log
}

func TestContent(t *testing.T) {
	b := newBox()
	log := twice(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "  key=s3cr3t\n\n", "CONTAINERPATH": "/etc/app.conf"})
	if f := b.files["/etc/app.conf"]; f.data != "  key=s3cr3t\n\n" || f.mode != 0o644 || f.uid != 0 || f.gid != 0 || f.typ != tar.TypeReg {
		t.Errorf("file %+v", f)
	}
	if strings.Contains(strings.Join(b.f.Calls, " "), "s3cr3t") {
		t.Errorf("calls %q", b.f.Calls)
	}
	if !strings.Contains(log, "##mz[task.setsecret]  key=s3cr3t") || strings.Count(log, "s3cr3t") != 1 {
		t.Errorf("content not masked or logged:\n%s", log)
	}
	if !strings.Contains(log, "variable=containerPath;isOutput=true]/etc/app.conf") {
		t.Errorf("no containerPath output:\n%s", log)
	}
	// Each attribute that differs makes a write.
	for _, in := range []map[string]string{
		{"CONTENT": "  key=s3cr3T\n\n"},
		{"CONTENT": "  key=s3cr3t\n\n", "MODE": "0600"},
		{"CONTENT": "  key=s3cr3t\n\n", "OWNERID": "1000", "GROUPID": "1000"},
		{"CONTENT": "short"},
	} {
		in["CONTAINER"], in["CONTAINERPATH"] = "web", "/etc/app.conf"
		b.f.Changes = nil
		twice(t, b, in)
	}
	if f := b.files["/etc/app.conf"]; f.data != "short" || f.mode != 0o644 || f.uid != 0 {
		t.Errorf("file %+v", f)
	}
}

func TestBase64AndOwner(t *testing.T) {
	b := newBox()
	twice(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "AAEC\n/w==", "CONTENTISB64": "true", "CONTAINERPATH": "/data/bin", "MODE": "755", "OWNERID": "33", "GROUPID": "34"})
	if f := b.files["/data/bin"]; f.data != "\x00\x01\x02\xff" || f.mode != 0o755 || f.uid != 33 || f.gid != 34 {
		t.Errorf("file %+v", f)
	}
}

func TestContainerUser(t *testing.T) {
	for user, want := range map[string][2]int{"": {0, 0}, "root": {0, 0}, "70:71": {70, 71}, "app": {1000, 1001}, "1000": {1000, 1001}} {
		b := newBox()
		b.user = user
		twice(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc/x"})
		if f := b.files["/etc/x"]; f.uid != want[0] || f.gid != want[1] {
			t.Errorf("user %q: owner %d:%d, want %v", user, f.uid, f.gid, want)
		}
	}
	b := newBox()
	b.user, b.running = "app", false
	if _, _, err := try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc/x"}, false); err == nil || !strings.Contains(err.Error(), "give ownerId and groupId") {
		t.Errorf("stopped, named user: %v", err)
	}
	// A stopped container with no user, or with IDs given, is fine.
	b.user = ""
	twice(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc/x"})
}

func TestLocalFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "app.conf")
	os.WriteFile(p, []byte("from disk\n"), 0o640)
	b := newBox()
	twice(t, b, map[string]string{"CONTAINER": "web", "PATH": p, "CONTAINERPATH": "/etc/app.conf"})
	want := int64(0o640)
	if runtime.GOOS == "windows" {
		want = 0o644
	}
	if f := b.files["/etc/app.conf"]; f.data != "from disk\n" || f.mode != want {
		t.Errorf("file %+v", f)
	}
	if runtime.GOOS == "windows" {
		return
	}
	link := filepath.Join(dir, "link")
	os.Symlink("app.conf", link)
	b.f.Changes = nil
	twice(t, b, map[string]string{"CONTAINER": "web", "PATH": link, "CONTAINERPATH": "/etc/viafollow"})
	if f := b.files["/etc/viafollow"]; f.typ != tar.TypeReg || f.data != "from disk\n" {
		t.Errorf("localFollow true: %+v", f)
	}
	b.f.Changes = nil
	twice(t, b, map[string]string{"CONTAINER": "web", "PATH": link, "CONTAINERPATH": "/etc/aslink", "LOCALFOLLOW": "false"})
	if f := b.files["/etc/aslink"]; f.typ != tar.TypeSymlink || f.link != "app.conf" {
		t.Errorf("localFollow false: %+v", f)
	}
}

func TestFollow(t *testing.T) {
	b := newBox()
	b.files["/etc/link"] = file{typ: tar.TypeSymlink, link: "../data/real", mode: 0o777}
	in := map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc/link", "FOLLOW": "true"}
	log := twice(t, b, in)
	if b.files["/data/real"].data != "x" || b.files["/etc/link"].typ != tar.TypeSymlink || !strings.Contains(log, "containerPath;isOutput=true]/data/real") {
		t.Errorf("follow: %+v %+v\n%s", b.files["/data/real"], b.files["/etc/link"], log)
	}
	// Without follow the link itself is replaced by the file.
	delete(in, "FOLLOW")
	b.f.Changes = nil
	twice(t, b, in)
	if f := b.files["/etc/link"]; f.typ != tar.TypeReg || f.data != "x" {
		t.Errorf("no follow: %+v", f)
	}
	// The container's user (app, 1000:1001) may have made the link: the file it points to keeps its owner,
	// a new one is root's, and only ownerId and groupId give it to someone else.
	b.user = "app"
	b.files["/usr/bin/entry.sh"] = file{typ: tar.TypeReg, data: "#!/bin/sh", mode: 0o755}
	b.files["/usr/bin"] = file{typ: tar.TypeDir, mode: 0o755}
	b.files["/etc/app.conf"] = file{typ: tar.TypeSymlink, link: "/usr/bin/entry.sh"}
	b.files["/etc/new.conf"] = file{typ: tar.TypeSymlink, link: "/usr/bin/new.sh"}
	for _, tc := range []struct {
		in       map[string]string
		path     string
		uid, gid int
	}{
		{map[string]string{"CONTAINERPATH": "/etc/app.conf", "MODE": "0755"}, "/usr/bin/entry.sh", 0, 0},
		{map[string]string{"CONTAINERPATH": "/etc/new.conf"}, "/usr/bin/new.sh", 0, 0},
		{map[string]string{"CONTAINERPATH": "/etc/app.conf", "MODE": "0755", "OWNERID": "7", "GROUPID": "8"}, "/usr/bin/entry.sh", 7, 8},
		{map[string]string{"CONTAINERPATH": "/data/plain"}, "/data/plain", 1000, 1001},
	} {
		tc.in["CONTAINER"], tc.in["CONTENT"], tc.in["FOLLOW"] = "web", "pwned", "true"
		b.f.Changes = nil
		twice(t, b, tc.in)
		if f := b.files[tc.path]; f.data != "pwned" || f.uid != tc.uid || f.gid != tc.gid {
			t.Errorf("%v: %s is %+v, want owner %d:%d", tc.in, tc.path, f, tc.uid, tc.gid)
		}
	}
	// Without mode the file a followed link leads to keeps its own mode too.
	b.files["/usr/bin/entry.sh"] = file{typ: tar.TypeReg, data: "#!/bin/sh", mode: 0o750}
	b.f.Changes = nil
	twice(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "new", "CONTAINERPATH": "/etc/app.conf", "FOLLOW": "true"})
	if f := b.files["/usr/bin/entry.sh"]; f.data != "new" || f.mode != 0o750 {
		t.Errorf("followed without mode: %+v, want mode 0750", f)
	}
	b.files["/etc/loop"] = file{typ: tar.TypeSymlink, link: "/etc/loop"}
	if _, _, err := try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc/loop", "FOLLOW": "true"}, false); err == nil || !strings.Contains(err.Error(), "symbolic links") {
		t.Errorf("loop: %v", err)
	}
}

func TestForce(t *testing.T) {
	b := newBox()
	b.files["/etc/x"] = file{typ: tar.TypeReg, data: "old", mode: 0o644}
	r, _, err := try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "new", "CONTAINERPATH": "/etc/x", "FORCE": "whenMissing"}, false)
	if err != nil || r.Changed || b.files["/etc/x"].data != "old" {
		t.Errorf("whenMissing over a file: %v %v", err, r.Changed)
	}
	twice(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "new", "CONTAINERPATH": "/etc/y", "FORCE": "whenMissing"})
	for i := 0; i < 2; i++ {
		b.f.Changes = nil
		r, _, err := try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "old", "CONTAINERPATH": "/etc/x", "FORCE": "always"}, false)
		if err != nil || !r.Changed || len(b.f.Changes) != 1 {
			t.Errorf("always run %d: %v %v", i, err, r.Changed)
		}
	}
}

// The content is compared from the one docker cp stream: no second copy, no local file.
func TestBigFile(t *testing.T) {
	b := newBox()
	big := strings.Repeat("0123456789", 1000)
	twice(t, b, map[string]string{"CONTAINER": "web", "CONTENT": big, "CONTAINERPATH": "/data/big"})
	for _, c := range b.f.Calls {
		if strings.HasPrefix(c, "cp -- web:") && !strings.HasSuffix(c, " -") {
			t.Errorf("a copy out to a file: %q", c)
		}
	}
	b.files["/data/big"] = file{typ: tar.TypeReg, data: big[:9999] + "X", mode: 0o644}
	b.f.Changes = nil
	twice(t, b, map[string]string{"CONTAINER": "web", "CONTENT": big, "CONTAINERPATH": "/data/big"})
	// A stream cut short (the content cannot be compared) writes the file.
	b.limit = 4096
	if r, _, err := try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": big, "CONTAINERPATH": "/data/big"}, false); err != nil || !r.Changed {
		t.Errorf("cut stream: %v %v", err, r.Changed)
	}
}

// With the real CLI the stream is read only as far as it is worth: a container that makes its file endless
// (here a fake docker that sends zeros for ever) cannot keep the step reading or fill the agent's disk.
func TestStreamStopsEarly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake docker is a shell script")
	}
	dir := t.TempDir()
	stream := func(size int64, data string) string {
		var b bytes.Buffer
		tw := tar.NewWriter(&b)
		tw.WriteHeader(&tar.Header{Name: "f", Typeflag: tar.TypeReg, Size: size, Mode: 0o644})
		tw.Write([]byte(data))
		tw.Flush()
		p := filepath.Join(dir, "stream")
		if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	script := "#!/bin/sh\ncase \"$*\" in\n*'cp -- - web:'*) cat >/dev/null ;;\n*'cp -- web:'*) cat \"$MZ_STREAM\"; exec cat /dev/zero ;;\n" +
		"*'container inspect'*) echo '[{\"Config\":{\"User\":\"\"},\"State\":{\"Running\":true}}]' ;;\n*) echo \"unknown $*\" >&2; exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	in := map[string]string{"CONTAINER": "web", "CONTENT": "abc", "CONTAINERPATH": "/data/f"}
	for _, tc := range []struct {
		size    int64
		data    string
		changed bool
	}{{1 << 40, "", true}, {3, "abc", false}, {3, "abd", true}} {
		t.Setenv("MZ_STREAM", stream(tc.size, tc.data))
		for _, k := range allInputs {
			t.Setenv("INPUT_"+k, in[k])
		}
		t.Setenv("MZ_TEMP", t.TempDir())
		t.Setenv("DOCKER_HOST", "")
		task.Out = io.Discard
		done := make(chan error, 1)
		r := &task.Run{}
		go func() { done <- run(r, nil) }()
		select {
		case err := <-done:
			if err != nil || r.Changed != tc.changed {
				t.Errorf("size %d %q: %v changed %v", tc.size, tc.data, err, r.Changed)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("size %d: the stream was read to its end", tc.size)
		}
	}
}

func TestCheckOnlyAndDiff(t *testing.T) {
	b := newBox()
	b.files["/etc/x"] = file{typ: tar.TypeReg, data: "old", mode: 0o644}
	r, log, err := try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "new", "CONTAINERPATH": "/etc/x", "DIFF": "true"}, true)
	if err != nil || !r.Changed || len(b.f.Changes) != 0 || b.files["/etc/x"].data != "old" || !strings.Contains(log, "Would write web:/etc/x (the content differs)") {
		t.Errorf("checkOnly: %v %v %q\n%s", err, r.Changed, b.f.Changes, log)
	}
	if !strings.Contains(log, "-other content") || !strings.Contains(log, "+the content wanted") || strings.Contains(log, "+new") || strings.Contains(log, "sha") {
		t.Errorf("diff:\n%s", log)
	}
	r, _, err = try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "old", "CONTAINERPATH": "/etc/x"}, true)
	if err != nil || r.Changed {
		t.Errorf("checkOnly same: %v %v", err, r.Changed)
	}
}

func TestErrors(t *testing.T) {
	cases := []struct {
		in   map[string]string
		want string
	}{
		{map[string]string{"CONTAINER": "db", "CONTENT": "x", "CONTAINERPATH": "/etc/x"}, "container db does not exist"},
		{map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc"}, "is a folder"},
		{map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/nodir/x"}, "Could not find the file /nodir"},
	}
	for _, c := range cases {
		b := newBox()
		if _, _, err := try(t, b, c.in, false); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.in, err, c.want)
		}
	}
	b := newBox()
	b.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc/x"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	b = newBox()
	b.f.Reply = func([]string) (cmdrun.Result, error) { return fail("Cannot connect to the Docker daemon") }
	if _, _, err := try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc/x"}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
}

func TestWhenMissingOverAFolder(t *testing.T) {
	b := newBox()
	r, _, err := try(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc", "FORCE": "whenMissing"}, false)
	if err != nil || r.Changed || len(b.f.Changes) != 0 {
		t.Errorf("whenMissing over a folder: %v %v %q", err, r.Changed, b.f.Changes)
	}
}
