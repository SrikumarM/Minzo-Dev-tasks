// SPDX-License-Identifier: Apache-2.0

// HelmInfo reads one helm release of a Kubernetes cluster: its state, chart, values, notes, manifest and hooks.
// It changes nothing.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

func main() { infoout.Main(func() error { return run(nil) }) }

var (
	releaseName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	namespace   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	states      = []string{"all", "deployed", "failed", "pending", "superseded", "uninstalled", "uninstalling"}
)

// release is one row of helm list -o json.
type release struct {
	Name       string `json:"name"`
	Namespace  string `json:"namespace"`
	Revision   string `json:"revision"`
	Updated    string `json:"updated"`
	Status     string `json:"status"`
	Chart      string `json:"chart"`
	AppVersion string `json:"app_version"`
}

// status is the result, with the keys of the source module.
type status struct {
	release
	Values   json.RawMessage `json:"values"`
	Notes    string          `json:"notes"`
	Manifest string          `json:"manifest"`
	Hooks    string          `json:"hooks"`
}

// run reads the release; exec nil is the real helm.
func run(exec kube.ExecFunc) error {
	name, err := task.Required("releaseName")
	if err != nil {
		return err
	}
	if len(name) > 53 || !releaseName.MatchString(name) {
		return fmt.Errorf("the input releaseName %q is not a release name: lower-case letters, digits, - and ., at most 53", name)
	}
	ns, err := task.Required("releaseNamespace")
	if err != nil {
		return err
	}
	if !namespace.MatchString(ns) {
		return fmt.Errorf("the input releaseNamespace %q is not a namespace name: lower-case letters, digits and -, at most 63", ns)
	}
	var flags []string
	for _, s := range task.List("releaseState") {
		found := false
		for _, o := range states {
			if strings.EqualFold(s, o) {
				flags, found = append(flags, "--"+o), true
			}
		}
		if !found {
			return fmt.Errorf("the input releaseState holds %q, not one of %s", s, strings.Join(states, ", "))
		}
	}
	all, _, err := task.Bool("getAllValues")
	if err != nil {
		return err
	}
	c, err := kube.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	res, err := c.Helm(cmdrun.Cmd{Argv: append([]string{"list", "--namespace=" + ns, "--filter=^" + regexp.QuoteMeta(name) + "$", "--output=json"}, flags...)})
	if err != nil {
		return err
	}
	var rows []release
	if err := json.Unmarshal([]byte(res.Stdout), &rows); err != nil {
		return fmt.Errorf("helm list gave no JSON list: %v", err)
	}
	var st *status
	for _, row := range rows {
		// superseded can list several revisions of the release: the newest is the one to read.
		if row.Name == name && (st == nil || atoi(row.Revision) > atoi(st.Revision)) {
			st = &status{release: row}
		}
	}
	if st == nil {
		return infoout.Write("HelmInfo", nil, map[string]string{"exists": "false"})
	}
	get := func(what string, extra ...string) (string, error) {
		// KeepEnds: output cut at the cap is then exactly 1 MiB long, never a few line breaks short.
		res, err := c.Helm(cmdrun.Cmd{Argv: append([]string{"get", what, name, "--namespace=" + ns, "--revision=" + st.Revision}, extra...), KeepEnds: true})
		if len(res.Stdout) >= 1<<20 {
			task.Warning("helm get " + what + " printed 1 MiB or more, so it is cut there")
		}
		return strings.TrimRight(res.Stdout, "\r\n"), err
	}
	extra := []string{"--output=json"}
	if all {
		extra = append(extra, "--all")
	}
	values, err := get("values", extra...)
	if err != nil {
		return err
	}
	// helm prints null for a release given no values; JSON cut at 1 MiB stays null, as {} would say "no values".
	switch st.Values = json.RawMessage(values); {
	case strings.TrimSpace(values) == "null":
		st.Values = json.RawMessage("{}")
	case !json.Valid(st.Values):
		task.Warning("helm get values gave no whole JSON, so the values are left out (null) of the result file")
		st.Values = json.RawMessage("null")
	}
	if st.Manifest, err = get("manifest"); err != nil {
		return err
	}
	if st.Hooks, err = get("hooks"); err != nil {
		return err
	}
	notes, err := get("notes")
	if err != nil {
		return err
	}
	st.Notes = strings.TrimPrefix(notes, "NOTES:\n")
	return write(st)
}

// write is infoout.Write with the whole release in resultFile only: values, notes, manifest and hooks can hold
// passwords and Secrets, and the agent masks the log, not output variables. json gets the release row alone.
func write(st *status) error {
	dir := os.Getenv("MZ_TEMP")
	if dir == "" {
		return fmt.Errorf("MZ_TEMP is not set: run this task on an agent")
	}
	b, err := json.Marshal(st)
	if err != nil {
		return fmt.Errorf("encode the result: %w", err)
	}
	f, err := os.CreateTemp(dir, "HelmInfo-*.json") // 0600
	if err != nil {
		return fmt.Errorf("write the result file: %w", err)
	}
	_, err = f.Write(b)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("write the result file: %w", err)
	}
	row, _ := json.Marshal(st.release)
	task.SetOutput("resultFile", f.Name())
	task.SetOutput("exists", "true")
	task.SetOutput("revision", strconv.Itoa(atoi(st.Revision)))
	task.SetOutput("status", st.Status)
	task.SetOutput("json", string(row))
	return nil
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }
