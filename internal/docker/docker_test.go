// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/task"
)

const pem = "-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----"
const keyPEM = "-----BEGIN PRIVATE KEY-----\nS3CRETKEY\n-----END PRIVATE KEY-----"

func setInputs(t *testing.T, in map[string]string) {
	t.Helper()
	secrets = nil // one task run each
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	for _, k := range []string{"dockerHost", "tls", "validateCerts", "caPath", "clientCert", "clientKey", "apiVersion", "timeout", "debug"} {
		t.Setenv("INPUT_"+strings.ToUpper(k), "")
	}
	for k, v := range in {
		t.Setenv("INPUT_"+strings.ToUpper(k), v)
	}
}

func TestOpenFlagsAndFiles(t *testing.T) {
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = os.Stdout }()
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	os.WriteFile(caFile, []byte(pem+"\n"), 0o644)
	setInputs(t, map[string]string{"dockerHost": "tcp://10.0.0.5:2376", "validateCerts": "true", "caPath": caFile,
		"clientCert": pem, "clientKey": keyPEM, "apiVersion": "1.47", "timeout": "30", "debug": "true"})
	f := &Fake{}
	c, err := Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Read(cmdrun.Cmd{Argv: []string{"version"}}); err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(f.Last.Argv, " ")
	for _, want := range []string{"docker --host=tcp://10.0.0.5:2376 --tlsverify --tlscacert=", "--debug version"} {
		if !strings.Contains(argv, want) {
			t.Errorf("argv %q lacks %q", argv, want)
		}
	}
	if strings.Contains(argv, "S3CRET") || strings.Contains(argv, "MIIB") {
		t.Errorf("PEM text reached argv: %q", argv)
	}
	if f.Last.Timeout.Seconds() != 30 || len(f.Last.Env) != 1 || f.Last.Env[0] != "DOCKER_API_VERSION=1.47" {
		t.Errorf("timeout %v env %q", f.Last.Timeout, f.Last.Env)
	}
	key := filepath.Join(c.dir, "key.pem")
	data, err := os.ReadFile(key)
	if err != nil || !strings.Contains(string(data), "S3CRETKEY") {
		t.Fatalf("key file: %q %v", data, err)
	}
	if fi, _ := os.Stat(key); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("key mode %v", fi.Mode())
	}
	if !strings.HasPrefix(out.String(), "##mz[task.setsecret]-----BEGIN PRIVATE KEY-----%0AS3CRETKEY") {
		t.Errorf("the key was not masked first: %q", out.String())
	}
	dir := c.dir
	c.Close()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("Close left %s: %v", dir, err)
	}
}

func TestOpenDefaults(t *testing.T) {
	task.Out = io.Discard
	setInputs(t, nil)
	f := &Fake{}
	c, err := Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Read(cmdrun.Cmd{Argv: []string{"info"}})
	if got := strings.Join(f.Last.Argv, " "); got != "docker info" || f.Last.Timeout != 0 || c.dir != "" {
		t.Errorf("argv %q timeout %v dir %q", got, f.Last.Timeout, c.dir)
	}
	// tls alone with the CLI's default host: an empty CA, as the CLI fails on a missing ~/.docker/ca.pem
	setInputs(t, map[string]string{"tls": "true"})
	c2, err := Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	c2.Read(cmdrun.Cmd{Argv: []string{"info"}})
	if got := strings.Join(f.Last.Argv, " "); got != "docker --tls --tlscacert= info" {
		t.Errorf("argv %q", got)
	}
	// plain tls with a CA file: the CLI reads one even when it does not check the daemon
	setInputs(t, map[string]string{"tls": "true", "caPath": pem, "dockerHost": "tcp://h:2376"})
	c3, err := Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	defer c3.Close()
	c3.Read(cmdrun.Cmd{Argv: []string{"info"}})
	if got := strings.Join(f.Last.Argv, " "); !strings.Contains(got, " --tls --tlscacert=") || strings.Contains(got, "--tlsverify") {
		t.Errorf("argv %q", got)
	}
}

