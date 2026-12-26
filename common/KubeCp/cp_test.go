// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

// cluster is a fake API server with one pod p1 in ns1; paths are the container's paths: dir, file or link.
type cluster struct {
	containers []string
	paths      map[string]string
	copied     string // the content file as kubectl found it
	copiedMode os.FileMode
	copiedDir  string // the folder kubectl ran in for that copy
	f          kube.Fake
}

func newCluster(containers ...string) *cluster {
	c := &cluster{containers: containers, paths: map[string]string{"/tmp": "dir", "/etc/app.conf": "file", "/etc/config/app.conf": "link"}}
	c.f.Reply = c.reply
	return c
}

func (c *cluster) reply(argv []string) (cmdrun.Result, error) {
	switch argv[1] {
	case "get":
		if argv[3] != "p1" || argv[4] != "--namespace=ns1" {
			return cmdrun.Result{}, nil
		}
		var ks []map[string]string
		for _, n := range c.containers {
			ks = append(ks, map[string]string{"name": n})
		}
		b, _ := json.Marshal(map[string]any{"kind": "Pod", "spec": map[string]any{"containers": ks}})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "exec": // kubectl exec --namespace=ns1 p1 --container=x -- test -e|-d|-L path, or -- chmod 600 path
		if argv[6] == "chmod" {
			return cmdrun.Result{}, nil
		}
		kind, ok := c.paths[argv[8]]
		if ok && (argv[7] == "-e" || argv[7] == "-d" && kind == "dir" || argv[7] == "-L" && kind == "link") {
			return cmdrun.Result{}, nil
		}
		return cmdrun.Result{RC: 1, Stderr: "command terminated with exit code 1"}, errors.New("exit 1")
	case "cp":
		if strings.Contains(strings.Join(argv, " "), "./content") || strings.Contains(strings.Join(argv, " "), `.\content`) {
			c.copiedDir = c.f.Last.Dir
			p := filepath.Join(c.f.Last.Dir, "content")
			b, _ := os.ReadFile(p)
			fi, _ := os.Stat(p)
			c.copied, c.copiedMode = string(b), fi.Mode().Perm()
		}
		if n := len(argv); strings.HasPrefix(argv[n-2], "p1:") { // from_pod: kubectl writes the local side
			os.WriteFile(filepath.Join(c.f.Last.Dir, argv[n-1]), []byte("from pod"), 0o644)
		}
		return cmdrun.Result{}, nil
	}
	return cmdrun.Result{RC: 1, Stderr: "unknown"}, errors.New("exit 1")
}

var inputs = []string{"NAMESPACE", "POD", "CONTAINER", "REMOTEPATH", "LOCALPATH", "CONTENT", "STATE", "NOPRESERVE", "COPYTIMEOUT",
	"CONNECTION", "KUBECONFIG", "CONTEXT", "HOST", "APIKEY", "CACERT", "CLIENTCERT", "CLIENTKEY", "VALIDATECERTS", "PROXY", "NOPROXY",
	"IMPERSONATEUSER", "IMPERSONATEGROUPS"}

func try(t *testing.T, c *cluster, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, c.f.Exec)
	return r, out.String(), err
}

// files makes a file and a folder in a temp folder.
func files(t *testing.T) (dir, file, folder string) {
	dir = t.TempDir()
	file, folder = filepath.Join(dir, "f.txt"), filepath.Join(dir, "site")
	os.WriteFile(file, []byte("hi\n"), 0o644)
	os.Mkdir(folder, 0o755)
	return
}

