// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

var allInputs = []string{"CONTAINERS", "CONTAINERSFILTERS", "IMAGES", "IMAGESFILTERS", "NETWORKS", "NETWORKSFILTERS", "VOLUMES", "VOLUMESFILTERS",
	"BUILDERCACHE", "BUILDERCACHEALL", "BUILDERCACHEFILTERS", "BUILDERCACHEKEEPSTORAGE",
	"DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"}

var now = time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

// thing is one fake object of any kind.
type thing struct {
	id, name, image string
	running         bool
	configOnly      bool // a configuration-only network, which the daemon never prunes
	age             time.Duration
	labels          map[string]string
	containers      int
}

// host is a fake daemon with objects of every kind; a prune removes what it would remove, ignoring filters.
type host struct {
	containers, images, networks, volumes []thing
	cache                                 []string
	api                                   string // client and daemon API versions
	f                                     docker.Fake
}

func newHost() *host {
	h := &host{
		containers: []thing{
			{id: "c-run", image: "sha256:img-used", running: true},
			{id: "c-old", image: "sha256:img-used2", age: 48 * time.Hour, labels: map[string]string{"app": "web"}},
			{id: "c-new", image: "sha256:img-used2", age: time.Hour, labels: map[string]string{"app": "web", "keep": "yes"}},
		},
		images: []thing{
			{id: "sha256:img-used", name: "nginx:latest"},
			{id: "sha256:img-used2", name: "redis:7"},
			{id: "sha256:img-dangling", age: 72 * time.Hour},
			{id: "sha256:img-tagged", name: "old:1", age: 72 * time.Hour},
		},
		networks: []thing{{name: "bridge"}, {name: "host"}, {name: "none"}, {name: "busy", containers: 1}, {name: "idle", labels: map[string]string{"team": "a"}}, {name: "cfg", configOnly: true}},
		volumes:  []thing{{name: "anon1", labels: map[string]string{"com.docker.volume.anonymous": ""}}, {name: "named"}},
		cache:    []string{"cache1", "cache2"},
		api:      "1.47 1.47",
	}
	h.f.Reply = h.reply
	return h
}

func (t thing) inspect() map[string]any {
	created := now.Add(-t.age).Format(time.RFC3339Nano)
	m := map[string]any{"Id": t.id, "Name": t.name, "Image": t.image, "Created": created, "State": map[string]bool{"Running": t.running},
		"Config": map[string]any{"Labels": t.labels}}
	if t.name != "" && t.id == "" { // networks and volumes
		m = map[string]any{"Name": t.name, "Labels": t.labels, "CreatedAt": created, "Containers": map[string]any{}, "ConfigOnly": t.configOnly}
		if t.containers > 0 {
			m["Containers"] = map[string]any{"x": map[string]any{}}
		}
	}
	if strings.HasPrefix(t.id, "sha256:") && t.name != "" {
		m["RepoTags"] = []string{t.name}
	}
	return m
}

