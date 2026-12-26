// SPDX-License-Identifier: Apache-2.0

// DockerContainerInfo reads one container with docker container inspect and changes nothing.
package main

import (
	"bytes"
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

var containerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)

// run does the task; exec nil is the real docker CLI. A missing container is not an error: exists is false.
func run(exec docker.ExecFunc) error {
	name, err := task.Required("name")
	if err != nil {
		return err
	}
	if !containerName.MatchString(name) {
		return fmt.Errorf("the input name %q is not a container name or ID: use letters, digits and _ . -, starting with a letter or digit", name)
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	raw, found, err := docker.Inspect[json.RawMessage](c, "container", name)
	if err != nil {
		return err
	}
	var result any // null when the container is missing
	if found {
		if result, err = redact(raw); err != nil {
			return err
		}
	} else {
		task.Log("The container %s does not exist", name)
	}
	return infoout.Write("container-"+name, result, map[string]string{"exists": strconv.FormatBool(found)})
}

// redact hides every env value and the log, storage, volume and network driver options, which can hold
// credentials: the json output and the result file are readable by every later step.
func redact(raw []byte) (map[string]any, error) {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		return nil, fmt.Errorf("read the inspect output: %w", err)
	}
	stars := func(v any) {
		if o, ok := v.(map[string]any); ok {
			for k := range o {
				o[k] = "***"
			}
		}
	}
	obj := func(v any, k string) any { o, _ := v.(map[string]any); return o[k] }
	if cfg, ok := m["Config"].(map[string]any); ok {
		env, _ := cfg["Env"].([]any)
		for i, e := range env {
			k, _, _ := strings.Cut(fmt.Sprint(e), "=")
			env[i] = k + "=***"
		}
	}
	hc := m["HostConfig"]
	stars(obj(obj(hc, "LogConfig"), "Config"))
	stars(obj(hc, "StorageOpt"))
	mounts, _ := obj(hc, "Mounts").([]any)
	for _, mt := range mounts {
		stars(obj(obj(obj(mt, "VolumeOptions"), "DriverConfig"), "Options"))
	}
	nets, _ := obj(m["NetworkSettings"], "Networks").(map[string]any)
	for _, ep := range nets {
		stars(obj(ep, "DriverOpts"))
	}
	return m, nil
}
