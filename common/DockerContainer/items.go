// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/task"
)

// An item is one option given as an input: the docker create flags it adds, the value it wants, how to read
// that value from the container, and the docker update flags that change it in place (nil: recreate).
type item struct {
	key     string   // the comparisons key: the input name
	flags   []string // docker create flags
	want    any      // string, []string (a set) or map[string]string
	cur     func(st *view) any
	extra   func(st *view) any // values the image (or Docker) adds, allowed under strict
	update  []string
	subset  bool // only the keys given are compared, whatever the mode
	mayDrop bool // the daemon drops it where unsupported: an empty current value is not a difference
	hidden  bool // values never shown (env)
}

// view is what the comparison reads: the container's inspect JSON and the image whose defaults count.
type view struct {
	c   map[string]any
	img map[string]any // the reference image's inspect JSON, nil when unknown
	cim map[string]any // the container's own image, nil when unknown
	// peers maps the ID of a container that networkMode, ipcMode or pidMode join to the name the input gives.
	peers map[string]string
}

// peer turns a namespace mode container:<id>, as Docker keeps it, back into container:<name> as the input gives it.
func (st *view) peer(mode string) string {
	if id, ok := strings.CutPrefix(mode, "container:"); ok && st.peers[id] != "" {
		return "container:" + st.peers[id]
	}
	return mode
}

// at walks a dotted path through decoded JSON.
func at(m map[string]any, path string) any {
	var v any = m
	for _, p := range strings.Split(path, ".") {
		mm, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = mm[p]
	}
	return v
}

// text is a JSON scalar as text: nil is "", numbers keep their digits.
func text(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	}
	return jsonText(v)
}

func textList(v any) []string {
	var out []string
	if l, ok := v.([]any); ok {
		for _, x := range l {
			out = append(out, text(x))
		}
	}
	return out
}

func textMap(v any) map[string]string {
	out := map[string]string{}
	if m, ok := v.(map[string]any); ok {
		for k, x := range m {
			out[k] = text(x)
		}
	}
	return out
}

func keysOf(v any) []string {
	m, _ := v.(map[string]any)
	return slices.Sorted(maps.Keys(m))
}

func atPath(p string) func(*view) any { return func(st *view) any { return text(at(st.c, p)) } }

func pathBool(p string) func(*view) any {
	return func(st *view) any { return strconv.FormatBool(at(st.c, p) == true) }
}

func pathList(p string, norm func(string) string) func(*view) any {
	return func(st *view) any {
		var out []string
		for _, s := range textList(at(st.c, p)) {
			out = append(out, norm(s))
		}
		return out
	}
}

func pathMap(p string) func(*view) any { return func(st *view) any { return textMap(at(st.c, p)) } }

func same(s string) string { return s }

func set(l []string) map[string]bool {
	m := map[string]bool{}
	for _, s := range l {
		m[s] = true
	}
	return m
}

func empty(v any) bool {
	switch x := v.(type) {
	case string:
		return x == "" || x == "0" || x == "false"
	case []string:
		return len(x) == 0
	case map[string]string:
		return len(x) == 0
	}
	return v == nil
}

// differs compares the item with the container under mode (strict, allow_more_present or ignore).
func (it *item) differs(st *view, mode string) bool {
	if mode == "ignore" {
		return false
	}
	if it.subset {
		mode = "allow_more_present"
	}
	cur := it.cur(st)
	if it.mayDrop && empty(cur) && !empty(it.want) {
		task.Warning(fmt.Sprintf("The container has no %s although it is given: the Docker daemon drops it where the host does not support it, so it is not compared", it.key))
		return false
	}
	switch w := it.want.(type) {
	case string:
		return cur.(string) != w
	case []string:
		c := cur.([]string)
		have := set(c)
		for _, x := range w {
			if !have[x] {
				return true
			}
		}
		if mode == "strict" {
			want, extra := set(w), map[string]bool{}
			if it.extra != nil {
				extra = set(it.extra(st).([]string))
			}
			for _, x := range c {
				if !want[x] && !extra[x] {
					return true
				}
			}
		}
	case map[string]string:
		c := cur.(map[string]string)
		for k, v := range w {
			if cv, ok := c[k]; !ok || cv != v {
				return true
			}
		}
		if mode == "strict" {
			extra := map[string]string{}
			if it.extra != nil {
				extra = it.extra(st).(map[string]string)
			}
			for k, v := range c {
				if _, ok := w[k]; ok {
					continue
				}
				if ev, ok := extra[k]; !ok || ev != v {
					return true
				}
			}
		}
	}
	return false
}

// describe writes the item's value as lines for the diff; values of a hidden item are not shown, nor any
// value that looks like a credential: a command or entrypoint with such a word, a label, an option.
func (it *item) describe(v any) string {
	var b strings.Builder
	switch x := v.(type) {
	case string:
		if it.hidden || sensitive("", x) {
			x = "(hidden)"
		}
		fmt.Fprintf(&b, "%s %s\n", it.key, x)
	case []string:
		for _, s := range slices.Sorted(slices.Values(x)) {
			if it.hidden || sensitive("", s) {
				s = "(hidden)"
			}
			fmt.Fprintf(&b, "%s %s\n", it.key, s)
		}
	case map[string]string:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			val := x[k]
			if it.hidden || sensitive(k, val) {
				val = "(hidden)"
			}
			fmt.Fprintf(&b, "%s %s=%s\n", it.key, k, val)
		}
	}
	return b.String()
}

// shown is the current value cut to what the item compares, so the diff shows only the given options.
func (it *item) shown(st *view) any {
	cur := it.cur(st)
	if m, ok := cur.(map[string]string); ok && it.subset {
		out := map[string]string{}
		for k := range it.want.(map[string]string) {
			if v, ok := m[k]; ok {
				out[k] = v
			}
		}
		return out
	}
	return cur
}
