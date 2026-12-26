// SPDX-License-Identifier: Apache-2.0

// DockerStack deploys or removes a Docker swarm stack through the docker CLI.
//
// Change detection: `docker stack deploy` updates every service of the stack on each run, even when
// nothing differs, and its progress text says "Updating service" either way. So a real run reads the
// stack's objects before and after the deploy: the services (by the stack's namespace label) with the
// Spec of each from `docker service inspect`, and the networks, secrets and configs with their IDs. A
// service whose ID or Spec differs was created, updated or removed; Version, UpdatedAt and the replica
// counts of `docker stack services` are not compared, as they move on their own. A check-only run
// cannot deploy, so it reads the final compose model from `docker stack config` and compares each
// service's image and replica count with the running stack (see plan).
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/yamlite"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

// stackName is what swarm takes as a service name part: the stack name starts every service name.
var stackName = regexp.MustCompile(`^[A-Za-z0-9](?:[-_]*[A-Za-z0-9]+)*$`)

// sleep waits between absent retries; tests replace it.
var sleep = time.Sleep

const namespace = "com.docker.stack.namespace"

type inputs struct {
	name, state, resolve, definition string
	files                            []string
	prune, auth, detach              bool
	retries, interval                int
}

// object is what the task keeps of `docker <service|secret|config> inspect`; a network keeps its ID only.
type object struct {
	ID   string
	Spec json.RawMessage
}

// snapshot is the stack's swarm objects: services by name, and networks, secrets and configs by
// "kind name". A service's Spec holds env values, so no Spec is ever logged or put in an output; a secret's
// or config's Spec is its labels only.
type snapshot struct {
	services map[string]object
	others   map[string]object
}

func (s snapshot) empty() bool { return len(s.services)+len(s.others) == 0 }

// action is one thing the deploy or removal did (or would do), as in the actions output.
type action struct {
	What   string `json:"what"`
	ID     string `json:"id"`
	Status string `json:"status"`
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
		in.files = append(in.files, p)
	}

	before, err := snap(c, in.name)
	if err != nil {
		return err
	}
	var acts []action
	specDiff := map[string][]string{}
	switch {
	case in.state == "absent" && before.empty():
	case in.state == "absent" && r.CheckOnly:
		acts, _ = diff(before, snapshot{})
		_, err = c.Run(r, "remove the stack "+in.name, rmCmd(in.name))
	case in.state == "absent":
		if err = in.remove(c, r); err == nil {
			acts, specDiff, err = changes(c, in.name, before)
		}
	case r.CheckOnly:
		if acts, err = in.plan(c, before); err == nil {
			for _, a := range acts {
				if err = r.Change("deploy the stack "+in.name+": the "+a.What+" "+a.ID+" would be "+a.Status, nil); err != nil {
					break
				}
			}
		}
	default:
		if _, err = c.Run(r, "deploy the stack "+in.name, in.deploy()); err == nil {
			if acts, specDiff, err = changes(c, in.name, before); err == nil && len(acts) == 0 {
				task.Log("docker stack deploy changed no service, network, secret or config")
			}
		}
	}
	if err != nil {
		return err
	}
	if !r.CheckOnly {
		r.Changed = len(acts) > 0
	}
	if acts == nil {
		acts = []action{}
	}
	setJSON("actions", acts)
	setJSON("stackSpecDiff", specDiff)
	return nil
}

// setJSON sets an output to v as JSON, or to empty with a warning when it is too big for an output.
func setJSON(name string, v any) {
	b, _ := json.Marshal(v)
	if len(task.Escape(string(b))) > infoout.JSONMax {
		task.Warning(fmt.Sprintf("The %s output is over %d KiB, so it is empty", name, infoout.JSONMax>>10))
		b = nil
	}
	task.SetOutput(name, string(b))
}

