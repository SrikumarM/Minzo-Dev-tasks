// SPDX-License-Identifier: Apache-2.0

// HelmRepository adds or removes a chart repository in the helm configuration of the agent's user.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var repoName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

func control(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// checkURL refuses anything but a plain http or https URL; a user:password in it would reach the command line.
func checkURL(name, s string) error {
	u, err := url.Parse(s)
	if err == nil && u.User != nil || err != nil && strings.Contains(s, "@") { // first, so a password is not in the other message
		return fmt.Errorf("the input %s holds a user name or password: give them in repoUsername and repoPassword", name)
	}
	// Not UTF-8: helm repo list shows it changed, so a second run would find another URL.
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" || control(s) || strings.Contains(s, " ") || !utf8.ValidString(s) {
		return fmt.Errorf("the input %s %q must be an http or https URL such as https://charts.example.com", name, s)
	}
	return nil
}

// redacted is a URL helm already has, without its user name, password and query: a token can be any of them.
func redacted(s string) string {
	if u, err := url.Parse(s); err == nil {
		u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
		return u.String()
	}
	return "(an address that does not parse)"
}

// plainHTTP says whether a login to s would cross the network unencrypted: http to a host other than this machine.
func plainHTTP(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return !strings.EqualFold(u.Hostname(), "localhost") && (ip == nil || !ip.IsLoopback())
}

type entry struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// run does the task; exec nil is the real helm.
func run(r *task.Run, exec kube.ExecFunc) error {
	password := task.Input("repoPassword")
	kube.Secret(password)
	name, err := task.Required("repoName")
	if err != nil {
		return err
	}
	if !repoName.MatchString(name) {
		return fmt.Errorf("the input repoName %q is not a repository name: letters, digits, . _ -, starting with a letter or digit, at most 100", name)
	}
	state, err := task.Choice("repoState", "present", "absent")
	if err != nil {
		return err
	}
	if state == "" {
		state = "present"
	}
	repoURL := task.Input("repoUrl")
	if repoURL == "" && state == "present" {
		return errors.New("the input repoUrl is required when repoState is present")
	}
	if repoURL != "" {
		if err := checkURL("repoUrl", repoURL); err != nil {
			return err
		}
	}
	user := task.Input("repoUsername")
	switch {
	case control(user):
		return errors.New("the input repoUsername holds a control character")
	case control(password):
		return errors.New("the input repoPassword holds a control character")
	case (user == "") != (password == ""):
		return errors.New("the inputs repoUsername and repoPassword go together: give both or neither")
	case user != "" && state == "present" && plainHTTP(repoURL):
		return errors.New("the inputs repoUsername and repoPassword need an https repoUrl: over http the login would cross the network unencrypted")
	}
	force, _, err := task.Bool("forceUpdate")
	if err != nil {
		return err
	}
	var flags []string
	if force {
		flags = append(flags, "--force-update")
	}
	for _, b := range []struct{ input, flag string }{{"passCredentials", "--pass-credentials"}, {"insecureSkipTlsVerify", "--insecure-skip-tls-verify"}} {
		v, _, err := task.Bool(b.input)
		if err != nil {
			return err
		}
		if v {
			flags = append(flags, b.flag)
		}
	}

	c, err := kube.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	res, err := c.Helm(cmdrun.Cmd{Argv: []string{"repo", "list", "-o", "json"}})
	var repos []entry
	switch {
	case err != nil && strings.Contains(res.Stderr, "no repositories to show"):
	case err != nil:
		return err
	case json.Unmarshal([]byte(res.Stdout), &repos) != nil:
		return errors.New("helm repo list gave no JSON list")
	}
	var have *entry
	for i := range repos {
		if repos[i].Name == name {
			have = &repos[i]
		}
	}
	if state == "absent" {
		if have == nil {
			return nil
		}
		_, err = c.HelmRun(r, "remove the chart repository "+name, cmdrun.Cmd{Argv: []string{"repo", "remove", name}})
		return err
	}
	if have != nil && !force {
		if strings.TrimSuffix(have.URL, "/") == strings.TrimSuffix(repoURL, "/") {
			return nil
		}
		return fmt.Errorf("the chart repository %s already points to %s, not %s: set forceUpdate to true to replace it", name, redacted(have.URL), repoURL)
	}
	argv := append([]string{"repo", "add", name, repoURL}, flags...)
	cmd := cmdrun.Cmd{Argv: argv}
	if user != "" {
		cmd.Argv = append(cmd.Argv, "--username="+user, "--password-stdin")
		cmd.Stdin = password
	}
	what := "add the chart repository " + name + " (" + repoURL + ")"
	if have != nil {
		what = "replace the chart repository " + name + " (" + redacted(have.URL) + ") with " + repoURL
	}
	_, err = c.HelmRun(r, what, cmd)
	return err
}
