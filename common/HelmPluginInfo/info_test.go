// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

// listOut is helm 3's plugin list: cells padded with spaces, columns ending at tabs.
const listOut = "NAME   \tVERSION\tDESCRIPTION                          \n" +
	"diff   \t3.9.11 \tPreview helm upgrade changes as a diff\n" +
	"secrets\t4.6.0  \tThis plugin provides secrets values encryption"

func fake(out string) *kube.Fake {
	return &kube.Fake{Reply: func(argv []string) (cmdrun.Result, error) {
		if strings.Join(argv, " ") != "helm plugin list" {
			return cmdrun.Result{RC: 1, Stderr: "unknown"}, errors.New("exit 1")
		}
		return cmdrun.Result{Stdout: out}, nil
	}}
}

func try(t *testing.T, f *kube.Fake, name string) (string, error) {
	t.Helper()
	t.Setenv("INPUT_PLUGINNAME", name)
	t.Setenv("MZ_TEMP", t.TempDir())
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	err := run(f.Exec)
	return out.String(), err
}

func output(log, name string) string {
	for _, l := range strings.Split(log, "\n") {
		if v, ok := strings.CutPrefix(l, "##mz[task.setvariable variable="+name+";isOutput=true]"); ok {
			return strings.NewReplacer("%5D", "]", "%3B", ";", "%0A", "\n", "%0D", "\r", "%25", "%").Replace(v)
		}
	}
	return ""
}

func TestRun(t *testing.T) {
	tests := []struct{ name, out, filter, count, first string }{
		{"all", listOut, "", "2", `{"name":"diff","version":"3.9.11","description":"Preview helm upgrade changes as a diff"}`},
		{"one", listOut, "secrets", "1", `{"name":"secrets","version":"4.6.0","description":"This plugin provides secrets values encryption"}`},
		{"missing", listOut, "nope", "0", ""},
		{"none installed", "NAME\tVERSION\tDESCRIPTION", "", "0", ""},
		{"empty output", "", "", "0", ""},
		{"helm 4 columns", "NAME\tVERSION\tTYPE\tAPIVERSION\tPROVENANCE\tSOURCE\ndiff\t3.9.11\tcli/v1\tv1\tunknown\tunknown", "diff", "1",
			`{"name":"diff","version":"3.9.11","description":""}`},
		{"no tabs", "NAME VERSION DESCRIPTION\ndiff 3.9.11 Preview", "", "1", `{"name":"diff","version":"3.9.11","description":"Preview"}`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			log, err := try(t, fake(tc.out), tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			var list []json.RawMessage
			if err := json.Unmarshal([]byte(output(log, "json")), &list); err != nil {
				t.Fatalf("json output %q: %v", output(log, "json"), err)
			}
			if output(log, "count") != tc.count || len(list) > 0 && string(list[0]) != tc.first || len(list) == 0 && tc.first != "" {
				t.Errorf("count %q list %s\n%s", output(log, "count"), list, log)
			}
			if b, err := os.ReadFile(output(log, "resultFile")); err != nil || !json.Valid(b) {
				t.Errorf("resultFile: %v", err)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	f := &kube.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "helm", Err: exec.ErrNotFound}
	}}
	if _, err := try(t, f, ""); err == nil || !strings.Contains(err.Error(), "helm is not on PATH") {
		t.Errorf("no helm: %v", err)
	}
	f = &kube.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: "Error: plugins dir broken"}, errors.New("exit 1")
	}}
	if _, err := try(t, f, ""); err == nil || !strings.Contains(err.Error(), "plugins dir broken") {
		t.Errorf("helm fails: %v", err)
	}
}

// injections are harmless marker payloads: shell syntax, quotes, a line break and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "-x", "--x", "../x", "a/b", "a b", strings.Repeat("a", 101)}

func TestInvalid(t *testing.T) {
	for _, p := range injections {
		t.Run(p, func(t *testing.T) {
			f := fake(listOut)
			if _, err := try(t, f, p); err == nil || !strings.Contains(err.Error(), "input pluginName") || len(f.Calls) != 0 {
				t.Errorf("error %v, calls %q", err, f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic; an invalid name never reaches helm; any helm output parses into a list.
func FuzzInputs(f *testing.F) {
	f.Add("diff", listOut)
	f.Add("", "NAME\tVERSION\n\t\t\t")
	for _, p := range injections {
		f.Add(p, "x\ty")
	}
	f.Fuzz(func(t *testing.T, name, out string) {
		if strings.ContainsRune(name, 0) {
			return // an environment variable cannot hold a NUL byte
		}
		fk := fake(out)
		_, err := try(t, fk, name)
		if err != nil && len(fk.Calls) > 0 {
			t.Fatalf("error after helm ran: %v", err)
		}
		if !pluginName.MatchString(strings.TrimSpace(name)) && strings.TrimSpace(name) != "" && len(fk.Calls) > 0 {
			t.Fatalf("invalid name %q reached helm", name)
		}
	})
}
