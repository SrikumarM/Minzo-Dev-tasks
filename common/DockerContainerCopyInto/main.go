// SPDX-License-Identifier: Apache-2.0

// DockerContainerCopyInto writes one file into a container through docker cp, with its mode and owner,
// only when the file there differs. It reads and writes tar streams, so it needs nothing in the container.
package main

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	osexec "os/exec"
	"path"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textdiff"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	containerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	octalMode     = regexp.MustCompile(`^0?[0-7]{3,4}$`)
	numericUser   = regexp.MustCompile(`^([0-9]{1,10})(?::([0-9]{1,10}))?$`)
)

// maxHops is how many symbolic links follow resolves before it gives up, as the kernel does.
const maxHops = 40

// entry is a file as a tar header describes it, with a SHA-256 of its content when it is a regular file.
type entry struct {
	typ      byte // tar.TypeReg, tar.TypeSymlink, tar.TypeDir, ...
	size     int64
	mode     int64
	uid, gid int
	link     string
	sum      string
}

// source is what the task writes.
type source struct {
	data []byte
	link string // set when a link is copied as a link (localFollow false)
	mode int64
}

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	container, err := task.Required("container")
	if err != nil {
		return err
	}
	if !containerName.MatchString(container) {
		return fmt.Errorf("the input container %q is not a container name or ID: use letters, digits and _ . -, starting with a letter or digit", container)
	}
	target, err := task.Required("containerPath")
	if err != nil {
		return err
	}
	if strings.ContainsFunc(target, func(r rune) bool { return r < ' ' || r == 0x7f }) || !strings.HasPrefix(target, "/") || path.Clean(target) == "/" {
		return fmt.Errorf("the input containerPath %q must be an absolute file path in the container, on one line, and not /", target)
	}
	target = path.Clean(target)
	force, err := task.Choice("force", "compare", "always", "whenMissing")
	if err != nil {
		return err
	}
	follow, _, err := task.Bool("follow")
	if err != nil {
		return err
	}
	showDiff, _, err := task.Bool("diff")
	if err != nil {
		return err
	}
	modeText := task.Input("mode")
	if modeText != "" && !octalMode.MatchString(modeText) {
		return fmt.Errorf("the input mode %q is not an octal mode such as 0644", modeText)
	}
	owner, err := id("ownerId")
	if err != nil {
		return err
	}
	group, err := id("groupId")
	if err != nil {
		return err
	}
	if (owner < 0) != (group < 0) {
		return errors.New("the inputs ownerId and groupId go together: give both or neither")
	}
	src, err := readSource()
	if err != nil {
		return err
	}
	if modeText != "" {
		m, _ := strconv.ParseInt(modeText, 8, 64)
		src.mode = m
	}

	x := &cpExec{base: exec, size: int64(len(src.data))}
	c, err := docker.Open(x.exec)
	if err != nil {
		return err
	}
	defer c.Close()
	ct, found, err := docker.Inspect[struct {
		Config struct{ User string }
		State  struct{ Running bool }
	}](c, "container", container)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the container %s does not exist", container)
	}

	// Find the file to write: containerPath, or with follow the end of its chain of links.
	asked := target
	var cur *entry
	for hop := 0; ; hop++ {
		if cur, err = stat(c, x, container, target); err != nil {
			return err
		}
		if cur == nil || cur.typ != tar.TypeSymlink || !follow {
			break
		}
		if hop == maxHops {
			return fmt.Errorf("the path %s in the container: more than %d symbolic links", target, maxHops)
		}
		next := cur.link
		if !strings.HasPrefix(next, "/") {
			next = path.Join(path.Dir(target), next)
		}
		target = path.Clean(next)
		if target == "/" {
			return fmt.Errorf("the input containerPath leads to / in the container")
		}
	}
	task.SetOutput("containerPath", target)
	if cur != nil && force == "whenMissing" {
		return nil // something is there, whatever it is
	}
	if cur != nil && cur.typ == tar.TypeDir {
		return fmt.Errorf("the path %s in the container is a folder, not a file", target)
	}
	switch {
	case owner >= 0:
	case target != asked && cur != nil:
		// A link the container's user may have made points elsewhere: giving that user the file there would
		// hand it a file it may not own (an entrypoint run as root). Keep the target's owner.
		owner, group = cur.uid, cur.gid
	case target != asked:
		owner, group = 0, 0
	default:
		if owner, group, err = containerUser(c, container, ct.Config.User, ct.State.Running); err != nil {
			return err
		}
	}

	if target != asked && cur != nil && modeText == "" {
		src.mode = cur.mode // as with the owner: the file a followed link leads to keeps its own mode
	}
	want := entry{typ: tar.TypeReg, size: int64(len(src.data)), mode: src.mode, uid: owner, gid: group, link: src.link}
	if src.link != "" {
		want = entry{typ: tar.TypeSymlink, uid: owner, gid: group, link: src.link}
	} else {
		s := sha256.Sum256(src.data)
		want.sum = hex.EncodeToString(s[:])
	}
	why := ""
	switch {
	case cur == nil:
		why = "it is missing"
	case force == "always":
		why = "force is always"
	default:
		why = differs(cur, want)
	}
	if why == "" {
		return nil
	}
	if showDiff {
		textdiff.Log(container+":"+target, []byte(describe(cur, want.sum)), []byte(describe(&want, want.sum)))
	}
	archive, err := tarOf(path.Base(target), want, src.data)
	if err != nil {
		return err
	}
	what := fmt.Sprintf("write %s:%s (%s)", container, target, why)
	_, err = c.RunQuiet(r, what, cmdrun.Cmd{Argv: []string{"cp", "--", "-", container + ":" + path.Dir(target)}, Stdin: archive})
	return err
}