func (h *host) reply(args []string) (cmdrun.Result, error) {
	for len(args) > 0 && strings.HasPrefix(args[0], "--") {
		args = args[1:]
	}
	j := strings.Join(args, " ")
	byKind := map[string]*[]thing{"container": &h.containers, "image": &h.images, "network": &h.networks, "volume": &h.volumes}
	if j == "version --format {{.Client.APIVersion}} {{.Server.APIVersion}}" {
		return cmdrun.Result{Stdout: h.api}, nil
	}
	switch {
	case strings.HasPrefix(j, "container ls --all --quiet --no-trunc --filter=status"):
		return ids(h.containers, func(t thing) bool { return !t.running }), nil
	case j == "container ls --all --quiet --no-trunc":
		return ids(h.containers, func(thing) bool { return true }), nil
	case j == "image ls --quiet --no-trunc --filter=dangling=true":
		return ids(h.images, func(t thing) bool { return t.name == "" }), nil
	case j == "image ls --quiet --no-trunc":
		return ids(h.images, func(thing) bool { return true }), nil
	case j == "network ls --quiet --no-trunc --filter=dangling=true":
		return ids(h.networks, func(t thing) bool { return t.containers == 0 }), nil
	case j == "volume ls --quiet --filter=dangling=true":
		return ids(h.volumes, func(thing) bool { return true }), nil
	case len(args) > 3 && args[1] == "inspect":
		var out []map[string]any
		for _, t := range *byKind[args[0]] {
			if strings.Contains(" "+strings.Join(args[3:], " ")+" ", " "+key(t)+" ") {
				out = append(out, t.inspect())
			}
		}
		b, _ := json.Marshal(out)
		return cmdrun.Result{Stdout: string(b)}, nil
	case j == "system df --format {{json .}}":
		size := "0B"
		if len(h.cache) > 0 {
			size = "1.5GB"
		}
		return cmdrun.Result{Stdout: `{"Type":"Images","Reclaimable":"10MB (5%)"}` + "\n" + `{"Type":"Build Cache","Reclaimable":"` + size + `"}`}, nil
	case strings.HasPrefix(j, "container prune --force"):
		gone := h.remove(&h.containers, func(t thing) bool { return !t.running })
		return pruned("Deleted Containers:", gone, "1.5MB"), nil
	case strings.HasPrefix(j, "image prune --force"):
		all := strings.Contains(j, "--all")
		used := map[string]bool{}
		for _, c := range h.containers {
			used[c.image] = true
		}
		gone := h.remove(&h.images, func(t thing) bool { return !used[t.id] && (all || t.name == "") })
		var lines []string
		for _, g := range gone {
			if strings.HasPrefix(g, "sha256:img-tagged") {
				lines = append(lines, "untagged: old:1")
			}
			lines = append(lines, "deleted: "+g)
		}
		return pruned("Deleted Images:", lines, "10MB"), nil
	case strings.HasPrefix(j, "network prune --force"):
		gone := h.remove(&h.networks, func(t thing) bool {
			return t.containers == 0 && !t.configOnly && t.name != "bridge" && t.name != "host" && t.name != "none"
		})
		out := pruned("Deleted Networks:", gone, "")
		return out, nil
	case strings.HasPrefix(j, "volume prune --force"):
		all := strings.Contains(j, "all=true")
		gone := h.remove(&h.volumes, func(t thing) bool { _, anon := t.labels["com.docker.volume.anonymous"]; return all || anon })
		return pruned("Deleted Volumes:", gone, "2kB"), nil
	case strings.HasPrefix(j, "builder prune --force"):
		gone := h.cache
		h.cache = nil
		return pruned("Deleted build cache objects:", gone, "1.5GB"), nil
	}
	return cmdrun.Result{RC: 1, Stderr: "unknown " + j}, errors.New("exit 1")
}

func key(t thing) string {
	if t.id != "" {
		return t.id
	}
	return t.name
}

func ids(ts []thing, keep func(thing) bool) cmdrun.Result {
	var s []string
	for _, t := range ts {
		if keep(t) {
			s = append(s, key(t))
		}
	}
	return cmdrun.Result{Stdout: strings.Join(s, "\n")}
}

func (h *host) remove(ts *[]thing, gone func(thing) bool) []string {
	var keep []thing
	var out []string
	for _, t := range *ts {
		if gone(t) {
			out = append(out, key(t))
		} else {
			keep = append(keep, t)
		}
	}
	*ts = keep
	return out
}

func pruned(head string, items []string, size string) cmdrun.Result {
	s := ""
	if len(items) > 0 {
		s = head + "\n" + strings.Join(items, "\n") + "\n\n"
	} else {
		size = "0B"
	}
	if size != "" {
		s += "Total reclaimed space: " + size
	}
	return cmdrun.Result{Stdout: s}
}

func try(t *testing.T, h *host, in map[string]string, checkOnly bool) (*task.Run, string, error) {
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
	err := run(r, h.f.Exec, now)
	return r, out.String(), err
}

// jsonOut decodes the json output from the log.
func jsonOut(t *testing.T, log string) result {
	t.Helper()
	const m = "variable=json;isOutput=true]"
	i := strings.Index(log, m)
	if i < 0 {
		t.Fatalf("no json output:\n%s", log)
	}
	line := log[i+len(m):]
	line = line[:strings.IndexByte(line, '\n')]
	line = strings.NewReplacer("%3B", ";", "%5D", "]", "%0A", "\n", "%0D", "\r", "%25", "%").Replace(line)
	var r result
	if err := json.Unmarshal([]byte(line), &r); err != nil {
		t.Fatalf("json output %q: %v", line, err)
	}
	return r
}

