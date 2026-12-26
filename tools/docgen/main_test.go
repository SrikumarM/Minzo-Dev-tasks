// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"minzo.dev/plugins/internal/yamlite"
)

// TestRepoDocs fails when a task's doc.yml is missing or wrong, or docs/tasks is not what docgen writes.
func TestRepoDocs(t *testing.T) {
	fsys := os.DirFS("../..")
	pages, problems, err := build(fsys)
	if err != nil {
		t.Fatal(err)
	}
	problems = append(problems, compare(fsys, pages)...)
	for _, p := range problems {
		t.Error(p)
	}
}

const manifest = `name: DemoThing
version: 2.1.0
friendlyName: Demo thing
description: A demo.
category: Deploy
inputs:
  - name: target
    type: string
    required: true
  - name: state
    type: pickList
    default: present
    options:
      present: Present
      absent: Absent
  - name: force
    type: boolean
  - name: count
    type: int
outputs:
  - name: changed
  - name: result
execution:
  process:
    target: bin/task
    platforms: [linux-x64]
`

func doc(examples string) string {
	return `summary: Does a demo.
needs: Nothing beyond the agent.
outputs:
  changed: Whether it changed.
  result: The result.
notes:
  - One.
  - Two.
examples:
  - title: Good
    description: Fine.
    yaml: |
      steps:
        - task: DemoThing@2
          name: d
          inputs:
            target: /srv/app
            count: $(n)
        - script: echo "result=$(d.result)"
` + examples
}

func TestCheckDoc(t *testing.T) {
	good := "  - title: Also good\n    description: Fine.\n    yaml: |\n      jobs:\n        - job: a\n          steps:\n            - task: DemoThing@2\n              inputs:\n                target: x\n                state: absent\n                force: true\n                count: 3\n"
	for _, c := range []struct{ name, doc, want string }{
		{"good", doc(good), ""},
		{"other major", doc(strings.Replace(good, "DemoThing@2", "DemoThing@1", 1)), "uses DemoThing@1, not DemoThing@2"},
		{"undeclared input", doc(strings.Replace(good, "force:", "forced:", 1)), "the input forced is not in task.yaml"},
		{"required missing", doc(strings.Replace(good, "target: x", "count2: 1", 1)), "the required input target is missing"},
		{"bad pickList", doc(strings.Replace(good, "state: absent", "state: gone", 1)), "the input state is gone, not one of absent, present"},
		{"bad boolean", doc(strings.Replace(good, "force: true", "force: yes", 1)), "the input force is yes, not true or false"},
		{"bad int", doc(strings.Replace(good, "count: 3", "count: three", 1)), "the input count is three, not a whole number"},
		{"one example", doc(""), "examples has 1 items"},
		{"bad yaml", doc(strings.Replace(good, "force: true", `force: echo "a: b"`, 1)), "the yaml does not parse"},
		{"missing output", strings.Replace(doc(good), "  result: The result.\n", "", 1), "the output result is not described"},
		{"extra output", strings.Replace(doc(good), "  result: The result.\n", "  result: The result.\n  extra: No.\n", 1), "the output extra is not in task.yaml"},
		{"note as map", strings.Replace(doc(good), "  - Two.", "  - checkOnly: two", 1), "note 2 is not a text"},
	} {
		t.Run(c.name, func(t *testing.T) {
			fsys := fstest.MapFS{
				"linux/DemoThing/task.yaml": {Data: []byte(manifest)},
				"linux/DemoThing/doc.yml":   {Data: []byte(c.doc)},
			}
			_, problems, err := build(fsys)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Join(problems, "\n")
			// DemoThing has no index family, which is reported apart from the doc checks.
			got = strings.TrimSpace(strings.Replace(got, "linux/DemoThing: the name DemoThing has no family in the index", "", 1))
			if c.want == "" && got != "" || !strings.Contains(got, c.want) {
				t.Errorf("problems:\n%s\nwant one with %q", got, c.want)
			}
		})
	}
}

func TestCheckBlocks(t *testing.T) {
	readme := "# x\n\n```yaml\nsteps:\n  - task: DemoThing@2\n    inputs:\n      state: gone\n  - task: Other@1\n```\n\n```yaml\n- script: echo \"a: b\"\n```\n"
	got := strings.Join(checkBlocks(fstest.MapFS{"README.md": {Data: []byte(readme)}}, "README.md",
		map[string]map[string]any{"DemoThing@2": parse(t, manifest)}), "\n")
	for _, want := range []string{"block 1: DemoThing@2: the input state is gone", "block 1: DemoThing@2: the required input target is missing",
		"block 1: no task of this repository is Other@1", "block 2 does not parse"} {
		if !strings.Contains(got, want) {
			t.Errorf("problems:\n%s\nwant one with %q", got, want)
		}
	}
}

func parse(t *testing.T, s string) map[string]any {
	v, err := yamlite.Parse([]byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return v.(map[string]any)
}

func TestMissingDocAndPage(t *testing.T) {
	fsys := fstest.MapFS{"linux/LinuxDemo/task.yaml": {Data: []byte(strings.Replace(manifest, "DemoThing", "LinuxDemo", 1))}}
	pages, problems, err := build(fsys)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 1 || problems[0] != "linux/LinuxDemo: no doc.yml" {
		t.Errorf("problems %q", problems)
	}
	fsys["docs/tasks/Old.md"] = &fstest.MapFile{Data: []byte("x")}
	fsys["docs/tasks/README.md"] = &fstest.MapFile{Data: []byte(strings.ReplaceAll(pages["docs/tasks/README.md"], "\n", "\r\n"))}
	got := strings.Join(compare(fsys, pages), "\n")
	if !strings.Contains(got, "docs/tasks/LinuxDemo.md: out of date") || !strings.Contains(got, "docs/tasks/Old.md: no task") ||
		strings.Contains(got, "README.md") {
		t.Errorf("compare: %s", got)
	}
	if p := pages["docs/tasks/LinuxDemo.md"]; !strings.Contains(p, "| `state` |") || !strings.Contains(p, "`absent` (Absent)<br>`present` (Present)") {
		t.Errorf("page:\n%s", p)
	}
}