// id reads ownerId or groupId: -1 when empty.
func id(name string) (int, error) {
	v := task.Input(name)
	if v == "" {
		return -1, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 1<<31-2 {
		return 0, fmt.Errorf("the input %s is %q, not an ID from 0 to %d", name, v, 1<<31-2)
	}
	return n, nil
}

// readSource reads path or content, with the default mode. Content is masked before anything else.
func readSource() (source, error) {
	p := task.Input("path")
	raw := os.Getenv("INPUT_CONTENT") // as it is: task.Input would trim it
	b64, _, err := task.Bool("contentIsB64")
	if err != nil {
		return source{}, err
	}
	localFollow, set, err := task.Bool("localFollow")
	if err != nil {
		return source{}, err
	}
	localFollow = localFollow || !set
	switch {
	case p != "" && raw != "":
		return source{}, errors.New("give the input path or the input content, not both")
	case raw != "":
		docker.Secret(raw)
		data := []byte(raw)
		if b64 {
			if data, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(raw), "")); err != nil {
				return source{}, errors.New("the input content is not valid base64 (contentIsB64 is true)")
			}
		}
		return source{data: data, mode: 0o644}, nil
	case p == "":
		return source{}, errors.New("the input path or the input content is required")
	}
	if strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return source{}, errors.New("the input path must be one line")
	}
	stat := os.Stat
	if !localFollow {
		stat = os.Lstat
	}
	fi, err := stat(p)
	if err != nil {
		return source{}, fmt.Errorf("the input path: cannot read %s: %v", p, errors.Unwrap(err))
	}
	src := source{mode: int64(fi.Mode().Perm())}
	if runtime.GOOS == "windows" {
		src.mode = 0o644 // a Windows file's mode says nothing a Linux container could use
	}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		if src.link, err = os.Readlink(p); err != nil {
			return source{}, fmt.Errorf("the input path: cannot read the link %s: %v", p, errors.Unwrap(err))
		}
		return src, nil
	case !fi.Mode().IsRegular():
		return source{}, fmt.Errorf("the input path %s is not a regular file", p)
	}
	// shortcut: the whole file is held in memory for the tar stream; stream it if files of many GiB are copied.
	if src.data, err = os.ReadFile(p); err != nil {
		return source{}, fmt.Errorf("the input path: cannot read %s: %v", p, errors.Unwrap(err))
	}
	return src, nil
}

