// SPDX-License-Identifier: Apache-2.0

// DockerSwarmService creates, updates or removes a Docker swarm service through the docker CLI. The options
// given are compared with `docker service inspect`; what differs is changed in place with `docker service
// update`, except the mode, which needs the service removed and created again.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textdiff"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

// wait is the pause between checks that a removed service is gone; a variable so tests need not wait.
var wait = time.Second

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

	cur, found, err := inspect(c, in.name)
	if err != nil {
		return err
	}
	rebuilt, changes := false, []string{}
	defer func() {
		task.SetOutput("rebuilt", strconv.FormatBool(rebuilt))
		b, _ := json.Marshal(changes)
		task.SetOutput("changes", string(b))
	}()

	if in.state == "absent" {
		if found {
			if _, err := c.Run(r, "remove the service "+in.name, cmdrun.Cmd{Argv: []string{"service", "rm", "--", in.name}}); err != nil {
				return err
			}
			if in.diff {
				textdiff.Log("service "+in.name, []byte("service "+in.name+"\n"), nil)
			}
		}
		task.SetOutput("swarmService", "")
		return nil
	}
	if err := resolve(c, &in); err != nil {
		return err
	}

	var diffs []item
	var update []string
	if found {
		for _, it := range in.items {
			if it.cur(&cur) == it.want {
				continue
			}
			diffs = append(diffs, it)
			changes = append(changes, it.name)
			var f []string
			if it.update != nil {
				f = it.update(&cur)
			}
			if f == nil {
				rebuilt = true
			}
			update = append(update, f...)
		}
	}
	if (!found || rebuilt) && in.image == "" {
		return fmt.Errorf("the input image is required to create the service %s", in.name)
	}
	for _, f := range update {
		if k, ok := strings.CutPrefix(f, "--env-add="); ok && risky(k) && !rebuilt {
			return fmt.Errorf("the input env changes %s, which cannot be changed in place: its value would pass through the docker CLI's own environment and change the CLI too. Remove the service (state absent) and run again to create it with the new value", k)
		}
	}
	if in.diff {
		before, after := "", describe(in.items, nil, &cur, false)
		if found {
			before, after = describe(in.items, nil, &cur, true), describe(in.items, diffs, &cur, true)
		}
		textdiff.Log("service "+in.name, []byte(before), []byte(after))
	}

	var create cmdrun.Cmd
	if !found || rebuilt { // made first: a rebuild must not remove the service and then fail to create it
		if create, err = createCmd(c, in); err != nil {
			return err
		}
	}
	switch {
	case rebuilt:
		task.Log("The service %s is removed and created again: %s cannot change in place", in.name, strings.Join(changes, ", "))
		if _, err := c.Run(r, "remove the service "+in.name, cmdrun.Cmd{Argv: []string{"service", "rm", "--", in.name}}); err != nil {
			return err
		}
		if err := gone(c, r, in.name); err != nil {
			return err
		}
		fallthrough
	case !found:
		warnArgv(r, in, create.Argv)
		if _, err := c.Run(r, "create the service "+in.name, create); err != nil {
			return err
		}
	case len(update) > 0 || in.force:
		what := "update the service " + in.name
		if len(changes) > 0 {
			what += " (" + strings.Join(changes, ", ") + ")"
		} else {
			what += " (forceUpdate)"
		}
		cmd := updateCmd(in, update, in.force)
		warnArgv(r, in, cmd.Argv)
		if _, err := c.Run(r, what, cmd); err != nil {
			return err
		}
		if r.CheckOnly {
			break
		}
		// Some changes need a second update: a port that shares its target with a removed one.
		now, ok, err := inspect(c, in.name)
		if err != nil || !ok {
			return err
		}
		var more []string
		for _, it := range diffs {
			if it.cur(&now) != it.want {
				more = append(more, it.update(&now)...)
			}
		}
		if len(more) > 0 {
			cmd := updateCmd(in, more, false)
			warnArgv(r, in, cmd.Argv)
			if _, err := c.Run(r, "finish updating the service "+in.name, cmd); err != nil {
				return err
			}
		}
	}
	return output(c, r, in.name, found)
}

// updateCmd is docker service update with these flags. Env values reach the CLI through its environment:
// --env-add=NAME takes NAME's value from there, so no value is on the command line.
func updateCmd(in inputs, flags []string, force bool) cmdrun.Cmd {
	a := []string{"service", "update", "--detach"}
	if in.registryAuth {
		a = append(a, "--with-registry-auth")
	}
	if !in.resolve {
		a = append(a, "--no-resolve-image")
	}
	if force {
		a = append(a, "--force")
	}
	var env []string
	for _, f := range flags {
		if k, ok := strings.CutPrefix(f, "--env-add="); ok {
			env = append(env, k+"="+in.env[k])
		}
	}
	return cmdrun.Cmd{Argv: append(append(a, flags...), "--", in.name), Env: env}
}

