// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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

// writeTar writes an image archive with manifest.json (none when m is nil) and an index.json when given.
func writeTar(t *testing.T, p string, gz bool, m []entry, index ...string) {
	t.Helper()
	var buf bytes.Buffer
	var w io.Writer = &buf
	var z *gzip.Writer
	if gz {
		z = gzip.NewWriter(&buf)
		w = z
	}
	tw := tar.NewWriter(w)
	add := func(name string, data []byte) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))})
		tw.Write(data)
	}
	add("blobs/sha256/"+strings.Repeat("9", 64), bytes.Repeat([]byte("layer"), 1000))
	if index != nil {
		var ix struct{ Manifests []map[string]any }
		for _, nd := range index { // name=digest, or "=digest config" for an image without a name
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
	if m != nil {
		b, _ := json.Marshal(m)
		add("manifest.json", b)
	}
	tw.Close()
	if z != nil {
		z.Close()
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// daemon is a fake Docker daemon holding images by name; load takes the images of an archive in archives.
type daemon struct {
	imgs     map[string]imageref.Image // name or ID -> image
	archives map[string][]entry        // path -> what loading it gives (Config is the image ID)
	down     bool
	f        docker.Fake
}

func newDaemon(imgs map[string]imageref.Image, archives map[string][]entry) *daemon {
	d := &daemon{imgs: map[string]imageref.Image{}, archives: archives}
	for k, v := range imgs {
		d.imgs[k] = v
	}
	d.f.Reply = d.reply
	return d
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
		img, ok := d.imgs[args[3]]
		if !ok {
			return fail("Error: No such image: " + args[3])
		}
		b, _ := json.Marshal([]any{img})
		return cmdrun.Result{Stdout: string(b)}, nil
	case "image load":
		es, ok := d.archives[strings.TrimPrefix(args[3], "--input=")]
		if !ok {
			return fail("Error response from daemon: unexpected EOF")
		}
		var out []string
		for _, e := range es {
			img := imageref.Image{ID: e.Config, RepoTags: e.RepoTags, Os: "linux", Architecture: "amd64"}
			d.imgs[e.Config] = img
			for _, t := range e.RepoTags {
				d.imgs[t] = img
				out = append(out, "Loaded image: "+t)
			}
			if len(e.RepoTags) == 0 {
				out = append(out, "Loaded image ID: "+e.Config)
			}
		}
		return cmdrun.Result{Stdout: strings.Join(out, "\n")}, nil
	}
	return fail("unknown command")
}

var inputs = []string{"PATH", "DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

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

func TestRun(t *testing.T) {
	a, b, c := id("a"), id("b"), id("c")
	appImg := imageref.Image{ID: a, RepoTags: []string{"app:1.0"}}
	two := []entry{{Config: "blobs/sha256/" + a[7:], RepoTags: []string{"app:1.0", "app:latest"}}, {Config: b[7:] + ".json"}}
	loads := []entry{{Config: a, RepoTags: []string{"app:1.0", "app:latest"}}, {Config: b}}
	tests := []struct {
		name      string
		gz        bool
		manifest  []entry
		index     []string
		imgs      map[string]imageref.Image
		checkOnly bool
		changed   bool
		names     string
		again     bool // the second run loads again too (the archive cannot be listed)
	}{
		{"new", false, two, nil, nil, false, true, "app:1.0,app:latest," + b, false},
		{"gzip", true, two, nil, nil, false, true, "app:1.0,app:latest," + b, false},
		{"loaded", false, two, nil, map[string]imageref.Image{"app:1.0": appImg, "app:latest": appImg, b: {ID: b}}, false, false, "app:1.0,app:latest," + b, false},
		{"unnamed image missing", false, two, nil, map[string]imageref.Image{"app:1.0": appImg, "app:latest": appImg}, false, true, "app:1.0,app:latest," + b, false},
		{"name on another image", false, two, nil, map[string]imageref.Image{"app:1.0": appImg, "app:latest": {ID: c}, b: {ID: b}}, false, true, "app:1.0,app:latest," + b, false},
		{"containerd image ID from index.json", false, []entry{{Config: c[7:] + ".json", RepoTags: []string{"app:1.0"}}}, []string{"docker.io/library/app:1.0=" + a},
			map[string]imageref.Image{"app:1.0": appImg}, false, false, "app:1.0", false},
		// containerd store: an image without a name has its manifest digest as ID, found through the blob
		{"containerd unnamed image by manifest digest", false, []entry{{Config: "blobs/sha256/" + b[7:]}}, []string{"=" + c + " " + b},
			map[string]imageref.Image{c: {ID: c}}, false, false, b, false},
		{"checkOnly containerd unnamed image by manifest digest", false, []entry{{Config: "blobs/sha256/" + b[7:]}}, []string{"=" + c + " " + b},
			map[string]imageref.Image{c: {ID: c}}, true, false, b, false},
		{"no manifest.json", false, nil, nil, nil, false, true, "app:1.0,app:latest," + b, true},
		{"empty manifest.json", false, []entry{}, nil, map[string]imageref.Image{"app:1.0": appImg}, false, true, "app:1.0,app:latest," + b, true},
		{"checkOnly", false, two, nil, nil, true, true, "app:1.0,app:latest," + b, false},
		{"checkOnly loaded", false, two, nil, map[string]imageref.Image{"app:1.0": appImg, "app:latest": appImg, b: {ID: b}}, true, false, "app:1.0,app:latest," + b, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "images.tar")
			writeTar(t, p, tc.gz, tc.manifest, tc.index...)
			d := newDaemon(tc.imgs, map[string][]entry{p: loads})
			r, log, err := try(t, d, map[string]string{"PATH": p}, tc.checkOnly)
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if tc.changed && !tc.checkOnly {
				want = "image load --quiet --input=" + p
			}
			if got := strings.Join(d.f.Changes, "|"); got != want || r.Changed != tc.changed {
				t.Errorf("changes %q changed %v, want %q %v\n%s", got, r.Changed, want, tc.changed, log)
			}
			if !strings.Contains(log, "variable=imageNames;isOutput=true]"+tc.names+"\n") {
				t.Errorf("imageNames not %s:\n%s", tc.names, log)
			}
			if tc.checkOnly {
				if tc.changed && !strings.Contains(log, "Would load the images") {
					t.Errorf("checkOnly logged no Would line:\n%s", log)
				}
				return
			}
			if !strings.Contains(log, `variable=json;isOutput=true]{"imageNames":`) || !strings.Contains(log, `"images":[{`) || !strings.Contains(log, `"Id":"sha256:`) {
				t.Errorf("json output:\n%s", log)
			}
			d.f.Changes = nil
			r, _, err = try(t, d, map[string]string{"PATH": p}, false)
			if err != nil || r.Changed != tc.again {
				t.Errorf("second run: %v changed %v", err, r.Changed)
			}
		})
	}
}

// A name that points to another image of the archive, or an index.json digest of another name, is not loaded.
func TestNameOnOtherImage(t *testing.T) {
	a, b, c := id("a"), id("b"), id("c")
	for _, tc := range []struct {
		name     string
		manifest []entry
		index    []string
		imgs     map[string]imageref.Image
		loads    []entry
	}{
		{"names swapped", []entry{{Config: b[7:] + ".json", RepoTags: []string{"app:stable"}}, {Config: a[7:] + ".json", RepoTags: []string{"app:old"}}}, nil,
			map[string]imageref.Image{"app:stable": {ID: a}, "app:old": {ID: a}, "other:1": {ID: b}, a: {ID: a}, b: {ID: b}},
			[]entry{{Config: b, RepoTags: []string{"app:stable"}}, {Config: a, RepoTags: []string{"app:old"}}}},
		{"index.json digest of another name", []entry{{Config: c[7:] + ".json", RepoTags: []string{"app:1.0"}}}, []string{"web:1=" + a},
			map[string]imageref.Image{"app:1.0": {ID: a}}, []entry{{Config: c, RepoTags: []string{"app:1.0"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "images.tar")
			writeTar(t, p, false, tc.manifest, tc.index...)
			d := newDaemon(tc.imgs, map[string][]entry{p: tc.loads})
			if r, log, err := try(t, d, map[string]string{"PATH": p}, false); err != nil || !r.Changed || len(d.f.Changes) != 1 {
				t.Errorf("first run: %v changed %v changes %q\n%s", err, r.Changed, d.f.Changes, log)
			}
			d.f.Changes = nil
			if r, _, err := try(t, d, map[string]string{"PATH": p}, false); err != nil || r.Changed || len(d.f.Changes) != 0 {
				t.Errorf("second run: %v changed %v changes %q", err, r.Changed, d.f.Changes)
			}
		})
	}
}

func TestReadArchive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a.tar")
	writeTar(t, p, true, []entry{{Config: "abc.json", RepoTags: []string{"docker.io/library/app:1"}}, {Config: id("f")[7:] + ".json"}}, "app:1=sha256:123")
	a, err := readArchive(p)
	if err != nil || a.names["app:1"] != (digests{"sha256:abc", "sha256:123"}) || len(a.unnamed) != 1 || a.unnamed[0] != (digests{id("f"), ""}) || a.entries != 2 {
		t.Errorf("%+v %v", a, err)
	}
	// an image without a name: its manifest digest comes from the manifest blob that names its config
	writeTar(t, p, true, []entry{{Config: "blobs/sha256/" + id("d")[7:]}}, "="+id("e")+" "+id("d"))
	if a, err := readArchive(p); err != nil || len(a.unnamed) != 1 || a.unnamed[0] != (digests{id("d"), id("e")}) {
		t.Errorf("containerd unnamed: %+v %v", a, err)
	}
	for _, m := range [][]entry{{}, nil} {
		writeTar(t, p, false, m)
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
}

// The names come from the archive: too many leave imageNames empty rather than pass the output limits.
func TestManyNames(t *testing.T) {
	var tags []string
	for i := range 600 {
		tags = append(tags, "registry.example.com/team/app:"+strings.Repeat("v", 20)+string(rune('a'+i%26))+strings.Repeat("x", i/26))
	}
	p := filepath.Join(t.TempDir(), "images.tar")
	writeTar(t, p, false, []entry{{Config: "abc.json", RepoTags: tags}})
	_, log, err := try(t, newDaemon(nil, nil), map[string]string{"PATH": p}, true)
	if err != nil || !strings.Contains(log, "variable=imageNames;isOutput=true]\n") || !strings.Contains(log, "they are in resultFile") {
		t.Errorf("%v\n%.500s", err, log)
	}
	for _, l := range strings.Split(log, "\n") {
		if len(l) > 32<<10 {
			t.Errorf("a log line of %d bytes", len(l))
		}
	}
}

// An untrusted archive: only blobs with a digest name are kept, and the last index.json counts.
func TestReadArchiveBounds(t *testing.T) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	add := func(name, data string) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(data))})
		tw.Write([]byte(data))
	}
	add("blobs/sha256/abc", `{"config":{"digest":"`+id("d")+`"}}`)
	add("index.json", `{"manifests":[{"digest":"sha256:111","annotations":{"io.containerd.image.name":"app:1"}}]}`)
	add("index.json", `{"manifests":[{"digest":"sha256:abc"}]}`)
	add("manifest.json", `[{"Config":"blobs/sha256/`+id("d")[7:]+`"},{"Config":"x.json","RepoTags":["app:1"]}]`)
	tw.Close()
	p := filepath.Join(t.TempDir(), "a.tar")
	os.WriteFile(p, buf.Bytes(), 0o644)
	a, err := readArchive(p)
	if err != nil || len(a.unnamed) != 1 || a.unnamed[0] != (digests{id("d"), ""}) || a.names["app:1"] != (digests{"sha256:x", ""}) {
		t.Errorf("%+v %v", a, err)
	}
}