// containerUser is the uid and gid of the container's own user: root when it sets none, the numbers it
// names, else what id says inside the running container.
func containerUser(c *docker.Client, container, user string, running bool) (int, int, error) {
	switch user {
	case "", "root", "0", "0:0", "root:root":
		return 0, 0, nil
	}
	if m := numericUser.FindStringSubmatch(user); m != nil && m[2] != "" {
		u, err1 := strconv.Atoi(m[1])
		g, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil {
			return u, g, nil
		}
	}
	if !running {
		return 0, 0, fmt.Errorf("the container %s runs as %q and is stopped, so its user's IDs cannot be read: give ownerId and groupId", container, user)
	}
	var ids [2]int
	for i, flag := range []string{"-u", "-g"} {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{"exec", "--", container, "id", flag}})
		if err != nil {
			return 0, 0, fmt.Errorf("read the container user's IDs (give ownerId and groupId if it has no id program): %w", err)
		}
		if ids[i], err = strconv.Atoi(strings.TrimSpace(res.Stdout)); err != nil {
			return 0, 0, fmt.Errorf("id %s in the container gave %q, not a number", flag, res.Stdout)
		}
	}
	return ids[0], ids[1], nil
}

// stat reads the file at p in the container from the one tar stream docker cp gives (see cpExec); nil when
// nothing is there.
func stat(c *docker.Client, x *cpExec, container, p string) (*entry, error) {
	x.got, x.gotErr = nil, nil
	res, err := c.Read(cmdrun.Cmd{Argv: []string{"cp", "--", container + ":" + p, "-"}, KeepEnds: true})
	if err != nil {
		s := strings.ToLower(res.Stderr)
		if strings.Contains(s, "could not find the file") || strings.Contains(s, "no such container:path") {
			return nil, nil
		}
		return nil, err
	}
	if x.got == nil {
		return nil, fmt.Errorf("read %s:%s: docker cp gave no tar stream (%v)", container, p, x.gotErr)
	}
	return x.got, nil
}

// readEntry reads the first tar header of r, and the SHA-256 of its content when it is a regular file of
// size bytes: a file of another size differs anyway, so no more of it is read.
func readEntry(r io.Reader, size int64) (*entry, error) {
	tr := tar.NewReader(r)
	h, err := tr.Next()
	if err != nil {
		return nil, err
	}
	e := &entry{typ: h.Typeflag, size: h.Size, mode: h.Mode & 0o7777, uid: h.Uid, gid: h.Gid, link: h.Linkname}
	if e.typ == tar.TypeRegA {
		e.typ = tar.TypeReg
	}
	if e.typ == tar.TypeReg && e.size == size {
		s := sha256.New()
		if n, err := io.Copy(s, io.LimitReader(tr, size+1)); err == nil && n == size {
			e.sum = hex.EncodeToString(s.Sum(nil))
		}
	}
	return e, nil
}

// cpExec runs the docker commands. A read of a file to stdout (docker cp -- c:p -) goes through readEntry
// as it comes, and the real CLI is stopped once the header and the content worth comparing are read: the
// container decides what that stream holds, so the agent neither keeps nor stores more of it.
type cpExec struct {
	base   docker.ExecFunc // nil: the real docker CLI
	size   int64           // the size of the content to write
	got    *entry          // what the last read to stdout gave
	gotErr error
}

func (x *cpExec) exec(c cmdrun.Cmd, change bool) (cmdrun.Result, error) {
	n := len(c.Argv)
	read := !change && n >= 4 && c.Argv[n-4] == "cp" && c.Argv[n-1] == "-"
	switch {
	case read && x.base == nil:
		return x.stream(c)
	case x.base != nil:
		res, err := x.base(c, change)
		if read && err == nil {
			x.got, x.gotErr = readEntry(strings.NewReader(res.Stdout), x.size)
		}
		return res, err
	case !change: // as internal/docker's own: a read logs nothing, as inspect output can hold secrets
		out := task.Out
		task.Out = io.Discard
		defer func() { task.Out = out }()
	}
	return cmdrun.Read(c)
}

