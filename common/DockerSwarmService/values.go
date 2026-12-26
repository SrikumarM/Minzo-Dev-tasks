// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/yamlite"
)

// Small value parsers shared by the inputs. Every error names the input.

var (
	objName   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	imageRef  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/:@+-]{0,511}$`)
	envKey    = regexp.MustCompile(`^[^=\s]+$`)
	sizeValue = regexp.MustCompile(`^(?i)([0-9]+(?:\.[0-9]+)?)\s*([kmgtp]?)i?b?$`)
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
	if v == "" || strings.ContainsRune(v, ' ') || strings.HasPrefix(v, "-") {
		return fmt.Errorf("the input %s value %q must not be empty, hold a space or start with -", name, v)
	}
	return nil
}

// lines reads a multiLine input as items, one per line or separated by commas; each must be a word.
func lines(name string) ([]string, error) {
	out := task.List(name)
	for _, v := range out {
		if err := word(name, v); err != nil {
			return nil, err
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
		case strings.HasPrefix(k, "-") || strings.ContainsAny(k, " \t"):
			return nil, fmt.Errorf("the input %s line %d: the key %q starts with - or holds a space", name, n+1, k)
		}
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("the input %s gives the key %s twice", name, k)
		}
		m[k] = v
	}
	if len(m) == 0 {
		return nil, nil
	}
	return m, nil
}

// bytesOf reads a size such as 512, 64k, 1.5g or 2GB (powers of 1024) as bytes.
func bytesOf(name, v string) (int64, error) {
	m := sizeValue.FindStringSubmatch(v)
	f, err := 0.0, error(nil)
	if m != nil {
		f, err = strconv.ParseFloat(m[1], 64)
	}
	if m == nil || err != nil {
		return 0, fmt.Errorf("%s is %q, not a size such as 512m or 1g", name, v)
	}
	if m[2] != "" {
		f *= math.Pow(1024, float64(strings.Index("kmgtp", strings.ToLower(m[2]))+1))
	}
	if f >= 1<<62 {
		return 0, fmt.Errorf("%s is %q, which is too big", name, v)
	}
	return int64(f), nil
}

// duration reads a time such as 30s, 1m30s or a plain number of seconds.
func duration(name, s string) (time.Duration, error) {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 && n < 1<<33 {
		return time.Duration(n) * time.Second, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("%s is %q, not a time such as 30s or 1m30s", name, s)
	}
	return d, nil
}

// words reads a command: a YAML list such as ["sh", "-c", "echo hi"], or one line split as a shell would
// (' and " quotes, \ escapes) without expanding anything. No word may hold a control character.
func words(name string) ([]string, error) {
	v := task.Input(name)
	if v == "" {
		return nil, nil
	}
	var out []string
	if strings.HasPrefix(v, "[") {
		doc, err := yamlite.Parse([]byte(v))
		if err != nil {
			return nil, yamlErr(name, "starts with [ but is not a list", err)
		}
		list, ok := doc.([]any)
		if !ok {
			return nil, fmt.Errorf("the input %s starts with [ but is not a list", name)
		}
		for _, x := range list {
			switch x.(type) {
			case []any, map[string]any, nil:
				return nil, fmt.Errorf("the input %s list holds an item that is not text", name)
			}
			out = append(out, fmt.Sprint(x))
		}
	} else {
		var cur strings.Builder
		inWord, quote := false, rune(0)
		rs := []rune(v)
		for i := 0; i < len(rs); i++ {
			c := rs[i]
			switch {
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
	}
	for _, w := range out {
		if hasCtl(w) || strings.ContainsRune(w, '\t') {
			return nil, fmt.Errorf("the input %s holds a control character", name)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the input %s holds no word", name)
	}
	return out, nil
}

// shellQuote joins words for the CLI's --entrypoint and --args, which split their value as a shell
// would. Every word is single-quoted, so no character in it is special.
func shellQuote(ws []string) string {
	out := make([]string, len(ws))
	for i, w := range ws {
		out[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}

// csvField joins key=value fields as the docker CLI reads --mount, --network, --publish, --secret and
// --config: CSV, quoted where needed.
func csvField(fields ...string) string {
	var b strings.Builder
	w := csv.NewWriter(&b)
	_ = w.Write(fields)
	w.Flush()
	return strings.TrimSuffix(b.String(), "\n")
}

// yamlErr names the input and the line only: the parser quotes the text there, which may be a password
// not masked yet.
func yamlErr(name, what string, err error) error {
	var e *yamlite.Error
	if errors.As(err, &e) {
		return fmt.Errorf("the input %s %s: check line %d", name, what, e.Line)
	}
	return fmt.Errorf("the input %s %s", name, what)
}

// yamlInput reads a structured input (YAML or JSON); nil when empty.
func yamlInput(name string) (any, error) {
	v := task.Input(name)
	if v == "" {
		return nil, nil
	}
	doc, err := yamlite.Parse([]byte(v))
	if err != nil {
		return nil, yamlErr(name, "is not valid YAML", err)
	}
	if doc == nil {
		return nil, fmt.Errorf("the input %s holds no value", name)
	}
	return doc, nil
}

// yamlList reads an input holding a YAML list (a single item is taken as a list of one); nil when empty.
func yamlList(name string) ([]any, error) {
	doc, err := yamlInput(name)
	if doc == nil || err != nil {
		return nil, err
	}
	list, ok := doc.([]any)
	if !ok {
		list = []any{doc}
	}
	if len(list) > 256 {
		return nil, fmt.Errorf("the input %s holds more than 256 items", name)
	}
	return list, nil
}

// fields is one YAML mapping of a structured input, read key by key; unknown keys are errors.
type fields struct {
	what string
	m    map[string]any
}

func asFields(what string, v any, keys ...string) (*fields, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a mapping of keys and values", what)
	}
	for k := range m {
		if !strings.Contains(" "+strings.Join(keys, " ")+" ", " "+k+" ") {
			return nil, fmt.Errorf("%s has the unknown key %q (known: %s)", what, beforeEq(k), strings.Join(keys, ", "))
		}
	}
	return &fields{what: what, m: m}, nil
}

func (f *fields) has(k string) bool { return f.m[k] != nil }

// str is a text key; numbers and booleans are written as text. It holds no control character.
func (f *fields) str(k string) (string, error) {
	v := f.m[k]
	switch v.(type) {
	case nil:
		return "", nil
	case []any, map[string]any:
		return "", fmt.Errorf("%s key %s must be a single value", f.what, k)
	}
	s := strings.TrimSpace(fmt.Sprint(v))
	if hasCtl(s) || strings.ContainsRune(s, '\t') {
		return "", fmt.Errorf("%s key %s holds a control character", f.what, k)
	}
	return s, nil
}

// word is a str key that must not hold a space or start with -.
func (f *fields) word(k string) (string, error) {
	s, err := f.str(k)
	if err == nil && s != "" && (strings.ContainsRune(s, ' ') || strings.HasPrefix(s, "-")) {
		err = fmt.Errorf("%s key %s is %q, which holds a space or starts with -", f.what, k, s)
	}
	return s, err
}

// choice is a str key that must be one of options (or missing).
func (f *fields) choice(k string, options ...string) (string, error) {
	s, err := f.str(k)
	if err == nil && s != "" && !strings.Contains(" "+strings.Join(options, " ")+" ", " "+s+" ") {
		err = fmt.Errorf("%s key %s is %q, not one of %s", f.what, k, s, strings.Join(options, ", "))
	}
	return s, err
}

// num is a whole-number key within lo..hi, as text; "" when missing.
func (f *fields) num(k string, lo, hi int64) (string, error) {
	s, err := f.str(k)
	if err != nil || s == "" {
		return s, err
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n < lo || n > hi {
		return "", fmt.Errorf("%s key %s is %q, not a whole number from %d to %d", f.what, k, s, lo, hi)
	}
	return strconv.FormatInt(n, 10), nil
}

// dur is a time key as Go writes it (1m30s); "" when missing.
func (f *fields) dur(k string) (string, error) {
	s, err := f.str(k)
	if err != nil || s == "" {
		return s, err
	}
	d, err := duration(f.what+" key "+k, s)
	return d.String(), err
}

// flag is a boolean key: set is false when the key is missing.
func (f *fields) flag(k string) (value, set bool, err error) {
	v := f.m[k]
	if v == nil {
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
	v := f.m[k]
	if v == nil {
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
		if s == "" || hasCtl(s) || strings.ContainsRune(s, '\t') {
			return nil, fmt.Errorf("%s key %s holds an empty value or a control character", f.what, k)
		}
		out = append(out, s)
	}
	return out, nil
}

// dict is a key holding a mapping of text values.
func (f *fields) dict(k string) (map[string]string, error) {
	v := f.m[k]
	if v == nil {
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
		switch mv.(type) {
		case []any, map[string]any:
			return nil, fmt.Errorf("%s key %s has a nested value at %q", f.what, k, beforeEq(mk))
		}
		if hasCtl(mk+s) || strings.ContainsRune(mk+s, '\t') || strings.ContainsAny(mk, "= ") || mk == "" || strings.HasPrefix(mk, "-") {
			// Only the part before =: an unquoted o: user=u,password=p in a flow mapping makes password=p a key.
			return nil, fmt.Errorf("%s key %s has a bad entry %q", f.what, k, beforeEq(mk))
		}
		out[mk] = s
	}
	return out, nil
}

// beforeEq is s up to its first =, for an error that must not show an option's value.
func beforeEq(s string) string {
	k, _, _ := strings.Cut(s, "=")
	return k
}

// octal reads a file mode written as octal digits (0440 or 440), at most 07777.
func octal(what, s string) (uint32, error) {
	n, err := strconv.ParseUint(s, 8, 32)
	if err != nil || n > 0o7777 {
		return 0, fmt.Errorf("%s is %q, not a file mode in octal digits such as 0440", what, s)
	}
	return uint32(n), nil
}

// sensitive says whether an option looks like a credential (a key or value naming a password, token,
// secret, key or auth): such values are masked in the step log.
func sensitive(k, v string) bool {
	s := strings.ToLower(k + "=" + v)
	for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return userinfo(s)
}

var userinfoRe = regexp.MustCompile(`://[^/\s]*@`)

// userinfo says whether s holds a URL with a user (and maybe a password) before its host.
func userinfo(s string) bool { return userinfoRe.MatchString(s) }

// shown is the text of a command, args, healthcheck or labels item as the diff shows it. Each line is one
// label, one argument or a whole shell command line; one that looks like a credential is hidden: only its
// value when it is key=value, the whole line otherwise. A bare flag naming a credential (--requirepass)
// stays, and the next line, its value, is hidden.
func shown(v string) string {
	lines, after := strings.Split(v, "\n"), false
	for i, line := range lines {
		k, val, eq := strings.Cut(line, "=")
		bad, word := sensitive(line, ""), !strings.ContainsAny(line, " \t")
		switch {
		case after:
			lines[i] = hidden(line)
		case !bad:
		case eq && k != "" && !strings.ContainsAny(k, " \t"):
			lines[i] = k + "=" + hidden(val)
		case !strings.HasPrefix(line, "-") || !word:
			lines[i] = hidden(line)
		}
		after = bad && !eq && word && strings.HasPrefix(line, "-")
	}
	return strings.Join(lines, "\n")
}
