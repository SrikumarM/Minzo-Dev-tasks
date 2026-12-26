// SPDX-License-Identifier: Apache-2.0

// HelmPlugin installs, updates or removes a helm plugin of the agent's user, changing only what differs.
package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	pluginName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	version    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,99}$`)
)

type plugin struct{ Name, Version string }

func control(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// run does the task; exec nil is the real helm.
func run(r *task.Run, exec kube.ExecFunc) error {
	state, err := task.Choice("state", "present", "absent", "latest")
	if err != nil {
		return err
	}
	if state == "" {
		state = "present"
	}
	name, path, ver := task.Input("pluginName"), task.Input("pluginPath"), task.Input("pluginVersion")
	if name != "" && !pluginName.MatchString(name) {
		return fmt.Errorf("the input pluginName %q is not a plugin name: letters, digits, _ . -, at most 100", name)
	}
	if ver != "" && !version.MatchString(ver) {
		return fmt.Errorf("the input pluginVersion %q is not a version such as 3.9.11 or v3.9.11", ver)
	}
	verify, verifySet, err := task.Bool("verify")
	if err != nil {
		return err
	}
	verify = verify || !verifySet // the default; the agent fills it in, so it says nothing for absent and latest
	keyring := task.Input("keyring")
	if keyring != "" {
		if fi, err := os.Stat(keyring); control(keyring) || err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("the input keyring %q is not a file on this machine", keyring)
		}
	}
	local := false
	switch {
	case state != "present" && name == "":
		return fmt.Errorf("the input pluginName is required when state is %s", state)
	case state != "present" && keyring != "":
		return errors.New("the input keyring applies only when state is present")
	case state == "present" && path == "":
		return errors.New("the input pluginPath is required when state is present")
	case path == "":
	case strings.Contains(path, "://"):
		u, err := url.Parse(path)
		if err == nil && u.User != nil || err != nil && strings.Contains(path, "@") { // first, so a password is not in the other message
			return errors.New("the input pluginPath holds a user name or password, which would show on the command line")
		}
		if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" || control(path) || strings.Contains(path, " ") {
			return fmt.Errorf("the input pluginPath %q must be an https URL or an absolute path on the agent", path)
		}
		// Over plain http anyone on the way can swap the plugin, whose hook then runs here; helm 3 checks no signature.
		if ip := net.ParseIP(u.Hostname()); state == "present" && u.Scheme == "http" && !strings.EqualFold(u.Hostname(), "localhost") && (ip == nil || !ip.IsLoopback()) {
			return fmt.Errorf("the input pluginPath %q is a plain http URL: use https (http only to this machine, such as http://localhost)", path)
		}
		if state == "present" && ver != "" && name == "" {
			return errors.New("the input pluginVersion with a URL needs pluginName, so the installed version can be checked")
		}
	default:
		// helm installs only a folder from a local path: an archive file fails, so refuse it before checkOnly says "Would install".
		if fi, err := os.Stat(path); control(path) || !filepath.IsAbs(path) || err != nil || !fi.IsDir() {
			return fmt.Errorf("the input pluginPath %q must be an https URL or the absolute path of a plugin folder on the agent", path)
		}
		local = true
	}

	c, err := kube.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	list, err := plugins(c)
	if err != nil {
		return err
	}
	if name == "" && local {
		name, _ = manifest(path)
	}
	have := find(list, name)

	switch state {
	case "absent":
		if have == nil {
			return nil
		}
		_, err = c.HelmRun(r, "remove the helm plugin "+name+" "+have.Version, cmdrun.Cmd{Argv: []string{"plugin", "uninstall", name}})
		return err
	case "latest":
		if have == nil {
			return fmt.Errorf("the helm plugin %s is not installed: state latest updates an installed plugin; use present with pluginPath to install it", name)
		}
		if _, err = c.HelmRun(r, "update the helm plugin "+name+" from "+have.Version, cmdrun.Cmd{Argv: []string{"plugin", "update", name}}); err != nil || r.CheckOnly {
			return err
		}
		list, err := plugins(c)
		if err != nil {
			return err
		}
		if now := find(list, name); now != nil && now.Version == have.Version {
			r.Changed = false // the only change of the run, and it changed nothing
			task.Log("The helm plugin %s %s is already the latest", name, have.Version)
		}
		return nil
	}
	if have != nil {
		if ver != "" && trimV(ver) != trimV(have.Version) {
			return fmt.Errorf("the helm plugin %s %s is installed, not %s: remove it first with state absent, or use state latest", name, have.Version, ver)
		}
		return nil
	}
	argv := []string{"plugin", "install", path}
	if ver != "" {
		argv = append(argv, "--version="+ver)
	}
	// helm 4 checks signatures by default and helm 3 has neither flag, so only these need the version.
	if !verify || keyring != "" {
		major, err := helmMajor(c)
		if err != nil {
			return err
		}
		switch {
		case major < 4 && keyring != "":
			return errors.New("the input keyring needs helm 4 or later: helm 3 does not check plugin signatures")
		case major >= 4 && !verify:
			argv = append(argv, "--verify=false")
		}
		if major >= 4 && keyring != "" {
			argv = append(argv, "--keyring="+keyring)
		}
	}
	what := "install the helm plugin " + name + " from " + path
	if name == "" {
		what = "install the helm plugin from " + path
	}
	res, err := c.HelmRun(r, what, cmdrun.Cmd{Argv: argv})
	if err != nil && strings.Contains(res.Stderr, "plugin already exists") {
		r.Changed = false // the list could not tell; helm refused to install it twice
		task.Log("The helm plugin from %s is already installed", path)
		if name != "" {
			task.Warning("helm plugin list has no plugin " + name + ", but the plugin from " + path + " is installed: check pluginName")
		}
		return nil
	}
	return err
}

func trimV(s string) string { return strings.TrimPrefix(s, "v") }

func find(list []plugin, name string) *plugin {
	for i := range list {
		if name != "" && list[i].Name == name {
			return &list[i]
		}
	}
	return nil
}

// manifest reads name and version from the plugin.yaml of a local plugin folder; empty when there is none.
func manifest(dir string) (name, ver string) {
	b, err := os.ReadFile(filepath.Join(dir, "plugin.yaml"))
	if err != nil {
		return "", ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), ":")
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch {
		case !ok:
		case k == "name":
			name = v
		case k == "version":
			ver = v
		}
	}
	if !pluginName.MatchString(name) {
		name = ""
	}
	return name, ver
}

// helmMajor is helm's major version, from helm version --short (v3.16.4+g...).
func helmMajor(c *kube.Client) (int, error) {
	res, err := c.Helm(cmdrun.Cmd{Argv: []string{"version", "--short"}})
	if err != nil {
		return 0, err
	}
	var major int
	if _, err := fmt.Sscanf(strings.TrimSpace(res.Stdout), "v%d.", &major); err != nil {
		return 0, fmt.Errorf("helm version gave %q, not a version", res.Stdout)
	}
	return major, nil
}

func plugins(c *kube.Client) ([]plugin, error) {
	res, err := c.Helm(cmdrun.Cmd{Argv: []string{"plugin", "list"}})
	if err != nil {
		return nil, err
	}
	return parseList(res.Stdout), nil
}

// parseList reads the table of helm plugin list by its header: columns end at tabs, and helm 4 adds columns.
func parseList(out string) []plugin {
	col := map[string]int{}
	var list []plugin
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		cells := strings.Split(line, "\t")
		if len(cells) == 1 {
			cells = strings.Fields(line)
		}
		for j := range cells {
			cells[j] = strings.TrimSpace(cells[j])
		}
		if _, ok := col["NAME"]; !ok {
			for j, h := range cells {
				col[strings.ToUpper(h)] = j
			}
			if _, ok := col["NAME"]; !ok {
				col = map[string]int{}
			}
			continue
		}
		cell := func(h string) string {
			if j, ok := col[h]; ok && j < len(cells) {
				return cells[j]
			}
			return ""
		}
		if p := (plugin{cell("NAME"), cell("VERSION")}); p.Name != "" {
			list = append(list, p)
		}
	}
	return list
}
