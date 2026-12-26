// SPDX-License-Identifier: Apache-2.0

// DockerHostInfo reads the agent's Docker daemon: its info, and on request lists of containers, images,
// networks and volumes and the disk use, through the docker CLI's ls commands. It changes nothing.
// Lists come from `ls --format`, never from inspect, so container env values never reach the result.
package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
)

func main() { infoout.Main(func() error { return run(nil) }) }

// maxRows caps each list, so a host with many objects still gives a result of a usable size.
const maxRows = 1000

// keep is what cmdrun keeps of stdout: output this long was cut, and its last line may be partial.
const keep = 1 << 20

var filterKey = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.-]{0,63}$`)

// list is one of the lists the task can read: its input, CLI object, and the fields kept without verboseOutput.
type list struct {
	input, object string
	short         []string
}

var lists = []list{
	{"containers", "container", []string{"ID", "Image", "Command", "CreatedAt", "Status", "Ports", "Names"}},
	{"images", "image", []string{"ID", "Repository", "Tag", "CreatedAt", "Size"}},
	{"networks", "network", []string{"ID", "Name", "Driver", "Scope"}},
	{"volumes", "volume", []string{"Name", "Driver"}},
}

// run reads the daemon; exec nil is the real docker CLI.
func run(exec docker.ExecFunc) error {
	want := map[string]bool{}
	filters := map[string][]string{}
	for _, l := range lists {
		on, _, err := task.Bool(l.input)
		if err != nil {
			return err
		}
		want[l.input] = on
		if filters[l.input], err = readFilters(l.input + "Filters"); err != nil {
			return err
		}
	}
	all, _, err := task.Bool("containersAll")
	if err != nil {
		return err
	}
	disk, _, err := task.Bool("diskUsage")
	if err != nil {
		return err
	}
	verbose, _, err := task.Bool("verboseOutput")
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	result := map[string]any{"canTalkToDocker": false}
	fail := func(err error) error {
		task.SetOutput("canTalkToDocker", "false")
		return err
	}
	res, err := c.Read(cmdrun.Cmd{Argv: []string{"info", "--format", "{{json .}}"}})
	if err != nil {
		return fail(err)
	}
	var info map[string]any
	if err := json.Unmarshal([]byte(res.Stdout), &info); err != nil {
		return fail(fmt.Errorf("read docker info: %w", err))
	}
	// The CLI can exit 0 with the daemon's errors in the JSON, such as when it cannot reach the daemon.
	if errs, _ := info["ServerErrors"].([]any); len(errs) > 0 {
		return fail(fmt.Errorf("docker info: %v", errs[0]))
	}
	result["canTalkToDocker"] = true
	task.SetOutput("canTalkToDocker", "true") // set now, so a later failure does not say the daemon is unreachable
	result["hostInfo"] = info

	var truncated []string
	for _, l := range lists {
		if !want[l.input] {
			continue
		}
		argv := []string{l.object, "ls", "--format", "{{json .}}"}
		if l.object != "volume" { // volume ls has no --no-trunc
			argv = append(argv, "--no-trunc")
		}
		if l.object == "container" && all {
			argv = append(argv, "--all")
		}
		for _, f := range filters[l.input] {
			argv = append(argv, "--filter="+f)
		}
		// KeepEnds: output cut at the cap is then exactly keep long, never a few line breaks short; parseRows skips blank lines.
		res, err := c.Read(cmdrun.Cmd{Argv: argv, KeepEnds: true})
		if err != nil {
			return err
		}
		rows, cut, err := parseRows(res.Stdout, l.short, verbose)
		if err != nil {
			return fmt.Errorf("read docker %s ls: %w", l.object, err)
		}
		if cut {
			truncated = append(truncated, l.input)
			task.Warning(fmt.Sprintf("The %s list was cut at %d entries or 1 MiB; use %sFilters to narrow it", l.input, len(rows), l.input))
		}
		result[l.input] = rows
	}
	if disk {
		argv := []string{"system", "df", "--format", "{{json .}}"}
		if verbose {
			argv = append(argv, "--verbose")
		}
		res, err := c.Read(cmdrun.Cmd{Argv: argv})
		if err != nil {
			return err
		}
		if verbose { // one object with every image, container, volume and build cache entry
			var v map[string]any
			if err := json.Unmarshal([]byte(res.Stdout), &v); err != nil {
				return fmt.Errorf("read docker system df: %w", err)
			}
			result["diskUsage"] = v
		} else { // one line per kind: Images, Containers, Local Volumes, Build Cache
			rows, _, err := parseRows(res.Stdout, nil, true)
			if err != nil {
				return fmt.Errorf("read docker system df: %w", err)
			}
			result["diskUsage"] = rows
		}
	}
	if truncated != nil {
		result["truncated"] = truncated
	}
	return infoout.Write("DockerHostInfo", result, nil)
}

// parseRows reads one JSON object per line, keeping only the short fields unless verbose. cut is true when
// the list had more than maxRows entries or the CLI output was cut at 1 MiB (its partial last line is dropped).
func parseRows(out string, short []string, verbose bool) (rows []map[string]any, cut bool, err error) {
	lines := strings.Split(out, "\n")
	if len(out) >= keep {
		lines, cut = lines[:len(lines)-1], true
	}
	rows = []map[string]any{}
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(rows) == maxRows {
			return rows, true, nil
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			return nil, false, err
		}
		if !verbose {
			s := map[string]any{}
			for _, k := range short {
				if v, ok := m[k]; ok {
					s[k] = v
				}
			}
			m = s
		}
		rows = append(rows, m)
	}
	return rows, cut, nil
}

// readFilters reads a multiLine input of key=value lines, given to the CLI as --filter key=value. A key
// may repeat (label=a, label=b): docker then matches any of the values, or all of them for label.
func readFilters(name string) ([]string, error) {
	var out []string
	for n, line := range strings.Split(task.Input(name), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case !ok || !filterKey.MatchString(k) || v == "":
			return nil, fmt.Errorf("the input %s line %d needs the form key=value, with a key of letters, digits and _ . -, such as status=running or label=app=web", name, n+1)
		case strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == 0x7f }):
			return nil, fmt.Errorf("the input %s line %d holds a control character", name, n+1)
		}
		out = append(out, k+"="+v)
	}
	return out, nil
}