func TestNothingSelected(t *testing.T) {
	for _, in := range []map[string]string{{}, {"CONTAINERS": "false", "IMAGES": "false", "NETWORKS": "false", "VOLUMES": "false", "BUILDERCACHE": "false"},
		{"CONTAINERSFILTERS": "until=24h", "BUILDERCACHEALL": "true"}} {
		for _, checkOnly := range []bool{false, true} {
			h := newHost()
			r, _, err := try(t, h, in, checkOnly)
			if err == nil || !strings.Contains(err.Error(), "select at least one") || r.Changed || len(h.f.Calls) != 0 {
				t.Errorf("%v: %v changed %v calls %q", in, err, r.Changed, h.f.Calls)
			}
		}
	}
}

func TestEachKindOnly(t *testing.T) {
	cases := []struct {
		input, prune string
		check        func(result) bool
	}{
		{"CONTAINERS", "container prune --force", func(r result) bool {
			return reflect.DeepEqual(r.Containers, []string{"c-old", "c-new"}) && r.ContainersSpaceReclaimed == 1_500_000
		}},
		{"IMAGES", "image prune --force", func(r result) bool {
			return reflect.DeepEqual(r.Images, []string{"deleted: sha256:img-dangling"}) && r.ImagesSpaceReclaimed == 10_000_000
		}},
		{"NETWORKS", "network prune --force", func(r result) bool { return reflect.DeepEqual(r.Networks, []string{"idle"}) }},
		{"VOLUMES", "volume prune --force", func(r result) bool {
			return reflect.DeepEqual(r.Volumes, []string{"anon1"}) && r.VolumesSpaceReclaimed == 2000
		}},
		{"BUILDERCACHE", "builder prune --force", func(r result) bool {
			return reflect.DeepEqual(r.BuilderCacheCachesDeleted, []string{"cache1", "cache2"}) && r.BuilderCacheSpaceReclaimed == 1_500_000_000
		}},
	}
	for _, c := range cases {
		t.Run(c.input, func(t *testing.T) {
			h := newHost()
			r, log, err := try(t, h, map[string]string{c.input: "true"}, false)
			if err != nil || !r.Changed || strings.Join(h.f.Changes, "|") != c.prune {
				t.Fatalf("%v changed %v changes %q\n%s", err, r.Changed, h.f.Changes, log)
			}
			if res := jsonOut(t, log); !c.check(res) {
				t.Errorf("result %+v", res)
			}
			h.f.Changes = nil
			r, log, err = try(t, h, map[string]string{c.input: "true"}, false)
			if err != nil || r.Changed || len(h.f.Changes) != 1 {
				t.Errorf("second run: %v changed %v changes %q\n%s", err, r.Changed, h.f.Changes, log)
			}
			if res := jsonOut(t, log); res.Containers == nil || len(res.Containers)+len(res.Images)+len(res.Networks)+len(res.Volumes)+len(res.BuilderCacheCachesDeleted) != 0 {
				t.Errorf("second run result %+v", res)
			}
		})
	}
}

func TestAllKinds(t *testing.T) {
	h := newHost()
	in := map[string]string{"CONTAINERS": "true", "IMAGES": "true", "NETWORKS": "true", "VOLUMES": "true", "BUILDERCACHE": "true", "IMAGESFILTERS": "dangling=false", "VOLUMESFILTERS": "all=true"}
	r, log, err := try(t, h, in, false)
	if err != nil || !r.Changed || len(h.f.Changes) != 5 {
		t.Fatalf("%v %v %q", err, r.Changed, h.f.Changes)
	}
	res := jsonOut(t, log)
	if !reflect.DeepEqual(res.Images, []string{"deleted: sha256:img-used2", "deleted: sha256:img-dangling", "untagged: old:1", "deleted: sha256:img-tagged"}) || len(res.Volumes) != 2 {
		t.Errorf("result %+v", res)
	}
	if !strings.Contains(log, "variable=containersSpaceReclaimed;isOutput=true]1500000") || !strings.Contains(log, "variable=builderCacheSpaceReclaimed;isOutput=true]1500000000") {
		t.Errorf("scalar outputs:\n%s", log)
	}
}

