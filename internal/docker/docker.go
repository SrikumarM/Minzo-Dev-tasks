// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/task"
)

// ExecFunc runs one command; Argv[0] is the program. change says whether it is a change (Run) or a read.
type ExecFunc func(c cmdrun.Cmd, change bool) (cmdrun.Result, error)

// Client runs the docker CLI with the daemon inputs. Make one with Open and Close it.
type Client struct {
	global  []string
	env     []string
	timeout time.Duration
	exec    ExecFunc
	dir     string
}

var apiVersion = regexp.MustCompile(`^[0-9]{1,2}\.[0-9]{1,3}$`)

// secrets are the values given to Secret, replaced by *** in a failed command's stderr before it is cut.
// Package-wide, not in a Client: tasks register secrets before Open.
var secrets []string

// Secret masks s in the step log from now on. A value of only blanks is skipped: it would mask every space.
func Secret(s string) {
	if strings.TrimSpace(s) != "" {
		secrets = append(secrets, s)
		fmt.Fprintf(task.Out, "##mz[task.setsecret]%s\n", task.Escape(s))
	}
}

// minHidden is the shortest secret hide replaces: a shorter one would turn every word holding it into
// noise, and a cut cannot split off a useful part of it.
const minHidden = 4

// hide replaces every registered secret in s with ***, the longest first so a secret holding another
// is replaced whole.
func hide(s string) string {
	if len(secrets) == 0 {
		return s
	}
	l := slices.Clone(secrets)
	slices.SortFunc(l, func(a, b string) int { return len(b) - len(a) })
	pairs := make([]string, 0, 2*len(l))
	for _, v := range l {
		if len(v) >= minHidden {
			pairs = append(pairs, v, "***")
		}
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

// cut keeps at most n bytes of s, ending at a rune boundary, and marks a cut with " ...".
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + " ..."
}

// realExec runs the real command; a read logs nothing, as inspect output can hold secrets.
func realExec(c cmdrun.Cmd, change bool) (cmdrun.Result, error) {
	if !change {
		out := task.Out
		task.Out = io.Discard
		defer func() { task.Out = out }()
	}
	return cmdrun.Read(c)
}

// Open reads and checks the daemon inputs (see the package doc) and writes the TLS files.
func Open(exec ExecFunc) (*Client, error) {
	if k := task.Input("clientKey"); isPEM(k) {
		Secret(k)
	}
	c := &Client{exec: exec}
	if c.exec == nil {
		c.exec = realExec
	}
	host := task.Input("dockerHost")
	if host != "" {
		if err := checkHost(host); err != nil {
			return nil, err
		}
	} else if h := strings.ToLower(strings.TrimSpace(os.Getenv("DOCKER_HOST"))); strings.HasPrefix(h, "ssh://") {
		return nil, errors.New("DOCKER_HOST on the agent names an ssh:// host, which is not supported: run the agent on the Docker machine, or set dockerHost")
	}
	tls, _, err := task.Bool("tls")
	if err != nil {
		return nil, err
	}
	verify, _, err := task.Bool("validateCerts")
	if err != nil {
		return nil, err
	}
	files := []struct {
		input, file, flag string
		data              []byte
	}{{"caPath", "ca.pem", "--tlscacert", nil}, {"clientCert", "cert.pem", "--tlscert", nil}, {"clientKey", "key.pem", "--tlskey", nil}}
	useTLS := tls || verify
	for i := range files {
		if files[i].data, err = pemInput(files[i].input); err != nil {
			return nil, err
		}
		useTLS = useTLS || files[i].data != nil
	}
	// caPath is allowed with plain tls too: the docker CLI reads a CA file (caPath, else
	// ~/.docker/ca.pem) even when it does not check the daemon's certificate.
	if (files[1].data == nil) != (files[2].data == nil) {
		return nil, errors.New("the inputs clientCert and clientKey go together: give both or neither")
	}
	if useTLS && host != "" && !strings.HasPrefix(strings.ToLower(host), "tcp://") {
		return nil, errors.New("TLS (tls, validateCerts, caPath, clientCert, clientKey) needs a tcp:// dockerHost")
	}
	if v := task.Input("apiVersion"); v != "" && !strings.EqualFold(v, "auto") {
		if !apiVersion.MatchString(v) {
			return nil, fmt.Errorf("the input apiVersion is %q, not auto or a version such as 1.47", v)
		}
		c.env = append(c.env, "DOCKER_API_VERSION="+v)
	}
	secs, err := task.Int("timeout", 0)
	if err != nil {
		return nil, err
	}
	if secs < 0 || secs > 86400 {
		return nil, fmt.Errorf("the input timeout is %d, not 0 to 86400 seconds", secs)
	}
	c.timeout = time.Duration(secs) * time.Second
	debug, _, err := task.Bool("debug")
	if err != nil {
		return nil, err
	}

	// Every input is valid: only now write anything.
	if useTLS && !verify {
		task.Warning("TLS is on but the daemon's certificate is not checked: set validateCerts")
	}
	if host != "" {
		c.global = append(c.global, "--host="+host)
	}
	if verify {
		c.global = append(c.global, "--tlsverify")
	} else if useTLS {
		c.global = append(c.global, "--tls")
		if files[0].data == nil { // else the CLI fails on a missing ~/.docker/ca.pem it would not use
			c.global = append(c.global, "--tlscacert=")
		}
	}
	for _, f := range files {
		if f.data == nil {
			continue
		}
		p, err := c.TempFile(f.file, f.data)
		if err != nil {
			c.Close()
			return nil, err
		}
		c.global = append(c.global, f.flag+"="+p)
	}
	if debug {
		c.global = append(c.global, "--debug")
	}
	return c, nil
}

// Close removes the temp folder and every file in it.
func (c *Client) Close() {
	if c != nil && c.dir != "" {
		os.RemoveAll(c.dir)
		c.dir = ""
	}
}

// TempFile writes data to a new file name (a plain file name) in the client's temp folder, readable by the
// agent's user only, and returns its path. Close removes it.
func (c *Client) TempFile(name string, data []byte) (string, error) {
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		return "", fmt.Errorf("temp file name %q is not a plain file name", name)
	}
	if c.dir == "" {
		base := os.Getenv("MZ_TEMP")
		if base == "" {
			base = os.TempDir()
		}
		d, err := os.MkdirTemp(base, "mz-docker-*") // 0700
		if err != nil {
			return "", fmt.Errorf("make a temp folder: %w", err)
		}
		c.dir = d
	}
	p := filepath.Join(c.dir, name)
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("write a temp file: %w", err)
	}
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", fmt.Errorf("write a temp file: %w", err)
	}
	return p, nil
}

