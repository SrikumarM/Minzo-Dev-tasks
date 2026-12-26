// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/yamlite"
)

// Small value parsers shared by the inputs. Every error names the input.

var (
	containerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{1,254}$`)
	imageRef      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@+-]{0,511}$`)
	netName       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	envKey        = regexp.MustCompile(`^[^=\s]+$`)
	ulimitName    = regexp.MustCompile(`^[a-z]+$`)
	sizeValue     = regexp.MustCompile(`^(?i)([0-9]+(?:\.[0-9]+)?)\s*([kmgtp]?)i?b?$`)
)

func hasCtl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f })
}

// oneLine checks a value is one line with no control character.
func oneLine(name, v string) error {
	if strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return fmt.Errorf("the input %s holds a line break or a control character", name)
	}
	return nil
}

// word checks a value that names something for the CLI: one line, no space, not starting with -.
func word(name, v string) error {
	if err := oneLine(name, v); err != nil {
		return err
	}
	if strings.ContainsRune(v, ' ') || strings.HasPrefix(v, "-") {
		return fmt.Errorf("the input %s value %q must not hold a space or start with -", name, v)
	}
	return nil
}

// lines reads a multiLine input as items, one per line (also split at commas when commas is true).
func lines(name string, commas bool) ([]string, error) {
	var out []string
	for _, l := range strings.Split(task.Input(name), "\n") {
		parts := []string{l}
		if commas {
			parts = strings.Split(l, ",")
		}
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if hasCtl(p) {
				return nil, fmt.Errorf("the input %s holds a control character", name)
			}
			out = append(out, p)
		}
	}
	return out, nil
}

// pairs reads a multiLine input of key=value lines. A value may hold = and commas.
func pairs(name string) (map[string]string, error) {
	m := map[string]string{}
	for n, line := range strings.Split(task.Input(name), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		switch {
		case !ok || k == "":
			return nil, fmt.Errorf("the input %s line %d needs the form key=value", name, n+1)
		case hasCtl(line):
			return nil, fmt.Errorf("the input %s line %d holds a control character", name, n+1)
		case strings.HasPrefix(k, "-"):
			return nil, fmt.Errorf("the input %s line %d: the key %q starts with -", name, n+1, k)
		}
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("the input %s gives the key %s twice", name, k)
		}
		m[k] = v
	}
	return m, nil
}

// bytesOf reads a size such as 512, 64k, 1.5g or 2GB (powers of 1024) as bytes.
func bytesOf(name, v string) (int64, error) {
	m := sizeValue.FindStringSubmatch(v)
	if m == nil {
		return 0, fmt.Errorf("the input %s is %q, not a size such as 512m or 1g", name, v)
	}
	f, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, fmt.Errorf("the input %s is %q, not a size such as 512m or 1g", name, v)
	}
	if m[2] != "" {
		f *= math.Pow(1024, float64(strings.Index("kmgtp", strings.ToLower(m[2]))+1))
	}
	if f >= 1<<62 {
		return 0, fmt.Errorf("the input %s is %q, which is too big", name, v)
	}
	return int64(f), nil
}

// intOf reads an integer within lo..hi.
func intOf(name, v string, lo, hi int64) (int64, error) {
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < lo || n > hi {
		return 0, fmt.Errorf("the input %s is %q, not a whole number from %d to %d", name, v, lo, hi)
	}
	return n, nil
}

// duration reads a time such as 30s, 1m30s or a plain number of seconds, in nanoseconds.
func duration(name string, v any) (int64, error) {
	s := fmt.Sprint(v)
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 && n < 1<<33 {
		return n * int64(time.Second), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("the input %s has %q, not a time such as 30s or 1m30s", name, s)
	}
	return int64(d), nil
}

// words reads a command: a YAML list such as ["sh", "-c", "echo hi"], or one line split as a shell would
// (' and " quotes, \ escapes) without expanding anything.
func words(name string) ([]string, error) {
	v := task.Input(name)
	if v == "" {
		return nil, nil
	}
	if strings.HasPrefix(v, "[") {
		doc, err := yamlite.Parse([]byte(v))
		list, ok := doc.([]any)
		// Only the line: the parser quotes the text there, which may be a password not masked yet.
		var e *yamlite.Error
		switch {
		case errors.As(err, &e):
			return nil, fmt.Errorf("the input %s starts with [ but is not a list: check line %d", name, e.Line)
		case err != nil || !ok:
			return nil, fmt.Errorf("the input %s starts with [ but is not a list", name)
		}
		var out []string
		for _, x := range list {
			if _, isMap := x.(map[string]any); isMap || x == nil {
				return nil, fmt.Errorf("the input %s list holds an item that is not text", name)
			}
			out = append(out, fmt.Sprint(x))
		}
		return out, nil
	}
	var out []string
	var cur strings.Builder
	inWord, quote := false, rune(0)
	rs := []rune(v)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == 0:
			return nil, fmt.Errorf("the input %s holds a NUL byte", name)
		case quote == '\'':
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteRune(c)
			}
		case c == '\\' && quote == '"':
			if i+1 < len(rs) && strings.ContainsRune(`"\$`+"`", rs[i+1]) {
				i++
			}
			cur.WriteRune(rs[i])
		case quote == '"':
			if c == '"' {
				quote = 0
			} else {
				cur.WriteRune(c)
			}
		case c == '\\':
			if i+1 >= len(rs) {
				return nil, fmt.Errorf("the input %s ends with a lone \\", name)
			}
			i++
			cur.WriteRune(rs[i])
			inWord = true
		case c == '\'' || c == '"':
			quote, inWord = c, true
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("the input %s has a quote that is not closed", name)
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out, nil
}