func TestOpenInvalid(t *testing.T) {
	task.Out = io.Discard
	cases := []struct {
		in   map[string]string
		want string
	}{
		{map[string]string{"dockerHost": "ssh://me@host"}, "ssh://"},
		{map[string]string{"dockerHost": "SSH://host"}, "ssh://"},
		{map[string]string{"dockerHost": "http://host:2375"}, "dockerHost"},
		{map[string]string{"dockerHost": "tcp://"}, "dockerHost"},
		{map[string]string{"dockerHost": "tcp://u:p@host:2376"}, "dockerHost"},
		{map[string]string{"dockerHost": "tcp://host:2376/x"}, "dockerHost"},
		{map[string]string{"dockerHost": "unix://"}, "dockerHost"},
		{map[string]string{"dockerHost": "tcp://h;echo INJECTED"}, "dockerHost"},
		{map[string]string{"dockerHost": "tcp://h\necho"}, "dockerHost"},
		{map[string]string{"dockerHost": "-H"}, "dockerHost"},
		{map[string]string{"dockerHost": "unix:///var/run/docker.sock", "tls": "true"}, "tcp://"},
		{map[string]string{"tls": "yes"}, "input tls"},
		{map[string]string{"validateCerts": "1"}, "input validateCerts"},
		{map[string]string{"debug": "on"}, "input debug"},
		{map[string]string{"clientCert": pem}, "go together"},
		{map[string]string{"clientKey": keyPEM}, "go together"},
		{map[string]string{"caPath": "/no/such/file"}, "input caPath"},
		{map[string]string{"caPath": "not pem\x01"}, "input caPath"},
		{map[string]string{"caPath": "-----BEGIN"}, "input caPath"},
		{map[string]string{"apiVersion": "latest"}, "input apiVersion"},
		{map[string]string{"apiVersion": "1.47;echo"}, "input apiVersion"},
		{map[string]string{"timeout": "abc"}, "input timeout"},
		{map[string]string{"timeout": "-1"}, "input timeout"},
		{map[string]string{"timeout": "86401"}, "input timeout"},
	}
	for _, tc := range cases {
		setInputs(t, tc.in)
		f := &Fake{}
		_, err := Open(f.Exec)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: err %v, want %q", tc.in, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("%v: the key reached the error", tc.in)
		}
		if len(f.Calls) != 0 {
			t.Errorf("%v: calls %q", tc.in, f.Calls)
		}
	}
	setInputs(t, nil)
	t.Setenv("DOCKER_HOST", "ssh://me@far")
	if _, err := Open(nil); err == nil || !strings.Contains(err.Error(), "DOCKER_HOST") {
		t.Errorf("inherited ssh DOCKER_HOST: %v", err)
	}
}

func TestRunReadInspect(t *testing.T) {
	task.Out = io.Discard
	setInputs(t, nil)
	f := &Fake{Reply: func(args []string) (cmdrun.Result, error) {
		switch args[len(args)-1] {
		case "here":
			return cmdrun.Result{Stdout: `[{"Name":"here","Driver":"local"}]`}, nil
		case "gone":
			return cmdrun.Result{RC: 1, Stderr: "Error response from daemon: get gone: no such volume"}, errors.New("exit 1")
		case "down":
			return cmdrun.Result{RC: 1, Stderr: "Cannot connect to the Docker daemon"}, errors.New("exit 1")
		case "nohost":
			return cmdrun.Result{RC: 1, Stderr: "error during connect: dial tcp: lookup badhost: no such host"}, errors.New("exit 1")
		case "noca":
			return cmdrun.Result{RC: 1, Stderr: "could not read CA certificate: open /root/.docker/ca.pem: no such file or directory"}, errors.New("exit 1")
		case "nosock":
			return cmdrun.Result{RC: 1, Stderr: "dial unix /var/run/docker.sock: connect: no such file or directory"}, errors.New("exit 1")
		case "nonet":
			return cmdrun.Result{RC: 1, Stderr: `Error response from daemon: network "nonet" not found`}, errors.New("exit 1")
		case "quiet":
			fmt.Fprintln(task.Out, "SWMTKN-secret")
			return cmdrun.Result{Stdout: "SWMTKN-secret"}, nil
		case "nocli":
			return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
		}
		return cmdrun.Result{}, nil
	}}
	c, _ := Open(f.Exec)
	type vol struct{ Name, Driver string }
	if v, found, err := Inspect[vol](c, "volume", "here"); err != nil || !found || v.Driver != "local" {
		t.Errorf("here: %+v %v %v", v, found, err)
	}
	if _, found, err := Inspect[vol](c, "volume", "gone"); err != nil || found {
		t.Errorf("gone: %v %v", found, err)
	}
	if _, _, err := Inspect[vol](c, "volume", "down"); err == nil || !strings.Contains(err.Error(), "docker volume inspect: Cannot connect") {
		t.Errorf("down: %v", err)
	}
	for _, name := range []string{"nohost", "noca", "nosock"} {
		if _, found, err := Inspect[vol](c, "volume", name); err == nil || found {
			t.Errorf("%s: a connection failure read as absent: %v %v", name, found, err)
		}
	}
	if _, found, err := Inspect[vol](c, "network", "nonet"); err != nil || found {
		t.Errorf("nonet: %v %v", found, err)
	}
	if _, err := c.Read(cmdrun.Cmd{Argv: []string{"nocli"}}); err == nil || !strings.Contains(err.Error(), "not on PATH") {
		t.Errorf("nocli: %v", err)
	}
	if got := strings.Join(f.Calls, "|"); got != "volume inspect -- here|volume inspect -- gone|volume inspect -- down|volume inspect -- nohost|"+
		"volume inspect -- noca|volume inspect -- nosock|network inspect -- nonet|nocli" || len(f.Changes) != 0 {
		t.Errorf("calls %q changes %q", got, f.Changes)
	}
	var out bytes.Buffer
	task.Out = &out
	if _, err := c.RunQuiet(&task.Run{}, "init", cmdrun.Cmd{Argv: []string{"quiet"}}); err != nil || strings.Contains(out.String(), "SWMTKN") ||
		!strings.Contains(out.String(), "Changing: init") || f.Changes[0] != "quiet" {
		t.Errorf("RunQuiet: %v %q %q", err, out.String(), f.Changes)
	}
	task.Out = io.Discard
	f.Changes = nil
	r := &task.Run{CheckOnly: true}
	if _, err := c.Run(r, "remove x", cmdrun.Cmd{Argv: []string{"volume", "rm", "--", "x"}}); err != nil || !r.Changed || len(f.Changes) != 0 {
		t.Errorf("checkOnly run: %v %v %q", err, r.Changed, f.Changes)
	}
	r = &task.Run{}
	if _, err := c.Run(r, "remove x", cmdrun.Cmd{Argv: []string{"volume", "rm", "--", "x"}}); err != nil || !r.Changed || len(f.Changes) != 1 {
		t.Errorf("run: %v %v %q", err, r.Changed, f.Changes)
	}
	if _, err := c.TempFile("../x", nil); err == nil {
		t.Error("TempFile took ../x")
	}
}

