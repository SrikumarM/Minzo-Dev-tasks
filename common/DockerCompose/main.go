// SPDX-License-Identifier: Apache-2.0

// DockerCompose brings a Docker Compose project to a state (present, stopped, restarted or absent)
// through the docker compose CLI plugin.
//
// Change detection: a real run compares `docker compose ps --all --format json` (and the project's
// networks and volumes, found by the compose project label) before and after the command. That JSON is
// stable across compose versions, while the progress text is meant for people and changes between
// them, and it also catches what a dry run cannot know: a pulled or built image that turned out new
// and recreated a container. A check-only run cannot run the command, so for present and stopped it
// reads compose's own plan from `docker compose --dry-run up`; for restarted and absent the plan
// follows from the containers that exist.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	projectName = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,254}$`)
	serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)
	// defaultFiles are the names compose looks for in the project folder, in its order.
	defaultFiles = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}
)

// outMax is the most bytes each of the containers, images and actions outputs may take once escaped:
// three of them stay well under the 64 KiB a job's outputs may hold.
const outMax = infoout.JSONMax / 2

type inputs struct {
	src, name, definition                 string
	files, envFiles, profiles, services   []string
	scale                                 map[string]int
	state, recreate, removeImages         string
	pull, build                           string
	deps, renew, removeOrphans, removeVol bool
	wait, yes, ignoreBuild                bool
	stopTimeout, waitTimeout              int // -1: not given
}

// action is one thing compose did (or would do) to a resource, as in the actions output.
type action struct {
	What   string `json:"what"`
	ID     string `json:"id"`
	Status string `json:"status"`
}

type container struct {
	ID, Name, Service, State string
	raw                      json.RawMessage
}

// snapshot is the project's state that the task compares before and after a command.
type snapshot struct {
	containers        []container
	networks, volumes []string
}

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	in, err := readInputs()
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	if in.definition != "" {
		p, err := c.TempFile("compose.yaml", []byte(in.definition))
		if err != nil {
			return err
		}
		in.files = []string{p}
	}

	res, err := read(c, in.cmd(false, "config", "--format=json"))
	if err != nil {
		return err
	}
	var cfg struct {
		Name              string
		Networks, Volumes map[string]struct{ Name string }
	}
	if err := json.Unmarshal([]byte(res.Stdout), &cfg); err != nil || cfg.Name == "" {
		return fmt.Errorf("docker compose config gave no project name (%v)", err)
	}
	project := cfg.Name
	model := map[string]bool{} // the networks and volumes of the compose file: down removes no others
	for _, n := range cfg.Networks {
		model["network "+n.Name] = true
	}
	for _, v := range cfg.Volumes {
		model["volume "+v.Name] = true
	}
	before, err := in.snapshot(c, project)
	if err != nil {
		return err
	}

	var actions []action
	if r.CheckOnly {
		if actions, err = in.plan(c, project, before, model); err != nil {
			return err
		}
		for _, a := range actions {
			if err := r.Change("change the "+a.What+" "+a.ID+" ("+a.Status+")", nil); err != nil {
				return err
			}
		}
		return outputs(c, in, before, actions)
	}

	after := before
	var images []action // the images down removed: no snapshot holds them
	switch in.state {
	case "present":
		_, err = in.change(c, r, "bring up the compose project "+project, in.up(false))
	case "stopped":
		if _, err = in.change(c, r, "create the missing containers of the compose project "+project, in.up(true)); err == nil {
			after, err = in.snapshot(c, project)
		}
		if err == nil && slices.ContainsFunc(in.mine(after.containers), running) {
			_, err = in.change(c, r, "stop the compose project "+project, in.stop())
		}
	case "restarted":
		if len(in.mine(before.containers)) > 0 {
			_, err = in.change(c, r, "restart the compose project "+project, in.restart())
		}
	case "absent":
		if len(in.absentPlan(before, model, func(container) bool { return false })) > 0 || in.removeImages != "none" {
			var res cmdrun.Result
			res, err = in.change(c, r, "take down the compose project "+project, in.down())
			images = imageEvents(res.Stderr + "\n" + res.Stdout)
		}
	}
	if err != nil {
		return err
	}
	if after, err = in.snapshot(c, project); err != nil {
		return err
	}
	actions = append(diff(before, after), images...)
	if in.state == "restarted" {
		for _, ct := range in.mine(before.containers) {
			actions = append(actions, action{"container", ct.Name, "restarted"})
		}
	}
	actions = append(actions, in.buildAction(project)...)
	if r.Changed && len(actions) == 0 {
		task.Log("docker compose changed nothing")
	}
	r.Changed = len(actions) > 0
	return outputs(c, in, after, actions)
}