func TestFlagsReachTheCLI(t *testing.T) {
	h := newHost()
	in := map[string]string{"CONTAINERS": "true", "CONTAINERSFILTERS": "until=24h\nlabel=app=web\r\nlabel!=keep\n", "IMAGES": "true", "IMAGESFILTERS": "dangling=false\nlabel=x",
		"VOLUMES": "true", "VOLUMESFILTERS": "all=true", "BUILDERCACHE": "true", "BUILDERCACHEALL": "true", "BUILDERCACHEKEEPSTORAGE": "10 GB", "BUILDERCACHEFILTERS": "type=regular\nuntil=48h"}
	if _, _, err := try(t, h, in, false); err != nil {
		t.Fatal(err)
	}
	want := []string{"container prune --force --filter=until=24h --filter=label=app=web --filter=label!=keep",
		"image prune --force --all --filter=label=x",
		"volume prune --force --filter=all=true",
		"builder prune --force --filter=type=regular --filter=until=48h --all --keep-storage=10GB"}
	if !reflect.DeepEqual(h.f.Changes, want) {
		t.Errorf("changes\n%q\nwant\n%q", h.f.Changes, want)
	}
}

func TestCheckOnly(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]string
		want result
	}{
		{"containers", map[string]string{"CONTAINERS": "true"}, result{Containers: []string{"c-old", "c-new"}}},
		{"containers until", map[string]string{"CONTAINERS": "true", "CONTAINERSFILTERS": "until=24h"}, result{Containers: []string{"c-old"}}},
		{"containers label!", map[string]string{"CONTAINERS": "true", "CONTAINERSFILTERS": "label=app=web\nlabel!=keep"}, result{Containers: []string{"c-old"}}},
		{"containers label value", map[string]string{"CONTAINERS": "true", "CONTAINERSFILTERS": "label=app=db"}, result{}},
		{"images dangling", map[string]string{"IMAGES": "true"}, result{Images: []string{"sha256:img-dangling"}}},
		{"images all", map[string]string{"IMAGES": "true", "IMAGESFILTERS": "dangling=false"}, result{Images: []string{"sha256:img-dangling", "sha256:img-tagged"}}},
		{"images until", map[string]string{"IMAGES": "true", "IMAGESFILTERS": "dangling=false\nuntil=100h"}, result{}},
		{"networks", map[string]string{"NETWORKS": "true"}, result{Networks: []string{"idle"}}},
		{"networks label!", map[string]string{"NETWORKS": "true", "NETWORKSFILTERS": "label!=team"}, result{}},
		{"volumes anonymous", map[string]string{"VOLUMES": "true"}, result{Volumes: []string{"anon1"}}},
		{"volumes all", map[string]string{"VOLUMES": "true", "VOLUMESFILTERS": "all=true"}, result{Volumes: []string{"anon1", "named"}}},
		{"builder", map[string]string{"BUILDERCACHE": "true"}, result{BuilderCacheSpaceReclaimed: 1_500_000_000}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHost()
			r, log, err := try(t, h, c.in, true)
			if err != nil || len(h.f.Changes) != 0 {
				t.Fatalf("%v changes %q", err, h.f.Changes)
			}
			got := jsonOut(t, log)
			norm := func(s []string) []string {
				if len(s) == 0 {
					return nil
				}
				return s
			}
			for _, p := range [][2][]string{{got.Containers, c.want.Containers}, {got.Images, c.want.Images}, {got.Networks, c.want.Networks}, {got.Volumes, c.want.Volumes}} {
				if !reflect.DeepEqual(norm(p[0]), norm(p[1])) {
					t.Errorf("got %+v, want %+v", got, c.want)
				}
			}
			wantChanged := len(c.want.Containers)+len(c.want.Images)+len(c.want.Networks)+len(c.want.Volumes) > 0 || c.want.BuilderCacheSpaceReclaimed > 0
			if r.Changed != wantChanged || got.BuilderCacheSpaceReclaimed != c.want.BuilderCacheSpaceReclaimed {
				t.Errorf("changed %v, want %v; result %+v", r.Changed, wantChanged, got)
			}
			if wantChanged && !strings.Contains(log, "Would ") {
				t.Errorf("no Would line:\n%s", log)
			}
		})
	}
}

