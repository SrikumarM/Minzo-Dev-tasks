// SPDX-License-Identifier: Apache-2.0

// DockerVolume creates, recreates or removes a Docker volume through the docker CLI.
package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textdiff"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	volumeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{1,254}$`)
	driverName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/@-]{0,254}$`)
)

// volume is what docker volume inspect gives that the task compares.
type volume struct {
	Driver  string
	Options map[string]string
	Labels  map[string]string
}

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	name, err := task.Required("volumeName")
	if err != nil {
		return err
	}
	if !volumeName.MatchString(name) {
		return fmt.Errorf("the input volumeName %q is not valid: use letters, digits and _ . -, at least two, starting with a letter or digit", name)
	}
	state, err := task.Choice("state", "present", "absent")
	if err != nil {
		return err
	}
	if state == "" {
		state = "present"
	}
	driver := task.Input("driver")
	if driver != "" && !driverName.MatchString(driver) {
		return fmt.Errorf("the input driver %q is not a driver name", driver)
	}
	opts, err := pairs("driverOptions")
	if err != nil {
		return err
	}
	onArgv := maskOpts(opts)
	labels, err := pairs("labels")
	if err != nil {
		return err
	}
	labelsOnArgv := maskOpts(labels)
	recreate, err := task.Choice("recreate", "never", "options-changed", "always")
	if err != nil {
		return err
	}
	showDiff, _, err := task.Bool("diff")
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	raw, found, err := docker.Inspect[json.RawMessage](c, "volume", name)
	if err != nil {
		return err
	}
	var cur volume
	if found {
		if err := json.Unmarshal(raw, &cur); err != nil {
			return fmt.Errorf("read the volume %s: %w", name, err)
		}
	}
	want := volume{Driver: driver, Options: opts, Labels: labels}
	if want.Driver == "" {
		want.Driver = "local"
		if found {
			want.Driver = cur.Driver
		}
	}
	create := []string{"volume", "create"}
	if want.Driver != "local" || driver != "" { // a recreate keeps the driver the volume had
		create = append(create, "--driver="+want.Driver)
	}
	for _, k := range slices.Sorted(maps.Keys(opts)) {
		// shortcut: docker volume create takes driver options only as --opt, so a password in one is in the
		// process list while the command runs (masked in the log, hidden in the diff and output, warned of);
		// use a driver's credentials file option instead if that matters.
		create = append(create, "--opt="+k+"="+opts[k])
	}
	runCreate := func(what string) error {
		if onArgv && !r.CheckOnly {
			task.Warning("driverOptions: the value is on the docker command line, where other local users can see it in the process list")
		}
		if labelsOnArgv && !r.CheckOnly {
			task.Warning("labels: the value is on the docker command line, where other local users can see it in the process list")
		}
		_, err := c.Run(r, what, cmdrun.Cmd{Argv: create})
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		create = append(create, "--label="+k+"="+labels[k])
	}
	create = append(create, "--", name)
	remove := cmdrun.Cmd{Argv: []string{"volume", "rm", "--", name}}

	before, after := "", ""
	if found {
		before = describe(cur)
	}
	switch {
	case state == "absent" && found:
		_, err = c.Run(r, "remove the volume "+name, remove)
	case state == "absent":
	case !found:
		after = describe(want)
		err = runCreate("create the volume " + name)
	default:
		after = before
		diffs := differences(cur, driver, opts, labels)
		if recreate == "always" || recreate == "options-changed" && len(diffs) > 0 {
			why := "recreate is always"
			if len(diffs) > 0 {
				why = strings.Join(diffs, ", ")
			}
			after = describe(want)
			if _, err = c.Run(r, "remove the volume "+name+" to recreate it ("+why+")", remove); err == nil {
				err = runCreate("create the volume " + name + " again")
			}
		} else if len(diffs) > 0 {
			task.Warning(fmt.Sprintf("The volume %s differs (%s) but recreate is never, so it is left as it is", name, strings.Join(diffs, ", ")))
		}
	}
	if showDiff {
		textdiff.Log("volume "+name, []byte(before), []byte(after))
	}
	if err != nil {
		return err
	}
	out := ""
	if state == "present" {
		if r.Changed && !r.CheckOnly {
			if raw, found, err = docker.Inspect[json.RawMessage](c, "volume", name); err != nil {
				return err
			}
		}
		if found {
			out = redact(raw)
		}
	}
	task.SetOutput("volume", out)
	return nil
}

var userinfo = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/?#\s]*@`)

// sensitive says whether a driver option looks like a credential (its key or value names a password, token,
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

// maskOpts masks the credential-like option values in the step log: the whole value, and each part of a
// comma list that names one, such as p in o=username=u,password=p. It says whether there was one.
func maskOpts(m map[string]string) bool {
	found := false
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !sensitive(k, m[k]) {
			continue
		}
		found = true
		docker.Secret(m[k])
		for _, part := range strings.Split(m[k], ",") {
			if pk, pv, ok := strings.Cut(part, "="); ok && sensitive(pk, "") {
				docker.Secret(pv)
			}
		}
	}
	return found
}

// hidden is the option value or label as the diff and the output show it.
func hidden(k, v string) string {
	if sensitive(k, v) {
		return "(hidden)"
	}
	return v
}

// redact is the inspect JSON, compact, with every driver option value and the credential-like label values
// hidden: the output is readable by every later step, and a driver's credential can take any form.
func redact(raw json.RawMessage) string {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return ""
	}
	var opts, labels map[string]string
	if json.Unmarshal(m["Options"], &opts) == nil && opts != nil {
		for k := range opts {
			opts[k] = "(hidden)"
		}
		m["Options"], _ = json.Marshal(opts)
	}
	if json.Unmarshal(m["Labels"], &labels) == nil && labels != nil {
		for k, v := range labels {
			labels[k] = hidden(k, v)
		}
		m["Labels"], _ = json.Marshal(labels)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return ""
	}
	return string(b)
}

// sameDriver compares driver names; Docker reports a plugin driver given as vieux/sshfs as vieux/sshfs:latest.
func sameDriver(a, b string) bool { return a == b || a+":latest" == b || a == b+":latest" }

// differences lists what the existing volume has other than the inputs given.
func differences(cur volume, driver string, opts, labels map[string]string) []string {
	var d []string
	if driver != "" && !sameDriver(cur.Driver, driver) {
		d = append(d, fmt.Sprintf("driver %s, not %s", cur.Driver, driver))
	}
	for _, m := range []struct {
		what      string
		want, has map[string]string
	}{{"option", opts, cur.Options}, {"label", labels, cur.Labels}} {
		for _, k := range slices.Sorted(maps.Keys(m.want)) {
			if v, ok := m.has[k]; !ok || v != m.want[k] {
				d = append(d, m.what+" "+k)
			}
		}
	}
	return d
}

// describe is a volume as text lines, for the diff.
func describe(v volume) string {
	s := "driver " + v.Driver + "\n"
	for _, k := range slices.Sorted(maps.Keys(v.Options)) {
		s += "option " + k + "=" + hidden(k, v.Options[k]) + "\n"
	}
	for _, k := range slices.Sorted(maps.Keys(v.Labels)) {
		s += "label " + k + "=" + hidden(k, v.Labels[k]) + "\n"
	}
	return s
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