// readInputs reads and checks every input, before any command runs.
func readInputs() (*inputs, error) {
	in := &inputs{stopTimeout: -1, waitTimeout: -1}
	var err error
	if in.state, err = task.Choice("state", "present", "absent", "stopped", "restarted"); err != nil {
		return nil, err
	}
	if in.state == "" {
		in.state = "present"
	}
	// Not task.Input: trimming would take the indent off the first YAML line.
	in.definition = os.Getenv("INPUT_DEFINITION")
	if strings.TrimSpace(in.definition) == "" {
		in.definition = ""
	}
	if strings.ContainsRune(in.definition, 0) {
		return nil, errors.New("the input definition holds a NUL byte")
	}
	in.src = task.Input("projectSrc")
	if in.files, err = paths("files"); err != nil {
		return nil, err
	}
	if in.envFiles, err = paths("envFiles"); err != nil {
		return nil, err
	}
	in.name = task.Input("projectName")
	if in.name != "" && !projectName.MatchString(in.name) {
		return nil, fmt.Errorf("the input projectName %q is not valid: use lower-case letters, digits, - and _, starting with a letter or digit", in.name)
	}
	checkFiles, set, err := task.Bool("checkFilesExisting")
	if err != nil {
		return nil, err
	}
	checkFiles = checkFiles || !set
	switch {
	case in.definition != "" && (in.src != "" || len(in.files) > 0):
		return nil, errors.New("the input definition goes without projectSrc and files: give the project one way")
	case in.definition != "" && in.name == "":
		return nil, errors.New("the input projectName is required with definition")
	case in.definition == "" && in.src == "":
		return nil, errors.New("the input projectSrc is required (or give definition)")
	}
	if in.src != "" {
		if err := checkPath("projectSrc", in.src); err != nil {
			return nil, err
		}
		if in.src, err = filepath.Abs(in.src); err != nil {
			return nil, fmt.Errorf("the input projectSrc: %v", err)
		}
		if fi, err := os.Stat(in.src); err != nil || !fi.IsDir() {
			return nil, fmt.Errorf("the input projectSrc %q is not an existing folder", in.src)
		}
		if checkFiles && len(in.files) == 0 && !slices.ContainsFunc(defaultFiles, func(f string) bool {
			fi, err := os.Stat(filepath.Join(in.src, f))
			return err == nil && fi.Mode().IsRegular()
		}) {
			return nil, fmt.Errorf("the input projectSrc: the folder %s holds no %s: give files, or set checkFilesExisting to false", in.src, strings.Join(defaultFiles, ", "))
		}
	}
	if in.profiles, err = names("profiles"); err != nil {
		return nil, err
	}
	if in.services, err = names("services"); err != nil {
		return nil, err
	}
	if in.scale, err = scale(); err != nil {
		return nil, err
	}
	for _, b := range []struct {
		name string
		def  bool
		v    *bool
	}{{"dependencies", true, &in.deps}, {"renewAnonVolumes", false, &in.renew}, {"removeOrphans", false, &in.removeOrphans},
		{"removeVolumes", false, &in.removeVol}, {"wait", false, &in.wait}, {"assumeYes", false, &in.yes}, {"ignoreBuildEvents", true, &in.ignoreBuild}} {
		v, set, err := task.Bool(b.name)
		if err != nil {
			return nil, err
		}
		*b.v = v || !set && b.def
	}
	for _, p := range []struct {
		name, def string
		v         *string
		options   []string
	}{{"recreate", "auto", &in.recreate, []string{"auto", "always", "never"}},
		{"removeImages", "none", &in.removeImages, []string{"none", "all", "local"}},
		{"pull", "policy", &in.pull, []string{"always", "missing", "never", "policy"}},
		{"build", "policy", &in.build, []string{"always", "never", "policy"}}} {
		if *p.v, err = task.Choice(p.name, p.options...); err != nil {
			return nil, err
		}
		if *p.v == "" {
			*p.v = p.def
		}
	}
	for _, t := range []struct {
		name string
		v    *int
	}{{"stopTimeout", &in.stopTimeout}, {"waitTimeout", &in.waitTimeout}} {
		if *t.v, err = task.Int(t.name, -1); err != nil {
			return nil, err
		}
		if task.Input(t.name) != "" && (*t.v < 0 || *t.v > 86400) {
			return nil, fmt.Errorf("the input %s is %d, not 0 to 86400 seconds", t.name, *t.v)
		}
	}
	if in.waitTimeout >= 0 && !in.wait {
		return nil, errors.New("the input waitTimeout needs wait set to true")
	}
	return in, nil
}

