// SPDX-License-Identifier: Apache-2.0

// KubeConfig builds or updates a kubeconfig file from given clusters, users and contexts, writing it only
// when its content changes.
package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textfile"
	"minzo.dev/plugins/internal/yamlite"
)

func main() { task.Main(run) }

// section is one named list of a kubeconfig: the list key, the key of each entry's body, and the body's
// keys with their kind of value.
type section struct {
	list, body string
	keys       map[string]string // key -> "text", "bool", "base64", "url" or "mapping"
	need       []string          // keys an entry must end up with
}

var sections = []section{
	{"clusters", "cluster", map[string]string{"server": "url", "certificate-authority": "text", "certificate-authority-data": "base64",
		"insecure-skip-tls-verify": "bool", "proxy-url": "url", "tls-server-name": "text"}, []string{"server"}},
	{"users", "user", map[string]string{"auth-provider": "mapping", "client-certificate": "text", "client-certificate-data": "base64",
		"client-key": "text", "client-key-data": "base64", "exec": "mapping", "password": "text", "token": "text", "username": "text"}, nil},
	{"contexts", "context", map[string]string{"cluster": "text", "user": "text", "namespace": "text"}, []string{"cluster", "user"}},
}

// shown is a key for an error. A users key is not shown: token:abc with no space is one key holding a secret.
func (s section) shown(k string) string {
	if s.body == "user" {
		return "(not shown, as it may hold a secret)"
	}
	return fmt.Sprintf("%q", k)
}

// entry is one item of a clusters, users or contexts input.
type entry struct {
	name, behavior string
	body           map[string]any
}

