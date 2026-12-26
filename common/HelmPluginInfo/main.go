// SPDX-License-Identifier: Apache-2.0

// HelmPluginInfo lists the helm plugins of the agent's user, or one of them, and changes nothing.
package main

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

func main() { infoout.Main(func() error { return run(nil) }) }

var pluginName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)

type plugin struct {
	Name        string `json:"name"`
	Version     string `json:"version"`
	Description string `json:"description"`
}

// run reads the plugins; exec nil is the real helm.
func run(exec kube.ExecFunc) error {
	name := task.Input("pluginName")
	if name != "" && !pluginName.MatchString(name) {
		return fmt.Errorf("the input pluginName %q is not a plugin name: letters, digits, _ . -, at most 100", name)
	}
	c, err := kube.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	res, err := c.Helm(cmdrun.Cmd{Argv: []string{"plugin", "list"}})
	if err != nil {
		return err
	}
	list := []plugin{}
	for _, p := range parseList(res.Stdout) {
		if name == "" || p.Name == name {
			list = append(list, p)
		}
	}
	return infoout.Write("HelmPluginInfo", list, map[string]string{"count": strconv.Itoa(len(list))})
}

// parseList reads the table of helm plugin list by its header: columns end at tabs, and helm 4 adds columns.
func parseList(out string) []plugin {
	col := map[string]int{}
	var list []plugin
	for _, line := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		cells := strings.Split(line, "\t")
		if len(cells) == 1 {
			cells = strings.Fields(line) // no tabs: only a description without spaces stays whole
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
		if p := (plugin{cell("NAME"), cell("VERSION"), cell("DESCRIPTION")}); p.Name != "" {
			list = append(list, p)
		}
	}
	return list
}
