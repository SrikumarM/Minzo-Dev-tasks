// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/task"
)

// ExecFunc runs one command; Argv[0] is the program. change says whether it is a change or a read.
type ExecFunc func(c cmdrun.Cmd, change bool) (cmdrun.Result, error)

// Client runs kubectl and helm against one cluster. Make one with Open and Close it.
type Client struct {
	env, helmEnv            []string
	kubectlFlags, helmFlags []string
	exec                    ExecFunc
	dir                     string
}

// helmClusterEnv are the variables helm takes cluster settings from over the kubeconfig: emptied when a
// cluster is given, so the agent's own (or a step's) cannot send helm, and the token, elsewhere.
var helmClusterEnv = []string{"HELM_KUBEAPISERVER=", "HELM_KUBETOKEN=", "HELM_KUBECONTEXT=", "HELM_KUBECAFILE=",
	"HELM_KUBEASUSER=", "HELM_KUBEASGROUPS=", "HELM_KUBEINSECURE_SKIP_TLS_VERIFY=", "HELM_KUBETLS_SERVER_NAME="}

// secrets are the values given to Secret, replaced by *** in a failed command's stderr before it is cut.
// Package-wide, not in a Client: Open and tasks register secrets before a Client exists.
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

// realExec runs the real command; a read logs nothing, as a get can show a Secret.
func realExec(c cmdrun.Cmd, change bool) (cmdrun.Result, error) {
	if !change {
		out := task.Out
		task.Out = io.Discard
		defer func() { task.Out = out }()
	}
	return cmdrun.Read(c)
}