// A secret registered before Open that crosses byte 500 of stderr is replaced whole, and the cut keeps
// whole runes.
func TestStderrSecretsAndCut(t *testing.T) {
	task.Out = io.Discard
	setInputs(t, nil)
	long := "TOPSECRET-" + strings.Repeat("z", 40)
	Secret(long)
	Secret("TOPSECRET") // a shorter secret inside the long one
	stderr := strings.Repeat("a", 480) + long + strings.Repeat("b", 100)
	f := &Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: stderr}, errors.New("exit 1")
	}}
	c, _ := Open(f.Exec)
	_, err := c.Read(cmdrun.Cmd{Argv: []string{"run", "x"}})
	if err == nil || strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), "zzz") || !strings.Contains(err.Error(), "a***b") {
		t.Errorf("secret across the cut: %v", err)
	}
	if got := cut(strings.Repeat("a", 499)+"é", 500); got != strings.Repeat("a", 499)+" ..." || !utf8.ValidString(got) {
		t.Errorf("cut %q", got)
	}
	if got := cut("short", 500); got != "short" {
		t.Errorf("cut %q", got)
	}
}

// TLS without validateCerts warns once; with it, no warning.
func TestTLSWarning(t *testing.T) {
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	for _, in := range []map[string]string{{"tls": "true"}, {"caPath": pem, "dockerHost": "tcp://h:2376"}} {
		out.Reset()
		setInputs(t, in)
		c, err := Open(nil)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
		if strings.Count(out.String(), "TLS is on but the daemon's certificate is not checked: set validateCerts") != 1 {
			t.Errorf("%v: log %q", in, out.String())
		}
	}
	out.Reset()
	setInputs(t, map[string]string{"validateCerts": "true"})
	if c, err := Open(nil); err != nil || strings.Contains(out.String(), "not checked") {
		t.Errorf("validateCerts: %v %q", err, out.String())
	} else {
		c.Close()
	}
}

// Review fixes: no secret in an Open error, a blank Secret writes nothing, a timeout keeps its reason.
func TestSecretsAndStops(t *testing.T) {
	task.Out = io.Discard
	for _, in := range []map[string]string{
		{"dockerHost": "tcp://u:PASSW0RD@host:2376"},
		{"dockerHost": "http://u:PASSW0RD@host:2375"},
		{"dockerHost": "tcp://h:2376", "clientCert": pem, "clientKey": "S3CRETB64KEY"},
	} {
		setInputs(t, in)
		_, err := Open(nil)
		if err == nil || strings.Contains(err.Error(), "PASSW0RD") || strings.Contains(err.Error(), "S3CRET") {
			t.Errorf("%v: err %v", in, err)
		}
	}
	var out bytes.Buffer
	task.Out = &out
	Secret("  ")
	if out.Len() != 0 {
		t.Errorf("blank Secret wrote %q", out.String())
	}
	task.Out = io.Discard
	setInputs(t, nil)
	f := &Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1, Stderr: "WARNING: some note"}, errors.New("the command did not end within 5s and was stopped")
	}}
	c, _ := Open(f.Exec)
	if _, err := c.Read(cmdrun.Cmd{Argv: []string{"pull", "x"}}); err == nil || !strings.Contains(err.Error(), "did not end within 5s") ||
		!strings.Contains(err.Error(), "WARNING: some note") {
		t.Errorf("timeout: %v", err)
	}
}