// readInputs reads and checks every input, before any command runs.
func readInputs() (*inputs, error) {
	in := &inputs{}
	var err error
	if in.name, err = task.Required("name"); err != nil {
		return nil, err
	}
	if len(in.name) > 63 || !stackName.MatchString(in.name) {
		return nil, fmt.Errorf("the input name %q is not a stack name: use up to 63 letters, digits, - and _, starting and ending with a letter or digit", in.name)
	}
	if in.state, err = task.Choice("state", "present", "absent"); err != nil {
		return nil, err
	}
	if in.state == "" {
		in.state = "present"
	}
	// Not task.Input: trimming would take the indent off the first YAML line.
	if in.definition = os.Getenv("INPUT_DEFINITION"); strings.TrimSpace(in.definition) == "" {
		in.definition = ""
	}
	if strings.ContainsRune(in.definition, 0) {
		return nil, errors.New("the input definition holds a NUL byte")
	}
	for _, l := range strings.Split(task.Input("composeFiles"), "\n") {
		if l = strings.TrimSpace(l); l == "" {
			continue
		}
		switch {
		case strings.ContainsFunc(l, func(r rune) bool { return r < ' ' || r == 0x7f }):
			return nil, errors.New("the input composeFiles holds a control character")
		case strings.HasPrefix(l, "-"):
			return nil, fmt.Errorf("the input composeFiles: the path %q starts with -", l)
		}
		if in.state == "present" { // absent needs no file: the stack is found by its name
			if fi, err := os.Stat(l); err != nil || !fi.Mode().IsRegular() {
				return nil, fmt.Errorf("the input composeFiles: %q is not an existing file", l)
			}
		}
		in.files = append(in.files, l)
	}
	if in.state == "present" && len(in.files) == 0 && in.definition == "" {
		return nil, errors.New("the input composeFiles or definition is required with state present")
	}
	for _, b := range []struct {
		name string
		def  bool
		v    *bool
	}{{"prune", false, &in.prune}, {"withRegistryAuth", false, &in.auth}, {"detach", true, &in.detach}} {
		v, set, err := task.Bool(b.name)
		if err != nil {
			return nil, err
		}
		*b.v = v || !set && b.def
	}
	if in.resolve, err = task.Choice("resolveImage", "always", "changed", "never"); err != nil {
		return nil, err
	}
	for _, n := range []struct {
		name     string
		def, max int
		v        *int
	}{{"absentRetries", 0, 1000, &in.retries}, {"absentRetriesInterval", 1, 3600, &in.interval}} {
		if *n.v, err = task.Int(n.name, n.def); err != nil {
			return nil, err
		}
		if *n.v < 0 || *n.v > n.max {
			return nil, fmt.Errorf("the input %s is %d, not 0 to %d", n.name, *n.v, n.max)
		}
	}
	return in, nil
}

func (in *inputs) fileArgs(a []string) []string {
	for _, f := range in.files {
		a = append(a, "--compose-file="+f)
	}
	return a
}

// deploy is the stack deploy command.
func (in *inputs) deploy() cmdrun.Cmd {
	a := in.fileArgs([]string{"stack", "deploy"})
	if in.prune {
		a = append(a, "--prune")
	}
	if in.auth {
		a = append(a, "--with-registry-auth")
	}
	if in.resolve != "" {
		a = append(a, "--resolve-image="+in.resolve)
	}
	if !in.detach { // only when asked: CLIs before 26.0 have no --detach
		a = append(a, "--detach=false")
	}
	return cmdrun.Cmd{Argv: append(a, "--", in.name)}
}

func rmCmd(name string) cmdrun.Cmd { return cmdrun.Cmd{Argv: []string{"stack", "rm", "--", name}} }

// remove runs stack rm, and with absentRetries again until nothing of the stack is left.
func (in *inputs) remove(c *docker.Client, r *task.Run) error {
	for try := 0; ; try++ {
		res, err := c.Run(r, "remove the stack "+in.name, rmCmd(in.name))
		if err != nil && pendingOnly(res.Stderr, in.name) {
			task.Log("Swarm is already removing the networks of the stack %s: they stay listed until their tasks are gone", in.name)
			err = nil
		}
		if in.retries == 0 {
			return err
		}
		s, serr := snap(c, in.name)
		if serr != nil {
			return serr
		}
		if s.empty() {
			return nil
		}
		if try == in.retries {
			left := slices.Sorted(maps.Keys(s.others))
			for _, n := range slices.Sorted(maps.Keys(s.services)) {
				left = append(left, "service "+n)
			}
			msg := fmt.Sprintf("the stack %s still has %s after %d retries", in.name, strings.Join(left, ", "), in.retries)
			if err != nil {
				return fmt.Errorf("%s: %w", msg, err)
			}
			return errors.New(msg)
		}
		sleep(time.Duration(in.interval) * time.Second)
	}
}

// pendingNet is how stack rm reports a network that swarm is already removing: the network is still
// listed, but removing it again says not found. The CLI writes these messages with no newline between.
var pendingNet = regexp.MustCompile(`Failed to remove network \S+: (?:Error response from daemon: )?network \S+ not found`)

