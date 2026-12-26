// SPDX-License-Identifier: Apache-2.0

// DockerPlugin installs, configures, enables, disables or removes a Docker managed plugin through the docker CLI.
package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textdiff"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	pluginRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@-]{0,254}$`)
	envKey    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// plugin is what docker plugin inspect gives that the task compares.
type plugin struct {
	ID       string `json:"Id"`
	Name     string
	Enabled  bool
	Settings struct{ Env []string }
}

type inputs struct {
	remote, local, alias, state string
	opts                        map[string]string
	forceRemove, grant, diff    bool
	enableTimeout               int
}

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	in, err := read()
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	raw, found, err := docker.Inspect[json.RawMessage](c, "plugin", in.local)
	if err != nil {
		return err
	}
	var cur plugin
	if found {
		if err := json.Unmarshal(raw, &cur); err != nil {
			return fmt.Errorf("read the plugin %s: %w", in.local, err)
		}
		// inspect also takes an ID prefix: that is another plugin, not this one
		if cur.Name != familiar(in.local) && strings.HasPrefix(cur.ID, in.local) {
			found, cur = false, plugin{}
		}
	}
	before, after := "", ""
	if found {
		// Only the settings given: one set by hand may be a credential, such as a cloud secret key.
		given := map[string]string{}
		for k, v := range env(cur) {
			if _, ok := in.opts[k]; ok {
				given[k] = v
			}
		}
		before = describe(cur.Enabled, given)
	}
	name := in.local
	// warnArgv warns when a credential-like setting of keys goes on the command line of a command that runs.
	warnArgv := func(keys []string) {
		for _, k := range keys {
			if sensitive(k, in.opts[k]) && !r.CheckOnly {
				task.Warning("pluginOptions: the value is on the docker command line, where other local users can see it in the process list")
				return
			}
		}
	}
	set := func() error { // the options that differ; a plugin must be disabled for them
		diff := differences(env(cur), in.opts)
		if len(diff) == 0 {
			return nil
		}
		argv := []string{"plugin", "set", "--", name}
		for _, k := range diff {
			argv = append(argv, k+"="+in.opts[k])
		}
		warnArgv(diff)
		_, err := c.Run(r, "set "+strings.Join(diff, ", ")+" on the plugin "+name, cmdrun.Cmd{Argv: argv})
		return err
	}
	enable := func() error {
		argv := []string{"plugin", "enable"}
		if in.enableTimeout > 0 {
			argv = append(argv, "--timeout="+strconv.Itoa(in.enableTimeout))
		}
		_, err := c.Run(r, "enable the plugin "+name, cmdrun.Cmd{Argv: append(argv, "--", name)})
		return err
	}
	disable := func() error {
		_, err := c.Run(r, "disable the plugin "+name, cmdrun.Cmd{Argv: []string{"plugin", "disable", "--", name}})
		return err
	}

	switch {
	case in.state == "absent" && found:
		if cur.Enabled && !in.forceRemove {
			return fmt.Errorf("the plugin %s is enabled: set forceRemove true to remove it anyway, or disable it first", name)
		}
		argv := []string{"plugin", "rm"}
		if in.forceRemove {
			argv = append(argv, "--force")
		}
		_, err = c.Run(r, "remove the plugin "+name, cmdrun.Cmd{Argv: append(argv, "--", name)})
	case in.state == "absent":
	case in.state == "disable" && !found:
		return fmt.Errorf("the plugin %s is not installed, so it cannot be disabled", name)
	case !found:
		after = describe(in.state == "enable", in.opts)
		// Installed disabled, so that enable below honours enableTimeout and present leaves it disabled.
		argv := []string{"plugin", "install", "--disable"}
		if in.alias != "" {
			argv = append(argv, "--alias="+in.alias)
		}
		if in.grant {
			argv = append(argv, "--grant-all-permissions")
		}
		argv = append(argv, "--", in.remote)
		for _, k := range slices.Sorted(maps.Keys(in.opts)) {
			argv = append(argv, k+"="+in.opts[k])
		}
		warnArgv(slices.Collect(maps.Keys(in.opts)))
		if _, err = c.Run(r, "install the plugin "+in.remote, cmdrun.Cmd{Argv: argv}); err != nil && !in.grant {
			err = fmt.Errorf("%w (if the plugin asks for permissions, set grantAllPermissions true to grant them)", err)
		}
		if err == nil && in.state == "enable" {
			err = enable()
		}
	default:
		enabled := cur.Enabled
		if in.state == "enable" {
			enabled = true
		} else if in.state == "disable" {
			enabled = false
		}
		after = describe(enabled, in.opts)
		differs := len(differences(env(cur), in.opts)) > 0
		if cur.Enabled && (differs || !enabled) {
			err = disable()
		}
		if err == nil {
			err = set()
			if err != nil && cur.Enabled && enabled {
				// put it back as it was
				if e := enable(); e != nil {
					err = fmt.Errorf("%w; enabling it again failed too: %v", err, e)
				}
			}
		}
		if err == nil && enabled && (!cur.Enabled || differs) {
			err = enable()
		}
	}
	if in.diff {
		textdiff.Log("plugin "+name, []byte(before), []byte(after))
	}
	if err != nil {
		return err
	}
	out := ""
	if in.state != "absent" {
		if r.Changed && !r.CheckOnly {
			if raw, found, err = docker.Inspect[json.RawMessage](c, "plugin", name); err != nil {
				return err
			}
		}
		if found {
			out = redact(raw)
		}
	}
	if len(task.Escape(out)) > infoout.JSONMax {
		task.Log("The plugin is %d bytes as JSON, over the %d bytes of an output, so the output plugin is empty", len(out), infoout.JSONMax)
		out = ""
	}
	task.SetOutput("plugin", out)
	return nil
}

