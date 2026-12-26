// SPDX-License-Identifier: Apache-2.0

// DockerNetworkInfo reads one Docker network through the docker CLI and changes nothing.
package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
)

func main() { infoout.Main(func() error { return run(nil) }) }

var networkName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)

// run reads the network; exec nil is the real docker CLI. json is the network as docker inspects it, or null.
func run(exec docker.ExecFunc) error {
	name, err := task.Required("name")
	if err != nil {
		return err
	}
	if !networkName.MatchString(name) {
		return fmt.Errorf("the input name %q is not a network name or ID: use letters, digits and _ . -, starting with a letter or digit", name)
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	raw, found, err := docker.Inspect[json.RawMessage](c, "network", name)
	if err != nil {
		return err
	}
	if !found {
		raw = json.RawMessage("null")
	} else {
		raw = redact(raw)
	}
	return infoout.Write("DockerNetworkInfo", raw, map[string]string{"exists": strconv.FormatBool(found)})
}

// redact hides every driver and IPAM driver option value and the label values that look like credentials
// (a key or value naming a password, token, secret, key or auth, or a URL with a user part): the json output
// and the result file are readable by every later step. The same rule as DockerNetwork's; the JSON is kept
// as it is when nothing is hidden.
func redact(raw json.RawMessage) json.RawMessage {
	var v map[string]any
	if json.Unmarshal(raw, &v) != nil {
		return raw // not an object, so it holds no options
	}
	ipam, _ := v["IPAM"].(map[string]any)
	hid := false
	for _, m := range []any{v["Options"], ipam["Options"]} {
		opts, _ := m.(map[string]any)
		for k := range opts {
			opts[k], hid = "(hidden)", true
		}
	}
	labels, _ := v["Labels"].(map[string]any)
	for k, o := range labels {
		if sensitive(k, fmt.Sprint(o)) {
			labels[k], hid = "(hidden)", true
		}
	}
	if !hid {
		return raw
	}
	b, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return b
}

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