func TestRun(t *testing.T) {
	dir, file, folder := files(t)
	sep := string(filepath.Separator)
	tests := []struct {
		name    string
		in      map[string]string
		argv    string
		cmdDir  string
		timeout time.Duration
	}{
		{"file to pod", map[string]string{"LOCALPATH": file, "REMOTEPATH": "/tmp/f.txt"},
			"kubectl cp --namespace=ns1 --container=app ." + sep + "f.txt p1:/tmp/f.txt", dir, 300 * time.Second},
		{"folder to pod copies its contents", map[string]string{"LOCALPATH": folder, "REMOTEPATH": "/srv/site", "COPYTIMEOUT": "0"},
			"kubectl cp --namespace=ns1 --container=app . p1:/srv/site", folder, 0},
		{"no preserve", map[string]string{"LOCALPATH": file, "REMOTEPATH": "/tmp/", "NOPRESERVE": "true", "COPYTIMEOUT": "60"},
			"kubectl cp --namespace=ns1 --container=app --no-preserve=true ." + sep + "f.txt p1:/tmp/", dir, 60 * time.Second},
		{"from pod", map[string]string{"STATE": "from_pod", "LOCALPATH": filepath.Join(dir, "got.conf"), "REMOTEPATH": "/etc/app.conf", "NOPRESERVE": "true"},
			"kubectl cp --namespace=ns1 --container=app p1:/etc/app.conf ." + sep + "got.conf", dir, 300 * time.Second},
		{"from pod, no limit", map[string]string{"STATE": "from_pod", "LOCALPATH": filepath.Join(dir, "got.conf"), "REMOTEPATH": "/etc/app.conf", "COPYTIMEOUT": "0"},
			"kubectl cp --namespace=ns1 --container=app p1:/etc/app.conf ." + sep + "got.conf", dir, 0},
		{"from pod, 30 s", map[string]string{"STATE": "from_pod", "LOCALPATH": filepath.Join(dir, "got.conf"), "REMOTEPATH": "/etc/app.conf", "COPYTIMEOUT": "30"},
			"kubectl cp --namespace=ns1 --container=app p1:/etc/app.conf ." + sep + "got.conf", dir, 30 * time.Second},
		{"named container", map[string]string{"LOCALPATH": file, "REMOTEPATH": "/tmp/f.txt", "CONTAINER": "app"},
			"kubectl cp --namespace=ns1 --container=app ." + sep + "f.txt p1:/tmp/f.txt", dir, 300 * time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, checkOnly := range []bool{false, true} {
				c := newCluster("app")
				tc.in["NAMESPACE"], tc.in["POD"] = "ns1", "p1"
				r, log, err := try(t, c, tc.in, checkOnly)
				if err != nil {
					t.Fatal(err)
				}
				if !r.Changed {
					t.Error("changed is false")
				}
				if checkOnly {
					if len(c.f.Changes) != 0 || !strings.Contains(log, "Would copy") {
						t.Errorf("checkOnly: changes %q\n%s", c.f.Changes, log)
					}
					continue
				}
				ran := c.f.Last.Dir
				if tc.in["STATE"] == "from_pod" { // in a temp folder beside localPath
					ran = filepath.Dir(ran)
				}
				if len(c.f.Changes) != 1 || c.f.Changes[0] != tc.argv || ran != tc.cmdDir || c.f.Last.Timeout != tc.timeout {
					t.Errorf("changes %q dir %q timeout %v, want %q in %q, %v", c.f.Changes, c.f.Last.Dir, c.f.Last.Timeout, tc.argv, tc.cmdDir, tc.timeout)
				}
				if !strings.Contains(log, "variable=result;isOutput=true]copy ") {
					t.Errorf("no result output:\n%s", log)
				}
			}
		})
	}
}