func control(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// Open reads and checks the cluster inputs (see the package doc) and writes the kubeconfig when one is built.
func Open(exec ExecFunc) (*Client, error) {
	conn := task.Input("connection")
	pre := "MZ_CONNECTION_" + task.EnvName("connection") + "_"
	get := func(k string) string { return strings.TrimSpace(os.Getenv(pre + k)) }
	if conn != "" {
		// Not AUTH_KUBECONFIG: the agent masks its credential values; masking it whole would hide every
		// line of it (such as "kind: Config") in the log, and over 32 KiB the agent refuses it.
		Secret(get("AUTH_TOKEN"))
	}
	apiKey := task.Input("apiKey")
	Secret(apiKey)
	if k := task.Input("clientKey"); isPEM(k) {
		Secret(k)
	}
	c := &Client{exec: exec}
	if c.exec == nil {
		c.exec = realExec
	}
	path, ctx, host := task.Input("kubeconfig"), task.Input("context"), task.Input("host")
	proxy, noProxy, user := task.Input("proxy"), task.Input("noProxy"), task.Input("impersonateUser")
	groups := task.List("impersonateGroups")
	for _, s := range []struct{ name, v string }{{"kubeconfig", path}, {"context", ctx}, {"proxy", proxy}, {"noProxy", noProxy},
		{"impersonateUser", user}, {"impersonateGroups", strings.Join(groups, "")}} {
		if control(s.v) {
			return nil, fmt.Errorf("the input %s holds a control character", s.name)
		}
	}
	if control(apiKey) {
		return nil, errors.New("the input apiKey holds a control character")
	}
	verify, verifySet, err := task.Bool("validateCerts")
	if err != nil {
		return nil, err
	}
	insecure := verifySet && !verify
	ca, err := pemInput("caCert")
	if err != nil {
		return nil, err
	}
	cert, err := pemInput("clientCert")
	if err != nil {
		return nil, err
	}
	key, err := pemInput("clientKey")
	if err != nil {
		return nil, err
	}
	hostOnly := apiKey != "" || ca != nil || cert != nil || key != nil
	switch {
	case conn != "" && (path != "" || host != "" || hostOnly):
		return nil, errors.New("the input connection cannot go with kubeconfig, host, apiKey, caCert, clientCert or clientKey")
	case path != "" && (host != "" || hostOnly):
		return nil, errors.New("the input kubeconfig cannot go with host, apiKey, caCert, clientCert or clientKey")
	case host == "" && hostOnly:
		return nil, errors.New("the inputs apiKey, caCert, clientCert and clientKey need host")
	case (cert == nil) != (key == nil):
		return nil, errors.New("the inputs clientCert and clientKey go together: give both or neither")
	case host != "" && insecure && ca != nil:
		return nil, errors.New("the input caCert cannot go with validateCerts false")
	}
	if proxy != "" {
		u, err := url.Parse(proxy)
		if err == nil && u.User != nil {
			p, _ := u.User.Password()
			Secret(p)
		}
		if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" {
			return nil, errors.New("the input proxy must be an http, https or socks5 URL such as http://proxy:3128")
		}
	}
	if user != "" && strings.HasPrefix(user, "-") {
		return nil, errors.New("the input impersonateUser starts with -")
	}
	if len(groups) > 0 && user == "" {
		return nil, errors.New("the input impersonateGroups needs impersonateUser")
	}

	var kubeconfig []byte // a kubeconfig to write
	built := false        // built from a token connection or host, with one context
	switch {
	case conn != "":
		switch scheme := strings.ToLower(get("SCHEME")); scheme {
		case "kubeconfig":
			if kubeconfig = []byte(get("AUTH_KUBECONFIG")); len(kubeconfig) == 0 {
				return nil, fmt.Errorf("the connection %s has no kubeconfig", conn)
			}
		case "token":
			caText := first(get("DATA_CACERT"), get("AUTH_CACERT"))
			ins := strings.EqualFold(first(get("DATA_INSECURE"), get("AUTH_INSECURE")), "true")
			if err := checkServer("the URL of the connection "+conn, get("URL"), true); err != nil {
				return nil, err
			}
			if get("AUTH_TOKEN") == "" {
				return nil, fmt.Errorf("the connection %s has no token", conn)
			}
			var caPEM []byte
			if caText != "" {
				caPEM = []byte(caText + "\n")
			}
			kubeconfig, built = build(get("URL"), get("AUTH_TOKEN"), caPEM, nil, nil, ins || insecure), true
			insecure = false // in the file
		case "":
			return nil, fmt.Errorf("the connection %s named in the input connection did not reach the step (no %sSCHEME)", conn, pre)
		default:
			return nil, fmt.Errorf("the connection %s has the auth scheme %s; a kubernetes connection holds a kubeconfig or a token", conn, scheme)
		}
	case host != "":
		if err := checkServer("the input host", host, apiKey != ""); err != nil {
			return nil, err
		}
		kubeconfig, built = build(host, apiKey, ca, cert, key, insecure), true
		insecure = false
	case path != "":
		if fi, err := os.Stat(path); err != nil || !fi.Mode().IsRegular() {
			return nil, fmt.Errorf("the input kubeconfig %q is not a file on this machine", path)
		}
	}
	if ctx != "" && built {
		return nil, errors.New("the input context needs a kubeconfig: a token connection or host has only one context")
	}

	// Every input is valid: only now write anything.
	if kubeconfig != nil {
		p, err := c.TempFile("kubeconfig", kubeconfig)
		if err != nil {
			c.Close()
			return nil, err
		}
		c.env = append(c.env, "KUBECONFIG="+p)
	} else if path != "" {
		c.env = append(c.env, "KUBECONFIG="+path)
	}
	if kubeconfig != nil || path != "" {
		c.helmEnv = helmClusterEnv
	}
	if proxy != "" {
		c.env = append(c.env, "HTTPS_PROXY="+proxy, "HTTP_PROXY="+proxy)
	}
	if noProxy != "" {
		c.env = append(c.env, "NO_PROXY="+noProxy)
	}
	if ctx != "" {
		c.kubectlFlags = append(c.kubectlFlags, "--context="+ctx)
		c.helmFlags = append(c.helmFlags, "--kube-context="+ctx)
	}
	if insecure {
		c.kubectlFlags = append(c.kubectlFlags, "--insecure-skip-tls-verify=true")
		c.helmFlags = append(c.helmFlags, "--kube-insecure-skip-tls-verify=true")
	}
	if user != "" {
		c.kubectlFlags = append(c.kubectlFlags, "--as="+user)
		c.helmFlags = append(c.helmFlags, "--kube-as-user="+user)
	}
	for _, g := range groups {
		c.kubectlFlags = append(c.kubectlFlags, "--as-group="+g)
		c.helmFlags = append(c.helmFlags, "--kube-as-group="+g)
	}
	return c, nil
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// checkServer checks an API server URL; token says a token goes with it, which needs https unless the
// server is this machine.
func checkServer(what, s string, token bool) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" || u.User != nil || control(s) || strings.Contains(s, " ") {
		if !strings.Contains(s, "@") { // else it may hold a password
			what += fmt.Sprintf(" %q", s)
		}
		return fmt.Errorf("%s must be an http or https URL such as https://10.0.0.1:6443", what)
	}
	if token && PlainHTTP(u) {
		return fmt.Errorf("%s %q is plain http: the token would cross the network unencrypted; use https (http only to this machine, such as http://localhost)", what, s)
	}
	return nil
}

// PlainHTTP says whether a credential sent to u would cross the network unencrypted: http to a host other
// than this machine.
func PlainHTTP(u *url.URL) bool {
	if u.Scheme != "http" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return !strings.EqualFold(u.Hostname(), "localhost") && (ip == nil || !ip.IsLoopback())
}

// build is a kubeconfig of one cluster, user and context, as JSON, which kubectl and helm read as YAML.
func build(server, token string, ca, cert, key []byte, insecure bool) []byte {
	b64 := base64.StdEncoding.EncodeToString
	cluster := map[string]any{"server": server}
	if ca != nil && !insecure { // kubectl refuses a CA together with skipping the check
		cluster["certificate-authority-data"] = b64(ca)
	}
	if insecure {
		cluster["insecure-skip-tls-verify"] = true
	}
	user := map[string]any{}
	if token != "" {
		user["token"] = token
	}
	if cert != nil {
		user["client-certificate-data"], user["client-key-data"] = b64(cert), b64(key)
	}
	b, _ := json.Marshal(map[string]any{
		"apiVersion": "v1", "kind": "Config", "current-context": "mz",
		"clusters": []any{map[string]any{"name": "mz", "cluster": cluster}},
		"users":    []any{map[string]any{"name": "mz", "user": user}},
		"contexts": []any{map[string]any{"name": "mz", "context": map[string]string{"cluster": "mz", "user": "mz"}}},
	})
	return b
}