// shellQuote joins words into one shell command line.
func shellQuote(ws []string) string {
	var out []string
	for _, w := range ws {
		if w != "" && !strings.ContainsAny(w, " \t\n'\"\\$`|&;<>()*?[]{}~#!") {
			out = append(out, w)
		} else {
			out = append(out, "'"+strings.ReplaceAll(w, "'", `'\''`)+"'")
		}
	}
	return strings.Join(out, " ")
}

// csvField joins key=value fields as the docker CLI reads --mount, --network and --gpus: CSV, quoted where needed.
func csvField(fields []string) string {
	var b strings.Builder
	w := csv.NewWriter(&b)
	_ = w.Write(fields)
	w.Flush()
	return strings.TrimSuffix(b.String(), "\n")
}

// yamlInput reads a structured input (YAML or JSON); nil when empty.
func yamlInput(name string) (any, error) {
	v := task.Input(name)
	if v == "" {
		return nil, nil
	}
	doc, err := yamlite.Parse([]byte(v))
	if err != nil {
		// Only the line: the parser quotes the text there, which may be a password not masked yet.
		var e *yamlite.Error
		if errors.As(err, &e) {
			return nil, fmt.Errorf("the input %s is not valid YAML: check line %d", name, e.Line)
		}
		return nil, fmt.Errorf("the input %s is not valid YAML", name)
	}
	return doc, nil
}

// fields is one YAML mapping of a structured input, read key by key; unknown keys are errors.
type fields struct {
	what string
	m    map[string]any
	used map[string]bool
}

func asFields(what string, v any, keys ...string) (*fields, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a mapping of keys and values", what)
	}
	allowed := map[string]bool{}
	for _, k := range keys {
		allowed[k] = true
	}
	for k := range m {
		if !allowed[k] {
			return nil, fmt.Errorf("%s has the unknown key %q (known: %s)", what, k, strings.Join(keys, ", "))
		}
	}
	return &fields{what: what, m: m}, nil
}

// str is a text key; numbers and booleans are written as text.
func (f *fields) str(k string) (string, error) {
	v, ok := f.m[k]
	if !ok || v == nil {
		return "", nil
	}
	switch v.(type) {
	case []any, map[string]any:
		return "", fmt.Errorf("%s key %s must be a single value", f.what, k)
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if hasCtl(s) {
		return "", fmt.Errorf("%s key %s holds a control character", f.what, k)
	}
	return s, nil
}

// flag is a boolean key: set is false when the key is missing.
func (f *fields) flag(k string) (value, set bool, err error) {
	v, ok := f.m[k]
	if !ok || v == nil {
		return false, false, nil
	}
	b, isBool := v.(bool)
	if !isBool {
		return false, true, fmt.Errorf("%s key %s must be true or false", f.what, k)
	}
	return b, true, nil
}

// list is a key holding a list of values (or one value).
func (f *fields) list(k string) ([]string, error) {
	v, ok := f.m[k]
	if !ok || v == nil {
		return nil, nil
	}
	items, isList := v.([]any)
	if !isList {
		items = []any{v}
	}
	var out []string
	for _, x := range items {
		switch x.(type) {
		case []any, map[string]any, nil:
			return nil, fmt.Errorf("%s key %s must be a list of values", f.what, k)
		}
		s := strings.TrimSpace(fmt.Sprint(x))
		if s == "" || hasCtl(s) {
			return nil, fmt.Errorf("%s key %s holds an empty value or a control character", f.what, k)
		}
		out = append(out, s)
	}
	return out, nil
}

// dict is a key holding a mapping of text values.
func (f *fields) dict(k string) (map[string]string, error) {
	v, ok := f.m[k]
	if !ok || v == nil {
		return nil, nil
	}
	m, isMap := v.(map[string]any)
	if !isMap {
		return nil, fmt.Errorf("%s key %s must be a mapping", f.what, k)
	}
	out := map[string]string{}
	for mk, mv := range m {
		s := fmt.Sprint(mv)
		if mv == nil {
			s = ""
		}
		if _, nested := mv.([]any); nested || hasCtl(mk+s) || strings.ContainsRune(mk, '=') || mk == "" {
			return nil, fmt.Errorf("%s key %s has a bad entry %q", f.what, k, mk)
		}
		out[mk] = s
	}
	return out, nil
}

// ip checks an IPv4 or IPv6 address.
func ip(what, v string, six bool) error {
	a, err := netip.ParseAddr(v)
	if err != nil || (a.Is6() && !a.Is4In6()) != six {
		kind := "IPv4"
		if six {
			kind = "IPv6"
		}
		return fmt.Errorf("%s %q is not an %s address", what, v, kind)
	}
	return nil
}

// jsonText is v as compact JSON, for ordered values compared as one text.
func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