func TestContent(t *testing.T) {
	c := newCluster("app")
	content := "  key: secret-value\n\nlast line\n"
	in := map[string]string{"NAMESPACE": "ns1", "POD": "p1", "REMOTEPATH": "/tmp/app.yaml", "CONTENT": content}
	_, log, err := try(t, c, in, false)
	if err != nil {
		t.Fatal(err)
	}
	if c.copied != content || c.copiedMode != 0o600 && filepath.Separator == '/' {
		t.Errorf("kubectl found %q mode %v", c.copied, c.copiedMode)
	}
	// The mode is set in the container too: from a Windows agent the tar header would say 0666.
	want := []string{"kubectl cp --namespace=ns1 --container=app --no-preserve=true ." + string(filepath.Separator) + "content p1:/tmp/app.yaml",
		"kubectl exec --namespace=ns1 p1 --container=app -- chmod 600 /tmp/app.yaml"}
	if strings.Join(c.f.Changes, "|") != strings.Join(want, "|") {
		t.Errorf("changes %q, want %q", c.f.Changes, want)
	}
	if c.f.Last.Timeout != 0 {
		t.Errorf("the chmod has the copy's timeout %v", c.f.Last.Timeout)
	}
	// checkOnly copies nothing and sets no mode.
	c = newCluster("app")
	if r, log, err := try(t, c, in, true); err != nil || !r.Changed || len(c.f.Changes) != 0 || !strings.Contains(log, "Would make ns1/p1:/tmp/app.yaml readable") {
		t.Errorf("checkOnly: %v %q\n%s", err, c.f.Changes, log)
	}
	// A failed chmod fails the step and says the content is there.
	c = newCluster("app")
	c.f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[1] == "exec" && argv[6] == "chmod" {
			return cmdrun.Result{RC: 1, Stderr: "chmod: Operation not permitted"}, errors.New("exit 1")
		}
		return c.reply(argv)
	}
	if _, _, err := try(t, c, in, false); err == nil || !strings.Contains(err.Error(), "content was written, but its mode") {
		t.Errorf("chmod fails: %v", err)
	}
	if strings.Contains(log, "secret-value") || strings.Contains(strings.Join(c.f.Calls, " "), "secret-value") {
		t.Errorf("the content reached the log or argv:\n%s", log)
	}
	if _, err := os.Stat(c.copiedDir); c.copiedDir == "" || !os.IsNotExist(err) {
		t.Errorf("the temp folder %q is still there: %v", c.copiedDir, err)
	}
	// A folder as remotePath would get the temp file's name: refused before any change.
	c = newCluster("app")
	in["REMOTEPATH"] = "/tmp"
	if _, _, err := try(t, c, in, false); err == nil || !strings.Contains(err.Error(), "is a folder") || len(c.f.Changes) != 0 {
		t.Errorf("content to a folder: %v %q", err, c.f.Changes)
	}
}

func TestErrors(t *testing.T) {
	dir, file, _ := files(t)
	base := map[string]string{"NAMESPACE": "ns1", "POD": "p1", "LOCALPATH": file, "REMOTEPATH": "/tmp/f.txt"}
	with := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	for _, tc := range []struct {
		name       string
		containers []string
		in         map[string]string
		want       string
	}{
		{"pod missing", []string{"app"}, with("POD", "p2"), "pod p2 was not found in the namespace ns1"},
		{"several containers", []string{"app", "side"}, base, "has the containers app, side"},
		{"unknown container", []string{"app", "side"}, with("CONTAINER", "web"), "has no container web"},
		{"from pod, remote missing", []string{"app"}, with("STATE", "from_pod", "REMOTEPATH", "/no/such", "LOCALPATH", filepath.Join(dir, "x")), "is not in the container"},
		{"from pod, remote a link", []string{"app"}, with("STATE", "from_pod", "REMOTEPATH", "/etc/config/app.conf", "LOCALPATH", filepath.Join(dir, "x")), "is a link in the container"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(tc.containers...)
			r, _, err := try(t, c, tc.in, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(c.f.Changes) != 0 || r.Changed {
				t.Errorf("error %v changes %q, want %q", err, c.f.Changes, tc.want)
			}
		})
	}
	// test fails for another reason than "no": that error, not a copy.
	c := newCluster("app")
	c.f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[1] == "exec" {
			return cmdrun.Result{RC: 1, Stderr: "error: unable to upgrade connection: Forbidden"}, errors.New("exit 1")
		}
		return c.reply(argv)
	}
	if _, _, err := try(t, c, with("STATE", "from_pod", "LOCALPATH", filepath.Join(dir, "x")), false); err == nil || !strings.Contains(err.Error(), "Forbidden") || len(c.f.Changes) != 0 {
		t.Errorf("exec forbidden: %v %q", err, c.f.Changes)
	}
	c.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "kubectl", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, c, base, false); err == nil || !strings.Contains(err.Error(), "kubectl is not on PATH") {
		t.Errorf("no kubectl: %v", err)
	}
	c = newCluster("app")
	c.f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[1] == "cp" {
			return cmdrun.Result{RC: 1, Stderr: "exec: \"tar\": executable file not found"}, errors.New("exit 1")
		}
		return c.reply(argv)
	}
	if _, _, err := try(t, c, base, false); err == nil || !strings.Contains(err.Error(), "kubectl cp --namespace=ns1: exec: \"tar\"") {
		t.Errorf("no tar in the pod: %v", err)
	}
}