// Close removes the temp folder and every file in it. A kubeconfig input's own file is never removed.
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
		d, err := os.MkdirTemp(base, "mz-kube-*") // 0700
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

// Kubectl runs a kubectl command that changes nothing, also in checkOnly runs, without logging its output.
func (c *Client) Kubectl(cmd cmdrun.Cmd) (cmdrun.Result, error) { return c.do("kubectl", cmd, false) }

// Helm runs a helm command that changes nothing, also in checkOnly runs, without logging its output.
func (c *Client) Helm(cmd cmdrun.Cmd) (cmdrun.Result, error) { return c.do("helm", cmd, false) }

// KubectlRun runs a kubectl change through r.Change: in checkOnly it logs "Would <what>" and runs nothing.
func (c *Client) KubectlRun(r *task.Run, what string, cmd cmdrun.Cmd) (cmdrun.Result, error) {
	return c.change(r, "kubectl", what, cmd, false)
}

// HelmRun runs a helm change through r.Change: in checkOnly it logs "Would <what>" and runs nothing.
func (c *Client) HelmRun(r *task.Run, what string, cmd cmdrun.Cmd) (cmdrun.Result, error) {
	return c.change(r, "helm", what, cmd, false)
}

// KubectlRunQuiet is KubectlRun without logging the output, for a change that prints a secret.
func (c *Client) KubectlRunQuiet(r *task.Run, what string, cmd cmdrun.Cmd) (cmdrun.Result, error) {
	return c.change(r, "kubectl", what, cmd, true)
}

// HelmRunQuiet is HelmRun without logging the output, for a change that prints a secret.
func (c *Client) HelmRunQuiet(r *task.Run, what string, cmd cmdrun.Cmd) (cmdrun.Result, error) {
	return c.change(r, "helm", what, cmd, true)
}

func (c *Client) change(r *task.Run, tool, what string, cmd cmdrun.Cmd, quiet bool) (cmdrun.Result, error) {
	var res cmdrun.Result
	err := r.Change(what, func() error {
		if quiet {
			out := task.Out
			task.Out = io.Discard
			defer func() { task.Out = out }()
		}
		var e error
		res, e = c.do(tool, cmd, true)
		return e
	})
	return res, err
}

func (c *Client) do(tool string, cmd cmdrun.Cmd, change bool) (cmdrun.Result, error) {
	args := cmd.Argv
	flags, env := c.kubectlFlags, c.env
	if tool == "helm" {
		flags, env = c.helmFlags, append(append([]string{}, c.helmEnv...), env...)
	}
	cmd.Argv = append(append([]string{tool}, flags...), args...)
	cmd.Line = ""
	cmd.Env = append(append([]string{}, env...), cmd.Env...)
	res, err := c.exec(cmd, change)
	if err == nil {
		return res, nil
	}
	if errors.Is(err, exec.ErrNotFound) {
		return res, fmt.Errorf("%s is not on PATH: install it on the agent's machine", tool)
	}
	// Secrets go before the cut: a cut secret would no longer match the log's mask.
	msg := strings.TrimSpace(hide(res.Stderr))
	if msg == "" {
		msg = hide(err.Error())
	} else if res.RC < 0 { // timed out or killed: say so, not only what it printed
		msg = hide(err.Error()) + ": " + msg
	}
	return res, fmt.Errorf("%s %s: %s", tool, strings.Join(args[:min(2, len(args))], " "), cut(msg, 500))
}

// Get reads one object with `kubectl get <kind> <name> <extra...> -o json --ignore-not-found`.
func Get[T any](c *Client, kind, name string, extra ...string) (v T, found bool, err error) {
	args := append([]string{"get", kind, name}, extra...)
	res, err := c.Kubectl(cmdrun.Cmd{Argv: append(args, "-o", "json", "--ignore-not-found")})
	if err != nil {
		return v, false, err
	}
	if strings.TrimSpace(res.Stdout) == "" {
		return v, false, nil
	}
	if err := json.Unmarshal([]byte(res.Stdout), &v); err != nil {
		return v, false, fmt.Errorf("kubectl get %s %s gave no JSON object: %v", kind, name, err)
	}
	return v, true, nil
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
		if control(v) {
			return nil, fmt.Errorf("the input %s must be a file path or PEM text", name)
		}
		var err error
		if b, err = os.ReadFile(v); err != nil {
			if name == "clientKey" { // it may be the key itself, as base64 copied from a kubeconfig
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