func control(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// yamlInput parses a YAML input; an error names the input and the line, never the text, which may hold a secret.
func yamlInput(name string) (any, error) {
	in := task.Input(name)
	if in == "" {
		return nil, nil
	}
	v, err := yamlite.Parse([]byte(in))
	if err != nil {
		var ye *yamlite.Error
		if errors.As(err, &ye) {
			return nil, fmt.Errorf("the input %s is not YAML this task reads (line %d)", name, ye.Line)
		}
		return nil, fmt.Errorf("the input %s is not YAML this task reads", name)
	}
	return v, nil
}

// maskUser masks the secrets of a user body before anything else looks at it.
func maskUser(body map[string]any) {
	for _, k := range []string{"token", "password", "client-key-data"} {
		if s, ok := body[k].(string); ok {
			kube.Secret(s)
		}
	}
	if cfg, ok := dig(body, "auth-provider", "config").(map[string]any); ok {
		for _, v := range cfg {
			if s, ok := v.(string); ok {
				kube.Secret(s)
			}
		}
	}
	if env, ok := dig(body, "exec", "env").([]any); ok {
		for _, e := range env {
			if s, ok := dig(e, "value").(string); ok {
				kube.Secret(s)
			}
		}
	}
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

// parseSection reads the clusters, users or contexts input.
func parseSection(s section) ([]entry, error) {
	v, err := yamlInput(s.list)
	if err != nil || v == nil {
		return nil, err
	}
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("the input %s must be a YAML list of entries with name and %s", s.list, s.body)
	}
	if s.body == "user" { // mask first: a later error must not be the first place a secret shows
		for _, it := range list {
			if b, ok := dig(it, "user").(map[string]any); ok {
				maskUser(b)
			}
		}
	}
	var out []entry
	seen := map[string]bool{}
	for i, it := range list {
		where := fmt.Sprintf("the input %s entry %d", s.list, i+1)
		m, ok := it.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be a mapping with name and %s", where, s.body)
		}
		var e entry
		for k, x := range m {
			switch k {
			case "name", "behavior":
				str, ok := x.(string)
				if !ok || str == "" || control(str) {
					return nil, fmt.Errorf("%s: %s must be one line of text (quote it)", where, k)
				}
				if k == "name" {
					e.name = str
				} else {
					e.behavior = str
				}
			case s.body:
				if e.body, ok = x.(map[string]any); !ok {
					return nil, fmt.Errorf("%s: %s must be a mapping", where, s.body)
				}
			default:
				return nil, fmt.Errorf("%s has the key %s: use name, behavior and %s", where, s.shown(k), s.body)
			}
		}
		if e.name == "" {
			return nil, fmt.Errorf("%s has no name", where)
		}
		where += " (" + e.name + ")"
		if seen[e.name] {
			return nil, fmt.Errorf("%s: the name is given twice", where)
		}
		seen[e.name] = true
		switch e.behavior {
		case "":
			e.behavior = "merge"
		case "merge", "replace", "keep", "remove":
		default:
			return nil, fmt.Errorf("%s: behavior must be merge, replace, keep or remove", where)
		}
		if e.body == nil && e.behavior != "remove" {
			return nil, fmt.Errorf("%s needs %s, or behavior remove", where, s.body)
		}
		for k, x := range e.body {
			if err := checkValue(s.keys[k], x); err != nil {
				if s.keys[k] == "" {
					return nil, fmt.Errorf("%s: %s has the key %s, which this task does not know", where, s.body, s.shown(k))
				}
				return nil, fmt.Errorf("%s: %s.%s %v", where, s.body, k, err)
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// checkValue checks one body value against its kind. The value is never in the error.
func checkValue(kind string, x any) error {
	s, isText := x.(string)
	switch kind {
	case "":
		return errors.New("unknown key")
	case "bool":
		if _, ok := x.(bool); !ok {
			return errors.New("must be true or false")
		}
		return nil
	case "mapping":
		if _, ok := x.(map[string]any); !ok {
			return errors.New("must be a mapping")
		}
		return nil
	}
	if !isText || s == "" || control(s) {
		return errors.New("must be one line of text (quote it)")
	}
	switch kind {
	case "base64":
		if _, err := base64.StdEncoding.DecodeString(s); err != nil {
			return errors.New("must be base64 text")
		}
	case "url":
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || u.User != nil || strings.Contains(s, " ") ||
			u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "socks5" {
			return errors.New("must be an http or https URL with no user name or password in it")
		}
	}
	return nil
}

// filePath checks a path input: an absolute path (or one starting with ~), no .., not a folder.
func filePath(name, p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("the input %s starts with ~ but the agent user has no home folder", name)
		}
		p = filepath.Join(home, p[1:])
	}
	switch {
	case control(p):
		return "", fmt.Errorf("the input %s holds a control character", name)
	case !filepath.IsAbs(p):
		return "", fmt.Errorf("the input %s %q must be an absolute path", name, p)
	case strings.Contains("/"+filepath.ToSlash(p)+"/", "/../"):
		return "", fmt.Errorf("the input %s %q must not hold ..", name, p)
	}
	if fi, err := os.Stat(p); err == nil && fi.IsDir() {
		return "", fmt.Errorf("the input %s %q is a folder, not a file", name, p)
	}
	return filepath.Clean(p), nil
}

// load reads a kubeconfig file; exists is false when there is none.
func load(name, path string) (cfg map[string]any, exists bool, mode fs.FileMode, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, 0, nil
	}
	if err != nil {
		return nil, false, 0, fmt.Errorf("the input %s: cannot read %s: %v", name, path, errors.Unwrap(err))
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, false, 0, err
	}
	// Another user's file (one planted in a shared folder) would keep its owner, who could then read the credentials.
	if who, err := foreignOwner(path, fi); err != nil || who != "" {
		if err != nil {
			return nil, false, 0, fmt.Errorf("the input %s: cannot read the owner of %s: %v", name, path, err)
		}
		return nil, false, 0, fmt.Errorf("the input %s: %s belongs to %s, not to the agent's user, so it is left as it is", name, path, who)
	}
	v, err := yamlite.Parse(data)
	if err != nil {
		line := 0
		var ye *yamlite.Error
		if errors.As(err, &ye) {
			line = ye.Line
		}
		return nil, false, 0, fmt.Errorf("the input %s: %s is not a kubeconfig this task can read (line %d); it is left as it is", name, path, line)
	}
	if v == nil {
		return map[string]any{}, true, fi.Mode().Perm(), nil
	}
	if cfg, ok := v.(map[string]any); ok {
		return cfg, true, fi.Mode().Perm(), nil
	}
	return nil, false, 0, fmt.Errorf("the input %s: %s is not a kubeconfig (not a YAML mapping); it is left as it is", name, path)
}

func run(r *task.Run) error {
	p, err := task.Required("path")
	if err != nil {
		return err
	}
	if p, err = filePath("path", p); err != nil {
		return err
	}
	dest := p
	if d := task.Input("dest"); d != "" {
		if dest, err = filePath("dest", d); err != nil {
			return err
		}
	}
	current := task.Input("currentContext")
	if control(current) {
		return errors.New("the input currentContext holds a control character")
	}
	prefs, err := yamlInput("preferences")
	if err != nil {
		return err
	}
	if _, ok := prefs.(map[string]any); prefs != nil && !ok {
		return errors.New("the input preferences must be a YAML mapping")
	}
	entries := make([][]entry, len(sections))
	for i, s := range sections {
		if entries[i], err = parseSection(s); err != nil {
			return err
		}
	}

	cfg, _, _, err := load("path", p)
	if err != nil {
		return err
	}
	if cfg == nil {
		cfg = map[string]any{"preferences": map[string]any{}, "clusters": []any{}, "users": []any{}, "contexts": []any{}}
	}
	for k, v := range map[string]string{"apiVersion": "v1", "kind": "Config"} {
		if cfg[k] == nil {
			cfg[k] = v
		}
	}
	var what []string
	for i, s := range sections {
		w, err := apply(cfg, s, entries[i])
		if err != nil {
			return err
		}
		what = append(what, w...)
	}
	if prefs != nil && !jsonEqual(cfg["preferences"], prefs) {
		cfg["preferences"] = prefs
		what = append(what, "set the preferences")
	}
	if current != "" {
		if !hasName(cfg["contexts"], current) {
			return fmt.Errorf("the input currentContext %q names no context of the kubeconfig", current)
		}
		if cfg["current-context"] != current {
			cfg["current-context"] = current
			what = append(what, "set the current context to "+current)
		}
	} else if cc, _ := cfg["current-context"].(string); cc != "" && !hasName(cfg["contexts"], cc) {
		// Left naming a removed context, every later kubectl or helm call without --context fails.
		for _, e := range entries[2] {
			if e.behavior == "remove" && e.name == cc {
				cfg["current-context"] = ""
				what = append(what, "clear the current context, as context "+cc+" is removed")
			}
		}
	}
	if err := plainLogin(cfg, entries); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return fmt.Errorf("the kubeconfig cannot be written: %v", err)
	}
	data = append(data, '\n')

	old, exists, mode, err := load("dest", dest)
	if err != nil {
		return err
	}
	// Only the content counts: a file of the same content in another layout is not rewritten.
	same := exists && jsonEqual(old, cfg)
	loose := exists && runtime.GOOS != "windows" && mode&0o077 != 0
	if !same || loose {
		verb := "update "
		if !exists {
			verb = "create "
		}
		if same {
			what = []string{"make it readable by its owner only"}
		} else if len(what) == 0 {
			what = []string{"write the merged content"}
		}
		if err := r.Change(verb+dest+": "+strings.Join(what, ", "), func() error { return write(dest, data, exists, loose, !same) }); err != nil {
			return err
		}
	}
	cc, _ := cfg["current-context"].(string)
	task.SetOutput("dest", dest)
	task.SetOutput("currentContext", cc)
	return nil
}

