// SPDX-License-Identifier: Apache-2.0

// DockerSwarmServiceInfo reads one Docker swarm service from the swarm manager the agent's Docker daemon is,
// and changes nothing.
package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
)

func main() { infoout.Main(func() error { return run(nil) }) }

var serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)

// run reads the service; exec nil is the real docker CLI. json is the service as docker inspects it, with
// what can hold a credential hidden, or null.
func run(exec docker.ExecFunc) error {
	name, err := task.Required("name")
	if err != nil {
		return err
	}
	if !serviceName.MatchString(name) {
		return fmt.Errorf("the input name %q is not a service name or ID: use letters, digits and _ . -, starting with a letter or digit", name)
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	raw, found, err := docker.Inspect[json.RawMessage](c, "service", name)
	if err != nil {
		return err
	}
	var svc struct {
		ID   string
		Spec struct{ Name string }
	}
	_ = json.Unmarshal(raw, &svc)
	// Docker also matches an ID prefix: that is another service, not the one named.
	if found && svc.ID != name && !strings.EqualFold(svc.Spec.Name, name) {
		found = false
	}
	out := json.RawMessage("null")
	if found {
		out = redact(raw)
	}
	return infoout.Write("DockerSwarmServiceInfo", out, map[string]string{"exists": strconv.FormatBool(found)})
}

// redact hides what can hold a credential (see clean): the json output and result file are readable by
// every later step.
func redact(raw []byte) json.RawMessage {
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		return json.RawMessage("null")
	}
	clean(v)
	b, _ := json.Marshal(v)
	return b
}

// sensitive says whether a key or value names a password, token, secret, key or auth.
func sensitive(k, v string) bool {
	s := strings.ToLower(k + "=" + v)
	for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

var userinfoRe = regexp.MustCompile(`://[^/\s]*@`)

// userinfo says whether s holds a URL with a user (and maybe a password) before its host.
func userinfo(s string) bool { return userinfoRe.MatchString(s) }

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