// Read runs a command that changes nothing, also in checkOnly runs, without logging its output.
func (c *Client) Read(cmd cmdrun.Cmd) (cmdrun.Result, error) { return c.do(cmd, false) }

// Run runs a change through r.Change: in checkOnly it logs "Would <what>" and runs nothing.
func (c *Client) Run(r *task.Run, what string, cmd cmdrun.Cmd) (cmdrun.Result, error) {
	return c.change(r, what, cmd, false)
}

// RunQuiet is Run without logging the command's output, for a change that prints a secret.
func (c *Client) RunQuiet(r *task.Run, what string, cmd cmdrun.Cmd) (cmdrun.Result, error) {
	return c.change(r, what, cmd, true)
}

func (c *Client) change(r *task.Run, what string, cmd cmdrun.Cmd, quiet bool) (cmdrun.Result, error) {
	var res cmdrun.Result
	err := r.Change(what, func() error {
		if quiet {
			out := task.Out
			task.Out = io.Discard
			defer func() { task.Out = out }()
		}
		var e error
		res, e = c.do(cmd, true)
		return e
	})
	return res, err
}

func (c *Client) do(cmd cmdrun.Cmd, change bool) (cmdrun.Result, error) {
	args := cmd.Argv
	cmd.Argv = append(append([]string{"docker"}, c.global...), args...)
	cmd.Line = ""
	cmd.Env = append(append([]string{}, c.env...), cmd.Env...)
	if cmd.Timeout == 0 {
		cmd.Timeout = c.timeout
	}
	res, err := c.exec(cmd, change)
	if err == nil {
		return res, nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return res, errors.New("the docker CLI is not on PATH: install Docker on the agent's machine")
	}
	// Secrets go before the cut: a cut secret would no longer match the log's mask.
	msg := strings.TrimSpace(hide(res.Stderr))
	if msg == "" {
		msg = hide(err.Error())
	} else if res.RC < 0 { // timed out or killed: say so, not only what it printed
		msg = hide(err.Error()) + ": " + msg
	}
	return res, fmt.Errorf("docker %s: %s", strings.Join(args[:min(2, len(args))], " "), cut(msg, 500))
}

