// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

func id(c string) string { return "sha256:" + strings.Repeat(c, 64) }

// entry is one image of manifest.json.
type entry struct {
	Config   string
	RepoTags []string
}

// writeTar writes an image archive with a manifest.json, and an index.json when index gives name=digest pairs.
// A pair "=digest config" is an image without a name, with a manifest blob naming its config digest.
func writeTar(t *testing.T, p string, m []entry, index ...string) {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name string, data []byte) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))})
		tw.Write(data)
	}
	add("blobs/sha256/"+strings.Repeat("9", 64), bytes.Repeat([]byte("layer"), 1000))
	if index != nil {
		var ix struct{ Manifests []map[string]any }
		for _, nd := range index {
			n, d, _ := strings.Cut(nd, "=")
			if n == "" {
				d, config, _ := strings.Cut(d, " ")
				add("blobs/sha256/"+d[7:], []byte(`{"schemaVersion":2,"config":{"digest":"`+config+`"},"layers":[]}`))
				ix.Manifests = append(ix.Manifests, map[string]any{"digest": d})
				continue
			}
			ix.Manifests = append(ix.Manifests, map[string]any{"digest": d, "annotations": map[string]string{"io.containerd.image.name": n}})
		}
		b, _ := json.Marshal(ix)
		add("index.json", b)
	}
	b, _ := json.Marshal(m)
	add("manifest.json", b)
	tw.Close()
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// daemon is a fake Docker daemon holding images by name; image save writes a real archive.
type daemon struct {
	t    *testing.T
	imgs map[string]imageref.Image
	down bool
	f    docker.Fake
}

func newDaemon(t *testing.T, imgs map[string]imageref.Image) *daemon {
	d := &daemon{t: t, imgs: imgs}
	d.f.Reply = d.reply
	return d
}

func (d *daemon) find(ref string) (imageref.Image, bool) {
	if img, ok := d.imgs[imageref.Normal(ref)]; ok {
		return img, true
	}
	for _, img := range d.imgs {
		if img.ID == ref {
			return img, true
		}
	}
	return imageref.Image{}, false
}

func (d *daemon) reply(args []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	if d.down {
		return fail("Cannot connect to the Docker daemon at unix:///var/run/docker.sock")
	}
	for len(args) > 0 && strings.HasPrefix(args[0], "--") { // global flags
		args = args[1:]
	}
	switch strings.Join(args[:2], " ") {
	case "image inspect":
		img, ok := d.find(args[3])
		if !ok {
			return fail("Error: No such image: " + args[3])
		}
		b, _ := json.Marshal([]any{img})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "image save":
		out := strings.TrimPrefix(args[2], "--output=")
		i := 0
		for args[i] != "--" {
			i++
		}
		byID := map[string]*entry{}
		var m []entry
		for _, ref := range args[i+1:] {
			img, ok := d.find(ref)
			if !ok {
				return fail("Error response from daemon: reference does not exist")
			}
			e := byID[img.ID]
			if e == nil {
				m = append(m, entry{Config: "blobs/sha256/" + img.ID[7:]})
				e = &m[len(m)-1]
				byID[img.ID] = e
			}
			if !imageref.IsID(ref) {
				e.RepoTags = append(e.RepoTags, imageref.Normal(ref))
			}
		}
		writeTar(d.t, out, m)
		return cmdrun.Result{}, nil
	}
	return fail("unknown command")
}

var inputs = []string{"NAMES", "TAG", "PATH", "FORCE", "PLATFORM", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH",
	"CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

// try runs the task once with the inputs on d and returns the log.
func try(t *testing.T, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, d.f.Exec)
	return r, out.String(), err
}

