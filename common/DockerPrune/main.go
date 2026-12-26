// SPDX-License-Identifier: Apache-2.0

// DockerPrune removes unused containers, images, networks, volumes and build cache through the docker
// CLI's prune commands. Nothing is removed unless its kind is selected.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil, time.Now()) }) }

// kind is one kind of object to prune: its inputs, the docker object name and the filter keys it takes.
type kind struct {
	input, filters, object string
	keys                   []string
}

var kinds = []kind{
	{"containers", "containersFilters", "container", []string{"until", "label", "label!"}},
	{"images", "imagesFilters", "image", []string{"dangling", "until", "label", "label!"}},
	{"networks", "networksFilters", "network", []string{"until", "label", "label!"}},
	{"volumes", "volumesFilters", "volume", []string{"all", "label", "label!"}},
	{"builderCache", "builderCacheFilters", "builder", []string{"until", "id", "parent", "type", "description", "inuse", "shared", "private"}},
}

var keepStorage = regexp.MustCompile(`^[0-9]{1,15}(\.[0-9]{1,6})?\s?([kKmMgGtTpP]i?)?[bB]?$`)

// filter is one key=value line, in input order: label may come more than once.
type filter struct{ key, value string }

// result is what was (or, check-only, would be) removed; the json output.
type result struct {
	Containers                 []string `json:"containers"`
	ContainersSpaceReclaimed   int64    `json:"containersSpaceReclaimed"`
	Images                     []string `json:"images"`
	ImagesSpaceReclaimed       int64    `json:"imagesSpaceReclaimed"`
	Networks                   []string `json:"networks"`
	Volumes                    []string `json:"volumes"`
	VolumesSpaceReclaimed      int64    `json:"volumesSpaceReclaimed"`
	BuilderCacheSpaceReclaimed int64    `json:"builderCacheSpaceReclaimed"`
	BuilderCacheCachesDeleted  []string `json:"builderCacheCachesDeleted"`
}