// warnArgv logs one warning for each input whose credential is on argv, once per run.
func warnArgv(r *task.Run, in inputs, argv []string) {
	if r.CheckOnly {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(in.argvSecrets)) {
		on := slices.ContainsFunc(argv, func(a string) bool {
			return slices.ContainsFunc(in.argvSecrets[name], func(f string) bool { return strings.HasSuffix(a, "="+f) })
		})
		if on {
			task.Warning(name + ": the value is on the docker command line, where other local users can see it in the process list")
			delete(in.argvSecrets, name)
		}
	}
}

// inspect reads the service named name; one found by an ID or another name counts as missing, so the
// task never changes the wrong one.
func inspect(c *docker.Client, name string) (spec, bool, error) {
	v, found, err := docker.Inspect[struct{ Spec spec }](c, "service", name)
	if err != nil || !found || v.Spec.Name != name {
		return spec{}, false, err
	}
	return v.Spec, true, nil
}

// resolve turns the network names into the IDs the service keeps, checks the secret and config IDs given,
// and with resolveImage reads the digest the image's tag has now in its registry.
func resolve(c *docker.Client, in *inputs) error {
	if i := slices.IndexFunc(in.items, func(it item) bool { return it.name == "image" }); i >= 0 && in.resolve && !strings.Contains(in.image, "@") {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{"buildx", "imagetools", "inspect", "--format", "{{json .Manifest}}", "--", in.image}})
		if err != nil {
			if strings.Contains(res.Stderr, "is not a docker command") || strings.Contains(res.Stderr, "unknown command") {
				return fmt.Errorf("the input resolveImage needs the docker buildx plugin on the agent, to read the digest of %s", in.image)
			}
			return err
		}
		var m struct{ Digest string }
		if json.Unmarshal([]byte(res.Stdout), &m) != nil || !strings.HasPrefix(m.Digest, "sha256:") {
			return fmt.Errorf("docker buildx imagetools inspect gave no digest for %s", in.image)
		}
		// The CLI resolves the tag to the same digest when it sets the image, so compare with it.
		in.items[i].want = normImage(in.image + "@" + m.Digest)
		in.items[i].cur = func(s *spec) string { return normImage(s.cs().Image) }
	}
	for _, k := range slices.Sorted(maps.Keys(in.ids)) {
		kind, name, _ := strings.Cut(k, " ")
		// The ID only: a config's data, base64 in a full inspect, could pass the 1 MiB of output the CLI keeps.
		res, err := c.Read(cmdrun.Cmd{Argv: []string{kind, "inspect", "--format={{.ID}}", "--", name}})
		id := strings.TrimSpace(res.Stdout)
		if err != nil {
			s := strings.ToLower(strings.NewReplacer(`"`, "", "'", "").Replace(res.Stderr))
			if !strings.Contains(s, "no such "+kind) && !strings.Contains(s, kind+" "+strings.ToLower(name)+" not found") {
				return err
			}
			id = ""
		}
		if id == "" && in.ids[k] == "" {
			return fmt.Errorf("the %s %s in %ss does not exist", kind, name, kind)
		}
		if id == "" || in.ids[k] != "" && id != in.ids[k] {
			return fmt.Errorf("the %s %s in %ss has the ID %q, not %s", kind, name, kind, id, in.ids[k])
		}
	}
	if in.nets == nil {
		return nil
	}
	var es []entry
	for _, n := range in.nets {
		v, found, err := docker.Inspect[struct{ Id, Name string }](c, "network", n.name)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the network %s in networks does not exist", n.name)
		}
		es = append(es, netEntry(v.Id, n.aliases, n.opts))
		for k, o := range n.opts {
			if sensitive(k, o) && strings.TrimSpace(o) != "" {
				in.argvSecrets["networks"] = append(in.argvSecrets["networks"], es[len(es)-1].flag)
				break
			}
		}
	}
	in.items = append(in.items, listItem("networks", es, curNets, replaceAll, "--network", "--network-add", "--network-rm"))
	return nil
}