func with(m map[string]string, kv ...string) map[string]string {
	n := map[string]string{}
	for k, v := range m {
		n[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		n[kv[i]] = kv[i+1]
	}
	return n
}

var (
	app = imageref.Image{ID: id("a"), Os: "linux", Architecture: "amd64"}
	db  = imageref.Image{ID: id("b"), Os: "linux", Architecture: "amd64"}
)

func images() map[string]imageref.Image {
	return map[string]imageref.Image{"app:1.0": app, "app:latest": app, "db:latest": db, "alpine:3.22": db}
}

func TestRun(t *testing.T) {
	same := []entry{{Config: "blobs/sha256/" + app.ID[7:], RepoTags: []string{"app:1.0"}}, {Config: db.ID[7:] + ".json", RepoTags: []string{"db:latest"}}}
	tests := []struct {
		name      string
		file      []entry // nil: no file; empty: a file that is not a tar
		index     []string
		in        map[string]string
		checkOnly bool
		changes   string
		changed   bool
	}{
		{"new archive", nil, nil, map[string]string{"NAMES": "app:1.0\ndb"}, false, "image save --output=@ -- app:1.0 db:latest", true},
		{"same images and names, both formats", same, nil, map[string]string{"NAMES": "app:1.0, db"}, false, "", false},
		{"same, force", same, nil, map[string]string{"NAMES": "app:1.0,db", "FORCE": "true"}, false, "image save --output=@ -- app:1.0 db:latest", true},
		{"one image more wanted", same[:1], nil, map[string]string{"NAMES": "app:1.0,db"}, false, "image save --output=@ -- app:1.0 db:latest", true},
		{"one name more wanted", same, nil, map[string]string{"NAMES": "app:1.0,app,db"}, false, "image save --output=@ -- app:1.0 app:latest db:latest", true},
		{"one image fewer wanted", same, nil, map[string]string{"NAMES": "app:1.0"}, false, "image save --output=@ -- app:1.0", true},
		{"other image ID", []entry{{Config: id("c")[7:] + ".json", RepoTags: []string{"app:1.0"}}}, nil, map[string]string{"NAMES": "app:1.0"}, false,
			"image save --output=@ -- app:1.0", true},
		{"image ID from index.json", []entry{{Config: id("c")[7:] + ".json", RepoTags: []string{"docker.io/library/app:1.0"}}}, []string{"docker.io/library/app:1.0=" + app.ID}, map[string]string{"NAMES": "app:1.0"}, false, "", false},
		{"index.json digest of another name", []entry{{Config: id("c")[7:] + ".json", RepoTags: []string{"app:1.0"}}}, []string{"db:latest=" + app.ID}, map[string]string{"NAMES": "app:1.0"}, false,
			"image save --output=@ -- app:1.0", true},
		{"index.json digest, platform: config needed", []entry{{Config: id("c")[7:] + ".json", RepoTags: []string{"app:1.0"}}}, []string{"app:1.0=" + app.ID},
			map[string]string{"NAMES": "app:1.0", "PLATFORM": "linux/amd64"}, false, "image save --output=@ --platform=linux/amd64 -- app:1.0", true},
		{"same, platform", same, nil, map[string]string{"NAMES": "app:1.0,db", "PLATFORM": "linux/amd64"}, false, "", false},
		{"names swapped", []entry{{Config: app.ID[7:] + ".json", RepoTags: []string{"db:latest"}}, {Config: db.ID[7:] + ".json", RepoTags: []string{"app:1.0"}}}, nil,
			map[string]string{"NAMES": "app:1.0,db"}, false, "image save --output=@ -- app:1.0 db:latest", true},
		{"unnamed image", []entry{{Config: app.ID[7:] + ".json"}}, nil, map[string]string{"NAMES": app.ID}, false, "", false},
		{"unnamed image, other wanted", []entry{{Config: app.ID[7:] + ".json"}}, nil, map[string]string{"NAMES": db.ID}, false, "image save --output=@ -- " + db.ID, true},
		// containerd store: the image ID is the manifest digest, paired with the config through the blob
		{"unnamed image, containerd ID", []entry{{Config: "blobs/sha256/" + id("c")[7:]}}, []string{"=" + app.ID + " " + id("c")},
			map[string]string{"NAMES": app.ID}, false, "", false},
		{"unnamed image, containerd ID of another", []entry{{Config: "blobs/sha256/" + id("c")[7:]}}, []string{"=" + db.ID + " " + id("c")},
			map[string]string{"NAMES": app.ID}, false, "image save --output=@ -- " + app.ID, true},
		{"by ID, no names", nil, nil, map[string]string{"NAMES": app.ID}, false, "image save --output=@ -- " + app.ID, true},
		{"hub names compared without docker.io", nil, nil, map[string]string{"NAMES": "docker.io/library/alpine:3.22"}, false, "image save --output=@ -- docker.io/library/alpine:3.22", true},
		{"not a tar", []entry{}, nil, map[string]string{"NAMES": "app"}, false, "image save --output=@ -- app:latest", true},
		{"platform", nil, nil, map[string]string{"NAMES": "app", "PLATFORM": "linux/amd64"}, false, "image save --output=@ --platform=linux/amd64 -- app:latest", true},
		{"checkOnly new", nil, nil, map[string]string{"NAMES": "app"}, true, "", true},
		{"checkOnly same", same, nil, map[string]string{"NAMES": "app:1.0,db"}, true, "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "images.tar")
			switch {
			case tc.file == nil:
			case len(tc.file) == 0:
				os.WriteFile(p, []byte("not a tar archive at all, just text that is long enough to fail as one"), 0o644)
			default:
				writeTar(t, p, tc.file, tc.index...)
			}
			in := with(tc.in, "PATH", p)
			d := newDaemon(t, images())
			r, log, err := try(t, d, in, tc.checkOnly)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.ReplaceAll(strings.Join(d.f.Changes, "|"), p, "@"); got != tc.changes || r.Changed != tc.changed {
				t.Errorf("changes %q changed %v, want %q %v\n%s", got, r.Changed, tc.changes, tc.changed, log)
			}
			if tc.checkOnly && tc.changed && !strings.Contains(log, "Would save") {
				t.Errorf("checkOnly logged no Would line:\n%s", log)
			}
			if _, err := os.Stat(p); tc.checkOnly && tc.file == nil && err == nil {
				t.Error("a check-only run wrote the archive")
			}
			if !strings.Contains(log, "variable=imageIds;isOutput=true]sha256:") || !strings.Contains(log, `variable=json;isOutput=true]{"images":[{`) || !strings.Contains(log, `"Id":"sha256:`) {
				t.Errorf("outputs missing:\n%s", log)
			}
			if tc.checkOnly {
				return
			}
			d.f.Changes = nil
			r, log, err = try(t, d, with(in, "FORCE", ""), false)
			if err != nil || r.Changed || len(d.f.Changes) != 0 {
				t.Errorf("second run: %v changed %v changes %q\n%s", err, r.Changed, d.f.Changes, log)
			}
		})
	}
}