// run does the task; exec nil is the real docker CLI. now is the time until durations count back from.
func run(r *task.Run, exec docker.ExecFunc, now time.Time) error {
	selected := map[string]bool{}
	filters := map[string][]filter{}
	for _, k := range kinds {
		on, _, err := task.Bool(k.input)
		if err != nil {
			return err
		}
		f, err := readFilters(k, now)
		if err != nil {
			return err
		}
		selected[k.input], filters[k.input] = on, f
	}
	all, _, err := task.Bool("builderCacheAll")
	if err != nil {
		return err
	}
	keep := task.Input("builderCacheKeepStorage")
	if keep != "" && !keepStorage.MatchString(keep) {
		return fmt.Errorf("the input builderCacheKeepStorage %q is not a size such as 10GB or 512MB", keep)
	}
	if !slices.Contains([]bool{selected["containers"], selected["images"], selected["networks"], selected["volumes"], selected["builderCache"]}, true) {
		return errors.New("select at least one of the inputs containers, images, networks, volumes and builderCache: nothing is removed by default")
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	if err := checkVolumeAPI(c, selected["volumes"], filters["volumes"]); err != nil {
		return err
	}

	var res result
	lists := map[string]*[]string{"containers": &res.Containers, "images": &res.Images, "networks": &res.Networks, "volumes": &res.Volumes, "builderCache": &res.BuilderCacheCachesDeleted}
	space := map[string]*int64{"containers": &res.ContainersSpaceReclaimed, "images": &res.ImagesSpaceReclaimed, "volumes": &res.VolumesSpaceReclaimed, "builderCache": &res.BuilderCacheSpaceReclaimed}
	write := func() error {
		for _, l := range lists {
			if *l == nil {
				*l = []string{} // [] in the json output, not null
			}
		}
		scalars := map[string]string{}
		for k, p := range space {
			scalars[k+"SpaceReclaimed"] = strconv.FormatInt(*p, 10)
		}
		return infoout.Write("prune", res, scalars)
	}
	for _, k := range kinds {
		if !selected[k.input] {
			continue
		}
		fs := filters[k.input]
		if r.CheckOnly {
			if err := predict(r, c, k, fs, now, lists[k.input], space[k.input]); err != nil {
				return err
			}
			continue
		}
		argv := []string{k.object, "prune", "--force"}
		for _, f := range fs {
			if k.input == "images" && f.key == "dangling" {
				if f.value == "false" {
					argv = append(argv, "--all") // the CLI adds its own dangling filter, so it is not passed
				}
				continue
			}
			argv = append(argv, "--filter="+f.key+"="+f.value)
		}
		if k.input == "builderCache" {
			if all {
				argv = append(argv, "--all")
			}
			if keep != "" {
				argv = append(argv, "--keep-storage="+strings.ReplaceAll(keep, " ", ""))
			}
		}
		before := r.Changed
		out, err := c.Run(r, "prune unused "+k.input, cmdrun.Cmd{Argv: argv})
		if err != nil {
			return errors.Join(err, write()) // the outputs still list what the earlier prunes removed
		}
		items, bytes := parse(out.Stdout)
		*lists[k.input] = items
		if p := space[k.input]; p != nil {
			*p = bytes
		}
		// The prune is a change only when it removed something, so a second run reports none.
		r.Changed = before || len(items) > 0 || bytes > 0
	}
	if r.CheckOnly && selected["containers"] && (selected["images"] || selected["volumes"]) {
		task.Log("Removing the containers first may free more images and volumes than listed here")
	}
	return write()
}

// readFilters reads a filters input: key=value lines, each key one the kind takes.
func readFilters(k kind, now time.Time) ([]filter, error) {
	var out []filter
	for n, line := range strings.Split(task.Input(k.filters), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, v, ok := strings.Cut(line, "=")
		key, v = strings.TrimSpace(key), strings.TrimSpace(v)
		switch {
		case strings.ContainsFunc(line, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }):
			return nil, fmt.Errorf("the input %s line %d holds a control character", k.filters, n+1)
		case !ok || v == "":
			return nil, fmt.Errorf("the input %s line %d needs the form key=value", k.filters, n+1)
		case !slices.Contains(k.keys, key):
			return nil, fmt.Errorf("the input %s line %d: the key %q is not one of %s", k.filters, n+1, key, strings.Join(k.keys, ", "))
		case (key == "dangling" || key == "all" || key == "inuse" || key == "shared" || key == "private") && v != "true" && v != "false":
			return nil, fmt.Errorf("the input %s line %d: %s must be true or false", k.filters, n+1, key)
		case strings.HasPrefix(v, "-") && key != "until":
			return nil, fmt.Errorf("the input %s line %d: the value starts with -", k.filters, n+1)
		case key != "label" && key != "label!" && slices.ContainsFunc(out, func(f filter) bool { return f.key == key }):
			return nil, fmt.Errorf("the input %s line %d: the key %s is given twice; only label and label! may repeat", k.filters, n+1, key)
		case key == "until" && k.input == "builderCache" && !isDuration(v):
			return nil, fmt.Errorf("the input %s line %d: until for the build cache must be a duration such as 24h", k.filters, n+1)
		}
		if key == "until" {
			if _, err := until(v, now); err != nil {
				return nil, fmt.Errorf("the input %s line %d: %v", k.filters, n+1, err)
			}
		}
		out = append(out, filter{key, v})
	}
	return out, nil
}

func isDuration(v string) bool { d, err := time.ParseDuration(v); return err == nil && d >= 0 }