// plainLogin refuses a context this step touches (its own entry, or its cluster's or user's) that would send
// a token or password over plain http to another machine. The URL stays out of the error: one already in
// the file may hold a password.
func plainLogin(cfg map[string]any, entries [][]entry) error {
	given := make([]map[string]bool, len(entries))
	for i, es := range entries {
		given[i] = map[string]bool{}
		for _, e := range es {
			given[i][e.name] = true
		}
	}
	body := func(s section, name string) any {
		l, _ := cfg[s.list].([]any)
		if i := index(l, name); i >= 0 {
			return dig(l[i], s.body)
		}
		return nil
	}
	contexts, _ := cfg["contexts"].([]any)
	for _, it := range contexts {
		name, _ := dig(it, "name").(string)
		cl, _ := dig(it, "context", "cluster").(string)
		us, _ := dig(it, "context", "user").(string)
		if !given[0][cl] && !given[1][us] && !given[2][name] {
			continue
		}
		server, _ := dig(body(sections[0], cl), "server").(string)
		u, err := url.Parse(server)
		if err != nil || !kube.PlainHTTP(u) {
			continue
		}
		if user := body(sections[1], us); dig(user, "token") != nil || dig(user, "password") != nil {
			return fmt.Errorf("the context %s sends the token or password of user %s over plain http, unencrypted: give cluster %s an https server (http only to this machine, such as http://localhost)", name, us, cl)
		}
	}
	return nil
}