// A name in the archive that is not an image name (it would reach imageNames, which a later step may paste
// into a script) refuses the step before docker runs, also in checkOnly; so does an unnamed image's config
// that is not a digest, and a name the CLI reports.
func TestBadNamesRefused(t *testing.T) {
	p := filepath.Join(t.TempDir(), "images.tar")
	evil := "A no such image;$(echo INJECTED)"
	for _, tc := range []struct {
		m     []entry
		index []string
	}{
		{[]entry{{Config: id("a")[7:] + ".json", RepoTags: []string{"app:1", evil}}}, nil},
		{[]entry{{Config: "x;echo INJECTED.json"}}, nil},
		{[]entry{{Config: id("a")[7:] + ".json", RepoTags: []string{"app:1"}}}, []string{evil + "=" + id("c")}},
	} {
		writeTar(t, p, false, tc.m, tc.index...)
		for _, checkOnly := range []bool{true, false} {
			d := newDaemon(nil, nil)
			r, log, err := try(t, d, map[string]string{"PATH": p}, checkOnly)
			if err == nil || !strings.Contains(err.Error(), "not an image name") || len(d.f.Calls) != 0 || r.Changed || strings.Contains(log, "INJECTED") {
				t.Errorf("%v checkOnly %v: %v, calls %q\n%s", tc, checkOnly, err, d.f.Calls, log)
			}
		}
	}
	// The CLI's own report of a name is checked too (the archive cannot be listed, so its lines are read).
	os.WriteFile(p, []byte("not a tar"), 0o644)
	d := newDaemon(nil, map[string][]entry{p: {{Config: id("a"), RepoTags: []string{evil}}}})
	if _, _, err := try(t, d, map[string]string{"PATH": p}, false); err == nil || !strings.Contains(err.Error(), "not an image name") {
		t.Errorf("CLI name: %v", err)
	}
}

