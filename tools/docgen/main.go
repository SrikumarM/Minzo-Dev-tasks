// SPDX-License-Identifier: Apache-2.0

// Command docgen writes docs/tasks/<Name>.md for every task, and the index docs/tasks/README.md, from each
// task folder's task.yaml and its hand-written doc.yml. Run it from the repository root:
//
//	go run ./tools/docgen          write the pages
//	go run ./tools/docgen -check   write nothing; fail when a doc.yml is missing or wrong, or a page is out of date
//
// Both modes print every problem on stderr and exit 1 when there is one.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"minzo.dev/plugins/internal/yamlite"
)

func main() {
	check := flag.Bool("check", false, "write nothing; report missing or wrong doc.yml files and out-of-date pages")
	root := flag.String("root", ".", "the repository root")
	flag.Parse()
	pages, problems, err := build(os.DirFS(*root))
	if err != nil {
		fmt.Fprintln(os.Stderr, "docgen:", err)
		os.Exit(1)
	}
	if *check {
		problems = append(problems, compare(os.DirFS(*root), pages)...)
	} else {
		if err := write(*root, pages); err != nil {
			fmt.Fprintln(os.Stderr, "docgen:", err)
			os.Exit(1)
		}
		problems = append(problems, stale(os.DirFS(*root), pages)...)
		fmt.Fprintf(os.Stderr, "docgen: wrote %d pages\n", len(pages))
	}
	for _, p := range problems {
		fmt.Fprintln(os.Stderr, p)
	}
	if len(problems) > 0 {
		fmt.Fprintf(os.Stderr, "docgen: %d problems\n", len(problems))
		os.Exit(1)
	}
}

// families are the index sections, in order; a task belongs to the first whose prefix its name has.
var families = []struct {
	title, intro string
	prefixes     []string
}{
	{"Play helpers", "Tasks that change nothing on the machine: they print, check, wait or set variables. Linux and Windows agents.", []string{"Play"}},
	{"Docker", "Tasks that drive the docker CLI on the agent's PATH, against the agent's Docker daemon or the one dockerHost names. Linux and Windows agents.", []string{"Docker"}},
	{"Kubernetes and Helm", "Tasks that drive the kubectl and helm CLIs on the agent's PATH. Linux and Windows agents.", []string{"Kube", "Helm"}},
	{"Linux", "Tasks for the Linux machine the agent runs on.", []string{"Linux"}},
	{"Windows", "Tasks for the Windows machine the agent runs on.", []string{"Win"}},
	{"IIS", "Tasks for IIS on a Windows Server agent, which needs the Web Server (IIS) role and administrator rights.", []string{"WinIis"}},
}

type task struct {
	dir      string         // the task folder, such as linux/LinuxService
	manifest map[string]any // task.yaml
	doc      map[string]any // doc.yml, nil when it is missing
}

// build reads every <family>/<Name>/task.yaml and doc.yml under fsys and returns the pages by path, with
// the problems found. An error is a task.yaml that cannot be read.
func build(fsys fs.FS) (map[string]string, []string, error) {
	var tasks []task
	var problems []string
	for _, fam := range []string{"common", "linux", "windows"} {
		manifests, err := fs.Glob(fsys, fam+"/*/task.yaml")
		if err != nil {
			return nil, nil, err
		}
		for _, m := range manifests {
			t := task{dir: path.Dir(m)}
			v, err := readYAML(fsys, m)
			if err != nil {
				return nil, nil, err
			}
			if t.manifest, _ = v.(map[string]any); t.manifest == nil {
				return nil, nil, fmt.Errorf("%s: not a mapping", m)
			}
			switch v, err := readYAML(fsys, t.dir+"/doc.yml"); {
			case errors.Is(err, fs.ErrNotExist):
				problems = append(problems, t.dir+": no doc.yml")
			case err != nil:
				problems = append(problems, err.Error())
			default:
				if t.doc, _ = v.(map[string]any); t.doc == nil {
					problems = append(problems, t.dir+"/doc.yml: not a mapping")
				} else {
					problems = append(problems, checkDoc(t)...)
				}
			}
			tasks = append(tasks, t)
		}
	}
	slices.SortFunc(tasks, func(a, b task) int { return strings.Compare(str(a.manifest, "name"), str(b.manifest, "name")) })
	catalogue := map[string]map[string]any{}
	for _, t := range tasks {
		catalogue[ref(t.manifest)] = t.manifest
	}
	for _, f := range []string{"README.md", "docs/yaml-reference.md"} {
		problems = append(problems, checkBlocks(fsys, f, catalogue)...)
	}
	pages := map[string]string{"docs/tasks/README.md": index(tasks, &problems)}
	for _, t := range tasks {
		pages["docs/tasks/"+str(t.manifest, "name")+".md"] = page(t)
	}
	return pages, problems, nil
}