// Inspect reads one object with `docker <object> inspect -- <name>`; found is false only for "no such".
func Inspect[T any](c *Client, object, name string) (v T, found bool, err error) {
	res, err := c.Read(cmdrun.Cmd{Argv: []string{object, "inspect", "--", name}})
	if err != nil {
		// Only the object's own "missing": "no such host" or "no such file" is a failure, not an absent object.
		s := strings.ToLower(strings.NewReplacer(`"`, "", "'", "").Replace(res.Stderr))
		if strings.Contains(s, "no such "+object) || strings.Contains(s, object+" "+strings.ToLower(name)+" not found") {
			return v, false, nil
		}
		return v, false, err
	}
	var list []T
	if err := json.Unmarshal([]byte(res.Stdout), &list); err != nil || len(list) != 1 {
		return v, false, fmt.Errorf("docker %s inspect %s gave no single JSON object (%v)", object, name, err)
	}
	return list[0], true, nil
}

// checkHost checks the dockerHost input.
func checkHost(h string) error {
	if strings.ContainsFunc(h, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return errors.New("the input dockerHost holds a space or a control character")
	}
	shown := fmt.Sprintf(" %q", h)
	if strings.Contains(h, "@") { // it may hold a password
		shown = ""
	}
	scheme, rest, _ := strings.Cut(strings.ToLower(h), "://")
	switch scheme {
	case "ssh":
		return errors.New("the input dockerHost is an ssh:// host, which is not supported: run the agent on the Docker machine")
	case "unix", "npipe":
		if rest == "" {
			return fmt.Errorf("the input dockerHost %q names no socket or pipe", h)
		}
		return nil
	case "tcp":
		u, err := url.Parse(h)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" {
			return fmt.Errorf("the input dockerHost%s must be tcp://host:port", shown)
		}
		return nil
	}
	return fmt.Errorf("the input dockerHost%s must start with unix://, npipe:// or tcp://", shown)
}

func isPEM(s string) bool { return strings.HasPrefix(s, "-----BEGIN") }

// pemInput reads an input that is PEM text or the path of a PEM file; nil when empty. The value never
// reaches an error, only the path does.
func pemInput(name string) ([]byte, error) {
	v := task.Input(name)
	if v == "" {
		return nil, nil
	}
	b := []byte(v + "\n")
	if !isPEM(v) {
		if strings.ContainsFunc(v, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return nil, fmt.Errorf("the input %s must be a file path or PEM text", name)
		}
		var err error
		if b, err = os.ReadFile(v); err != nil {
			if name == "clientKey" { // it may be the key itself, as base64 text
				return nil, fmt.Errorf("the input %s is not PEM text or a file this machine can read", name)
			}
			return nil, fmt.Errorf("the input %s: cannot read the file %q: %v", name, v, errors.Unwrap(err))
		}
	}
	if !bytes.Contains(b, []byte("-----BEGIN ")) {
		return nil, fmt.Errorf("the input %s is not PEM text or a PEM file", name)
	}
	return b, nil
}