// stream runs a docker cp read with its output read by readEntry.
func (x *cpExec) stream(c cmdrun.Cmd) (cmdrun.Result, error) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if c.Timeout > 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, c.Timeout)
		defer stop()
	}
	cmd := osexec.CommandContext(ctx, c.Argv[0], c.Argv[1:]...)
	if len(c.Env) > 0 {
		cmd.Env = append(cmd.Environ(), c.Env...)
	}
	cmd.WaitDelay = 5 * time.Second
	var stderr bytes.Buffer
	cmd.Stderr = &stderr // the CLI's own messages, short
	out, err := cmd.StdoutPipe()
	if err != nil {
		return cmdrun.Result{RC: -1}, err
	}
	if err := cmd.Start(); err != nil {
		return cmdrun.Result{RC: -1}, err // exec.ErrNotFound stays in it
	}
	x.got, x.gotErr = readEntry(out, x.size)
	if x.gotErr == nil {
		cancel() // enough is read: stop the copy
	} else {
		_, _ = io.Copy(io.Discard, out) // a failed copy: let it end and say why
	}
	err = cmd.Wait()
	if x.gotErr == nil {
		return cmdrun.Result{}, nil
	}
	res := cmdrun.Result{RC: cmd.ProcessState.ExitCode(), Stderr: strings.TrimSpace(stderr.String())}
	if ctx.Err() == context.DeadlineExceeded {
		return cmdrun.Result{RC: -1, Stderr: res.Stderr}, fmt.Errorf("the command did not end within %s and was stopped", c.Timeout)
	}
	if err != nil {
		return res, fmt.Errorf("the command exited with code %d", res.RC)
	}
	return res, nil
}

// differs says why the file in the container is not the one wanted, or "" when it is.
func differs(cur *entry, want entry) string {
	switch {
	case cur.typ != want.typ && want.typ == tar.TypeSymlink:
		return "it is not a symbolic link"
	case cur.typ != want.typ:
		return "it is not a regular file"
	case want.typ == tar.TypeSymlink:
		if cur.link != want.link {
			return "the link points elsewhere"
		}
		return ""
	case cur.size != want.size:
		return fmt.Sprintf("size %d, not %d", cur.size, want.size)
	case cur.mode != want.mode:
		return fmt.Sprintf("mode %04o, not %04o", cur.mode, want.mode)
	case cur.uid != want.uid || cur.gid != want.gid:
		return fmt.Sprintf("owner %d:%d, not %d:%d", cur.uid, cur.gid, want.uid, want.gid)
	case cur.sum != want.sum: // also a content that did not come through in full
		return "the content differs"
	}
	return ""
}

// tarOf is a tar stream holding the one file (or link) to write.
func tarOf(name string, e entry, data []byte) (string, error) {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	h := &tar.Header{Name: name, Typeflag: e.typ, Mode: e.mode, Uid: e.uid, Gid: e.gid, Linkname: e.link, ModTime: time.Now()}
	if e.typ == tar.TypeReg {
		h.Size = int64(len(data))
	} else {
		h.Mode, data = 0o777, nil
	}
	if err := tw.WriteHeader(h); err != nil {
		return "", fmt.Errorf("make the tar stream: %w", err)
	}
	if _, err := tw.Write(data); err != nil {
		return "", fmt.Errorf("make the tar stream: %w", err)
	}
	if err := tw.Close(); err != nil {
		return "", fmt.Errorf("make the tar stream: %w", err)
	}
	return b.String(), nil
}

// describe is a file's state as text lines for the diff. Neither the content nor its hash is shown (a
// hash of a short secret can be guessed): only whether it is the content wanted.
func describe(e *entry, wantSum string) string {
	if e == nil {
		return ""
	}
	switch e.typ {
	case tar.TypeSymlink:
		return fmt.Sprintf("symbolic link to %s\n", e.link)
	case tar.TypeReg:
		content := "the content wanted"
		if e.sum != wantSum { // no sum: another size, so not read
			content = "other content"
		}
		return fmt.Sprintf("size %d\n%s\nmode %04o\nowner %d:%d\n", e.size, content, e.mode, e.uid, e.gid)
	}
	return fmt.Sprintf("type %c\n", e.typ)
}