// checkPath refuses control characters and a leading - in a path input.
func checkPath(name, v string) error {
	if strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return fmt.Errorf("the input %s holds a control character", name)
	}
	if strings.HasPrefix(v, "-") {
		return fmt.Errorf("the input %s %q starts with -", name, v)
	}
	return nil
}

// paths reads a multiLine input of one path per line. Not task.List: a path may hold a comma.
func paths(name string) ([]string, error) {
	var out []string
	for _, l := range strings.Split(task.Input(name), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		if err := checkPath(name, l); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, nil
}

// names reads a list of service or profile names.
func names(name string) ([]string, error) {
	l := task.List(name)
	for _, s := range l {
		if !serviceName.MatchString(s) {
			return nil, fmt.Errorf("the input %s holds %q, not a name of letters, digits and . _ -, starting with a letter or digit", name, s)
		}
	}
	return l, nil
}

// scale reads service=count lines.
func scale() (map[string]int, error) {
	m := map[string]int{}
	for n, l := range strings.Split(task.Input("scale"), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		i, err := strconv.Atoi(v)
		switch {
		case !ok || !serviceName.MatchString(k):
			return nil, fmt.Errorf("the input scale line %d needs the form service=count", n+1)
		case err != nil || i < 0 || i > 10000:
			return nil, fmt.Errorf("the input scale line %d: the count %q is not 0 to 10000", n+1, v)
		}
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("the input scale gives the service %s twice", k)
		}
		m[k] = i
	}
	return m, nil
}

// cmd is a docker compose command for the project: the project flags, then args, then the services.
func (in *inputs) cmd(dry bool, args ...string) cmdrun.Cmd {
	a := []string{"compose", "--ansi=never"}
	if dry {
		a = append(a, "--dry-run")
	}
	if in.src != "" {
		a = append(a, "--project-directory="+in.src)
	}
	for _, f := range in.files {
		a = append(a, "--file="+f)
	}
	if in.name != "" {
		a = append(a, "--project-name="+in.name)
	}
	for _, f := range in.envFiles {
		a = append(a, "--env-file="+f)
	}
	for _, p := range in.profiles {
		a = append(a, "--profile="+p)
	}
	return cmdrun.Cmd{Argv: append(a, args...), Dir: in.src} // Dir: relative files and env files are taken from projectSrc
}

// withServices ends args with the services, after --.
func (in *inputs) withServices(args []string) []string {
	if len(in.services) > 0 {
		args = append(append(args, "--"), in.services...)
	}
	return args
}

func (in *inputs) timeoutArg(args []string) []string {
	if in.stopTimeout >= 0 {
		args = append(args, "--timeout="+strconv.Itoa(in.stopTimeout))
	}
	return args
}

// up is the up command's args; noStart only creates the containers.
func (in *inputs) up(noStart bool) []string {
	a := []string{"up"}
	if noStart {
		a = append(a, "--no-start")
	} else {
		a = append(a, "--detach")
	}
	if in.pull != "policy" {
		a = append(a, "--pull="+in.pull)
	}
	switch in.build {
	case "always":
		a = append(a, "--build")
	case "never":
		a = append(a, "--no-build")
	}
	switch in.recreate {
	case "always":
		a = append(a, "--force-recreate")
	case "never":
		a = append(a, "--no-recreate")
	}
	if !in.deps {
		a = append(a, "--no-deps")
	}
	if in.renew {
		a = append(a, "--renew-anon-volumes")
	}
	if in.removeOrphans {
		a = append(a, "--remove-orphans")
	}
	for _, k := range slices.Sorted(maps.Keys(in.scale)) {
		a = append(a, "--scale="+k+"="+strconv.Itoa(in.scale[k]))
	}
	a = in.timeoutArg(a)
	if in.wait && !noStart {
		a = append(a, "--wait")
		if in.waitTimeout >= 0 {
			a = append(a, "--wait-timeout="+strconv.Itoa(in.waitTimeout))
		}
	}
	if in.yes {
		a = append(a, "--yes")
	}
	return in.withServices(a)
}

func (in *inputs) stop() []string { return in.withServices(in.timeoutArg([]string{"stop"})) }

