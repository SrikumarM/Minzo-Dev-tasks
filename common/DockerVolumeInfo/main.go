// SPDX-License-Identifier: Apache-2.0

// DockerVolumeInfo reads one Docker volume through the docker CLI and changes nothing.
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

var volumeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{1,254}$`)

// run reads the volume; exec nil is the real docker CLI. json is the volume as docker inspects it, with
// every driver option value and credential-like label values hidden (see redact), or null.
func run(exec docker.ExecFunc) error {
	name, err := task.Required("name")
	if err != nil {
		return err
	}
	if !volumeName.MatchString(name) {
		return fmt.Errorf("the input name %q is not a volume name: use letters, digits and _ . -, at least two, starting with a letter or digit", name)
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
	if !found {
		raw = json.RawMessage("null")
	} else if raw, err = redact(raw); err != nil {
		return fmt.Errorf("read the volume %s: %w", name, err)
	}
	return infoout.Write("DockerVolumeInfo", raw, map[string]string{"exists": strconv.FormatBool(found)})
}

// redact hides every driver option value (a driver's credential can take any form, such as
// o=username=u,password=p for CIFS) and the label values that look like credentials: the json output and
// the result file are readable by every later step. The same rule as DockerVolume's.
func redact(raw json.RawMessage) (json.RawMessage, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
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
			if sensitive(k, v) {
				labels[k] = "(hidden)"
			}
		}
		m["Labels"], _ = json.Marshal(labels)
	}
	return json.Marshal(m)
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