// redact is the inspect JSON, compact, with the values of the plugin's env settings and its args hidden:
// one set by hand may be a credential, such as a cloud secret key, and an output is not masked.
func redact(raw []byte) string {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	st, _ := v["Settings"].(map[string]any)
	env, _ := st["Env"].([]any)
	for i, e := range env {
		k, _, _ := strings.Cut(fmt.Sprint(e), "=")
		env[i] = k + "=(hidden)"
	}
	args, _ := st["Args"].([]any)
	for i := range args {
		args[i] = "(hidden)"
	}
	b, _ := json.Marshal(v)
	return string(b)
}

var userinfo = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/?#\s]*@`)

// sensitive says whether a setting looks like a credential (its name or value names a password, token,
// secret, key or auth, or holds a URL with a user part), as DockerContainer judges it.
func sensitive(k, v string) bool {
	s := strings.ToLower(k + "=" + v)
	for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return userinfo.MatchString(s)
}

// familiar is the name docker shows for a plugin reference: without docker.io/ and library/, with :latest
// when it has no tag or digest.
func familiar(ref string) string {
	ref = strings.TrimPrefix(strings.TrimPrefix(ref, "docker.io/"), "library/")
	last := ref[strings.LastIndex(ref, "/")+1:]
	if !strings.ContainsAny(last, ":@") {
		ref += ":latest"
	}
	return ref
}

// env is the plugin's environment settings as a map.
func env(p plugin) map[string]string {
	m := map[string]string{}
	for _, e := range p.Settings.Env {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return m
}

// differences lists the option keys whose value the plugin does not have, sorted.
func differences(has, want map[string]string) []string {
	var d []string
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if v, ok := has[k]; !ok || v != want[k] {
			d = append(d, k)
		}
	}
	return d
}

// describe is a plugin's state as text lines, for the diff.
func describe(enabled bool, env map[string]string) string {
	s := "enabled " + strconv.FormatBool(enabled) + "\n"
	for _, k := range slices.Sorted(maps.Keys(env)) {
		v := env[k]
		if sensitive(k, v) {
			v = "(hidden)"
		}
		s += "env " + k + "=" + v + "\n"
	}
	return s
}

// read reads and checks the task's own inputs; docker.Open checks the daemon inputs.
func read() (inputs, error) {
	var in inputs
	var err error
	if in.remote, err = task.Required("pluginName"); err != nil {
		return in, err
	}
	if !pluginRef.MatchString(in.remote) {
		return in, fmt.Errorf("the input pluginName %q is not a plugin reference such as vieux/sshfs:latest", in.remote)
	}
	in.alias = task.Input("alias")
	if in.alias != "" && (!pluginRef.MatchString(in.alias) || strings.Contains(in.alias, "@")) {
		return in, fmt.Errorf("the input alias %q is not a plugin name", in.alias)
	}
	in.local = in.remote
	if in.alias != "" {
		in.local = in.alias
	} else if strings.Contains(in.remote, "@") { // the daemon finds no plugin by a digest
		return in, fmt.Errorf("the input pluginName %q is a digest reference: give an alias too, to find the plugin by on later runs", in.remote)
	}
	if in.state, err = task.Choice("state", "present", "absent", "enable", "disable"); err != nil {
		return in, err
	}
	if in.state == "" {
		in.state = "present"
	}
	if in.opts, err = pairs("pluginOptions"); err != nil {
		return in, err
	}
	for _, k := range slices.Sorted(maps.Keys(in.opts)) {
		if !envKey.MatchString(k) {
			return in, fmt.Errorf("the input pluginOptions key %q is not a setting name: only environment settings (NAME=value) are supported, not mounts, devices or args", k)
		}
		if !utf8.ValidString(in.opts[k]) {
			return in, fmt.Errorf("the input pluginOptions sets %s to a value that is not valid UTF-8", k)
		}
		if sensitive(k, in.opts[k]) {
			docker.Secret(in.opts[k])
		}
	}
	for _, b := range []struct {
		name string
		v    *bool
	}{{"forceRemove", &in.forceRemove}, {"grantAllPermissions", &in.grant}, {"diff", &in.diff}} {
		if *b.v, _, err = task.Bool(b.name); err != nil {
			return in, err
		}
	}
	if in.enableTimeout, err = task.Int("enableTimeout", 0); err != nil {
		return in, err
	}
	if in.enableTimeout < 0 || in.enableTimeout > 86400 {
		return in, fmt.Errorf("the input enableTimeout is %d, not 0 to 86400 seconds", in.enableTimeout)
	}
	return in, nil
}

// pairs reads a multiLine input of key=value lines. Not task.List: a value may hold commas.
func pairs(name string) (map[string]string, error) {
	m := map[string]string{}
	for n, line := range strings.Split(task.Input(name), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		switch {
		case !ok || k == "":
			return nil, fmt.Errorf("the input %s line %d needs the form key=value", name, n+1)
		case strings.ContainsFunc(line, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }):
			return nil, fmt.Errorf("the input %s line %d holds a control character", name, n+1)
		case strings.HasPrefix(k, "-"):
			return nil, fmt.Errorf("the input %s line %d: the key %q starts with -", name, n+1, k)
		}
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("the input %s gives the key %s twice", name, k)
		}
		m[k] = v
	}
	return m, nil
}