func (in *inputs) restart() []string {
	a := []string{"restart"}
	if !in.deps {
		a = append(a, "--no-deps")
	}
	return in.withServices(in.timeoutArg(a))
}

func (in *inputs) down() []string {
	a := []string{"down"}
	if in.removeOrphans {
		a = append(a, "--remove-orphans")
	}
	if in.removeImages != "none" {
		a = append(a, "--rmi="+in.removeImages)
	}
	if in.removeVol {
		a = append(a, "--volumes")
	}
	return in.withServices(in.timeoutArg(a))
}

// buildAction is the change a build counts as when ignoreBuildEvents is false: build always builds.
func (in *inputs) buildAction(project string) []action {
	if !in.ignoreBuild && in.build == "always" && (in.state == "present" || in.state == "stopped") {
		return []action{{"image", project, "built"}}
	}
	return nil
}

// read runs a state read, naming a missing compose plugin plainly.
func read(c *docker.Client, cmd cmdrun.Cmd) (cmdrun.Result, error) {
	res, err := c.Read(cmd)
	return res, plugin(res, err)
}

// change runs a compose command as a change.
func (in *inputs) change(c *docker.Client, r *task.Run, what string, args []string) (cmdrun.Result, error) {
	cmd := in.cmd(false, args...)
	res, err := c.Run(r, what, cmd)
	return res, plugin(res, err)
}

func plugin(res cmdrun.Result, err error) error {
	if err != nil && strings.Contains(res.Stderr, "is not a docker command") {
		return errors.New("the docker compose plugin is not installed on the agent: install docker-compose-plugin")
	}
	return err
}

// snapshot reads the project's containers, networks and volumes. All services, not only those given: up
// also starts their dependencies, and removeOrphans removes other containers.
func (in *inputs) snapshot(c *docker.Client, project string) (snapshot, error) {
	var s snapshot
	res, err := read(c, in.cmd(false, "ps", "--all", "--no-trunc", "--format=json")) // whole volume names in Mounts
	if err != nil {
		return s, err
	}
	list, err := jsonList(res.Stdout)
	if err != nil {
		return s, fmt.Errorf("read docker compose ps: %w", err)
	}
	for _, raw := range list {
		var ct container
		if err := json.Unmarshal(raw, &ct); err != nil || ct.Name == "" {
			return s, fmt.Errorf("read docker compose ps: an entry without a container name (%v)", err)
		}
		ct.State = strings.ToLower(ct.State)
		ct.raw = raw
		s.containers = append(s.containers, ct)
	}
	for _, o := range []struct {
		object string
		v      *[]string
	}{{"network", &s.networks}, {"volume", &s.volumes}} {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{o.object, "ls", "--filter=label=com.docker.compose.project=" + project, "--format={{.Name}}"}})
		if err != nil {
			return s, err
		}
		for _, l := range strings.Split(res.Stdout, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				*o.v = append(*o.v, l)
			}
		}
	}
	return s, nil
}

// jsonList reads a JSON array or JSON objects one per line: compose changed from one to the other.
func jsonList(s string) ([]json.RawMessage, error) {
	s = strings.TrimSpace(s)
	var list []json.RawMessage
	if strings.HasPrefix(s, "[") {
		return list, json.Unmarshal([]byte(s), &list)
	}
	d := json.NewDecoder(strings.NewReader(s))
	for d.More() {
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			return nil, err
		}
		list = append(list, raw)
	}
	return list, nil
}

func running(c container) bool {
	return c.State == "running" || c.State == "restarting" || c.State == "paused"
}

// plan is what a real run would do, for a check-only run.
func (in *inputs) plan(c *docker.Client, project string, before snapshot, model map[string]bool) ([]action, error) {
	var acts []action
	switch in.state {
	case "present", "stopped":
		dry := *in
		dry.wait = false // a dry run starts nothing, so it would wait for nothing
		res, err := read(c, in.cmd(true, dry.up(in.state == "stopped")...))
		if err != nil {
			return nil, err
		}
		// Compose also says Created for a stopped container that is there and kept as it is.
		acts = slices.DeleteFunc(events(res.Stderr+"\n"+res.Stdout), func(a action) bool {
			return a.What == "container" && a.Status == "created" && slices.ContainsFunc(before.containers, func(c container) bool { return c.Name == a.ID })
		})
		if in.state == "stopped" {
			for _, ct := range in.mine(before.containers) {
				if running(ct) {
					acts = append(acts, action{"container", ct.Name, "stopped"})
				}
			}
		}
		acts = append(acts, in.buildAction(project)...)
	case "restarted":
		for _, ct := range in.mine(before.containers) {
			acts = append(acts, action{"container", ct.Name, "restarted"})
		}
	case "absent":
		// Compose's dry run lists the containers down would remove (orphans only with removeOrphans) and the
		// images, but says a network is still in use even when all its containers go.
		res, err := read(c, in.cmd(true, in.down()...))
		if err != nil {
			return nil, err
		}
		out := res.Stderr + "\n" + res.Stdout
		gone := events(out)
		acts = in.absentPlan(before, model, func(ct container) bool { return !slices.Contains(gone, action{"container", ct.Name, "removed"}) })
		if in.removeImages != "none" {
			acts = append(acts, imageEvents(out)...)
		}
	}
	return acts, nil
}