// until is the time an until filter names: a duration back from now (24h, 90m) or a time (RFC 3339, a
// date, or Unix seconds), as the daemon reads it.
func until(v string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(v); err == nil {
		if d < 0 {
			return time.Time{}, fmt.Errorf("until %q is a negative duration", v)
		}
		return now.Add(-d), nil
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil && s >= 0 && s < 1e11 && !strings.ContainsAny(v, "eEnN+") {
		return time.Unix(0, int64(s*1e9)), nil
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02"} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("until %q is not a duration such as 24h, a time such as 2026-01-02T15:04:05Z, or Unix seconds", v)
}

// parse reads a prune command's output: the IDs or names under its "Deleted ...:" heading (or a buildx
// table's ID column) and the bytes of its total line. The CLI rounds the total, so the bytes are close,
// not exact.
func parse(out string) ([]string, int64) {
	items := []string{}
	var bytes int64
	inList, table := false, false
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
			inList = false
		case strings.HasPrefix(line, "Total reclaimed space:") || strings.HasPrefix(line, "Total:"):
			_, size, _ := strings.Cut(line, ":")
			bytes = humanBytes(strings.TrimSpace(size))
			inList, table = false, false
		case strings.HasPrefix(line, "Deleted ") && strings.HasSuffix(line, ":"):
			inList = true
		case strings.HasPrefix(line, "ID") && strings.Contains(line, "RECLAIMABLE"):
			table = true
		case inList:
			items = append(items, line)
		case table:
			items = append(items, strings.TrimRight(strings.Fields(line)[0], "*"))
		}
	}
	return items, bytes
}

// humanBytes reads a size as the CLI prints it (1.5GB, 512kB, 0B: decimal units); 0 when it cannot.
func humanBytes(s string) int64 {
	i := strings.IndexFunc(s, func(r rune) bool { return !('0' <= r && r <= '9' || r == '.') })
	if i <= 0 {
		return 0
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0
	}
	mult := map[string]float64{"b": 1, "kb": 1e3, "mb": 1e6, "gb": 1e9, "tb": 1e12, "pb": 1e15, "kib": 1 << 10, "mib": 1 << 20, "gib": 1 << 30, "tib": 1 << 40}
	m, ok := mult[strings.ToLower(strings.TrimSpace(s[i:]))]
	if !ok {
		return 0
	}
	return int64(n * m)
}

// object is what inspect gives that the check-only filters need, for every kind of object.
type object struct {
	ID         string `json:"Id"`
	Name       string
	Image      string
	Created    string
	CreatedAt  string
	Labels     map[string]string
	Config     struct{ Labels map[string]string }
	State      struct{ Running bool }
	Ingress    bool
	ConfigOnly bool // the daemon's network prune skips configuration-only networks
	Containers map[string]json.RawMessage
}

func (o object) labels() map[string]string {
	if o.Labels != nil {
		return o.Labels
	}
	return o.Config.Labels
}

// predict lists, read-only, what the prune of kind k would remove, and records a change when it would
// remove anything.
func predict(r *task.Run, c *docker.Client, k kind, fs []filter, now time.Time, list *[]string, space *int64) error {
	if k.input == "builderCache" {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{"system", "df", "--format", "{{json .}}"}})
		if err != nil {
			return err
		}
		for _, line := range strings.Split(res.Stdout, "\n") {
			var row struct{ Type, Reclaimable string }
			if json.Unmarshal([]byte(line), &row) == nil && row.Type == "Build Cache" {
				size, _, _ := strings.Cut(row.Reclaimable, " ")
				if *space = humanBytes(size); *space > 0 {
					return r.Change("prune the build cache (about "+size+" reclaimable; filters and keep storage not counted)", nil)
				}
			}
		}
		return nil
	}
	ls := map[string][]string{
		"containers": {"container", "ls", "--all", "--quiet", "--no-trunc", "--filter=status=created", "--filter=status=exited", "--filter=status=dead"},
		"images":     {"image", "ls", "--quiet", "--no-trunc"},
		"networks":   {"network", "ls", "--quiet", "--no-trunc", "--filter=dangling=true"},
		"volumes":    {"volume", "ls", "--quiet", "--filter=dangling=true"},
	}[k.input]
	allImages, allVolumes := false, false
	for _, f := range fs {
		allImages = allImages || f.key == "dangling" && f.value == "false"
		allVolumes = allVolumes || f.key == "all" && f.value == "true"
	}
	if k.input == "images" && !allImages {
		ls = append(ls, "--filter=dangling=true")
	}
	objs, err := inspectAll(c, k.object, ls)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	if k.input == "images" {
		cs, err := inspectAll(c, "container", []string{"container", "ls", "--all", "--quiet", "--no-trunc"})
		if err != nil {
			return err
		}
		for _, ct := range cs {
			used[ct.Image] = true
		}
	}
	var cut time.Time
	var with, without []string
	for _, f := range fs {
		switch f.key {
		case "until":
			cut, _ = until(f.value, now)
		case "label":
			with = append(with, f.value)
		case "label!":
			without = append(without, f.value)
		}
	}
	var names []string
	for _, o := range objs {
		created := o.Created
		if created == "" {
			created = o.CreatedAt
		}
		t, terr := time.Parse(time.RFC3339Nano, created)
		switch {
		case k.input == "containers" && o.State.Running,
			k.input == "images" && used[o.ID],
			k.input == "networks" && (o.Ingress || o.ConfigOnly || len(o.Containers) > 0 || o.Name == "bridge" || o.Name == "host" || o.Name == "none"),
			k.input == "volumes" && !allVolumes && !hasKey(o.labels(), "com.docker.volume.anonymous"),
			!cut.IsZero() && (terr != nil || !t.Before(cut)),
			!matchAll(with, o.labels()),
			len(without) > 0 && matchAll(without, o.labels()):
			continue
		}
		name := o.ID
		if k.input == "networks" || k.input == "volumes" {
			name = o.Name
		}
		names = append(names, name)
	}
	*list = names
	if len(names) == 0 {
		return nil
	}
	shown := names
	if len(shown) > 20 {
		shown = append(slices.Clone(shown[:20]), "...")
	}
	return r.Change(fmt.Sprintf("remove %d %s: %s", len(names), k.input, strings.Join(shown, ", ")), nil)
}