// pendingOnly says whether every failure stack rm reported is a network swarm is already removing.
func pendingOnly(stderr, name string) bool {
	rest := pendingNet.ReplaceAllString(stderr, "")
	rest = strings.ReplaceAll(rest, "Failed to remove some resources from stack: "+name, "")
	return pendingNet.MatchString(stderr) && strings.TrimSpace(rest) == ""
}

// snap reads the stack's objects by its namespace label.
func snap(c *docker.Client, name string) (snapshot, error) {
	s := snapshot{services: map[string]object{}, others: map[string]object{}}
	for _, kind := range []string{"service", "network", "secret", "config"} {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{kind, "ls", "--filter=label=" + namespace + "=" + name, "--format={{.ID}} {{.Name}}"}})
		if err != nil {
			return s, err
		}
		for _, l := range strings.Split(res.Stdout, "\n") {
			id, n, ok := strings.Cut(strings.TrimSpace(l), " ")
			if !ok {
				continue
			}
			o, found := object{ID: id}, true
			if kind == "service" {
				o, found, err = docker.Inspect[object](c, kind, id)
			} else if kind != "network" { // a deploy updates a secret's or config's labels in place
				o, found, err = labels(c, kind, id)
			}
			if err != nil {
				return s, err
			}
			switch {
			case !found: // removed since the list was read
			case kind == "service":
				s.services[n] = o
			default:
				s.others[kind+" "+n] = o
			}
		}
	}
	return s, nil
}

// labels reads a secret's or config's ID, with its labels as the Spec: a config's data, base64 in a full
// inspect, could pass the 1 MiB of output the CLI keeps, and only labels change in place.
func labels(c *docker.Client, kind, id string) (object, bool, error) {
	var o object
	res, err := c.Read(cmdrun.Cmd{Argv: []string{kind, "inspect", `--format={"ID":{{json .ID}},"Spec":{{json .Spec.Labels}}}`, "--", id}})
	if err != nil {
		s := strings.ToLower(res.Stderr)
		if strings.Contains(s, "no such "+kind) || strings.Contains(s, kind+" "+strings.ToLower(id)+" not found") {
			return o, false, nil // removed since the list was read
		}
		return o, false, err
	}
	if err := json.Unmarshal([]byte(res.Stdout), &o); err != nil || o.ID == "" {
		return o, false, fmt.Errorf("docker %s inspect %s gave no JSON object (%v)", kind, id, err)
	}
	return o, true, nil
}

// changes reads the stack again and lists what differs from before.
func changes(c *docker.Client, name string, before snapshot) ([]action, map[string][]string, error) {
	after, err := snap(c, name)
	if err != nil {
		return nil, nil, err
	}
	acts, specDiff := diff(before, after)
	return acts, specDiff, nil
}

// diff is what changed between two snapshots, and for each updated service the paths of the spec
// fields that differ (never their values: the spec holds env values).
func diff(before, after snapshot) ([]action, map[string][]string) {
	var acts []action
	specDiff := map[string][]string{}
	for _, m := range []struct {
		before, after map[string]object
		service       bool
	}{{before.services, after.services, true}, {before.others, after.others, false}} {
		for _, k := range slices.Sorted(maps.Keys(m.after)) {
			kind, n := "service", k
			if !m.service {
				kind, n, _ = strings.Cut(k, " ")
			}
			b, ok := m.before[k]
			a := m.after[k]
			switch {
			case !ok:
				acts = append(acts, action{kind, n, "created"})
			case b.ID != a.ID:
				acts = append(acts, action{kind, n, "recreated"})
			case !bytes.Equal(b.Spec, a.Spec):
				acts = append(acts, action{kind, n, "updated"})
				if m.service {
					var bv, av any
					json.Unmarshal(b.Spec, &bv)
					json.Unmarshal(a.Spec, &av)
					specDiff[n] = fieldPaths("", bv, av, nil)
				}
			}
		}
		for _, k := range slices.Sorted(maps.Keys(m.before)) {
			if _, ok := m.after[k]; !ok {
				kind, n := "service", k
				if !m.service {
					kind, n, _ = strings.Cut(k, " ")
				}
				acts = append(acts, action{kind, n, "removed"})
			}
		}
	}
	return acts, specDiff
}