// mine are the containers of the services given, or all of them when none is given.
func (in *inputs) mine(cs []container) []container {
	if len(in.services) == 0 {
		return cs
	}
	return slices.DeleteFunc(slices.Clone(cs), func(c container) bool { return !slices.Contains(in.services, c.Service) })
}

// imageEvents are the images compose's progress lines say down removed, such as ` Image nginx:1 Removed`.
// Not Removing: an image still in use is only tried.
func imageEvents(out string) []action {
	var acts []action
	for _, l := range strings.Split(out, "\n") {
		f := strings.Fields(l)
		i := slices.IndexFunc(f, func(w string) bool { return strings.EqualFold(w, "image") })
		if i >= 0 && len(f) >= i+3 && strings.EqualFold(f[i+2], "removed") {
			if a := (action{"image", f[i+1], "removed"}); !slices.Contains(acts, a) {
				acts = append(acts, a)
			}
		}
	}
	return acts
}

// absentPlan is what down removes: the containers (of the services given), and for the whole project its
// networks, and its volumes with removeVolumes, those of the compose file (model) only. A container kept (an
// orphan) keeps the networks and volumes it uses.
func (in *inputs) absentPlan(s snapshot, model map[string]bool, kept func(container) bool) []action {
	var acts []action
	used := map[string]bool{}
	for _, ct := range in.mine(s.containers) {
		if kept(ct) {
			var u struct{ Networks, Mounts string }
			_ = json.Unmarshal(ct.raw, &u)
			for _, n := range strings.Split(u.Networks, ",") {
				used["network "+n] = true
			}
			for _, v := range strings.Split(u.Mounts, ",") {
				used["volume "+v] = true
			}
			continue
		}
		acts = append(acts, action{"container", ct.Name, "removed"})
	}
	if len(in.services) == 0 {
		for _, n := range s.networks {
			if model["network "+n] && !used["network "+n] {
				acts = append(acts, action{"network", n, "removed"})
			}
		}
		if in.removeVol {
			for _, v := range s.volumes {
				if model["volume "+v] && !used["volume "+v] {
					acts = append(acts, action{"volume", v, "removed"})
				}
			}
		}
	}
	return acts
}

// changeWords maps compose progress words to the action status; other words (Running, Waiting,
// Healthy, Pulling, Built ...) are no change of a container, network or volume.
var changeWords = map[string]string{
	"creating": "created", "created": "created", "recreate": "recreated", "recreated": "recreated",
	"starting": "started", "started": "started", "stopping": "stopped", "stopped": "stopped",
	"removing": "removed", "removed": "removed", "restarting": "restarted", "restarted": "restarted",
	"killing": "killed", "killed": "killed",
}

// events reads compose's progress lines, such as `DRY-RUN MODE -  Container web-1  Recreate`.
func events(out string) []action {
	var acts []action
	for _, l := range strings.Split(out, "\n") {
		if _, after, ok := strings.Cut(l, "DRY-RUN MODE -"); ok {
			l = after
		}
		f := strings.Fields(l)
		// Skip the marks (such as ✔) before the resource kind.
		if i := slices.IndexFunc(f, func(w string) bool { return kind(w) != "" }); i > 0 {
			f = f[i:]
		}
		if len(f) < 3 || kind(f[0]) == "" {
			continue
		}
		status, ok := changeWords[strings.ToLower(f[2])]
		a := action{kind(f[0]), strings.Trim(f[1], `"`), status}
		if ok && !slices.Contains(acts, a) {
			acts = append(acts, a)
		}
	}
	return acts
}

func kind(w string) string {
	switch k := strings.ToLower(w); k {
	case "container", "network", "volume":
		return k
	}
	return ""
}

