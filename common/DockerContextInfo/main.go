// SPDX-License-Identifier: Apache-2.0

// DockerContextInfo lists the docker CLI contexts of the agent's user and changes nothing. The result
// names TLS files by path only: the task never opens them, so no key or certificate reaches the result.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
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

func main() { infoout.Main(func() error { return run(nil) }) }

var contextName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,254}$`)

// inspected is the part of docker context inspect the result uses. TLSMaterial lists file names only.
type inspected struct {
	Name      string
	Metadata  struct{ Description string }
	Endpoints map[string]struct {
		Host          string
		SkipTLSVerify bool
	}
	TLSMaterial map[string][]string
	Storage     struct{ MetadataPath, TLSPath string }
}

type config struct {
	DockerHost    string `json:"dockerHost"`
	TLS           bool   `json:"tls"`
	ValidateCerts bool   `json:"validateCerts"`
	CaPath        string `json:"caPath,omitempty"`
	ClientCert    string `json:"clientCert,omitempty"`
	ClientKey     string `json:"clientKey,omitempty"`
}

type context struct {
	Name        string `json:"name"`
	Current     bool   `json:"current"`
	Description string `json:"description"`
	MetaPath    string `json:"metaPath,omitempty"`
	TLSPath     string `json:"tlsPath,omitempty"`
	Config      config `json:"config"`
}

type result struct {
	Contexts           []context `json:"contexts"`
	CurrentContextName string    `json:"currentContextName"`
}

func optName(input string) (string, error) {
	v := task.Input(input)
	if v != "" && !contextName.MatchString(v) {
		return "", fmt.Errorf("the input %s %q is not a context name: use letters, digits and _ . + -, starting with a letter or digit", input, v)
	}
	return v, nil
}

// run lists the contexts; exec nil is the real docker CLI.
func run(exec docker.ExecFunc) error {
	name, err := optName("name")
	if err != nil {
		return err
	}
	cli, err := optName("cliContext")
	if err != nil {
		return err
	}
	onlyCurrent, _, err := task.Bool("onlyCurrent")
	if err != nil {
		return err
	}
	if onlyCurrent && name != "" {
		return errors.New("the inputs name and onlyCurrent cannot be used together")
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	res, err := c.Read(cmdrun.Cmd{Argv: []string{"context", "ls", "--format", "{{json .}}"}})
	if err != nil {
		return err
	}
	var names []string
	current := cli
	for _, line := range strings.Split(res.Stdout, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var l struct {
			Name    string
			Current bool
		}
		if err := json.Unmarshal([]byte(line), &l); err != nil {
			return fmt.Errorf("read the docker context list: %w", err)
		}
		names = append(names, l.Name)
		if cli == "" && l.Current {
			current = l.Name
		}
	}
	for _, n := range []string{cli, name} {
		if n != "" && !slices.Contains(names, n) {
			return fmt.Errorf("the docker context %s does not exist", n)
		}
	}
	switch {
	case name != "":
		names = []string{name}
	case onlyCurrent:
		names = []string{current}
	}
	out := result{Contexts: []context{}, CurrentContextName: current}
	if len(names) > 0 && names[0] != "" {
		res, err := c.Read(cmdrun.Cmd{Argv: append([]string{"context", "inspect", "--"}, names...)})
		if err != nil {
			return err
		}
		var list []inspected
		if err := json.Unmarshal([]byte(res.Stdout), &list); err != nil {
			return fmt.Errorf("read docker context inspect: %w", err)
		}
		for _, i := range list {
			out.Contexts = append(out.Contexts, describe(i, current))
		}
	}
	return infoout.Write("DockerContextInfo", out, map[string]string{"currentContextName": current, "count": strconv.Itoa(len(out.Contexts))})
}

// describe turns one inspected context into its result entry, with TLS files as paths only.
func describe(i inspected, current string) context {
	ep := i.Endpoints["docker"]
	files := i.TLSMaterial["docker"]
	x := context{Name: i.Name, Current: i.Name == current, Description: i.Metadata.Description}
	// The outputs are readable by every later step: a host URL goes in them without its user part and query.
	if u, err := url.Parse(ep.Host); err == nil && u.Host != "" && (u.User != nil || !strings.Contains(ep.Host, "@")) {
		u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
		ep.Host = u.String()
	} else if strings.Contains(ep.Host, "@") { // a URL the parser reads otherwise, such as with a # in the password
		ep.Host = "(hidden)"
	}
	x.Config = config{DockerHost: ep.Host, TLS: len(files) > 0 || ep.SkipTLSVerify}
	x.Config.ValidateCerts = x.Config.TLS && !ep.SkipTLSVerify
	if i.Name == "default" { // the built-in context is in memory, it has no storage folders
		return x
	}
	x.MetaPath, x.TLSPath = i.Storage.MetadataPath, i.Storage.TLSPath
	for _, f := range files {
		p := filepath.Join(i.Storage.TLSPath, "docker", f)
		switch f {
		case "ca.pem":
			x.Config.CaPath = p
		case "cert.pem":
			x.Config.ClientCert = p
		case "key.pem":
			x.Config.ClientKey = p
		}
	}
	return x
}