// createCmd is docker service create with every option given; env goes in a file only the agent can read.
func createCmd(c *docker.Client, in inputs) (cmdrun.Cmd, error) {
	a := []string{"service", "create", "--detach"}
	if in.registryAuth {
		a = append(a, "--with-registry-auth")
	}
	a = append(a, "--name="+in.name)
	if !in.resolve {
		a = append(a, "--no-resolve-image")
	}
	for _, it := range in.items {
		a = append(a, it.create...)
	}
	if in.env != nil {
		var b bytes.Buffer
		for _, k := range slices.Sorted(maps.Keys(in.env)) {
			b.WriteString(k + "=" + in.env[k] + "\n")
		}
		file, err := c.TempFile("env", b.Bytes())
		if err != nil {
			return cmdrun.Cmd{}, err
		}
		a = append(a, "--env-file="+file)
	}
	return cmdrun.Cmd{Argv: append(append(a, "--", in.image), in.args...)}, nil
}

// gone waits until a removed service is no longer listed.
func gone(c *docker.Client, r *task.Run, name string) error {
	if r.CheckOnly {
		return nil
	}
	for range 30 {
		if _, found, err := inspect(c, name); err != nil || !found {
			return err
		}
		time.Sleep(wait)
	}
	return fmt.Errorf("the service %s was still there 30 seconds after it was removed", name)
}

// describe writes the options as lines for the diff: the service's values, or the wanted values of the
// items in diffs; with cur false, the wanted values of all items (a new service).
func describe(items, diffs []item, s *spec, cur bool) string {
	var b strings.Builder
	for _, it := range items {
		v := it.want
		if cur && !slices.ContainsFunc(diffs, func(d item) bool { return d.name == it.name }) {
			v = it.cur(s)
		}
		switch it.name { // the service's values may hold a credential no input of this run masks
		case "command", "args", "healthcheck.test", "labels", "containerLabels":
			v = shown(v)
		}
		fmt.Fprintf(&b, "%s: %s\n", it.name, strings.ReplaceAll(v, "\n", "\n  "))
	}
	return b.String()
}

// output sets swarmService to the service as docker service inspect gives it, env values hidden.
func output(c *docker.Client, r *task.Run, name string, found bool) error {
	out := ""
	if r.Changed && !r.CheckOnly || found {
		raw, ok, err := docker.Inspect[json.RawMessage](c, "service", name)
		if err != nil {
			return err
		}
		if ok {
			out = redact(raw)
		}
	}
	if len(task.Escape(out)) > infoout.JSONMax {
		task.Log("The service is %d bytes as JSON, over the %d bytes of an output, so the output swarmService is empty", len(out), infoout.JSONMax)
		out = ""
	}
	task.SetOutput("swarmService", out)
	return nil
}

// redact is the inspect JSON, compact, with what can hold a credential hidden (see clean).
func redact(raw []byte) string {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	clean(v)
	b, _ := json.Marshal(v)
	return string(b)
}

// clean hides, anywhere in v: every driver option value (Options and DriverOpts mappings: log, volume,
// network and IPAM drivers), every Env value, every word of Args (they follow the program), every word
// of Command and Healthcheck Test but a first one that is a plain program name, label values that look
// like credentials or hold a URL user; and it drops the user and query of every other URL.
func clean(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			m, isMap := c.(map[string]any)
			l, isList := c.([]any)
			switch {
			case isMap && (k == "Options" || k == "DriverOpts"):
				for mk := range m {
					m[mk] = "(hidden)"
				}
			case isMap && k == "Labels":
				for mk, mv := range m {
					if s := fmt.Sprint(mv); sensitive(mk, s) || userinfo(s) {
						m[mk] = "(hidden)"
					} else {
						m[mk] = cleanURL(mv)
					}
				}
			case isList && k == "Env":
				for i, e := range l {
					name, _, _ := strings.Cut(fmt.Sprint(e), "=")
					l[i] = name + "=(hidden)"
				}
			case isList && (k == "Args" || k == "Command" || k == "Test"):
				for i, w := range l {
					if s := fmt.Sprint(w); i > 0 || k == "Args" || strings.HasPrefix(s, "-") || sensitive(s, "") || userinfo(s) {
						l[i] = "(hidden)"
					}
				}
			default:
				x[k] = cleanURL(c)
			}
		}
	case []any:
		for i, c := range x {
			x[i] = cleanURL(c)
		}
	}
}

// cleanURL is c without the user and query of a URL it is; any other value is cleaned in place.
func cleanURL(c any) any {
	s, ok := c.(string)
	if !ok {
		clean(c)
		return c
	}
	if !strings.Contains(s, "://") {
		return s
	}
	u, err := url.Parse(s)
	if err != nil {
		if userinfo(s) {
			return "(hidden)"
		}
		return s
	}
	if u.User == nil && u.RawQuery == "" && !u.ForceQuery {
		return s
	}
	u.User, u.RawQuery, u.ForceQuery = nil, "", false
	return u.String()
}