// diff is what changed between two snapshots.
func diff(before, after snapshot) []action {
	var acts []action
	old := map[string]container{}
	for _, c := range before.containers {
		old[c.Name] = c
	}
	for _, c := range after.containers {
		o, ok := old[c.Name]
		delete(old, c.Name)
		switch {
		case !ok:
			acts = append(acts, action{"container", c.Name, "created"})
			if running(c) {
				acts = append(acts, action{"container", c.Name, "started"})
			}
		case o.ID != c.ID:
			acts = append(acts, action{"container", c.Name, "recreated"})
		case o.State != c.State:
			st := c.State
			if running(c) && !running(o) {
				st = "started"
			} else if running(o) && !running(c) {
				st = "stopped"
			}
			acts = append(acts, action{"container", c.Name, st})
		}
	}
	for _, c := range before.containers {
		if _, gone := old[c.Name]; gone {
			acts = append(acts, action{"container", c.Name, "removed"})
		}
	}
	for _, o := range []struct {
		what   string
		bf, af []string
	}{{"network", before.networks, after.networks}, {"volume", before.volumes, after.volumes}} {
		for _, n := range o.af {
			if !slices.Contains(o.bf, n) {
				acts = append(acts, action{o.what, n, "created"})
			}
		}
		for _, n := range o.bf {
			if !slices.Contains(o.af, n) {
				acts = append(acts, action{o.what, n, "removed"})
			}
		}
	}
	return acts
}

// outputs sets containers, images and actions; any too big for an output goes to resultFile instead.
var userinfo = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/?#\s]*@`)

// sensitive says whether a key=value looks like a credential: it names a password, token, secret, key,
// credential or auth, or holds a URL with a user part.
func sensitive(k, v string) bool {
	s := strings.ToLower(k + "=" + v)
	for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return userinfo.MatchString(s)
}

// redact hides, in one compose ps entry, what can hold a credential (the outputs are readable by every
// later step): the words of the command after the program, and label values that look like a credential.
func redact(raw json.RawMessage) json.RawMessage {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var m map[string]any
	if d.Decode(&m) != nil {
		return json.RawMessage(`{"error":"(hidden)"}`)
	}
	if s, ok := m["Command"].(string); ok {
		if w := strings.Fields(strings.Trim(s, `"`)); len(w) > 1 {
			m["Command"] = w[0] + " (hidden)"
		}
	}
	switch l := m["Labels"].(type) {
	case string: // k=v,k=v as ps prints them
		var parts []string
		for _, p := range strings.Split(l, ",") {
			if n := len(parts); n > 0 && !strings.Contains(p, "=") {
				parts[n-1] += "," + p // a comma inside a value; shortcut: a value part with its own = still splits
				continue
			}
			parts = append(parts, p)
		}
		for i, p := range parts {
			if k, v, _ := strings.Cut(p, "="); sensitive(k, v) {
				parts[i] = k + "=(hidden)"
			}
		}
		m["Labels"] = strings.Join(parts, ",")
	case map[string]any:
		for k, v := range l {
			if sensitive(k, fmt.Sprint(v)) {
				l[k] = "(hidden)"
			}
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return json.RawMessage(`{"error":"(hidden)"}`)
	}
	return b
}

func outputs(c *docker.Client, in *inputs, s snapshot, acts []action) error {
	images := []json.RawMessage{}
	mine := in.mine(s.containers)
	if len(mine) > 0 {
		res, err := read(c, in.cmd(false, in.withServices([]string{"images", "--format=json"})...))
		if err != nil {
			return err
		}
		if images, err = jsonList(res.Stdout); err != nil {
			return fmt.Errorf("read docker compose images: %w", err)
		}
	}
	cts := []json.RawMessage{}
	for _, ct := range mine {
		cts = append(cts, redact(ct.raw))
	}
	if acts == nil {
		acts = []action{}
	}
	all := map[string]any{"containers": cts, "images": images, "actions": acts}
	over := false
	for _, k := range []string{"containers", "images", "actions"} {
		b, err := json.Marshal(all[k])
		if err != nil {
			return fmt.Errorf("encode %s: %w", k, err)
		}
		if len(task.Escape(string(b))) > outMax {
			b, over = nil, true
			task.Warning(fmt.Sprintf("The %s list is over %d KiB, so the %s output is empty: read the file named by the output resultFile", k, outMax>>10, k))
		}
		task.SetOutput(k, string(b))
	}
	if over {
		return infoout.Write("DockerCompose", all, nil)
	}
	return nil
}