// TestFromPodStaged: a failed or cut copy from the pod leaves localPath as it was; a good one replaces it,
// keeping its mode; an existing folder is copied into in place.
func TestFromPodStaged(t *testing.T) {
	dir := t.TempDir()
	local := filepath.Join(dir, "got.conf")
	in := map[string]string{"NAMESPACE": "ns1", "POD": "p1", "STATE": "from_pod", "REMOTEPATH": "/etc/app.conf", "LOCALPATH": local}
	cut := func(c *cluster) {
		c.f.Reply = func(argv []string) (cmdrun.Result, error) {
			if argv[1] == "cp" {
				os.WriteFile(filepath.Join(c.f.Last.Dir, argv[len(argv)-1]), []byte("par"), 0o644)
				return cmdrun.Result{RC: -1, Stderr: "timed out"}, errors.New("timed out")
			}
			return c.reply(argv)
		}
	}
	leftovers := func(what string) {
		if l, _ := filepath.Glob(filepath.Join(dir, ".mz-*")); len(l) != 0 {
			t.Errorf("%s: left %q", what, l)
		}
	}
	// No file yet: a cut copy leaves none.
	c := newCluster("app")
	cut(c)
	if _, _, err := try(t, c, in, false); err == nil {
		t.Error("cut copy passed")
	}
	if _, err := os.Stat(local); !os.IsNotExist(err) {
		t.Errorf("cut copy left localPath: %v", err)
	}
	leftovers("cut, new")
	// An existing file keeps its content when the copy is cut, and its mode when it is replaced.
	os.WriteFile(local, []byte("old"), 0o600)
	os.Chmod(local, 0o600)
	c = newCluster("app")
	cut(c)
	if _, _, err := try(t, c, in, false); err == nil {
		t.Error("cut copy passed")
	}
	if b, _ := os.ReadFile(local); string(b) != "old" {
		t.Errorf("cut copy changed localPath to %q", b)
	}
	leftovers("cut, existing")
	if _, _, err := try(t, newCluster("app"), in, true); err != nil {
		t.Fatal(err)
	}
	leftovers("checkOnly")
	if _, _, err := try(t, newCluster("app"), in, false); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(local)
	if b, _ := os.ReadFile(local); string(b) != "from pod" || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("replaced: %q mode %v", b, fi.Mode().Perm())
	}
	leftovers("good copy")
	// A new file keeps the mode kubectl gave it; a new folder is moved in whole, or not at all when cut.
	write := func(c *cluster, folder, fail bool) {
		c.f.Reply = func(argv []string) (cmdrun.Result, error) {
			if argv[1] != "cp" {
				return c.reply(argv)
			}
			p := filepath.Join(c.f.Last.Dir, argv[len(argv)-1])
			if folder {
				os.Mkdir(p, 0o755)
				p = filepath.Join(p, "a.txt")
			}
			os.WriteFile(p, []byte("x"), 0o600)
			if fail {
				return cmdrun.Result{RC: -1}, errors.New("timed out")
			}
			return cmdrun.Result{}, nil
		}
	}
	newFile := filepath.Join(dir, "new.conf")
	c = newCluster("app")
	write(c, false, false)
	if _, _, err := try(t, c, map[string]string{"NAMESPACE": "ns1", "POD": "p1", "STATE": "from_pod", "REMOTEPATH": "/etc/app.conf", "LOCALPATH": newFile}, false); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(newFile); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("new file: %v %v", err, fi)
	}
	newDir := filepath.Join(dir, "newsite")
	in = map[string]string{"NAMESPACE": "ns1", "POD": "p1", "STATE": "from_pod", "REMOTEPATH": "/tmp", "LOCALPATH": newDir}
	c = newCluster("app")
	write(c, true, true)
	if _, _, err := try(t, c, in, false); err == nil {
		t.Error("cut folder copy passed")
	}
	if _, err := os.Stat(newDir); !os.IsNotExist(err) {
		t.Errorf("cut folder copy left localPath: %v", err)
	}
	c = newCluster("app")
	write(c, true, false)
	if _, _, err := try(t, c, in, false); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(newDir, "a.txt")); err != nil || string(b) != "x" {
		t.Errorf("new folder: %v %q", err, b)
	}
	leftovers("new file and folder")
	// An existing folder: kubectl copies into it where it is, so its other files stay.
	site := filepath.Join(dir, "site")
	os.Mkdir(site, 0o755)
	os.WriteFile(filepath.Join(site, "keep.txt"), []byte("k"), 0o644)
	c = newCluster("app")
	if _, _, err := try(t, c, map[string]string{"NAMESPACE": "ns1", "POD": "p1", "STATE": "from_pod", "REMOTEPATH": "/tmp", "LOCALPATH": site}, false); err != nil ||
		c.f.Last.Dir != dir {
		t.Errorf("folder: %v dir %q", err, c.f.Last.Dir)
	}
	if _, err := os.Stat(filepath.Join(site, "keep.txt")); err != nil {
		t.Errorf("folder lost a file: %v", err)
	}
	leftovers("folder")
}