// fieldPaths adds the dotted paths under which two decoded JSON values differ; lists count as one field.
func fieldPaths(prefix string, a, b any, out []string) []string {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if !aok || !bok {
		if !reflect.DeepEqual(a, b) {
			out = append(out, prefix)
		}
		return out
	}
	keys := maps.Clone(am)
	maps.Copy(keys, bm)
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		p := k
		if prefix != "" {
			p = prefix + "." + k
		}
		out = fieldPaths(p, am[k], bm[k], out)
	}
	return out
}

// plan is what a deploy would do, for a check-only run. It compares the services of the final compose
// model (`docker stack config`) with the running ones by name, image and replica count only; any other
// difference (env, ports, networks, secrets, configs) shows only in a real run, which a warning says.
func (in *inputs) plan(c *docker.Client, before snapshot) ([]action, error) {
	res, err := c.Read(cmdrun.Cmd{Argv: in.fileArgs([]string{"stack", "config"})})
	var want map[string]any
	switch {
	case err == nil:
		want, err = configServices(res.Stdout)
	case !oldCLI(res.Stderr):
		return nil, err // a compose file the CLI refuses fails the check as it would fail the deploy
	}
	if err != nil {
		task.Warning("The check cannot read the stack's compose model (" + err.Error() + "), so it cannot compare the services: a real run deploys the stack")
		return []action{{"stack", in.name, "deployed"}}, nil
	}
	var acts []action
	for _, svc := range slices.Sorted(maps.Keys(want)) {
		full := in.name + "_" + svc
		cur, ok := before.services[full]
		if !ok {
			acts = append(acts, action{"service", full, "created"})
		} else if why := differs(want[svc], cur.Spec); why != "" {
			acts = append(acts, action{"service", full, "updated (" + why + ")"})
		}
	}
	if in.prune {
		for _, n := range slices.Sorted(maps.Keys(before.services)) {
			if svc, ok := strings.CutPrefix(n, in.name+"_"); !ok || want[svc] == nil {
				acts = append(acts, action{"service", n, "removed"})
			}
		}
	}
	if len(acts) == 0 && !before.empty() {
		task.Warning("The check compared only the services' names, images and replica counts, and those match: other differences show only in a real run")
	}
	return acts, nil
}

// oldCLI says whether stderr is from an older docker CLI without `docker stack config`.
func oldCLI(stderr string) bool {
	s := strings.ToLower(stderr)
	return strings.Contains(s, "is not a docker command") || strings.Contains(s, "unknown command") || strings.Contains(s, "unknown flag: --compose-file")
}

// configServices reads the services mapping of `docker stack config` output.
func configServices(out string) (map[string]any, error) {
	v, err := yamlite.Parse([]byte(out))
	if err != nil { // only the line: the parser quotes the text, which can be an env value
		line := 0
		if e, ok := err.(*yamlite.Error); ok {
			line = e.Line
		}
		return nil, fmt.Errorf("docker stack config output is YAML this task cannot read (line %d)", line)
	}
	top, _ := v.(map[string]any)
	svcs, _ := top["services"].(map[string]any)
	if len(svcs) == 0 {
		return nil, errors.New("docker stack config gave no services")
	}
	for k, s := range svcs {
		if _, ok := s.(map[string]any); !ok {
			return nil, fmt.Errorf("docker stack config: the service %s is not a mapping", k)
		}
	}
	return svcs, nil
}

// differs says how a compose service differs from a running service's spec, or "" when its image and
// replica count match.
func differs(svc any, spec json.RawMessage) string {
	m := svc.(map[string]any)
	var cur struct {
		Labels map[string]string
		Mode   struct{ Replicated *struct{ Replicas *uint64 } }
	}
	if json.Unmarshal(spec, &cur) != nil {
		return "its spec cannot be read"
	}
	if img, _ := m["image"].(string); img != cur.Labels["com.docker.stack.image"] {
		return "image"
	}
	deploy, _ := m["deploy"].(map[string]any)
	mode, _ := deploy["mode"].(string)
	if mode != "" && mode != "replicated" {
		return "" // global and job services have no replica count to compare
	}
	want := uint64(1)
	if n, ok := deploy["replicas"].(int64); ok && n >= 0 {
		want = uint64(n)
	}
	if cur.Mode.Replicated == nil {
		return "mode"
	}
	if r := cur.Mode.Replicated.Replicas; r == nil || *r != want {
		return "replicas " + strconv.FormatUint(want, 10)
	}
	return ""
}