func TestParse(t *testing.T) {
	cases := []struct {
		out   string
		items []string
		bytes int64
	}{
		{"Total reclaimed space: 0B", []string{}, 0},
		{"Deleted Containers:\na\nb\n\nTotal reclaimed space: 1.234kB", []string{"a", "b"}, 1234},
		{"Deleted Networks:\nn1", []string{"n1"}, 0},
		{"ID\t\t\t\t\t\tRECLAIMABLE\tSIZE\tLAST ACCESSED\nabc*\ttrue\t1MB\t2 days ago\ndef\ttrue\t2MB\t3 days ago\nTotal:\t3MB", []string{"abc", "def"}, 3_000_000},
		{"Deleted build cache objects:\nx1\n\nTotal reclaimed space: 2GiB", []string{"x1"}, 2 << 30},
	}
	for _, c := range cases {
		items, n := parse(c.out)
		if !reflect.DeepEqual(items, c.items) || n != c.bytes {
			t.Errorf("parse(%q) = %q %d, want %q %d", c.out, items, n, c.items, c.bytes)
		}
	}
	for s, want := range map[string]int64{"1.5GB": 1_500_000_000, "512kB": 512_000, "0B": 0, "7B": 7, "x": 0, "3 MB": 3_000_000, "1.5XB": 0} {
		if got := humanBytes(s); got != want {
			t.Errorf("humanBytes(%q) = %d, want %d", s, got, want)
		}
	}
}

func TestUntil(t *testing.T) {
	for v, want := range map[string]time.Time{
		"24h":                  now.Add(-24 * time.Hour),
		"1700000000":           time.Unix(1700000000, 0),
		"2026-01-02":           time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		"2026-01-02T15:04:05Z": time.Date(2026, 1, 2, 15, 4, 5, 0, time.UTC),
	} {
		if got, err := until(v, now); err != nil || !got.Equal(want) {
			t.Errorf("until(%q) = %v %v, want %v", v, got, err, want)
		}
	}
}

func TestErrors(t *testing.T) {
	h := newHost()
	h.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: "Cannot connect to the Docker daemon"}, errors.New("exit 1")
	}
	for _, checkOnly := range []bool{false, true} {
		if _, _, err := try(t, h, map[string]string{"CONTAINERS": "true"}, checkOnly); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
			t.Errorf("daemon down: %v", err)
		}
	}
	h.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, h, map[string]string{"VOLUMES": "true"}, false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
}

// A later prune that fails still leaves the outputs of what the earlier ones removed.
func TestLaterPruneFails(t *testing.T) {
	h := newHost()
	h.f.Reply = func(args []string) (cmdrun.Result, error) {
		if strings.Contains(strings.Join(args, " "), "image prune") {
			return cmdrun.Result{RC: 1, Stderr: "Error response from daemon: a prune operation is already running"}, errors.New("exit 1")
		}
		return h.reply(args)
	}
	r, log, err := try(t, h, map[string]string{"CONTAINERS": "true", "IMAGES": "true"}, false)
	if err == nil || !strings.Contains(err.Error(), "already running") || !r.Changed {
		t.Fatalf("%v %v", err, r.Changed)
	}
	if res := jsonOut(t, log); len(res.Containers) == 0 || res.Images == nil || !strings.Contains(log, "variable=containersSpaceReclaimed;isOutput=true]1500000") {
		t.Errorf("outputs after the failure %+v\n%s", res, log)
	}
}

func TestOldVolumeAPI(t *testing.T) {
	for _, api := range []string{"1.41 1.47", "1.47 1.40", "", "x y"} {
		for _, checkOnly := range []bool{false, true} {
			h := newHost()
			h.api = api
			r, _, err := try(t, h, map[string]string{"CONTAINERS": "true", "VOLUMES": "true"}, checkOnly)
			if err == nil || len(h.f.Changes) != 0 || r.Changed {
				t.Errorf("api %q: %v changes %q", api, err, h.f.Changes)
			}
		}
	}
	// all=true removes named volumes on every API version, so it is allowed.
	h := newHost()
	h.api = "1.41 1.41"
	if _, _, err := try(t, h, map[string]string{"VOLUMES": "true", "VOLUMESFILTERS": "all=true"}, false); err != nil || len(h.f.Changes) != 1 {
		t.Errorf("all=true on 1.41: %v %q", err, h.f.Changes)
	}
}