func TestReadArchiveGzip(t *testing.T) {
	// The Load copy reads gzip archives too; this copy must stay the same.
	p := filepath.Join(t.TempDir(), "a.tar")
	def := "sha256:" + strings.Repeat("d", 64)
	writeTar(t, p, []entry{{Config: "abc.json", RepoTags: []string{"library/app:1"}}, {Config: "blobs/sha256/" + def[7:]}}, "docker.io/library/app:1=sha256:123")
	a, err := readArchive(p)
	if err != nil || a.names["app:1"] != (digests{"sha256:abc", "sha256:123"}) || len(a.unnamed) != 1 || a.unnamed[0] != (digests{def, ""}) || a.entries != 2 {
		t.Errorf("%+v %v", a, err)
	}
	// A name that is not an image name is an error the caller can tell apart: Export saves the archive again.
	writeTar(t, p, []entry{{Config: "abc.json", RepoTags: []string{"x;echo INJECTED"}}})
	if _, err := readArchive(p); !errors.Is(err, errBadName) {
		t.Errorf("bad name: %v", err)
	}
	for _, m := range [][]entry{{}, nil} {
		writeTar(t, p, m)
		if _, err := readArchive(p); err == nil {
			t.Errorf("manifest %v read as listing images", m)
		}
	}
	for _, bad := range []string{"", "x", "\x1f\x8bnot gzip"} {
		os.WriteFile(p, []byte(bad), 0o644)
		if _, err := readArchive(p); err == nil {
			t.Errorf("%q read as an archive", bad)
		}
	}
	if _, err := readArchive(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a missing file read")
	}
}

func TestErrors(t *testing.T) {
	p := filepath.Join(t.TempDir(), "images.tar")
	d := newDaemon(t, images())
	for _, checkOnly := range []bool{false, true} {
		if _, _, err := try(t, d, map[string]string{"NAMES": "app,web", "PATH": p}, checkOnly); err == nil || !strings.Contains(err.Error(), "web:latest is not on the Docker daemon") || len(d.f.Changes) != 0 {
			t.Errorf("missing image: %v", err)
		}
	}
	d.down = true
	if _, _, err := try(t, d, map[string]string{"NAMES": "app", "PATH": p}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
	d = newDaemon(t, nil)
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"NAMES": "app", "PATH": p}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	p := filepath.Join(t.TempDir(), "images.tar")
	d := newDaemon(t, images())
	if _, _, err := try(t, d, map[string]string{"NAMES": "app", "PATH": p, "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "900"}, false); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Changes[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= image save --output="+p+" -- app:latest" || d.f.Last.Timeout.Seconds() != 900 {
		t.Errorf("changes %q timeout %v", got, d.f.Last.Timeout)
	}
}