func hasKey(m map[string]string, k string) bool { _, ok := m[k]; return ok }

// matchAll says whether labels has every key or key=value of fs, as the daemon's label filters match.
func matchAll(fs []string, labels map[string]string) bool {
	for _, f := range fs {
		k, v, withValue := strings.Cut(f, "=")
		got, ok := labels[k]
		if !ok || withValue && got != v {
			return false
		}
	}
	return true
}

// inspectAll lists objects with the ls argv and inspects them all in one call.
// shortcut: one inspect call, so its output must fit the 1 MiB cmdrun keeps; batch it if hosts with thousands of objects need checkOnly.
func inspectAll(c *docker.Client, kind string, ls []string) ([]object, error) {
	res, err := c.Read(cmdrun.Cmd{Argv: ls})
	if err != nil {
		return nil, err
	}
	ids := slices.Compact(slices.Sorted(slices.Values(strings.Fields(res.Stdout))))
	if len(ids) == 0 {
		return nil, nil
	}
	res, err = c.Read(cmdrun.Cmd{Argv: append([]string{kind, "inspect", "--"}, ids...)})
	if err != nil {
		return nil, err
	}
	var objs []object
	if err := json.Unmarshal([]byte(res.Stdout), &objs); err != nil {
		return nil, fmt.Errorf("docker %s inspect gave no JSON list: %v", kind, err)
	}
	return objs, nil
}

// checkVolumeAPI refuses a volume prune without all=true when the client or the daemon speaks an API
// older than 1.42: there the daemon removes unused named volumes too, not only anonymous ones.
func checkVolumeAPI(c *docker.Client, volumes bool, fs []filter) error {
	if !volumes || slices.Contains(fs, filter{"all", "true"}) {
		return nil
	}
	res, err := c.Read(cmdrun.Cmd{Argv: []string{"version", "--format", "{{.Client.APIVersion}} {{.Server.APIVersion}}"}})
	if err != nil {
		return err
	}
	versions := strings.Fields(res.Stdout)
	if len(versions) != 2 {
		return fmt.Errorf("docker version gave %q, not the client and daemon API versions", res.Stdout)
	}
	for _, v := range versions {
		major, minor, _ := strings.Cut(v, ".")
		ma, err1 := strconv.Atoi(major)
		mi, err2 := strconv.Atoi(minor)
		if err1 != nil || err2 != nil || ma < 1 || ma == 1 && mi < 42 {
			return fmt.Errorf("the Docker API version is %s, older than 1.42, where a volume prune also removes named volumes: nothing was removed; add all=true to volumesFilters if that is meant, or use a newer docker CLI and daemon", v)
		}
	}
	return nil
}