// kubectl cp sends a link as a link, which the container could not follow: refused, as from_pod does.
// A link to a folder is fine, as kubectl runs inside it.
func TestLocalLink(t *testing.T) {
	dir, file, folder := files(t)
	if err := os.Symlink(file, filepath.Join(dir, "f.link")); err != nil {
		t.Skip(err)
	}
	os.Symlink(folder, filepath.Join(dir, "site.link"))
	c := newCluster("app")
	in := map[string]string{"NAMESPACE": "ns1", "POD": "p1", "LOCALPATH": filepath.Join(dir, "f.link"), "REMOTEPATH": "/tmp/f.txt"}
	if _, _, err := try(t, c, in, false); err == nil || !strings.Contains(err.Error(), "is a link") || len(c.f.Calls) != 0 {
		t.Errorf("file link: %v %q", err, c.f.Calls)
	}
	in["LOCALPATH"] = filepath.Join(dir, "site.link")
	if _, _, err := try(t, c, in, false); err != nil || len(c.f.Changes) != 1 {
		t.Errorf("folder link: %v %q", err, c.f.Changes)
	}
}

// A relative kubeconfig still works although kubectl cp runs in another folder.
func TestRelativeKubeconfig(t *testing.T) {
	dir, file, _ := files(t)
	os.WriteFile(filepath.Join(dir, "kc"), []byte("apiVersion: v1\n"), 0o600)
	t.Chdir(dir)
	c := newCluster("app")
	if _, _, err := try(t, c, map[string]string{"NAMESPACE": "ns1", "POD": "p1", "LOCALPATH": "f.txt", "REMOTEPATH": "/tmp/f", "KUBECONFIG": "kc"}, false); err != nil {
		t.Fatal(err)
	}
	env := c.f.Last.Env
	if len(env) == 0 || env[len(env)-1] != "KUBECONFIG="+filepath.Join(dir, "kc") || c.f.Last.Dir != filepath.Dir(file) {
		t.Errorf("env %q dir %q", env, c.f.Last.Dir)
	}
}