// write writes the kubeconfig readable by its owner only (on Windows, file modes do not apply).
func write(dest string, data []byte, exists, loose, content bool) error {
	if !exists {
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		// Made 0600 first, so the content never sits in a file others can read; textfile keeps the mode.
		f, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		f.Close()
		if err := textfile.Write(dest, data); err != nil {
			os.Remove(dest)
			return err
		}
		return nil
	}
	if loose {
		if err := os.Chmod(dest, 0o600); err != nil {
			return err
		}
	}
	if !content {
		return nil
	}
	return textfile.Write(dest, data)
}

// jsonEqual compares as JSON, where the YAML 1 and 1.0 of a reread file are the same number.
func jsonEqual(a, b any) bool {
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(x) == string(y)
}

func hasName(list any, name string) bool {
	l, _ := list.([]any)
	return index(l, name) >= 0
}

func index(l []any, name string) int {
	for i, it := range l {
		if dig(it, "name") == name {
			return i
		}
	}
	return -1
}

// apply merges the entries into the section's list of cfg and says what changed.
func apply(cfg map[string]any, s section, entries []entry) ([]string, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	var list []any
	switch l := cfg[s.list].(type) {
	case nil:
	case []any:
		list = l
	default:
		return nil, fmt.Errorf("the kubeconfig at path has %s that is not a list; it is left as it is", s.list)
	}
	var what []string
	for _, e := range entries {
		i := index(list, e.name)
		var next any
		switch {
		case e.behavior == "remove":
			if i >= 0 {
				list = append(list[:i:i], list[i+1:]...)
				what = append(what, "remove "+s.body+" "+e.name)
			}
			continue
		case i < 0:
			next = map[string]any{"name": e.name, s.body: e.body}
		case e.behavior == "keep":
			continue
		case e.behavior == "replace":
			next = map[string]any{"name": e.name, s.body: e.body}
		default:
			next = merge(list[i], map[string]any{s.body: e.body})
		}
		body, _ := dig(next, s.body).(map[string]any)
		for _, k := range s.need {
			if _, ok := body[k].(string); !ok {
				return nil, fmt.Errorf("the input %s entry %s needs %s.%s", s.list, e.name, s.body, k)
			}
		}
		switch {
		case i < 0:
			list = append(list, next)
			what = append(what, "add "+s.body+" "+e.name)
		case !jsonEqual(list[i], next):
			list[i] = next
			what = append(what, "change "+s.body+" "+e.name)
		}
	}
	if len(what) > 0 {
		if list == nil {
			list = []any{}
		}
		cfg[s.list] = list
	}
	return what, nil
}

// merge is a copy of old with new laid over it: mappings merge key by key, anything else is replaced.
func merge(old, new any) any {
	o, ok1 := old.(map[string]any)
	n, ok2 := new.(map[string]any)
	if !ok1 || !ok2 {
		return new
	}
	out := make(map[string]any, len(o)+len(n))
	for k, v := range o {
		out[k] = v
	}
	for k, v := range n {
		out[k] = merge(o[k], v)
	}
	return out
}