func TestErrors(t *testing.T) {
	p := filepath.Join(t.TempDir(), "images.tar")
	writeTar(t, p, false, []entry{{Config: id("a")[7:] + ".json", RepoTags: []string{"app:1"}}})
	d := newDaemon(nil, nil)
	if _, _, err := try(t, d, map[string]string{"PATH": p}, false); err == nil || !strings.Contains(err.Error(), "unexpected EOF") {
		t.Errorf("load fails: %v", err)
	}
	d.down = true
	if _, _, err := try(t, d, map[string]string{"PATH": p}, false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
		t.Errorf("daemon down: %v", err)
	}
	d = newDaemon(nil, nil)
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, map[string]string{"PATH": p}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	p := filepath.Join(t.TempDir(), "images.tar")
	writeTar(t, p, false, nil)
	d := newDaemon(nil, map[string][]entry{p: nil})
	if _, _, err := try(t, d, map[string]string{"PATH": p, "DOCKERHOST": "tcp://10.0.0.5:2376", "TLS": "true", "TIMEOUT": "900"}, false); err != nil {
		t.Fatal(err)
	}
	if got := d.f.Changes[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= image load --quiet --input="+p || d.f.Last.Timeout.Seconds() != 900 {
		t.Errorf("changes %q timeout %v", got, d.f.Last.Timeout)
	}
}
