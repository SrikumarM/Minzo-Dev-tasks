// SPDX-License-Identifier: Apache-2.0

// DockerSwarmServiceInfo reads one Docker swarm service from the swarm manager the agent's Docker daemon is,
// and changes nothing.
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

var serviceName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)

// run reads the service; exec nil is the real docker CLI. json is the service as docker inspects it, with
// env values hidden, or null.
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
	out := json.RawMessage("null")
	if found {
		out = redact(raw)
	}
	return infoout.Write("DockerSwarmServiceInfo", out, map[string]string{"exists": strconv.FormatBool(found)})
}

// redact replaces the value of every env variable, and of log and volume driver options that look like
// credentials, in Spec and PreviousSpec: they may hold secrets, and the json output and result file are
// readable by every later step.
func redact(raw []byte) json.RawMessage {
	var v map[string]any
	if err := json.Unmarshal(raw, &v); err != nil {
		return json.RawMessage("null")
	}
	hide := func(m any) {
		opts, _ := m.(map[string]any)
		for k, o := range opts {
			s := strings.ToLower(k + "=" + fmt.Sprint(o))
			for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
				if strings.Contains(s, w) {
					opts[k] = "(hidden)"
				}
			}
		}
	}
	for _, k := range []string{"Spec", "PreviousSpec"} {
		sp, _ := v[k].(map[string]any)
		tt, _ := sp["TaskTemplate"].(map[string]any)
		cs, _ := tt["ContainerSpec"].(map[string]any)
		env, _ := cs["Env"].([]any)
		for i, e := range env {
			name, _, _ := strings.Cut(fmt.Sprint(e), "=")
			env[i] = name + "=(hidden)"
		}
		ld, _ := tt["LogDriver"].(map[string]any)
		hide(ld["Options"])
		mounts, _ := cs["Mounts"].([]any)
		for _, m := range mounts {
			mm, _ := m.(map[string]any)
			vo, _ := mm["VolumeOptions"].(map[string]any)
			dc, _ := vo["DriverConfig"].(map[string]any)
			hide(dc["Options"])
		}
	}
	b, _ := json.Marshal(v)
	return b
}