func readYAML(fsys fs.FS, name string) (any, error) {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil, err
	}
	v, err := yamlite.Parse(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return v, nil
}

// str is m[key] as text: "" when missing, numbers and booleans as YAML writes them.
func str(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case nil:
		return ""
	case string:
		return v
	default:
		return fmt.Sprint(v)
	}
}

func list(v any) []map[string]any {
	items, _ := v.([]any)
	var out []map[string]any
	for _, it := range items {
		if m, ok := it.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

func ref(m map[string]any) string {
	major, _, _ := strings.Cut(str(m, "version"), ".")
	return str(m, "name") + "@" + major
}

func outputNames(m map[string]any) []string {
	var names []string
	for _, o := range list(m["outputs"]) {
		names = append(names, str(o, "name"))
	}
	return names
}

func platforms(m map[string]any) []string {
	exec, _ := m["execution"].(map[string]any)
	var out []string
	for _, h := range slices.Sorted(maps.Keys(exec)) {
		hm, _ := exec[h].(map[string]any)
		ps, _ := hm["platforms"].([]any)
		for _, p := range ps {
			if s := fmt.Sprint(p); !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	return out
}

func options(in map[string]any) []string {
	o, _ := in["options"].(map[string]any)
	return slices.Sorted(maps.Keys(o))
}

// checkDoc lists what is wrong with a task's doc.yml.
func checkDoc(t task) []string {
	var p []string
	bad := func(format string, a ...any) { p = append(p, t.dir+"/doc.yml: "+fmt.Sprintf(format, a...)) }
	for _, k := range slices.Sorted(maps.Keys(t.doc)) {
		if !slices.Contains([]string{"summary", "needs", "outputs", "examples", "notes"}, k) {
			bad("unknown key %s", k)
		}
	}
	for _, k := range []string{"summary", "needs"} {
		if s, _ := t.doc[k].(string); strings.TrimSpace(s) == "" {
			bad("%s must be a text", k)
		}
	}
	outs, _ := t.doc["outputs"].(map[string]any)
	want := outputNames(t.manifest)
	for _, o := range want {
		if s, _ := outs[o].(string); strings.TrimSpace(s) == "" {
			bad("the output %s is not described", o)
		}
	}
	for _, o := range slices.Sorted(maps.Keys(outs)) {
		if !slices.Contains(want, o) {
			bad("the output %s is not in task.yaml", o)
		}
	}
	notes, _ := t.doc["notes"].([]any)
	if len(notes) < 2 || len(notes) > 6 {
		bad("notes has %d items, not 2 to 6", len(notes))
	}
	for i, n := range notes {
		if s, _ := n.(string); strings.TrimSpace(s) == "" {
			bad("note %d is not a text (a note with ': ' in it needs quotes)", i+1)
		}
	}
	examples, _ := t.doc["examples"].([]any)
	if len(examples) < 2 || len(examples) > 3 {
		bad("examples has %d items, not 2 or 3", len(examples))
	}
	for i, e := range examples {
		em, _ := e.(map[string]any)
		for _, k := range slices.Sorted(maps.Keys(em)) {
			if !slices.Contains([]string{"title", "description", "yaml"}, k) {
				bad("example %d: unknown key %s", i+1, k)
			}
		}
		for _, k := range []string{"title", "description", "yaml"} {
			if s, _ := em[k].(string); strings.TrimSpace(s) == "" {
				bad("example %d: %s must be a text", i+1, k)
			}
		}
		y, _ := em["yaml"].(string)
		v, err := yamlite.Parse([]byte(y))
		if err != nil {
			bad("example %d: the yaml does not parse: %v", i+1, err)
			continue
		}
		steps := 0
		walk(v, func(step map[string]any) {
			steps++
			for _, msg := range checkStep(t.manifest, step) {
				bad("example %d: %s", i+1, msg)
			}
		})
		if steps == 0 {
			bad("example %d: no step uses %s", i+1, ref(t.manifest))
		}
	}
	return p
}

// walk calls fn for every mapping in v that has a task key.
func walk(v any, fn func(map[string]any)) {
	switch v := v.(type) {
	case map[string]any:
		if _, ok := v["task"]; ok {
			fn(v)
		}
		for _, k := range slices.Sorted(maps.Keys(v)) {
			walk(v[k], fn)
		}
	case []any:
		for _, it := range v {
			walk(it, fn)
		}
	}
}

// checkStep lists what is wrong with one task step of an example, against the task's manifest.
func checkStep(m map[string]any, step map[string]any) []string {
	var p []string
	if got, want := str(step, "task"), ref(m); got != want {
		return []string{fmt.Sprintf("the step uses %s, not %s", got, want)}
	}
	given, ok := step["inputs"].(map[string]any)
	if !ok && step["inputs"] != nil {
		return []string{"inputs is not a mapping"}
	}
	declared := map[string]map[string]any{}
	for _, in := range list(m["inputs"]) {
		declared[str(in, "name")] = in
	}
	for _, k := range slices.Sorted(maps.Keys(given)) {
		in := declared[k]
		v := given[k]
		if in == nil {
			p = append(p, "the input "+k+" is not in task.yaml")
			continue
		}
		if s, ok := v.(string); ok && strings.Contains(s, "$(") {
			continue
		}
		switch str(in, "type") {
		case "pickList":
			if !slices.Contains(options(in), fmt.Sprint(v)) {
				p = append(p, fmt.Sprintf("the input %s is %v, not one of %s", k, v, strings.Join(options(in), ", ")))
			}
		case "boolean":
			if _, ok := v.(bool); !ok {
				p = append(p, fmt.Sprintf("the input %s is %v, not true or false", k, v))
			}
		case "int":
			if _, ok := v.(int64); !ok {
				p = append(p, fmt.Sprintf("the input %s is %v, not a whole number", k, v))
			}
		}
	}
	for _, in := range list(m["inputs"]) {
		name := str(in, "name")
		if in["required"] == true && str(in, "default") == "" && strings.TrimSpace(str(given, name)) == "" {
			p = append(p, "the required input "+name+" is missing")
		}
	}
	return p
}

// checkBlocks checks the ```yaml blocks of a hand-written page: each parses, and each task step is valid for
// a task of this repository. A missing page is skipped.
func checkBlocks(fsys fs.FS, name string, catalogue map[string]map[string]any) []string {
	b, err := fs.ReadFile(fsys, name)
	if err != nil {
		return nil
	}
	var p []string
	blocks := strings.Split(strings.ReplaceAll(string(b), "\r\n", "\n"), "```yaml\n")
	for i, blk := range blocks[1:] {
		y, _, _ := strings.Cut(blk, "```")
		v, err := yamlite.Parse([]byte(y))
		if err != nil {
			p = append(p, fmt.Sprintf("%s: yaml block %d does not parse: %v", name, i+1, err))
			continue
		}
		walk(v, func(step map[string]any) {
			m := catalogue[str(step, "task")]
			if m == nil {
				p = append(p, fmt.Sprintf("%s: yaml block %d: no task of this repository is %s", name, i+1, str(step, "task")))
				return
			}
			for _, msg := range checkStep(m, step) {
				p = append(p, fmt.Sprintf("%s: yaml block %d: %s: %s", name, i+1, str(step, "task"), msg))
			}
		})
	}
	return p
}

// md escapes text for Markdown outside its `code` spans; cell also makes it fit one table cell.
func md(s string) string {
	parts := strings.Split(s, "`")
	for i := 0; i < len(parts); i += 2 {
		parts[i] = strings.NewReplacer(`\`, `\\`, "*", `\*`, "<", "&lt;").Replace(parts[i])
	}
	return strings.Join(parts, "`")
}

func cell(s string) string {
	return strings.NewReplacer("|", `\|`, "\n", " ").Replace(md(strings.TrimSpace(s)))
}

func code(s string) string {
	return "`" + strings.NewReplacer("|", `\|`, "\n", " ").Replace(s) + "`"
}

// page is the Markdown page of one task.
func page(t task) string {
	m := t.manifest
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	w("<!-- Generated by tools/docgen from %s/task.yaml and doc.yml. Do not edit: change those and run go run ./tools/docgen. -->\n\n", t.dir)
	w("# %s\n\n", md(str(m, "friendlyName")))
	w("| Item | Value |\n|---|---|\n")
	w("| Step | `task: %s` |\n", ref(m))
	w("| Version | %s |\n", str(m, "version"))
	w("| Runs on | %s |\n", strings.Join(platforms(m), ", "))
	w("| Category | %s |\n", cell(str(m, "category")))
	if v := str(m, "minimumAgentVersion"); v != "" {
		w("| Minimum agent | %s |\n", v)
	}
	w("| Source | [%s](../../%s) |\n\n", t.dir, t.dir)
	w("%s\n\n", md(str(m, "description")))
	if s := str(t.doc, "summary"); s != "" {
		w("%s\n\n", md(strings.TrimSpace(s)))
	}
	if s := str(t.doc, "needs"); s != "" {
		w("## Needs\n\n%s\n\n", md(strings.TrimSpace(s)))
	}

	w("## Inputs\n\n")
	if ins := list(m["inputs"]); len(ins) == 0 {
		w("None.\n\n")
	} else {
		w("| Input | Label | Type | Required | Default | Allowed values | Help |\n|---|---|---|---|---|---|---|\n")
		for _, in := range ins {
			req, def, allowed := "No", "—", "—"
			if in["required"] == true {
				req = "Yes"
			}
			if d := str(in, "default"); d != "" {
				def = code(d)
			}
			switch str(in, "type") {
			case "pickList":
				labels, _ := in["options"].(map[string]any)
				var l []string
				for _, k := range options(in) {
					l = append(l, code(k)+" ("+cell(str(labels, k))+")")
				}
				allowed = strings.Join(l, "<br>")
			case "boolean":
				allowed = "`true`, `false`"
			}
			w("| `%s` | %s | %s | %s | %s | %s | %s |\n", str(in, "name"), cell(str(in, "label")), code(str(in, "type")),
				req, def, allowed, cell(str(in, "helpMarkDown")))
		}
		w("\n")
	}

	w("## Outputs\n\n")
	outs, _ := t.doc["outputs"].(map[string]any)
	if names := outputNames(m); len(names) == 0 {
		w("None.\n\n")
	} else {
		w("Read an output in a later step of the job as `$(<step name>.<output>)`; the step needs a `name`.\n\n")
		w("| Output | What it holds |\n|---|---|\n")
		for _, o := range names {
			w("| `%s` | %s |\n", o, cell(str(outs, o)))
		}
		w("\n")
	}

	if examples, _ := t.doc["examples"].([]any); len(examples) > 0 {
		w("## Examples\n\n")
		for _, e := range examples {
			em, _ := e.(map[string]any)
			w("### %s\n\n%s\n\n```yaml\n%s\n```\n\n", md(str(em, "title")), md(strings.TrimSpace(str(em, "description"))),
				strings.TrimRight(str(em, "yaml"), "\n"))
		}
	}
	if notes, _ := t.doc["notes"].([]any); len(notes) > 0 {
		w("## Notes\n\n")
		for _, n := range notes {
			w("- %s\n", md(strings.TrimSpace(fmt.Sprint(n))))
		}
		w("\n")
	}
	w("---\n\n[All tasks](README.md) · [YAML reference](../yaml-reference.md): how a step uses a task, its inputs and its outputs.\n")
	return b.String()
}

// index is docs/tasks/README.md; a task of no family is a problem.
func index(tasks []task, problems *[]string) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	w("<!-- Generated by tools/docgen. Do not edit: run go run ./tools/docgen. -->\n\n# Task reference\n\n")
	w("Every plugin task of this repository, with its inputs, outputs and examples. Each page is generated from the task's `task.yaml` and `doc.yml`. ")
	w("For how a pipeline step uses a task, see the [YAML reference](../yaml-reference.md).\n\n")
	groups := make([][]task, len(families))
	for _, t := range tasks {
		name, best, longest := str(t.manifest, "name"), -1, 0
		for i, f := range families { // the longest prefix wins, so WinIis beats Win
			for _, p := range f.prefixes {
				if strings.HasPrefix(name, p) && len(p) > longest {
					best, longest = i, len(p)
				}
			}
		}
		if best < 0 {
			*problems = append(*problems, t.dir+": the name "+name+" has no family in the index")
			continue
		}
		groups[best] = append(groups[best], t)
	}
	w("There are %d tasks:", len(tasks))
	for i, f := range families {
		sep := ","
		if i == len(families)-1 {
			sep = "."
		}
		w(" [%s](#%s) (%d)%s", f.title, anchor(f.title), len(groups[i]), sep)
	}
	w("\n\n")
	for i, f := range families {
		w("## %s\n\n%s\n\n| Task | Runs on | What it does |\n|---|---|---|\n", f.title, f.intro)
		for _, t := range groups[i] {
			m := t.manifest
			w("| [`%s`](%s.md) | %s | %s |\n", ref(m), str(m, "name"), strings.Join(platforms(m), ", "), cell(str(m, "description")))
		}
		w("\n")
	}
	return b.String()
}

func anchor(title string) string { return strings.ReplaceAll(strings.ToLower(title), " ", "-") }

// write puts the pages under root, with LF line endings.
func write(root string, pages map[string]string) error {
	for _, name := range slices.Sorted(maps.Keys(pages)) {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, []byte(pages[name]), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// compare lists the pages that differ from the files on disk, and the stale ones.
func compare(fsys fs.FS, pages map[string]string) []string {
	var p []string
	for _, name := range slices.Sorted(maps.Keys(pages)) {
		b, err := fs.ReadFile(fsys, name)
		if err != nil || strings.ReplaceAll(string(b), "\r\n", "\n") != pages[name] {
			p = append(p, name+": out of date, run go run ./tools/docgen")
		}
	}
	return append(p, stale(fsys, pages)...)
}

// stale lists the pages under docs/tasks that no task writes.
func stale(fsys fs.FS, pages map[string]string) []string {
	var p []string
	files, _ := fs.Glob(fsys, "docs/tasks/*.md")
	for _, f := range files {
		if _, ok := pages[f]; !ok {
			p = append(p, f+": no task writes this page; delete it")
		}
	}
	return p
}
