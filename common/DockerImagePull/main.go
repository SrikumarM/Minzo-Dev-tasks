// SPDX-License-Identifier: Apache-2.0

// DockerImagePull pulls an image onto the agent's Docker daemon through the docker CLI.
package main

import (
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"minzo.dev/plugins/common/DockerImagePull/imageref"
	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textdiff"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

// hubKey is where the docker CLI keeps a Docker Hub sign-in.
const hubKey = "https://index.docker.io/v1/"

// login is a registry sign-in from the registry connection input.
type login struct{ server, user, pass string }

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	name, err := task.Required("name")
	if err != nil {
		return err
	}
	if imageref.IsID(name) {
		return fmt.Errorf("the input name %q is an image ID: a pull needs an image name", name)
	}
	ref, err := imageref.Full("name", name, task.Input("tag"))
	if err != nil {
		return err
	}
	platform := task.Input("platform")
	if err := imageref.Platform("platform", platform); err != nil {
		return err
	}
	pull, err := task.Choice("pull", "always", "not_present")
	if err != nil {
		return err
	}
	showDiff, _, err := task.Bool("diff")
	if err != nil {
		return err
	}
	lg, err := connection(ref)
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	if lg != nil {
		if err := plainTCP(); err != nil {
			return err
		}
	}

	before, raw, found, err := imageref.Inspect(c, ref)
	if err != nil {
		return err
	}
	need := pull != "not_present" || !found || platform != "" && !imageref.Matches(platform, before)
	after, afterFound := before, found
	if need {
		var env []string
		if lg != nil {
			if env, err = lg.signIn(c, r.CheckOnly); err != nil {
				return err
			}
		}
		args := []string{"image", "pull"}
		if platform != "" {
			args = append(args, "--platform="+platform)
		}
		was := r.Changed
		if _, err = c.Run(r, "pull the image "+ref, cmdrun.Cmd{Argv: append(args, "--", ref), Env: env}); err != nil {
			r.Changed = was // a failed pull changes nothing
			return err
		}
		if !r.CheckOnly {
			if after, raw, afterFound, err = imageref.Inspect(c, ref); err != nil {
				return err
			}
			if !afterFound {
				return fmt.Errorf("the pull of %s ended but the daemon has no image of that name", ref)
			}
			// Pulling an image that is up to date changes nothing.
			r.Changed = was || !found || after.ID != before.ID
			if !r.Changed {
				task.Log("The image %s is up to date", ref)
			}
		}
	} else {
		task.Log("The image %s is present (pull is not_present)", ref)
	}
	if showDiff {
		was := ""
		if found {
			was = describe(before)
		}
		now := was
		switch {
		case need && r.CheckOnly:
			now = "id unknown until the pull\n"
		case afterFound:
			now = describe(after)
		}
		textdiff.Log("image "+ref, []byte(was), []byte(now))
	}
	id := ""
	if afterFound {
		id = after.ID
	} else {
		raw = nil
	}
	return infoout.Write("image", map[string]json.RawMessage{"image": raw}, map[string]string{"imageId": id})
}

// describe is an image as text lines, for the diff.
func describe(img imageref.Image) string {
	p := img.Os + "/" + img.Architecture
	if img.Variant != "" {
		p += "/" + img.Variant
	}
	return "id " + img.ID + "\nplatform " + p + "\n"
}

// connection reads and checks the registry connection input; nil when it is empty.
func connection(ref string) (*login, error) {
	if task.Input("registry") == "" {
		return nil, nil
	}
	pre := "MZ_CONNECTION_" + task.EnvName("registry") + "_"
	get := func(k string) string { return strings.TrimSpace(os.Getenv(pre + k)) }
	pass := get("AUTH_PASSWORD")
	if get("SCHEME") == "token" {
		pass = get("AUTH_TOKEN")
	}
	docker.Secret(pass)
	host, err := imageref.ServerHost(get("URL"))
	if err != nil {
		return nil, fmt.Errorf("the registry connection's URL: %v", err)
	}
	user := get("DATA_USERNAME")
	if user == "" || pass == "" {
		return nil, fmt.Errorf("the registry connection %s has no username and password (or token) to sign in with", task.Input("registry"))
	}
	if strings.ContainsFunc(user, func(r rune) bool { return r < ' ' || r == 0x7f }) || strings.ContainsAny(pass, "\r\n\x00") {
		return nil, fmt.Errorf("the registry connection %s has a control character in its username or password", task.Input("registry"))
	}
	if reg := imageref.Registry(ref); reg != host {
		return nil, fmt.Errorf("the image %s is on the registry %s, not on %s of the registry connection", ref, reg, host)
	}
	return &login{server: host, user: user, pass: pass}, nil
}

// plainTCP fails when the daemon is reached over the network without TLS: docker login and the pull send
// the registry password to it in clear text. A loopback host is fine. Call it after docker.Open checked
// the TLS inputs.
func plainTCP() error {
	h, where := task.Input("dockerHost"), "the input dockerHost"
	if h == "" {
		h, where = strings.TrimSpace(os.Getenv("DOCKER_HOST")), "DOCKER_HOST on the agent"
	}
	low := strings.ToLower(h)
	if h == "" || strings.HasPrefix(low, "unix://") || strings.HasPrefix(low, "npipe://") || os.Getenv("DOCKER_TLS_VERIFY") != "" {
		return nil
	}
	for _, k := range []string{"tls", "validateCerts"} {
		if on, _, _ := task.Bool(k); on {
			return nil
		}
	}
	if task.Input("caPath") != "" || task.Input("clientCert") != "" {
		return nil
	}
	if !strings.Contains(h, "://") { // the docker CLI takes a bare host:port as tcp
		h = "tcp://" + h
	}
	if u, err := url.Parse(h); err == nil {
		if n := u.Hostname(); strings.EqualFold(n, "localhost") || net.ParseIP(n).IsLoopback() {
			return nil
		}
	}
	return fmt.Errorf("%s names a network daemon without TLS, and the sign-in of the input registry would send its password there in clear text: set tls or validateCerts (with caPath, clientCert and clientKey as the daemon needs)", where)
}

// signIn signs in to the registry in a docker config folder of the step's own, and returns the
// environment the pull needs to use it and to reach the same daemon as the other commands. With checkOnly it
// only checks the current context, so a check fails where the real run would.
func (l *login) signIn(c *docker.Client, checkOnly bool) ([]string, error) {
	var env []string
	// A new DOCKER_CONFIG hides the agent user's current context: name its host instead.
	if task.Input("dockerHost") == "" && strings.TrimSpace(os.Getenv("DOCKER_HOST")) == "" {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{"context", "inspect", "--format", "{{.Endpoints.docker.Host}}"}})
		if err != nil {
			return nil, err
		}
		h := strings.TrimSpace(res.Stdout)
		if strings.HasPrefix(strings.ToLower(h), "ssh://") {
			return nil, fmt.Errorf("the agent user's current docker context names an ssh:// host, which is not supported: set dockerHost")
		}
		// The context's TLS files stay in the user's own config folder: its host alone would send the
		// sign-in to the daemon without TLS.
		if strings.HasPrefix(strings.ToLower(h), "tcp://") {
			return nil, fmt.Errorf("the agent user's current docker context names the tcp:// host %s, whose TLS settings a sign-in cannot use: set dockerHost and the TLS inputs", h)
		}
		if h != "" {
			env = append(env, "DOCKER_HOST="+h)
		}
	}
	if checkOnly {
		return env, nil
	}
	if os.Getenv("DOCKER_CERT_PATH") == "" { // keep the default TLS files of the user's own config folder
		dir := os.Getenv("DOCKER_CONFIG")
		if home, err := os.UserHomeDir(); dir == "" && err == nil {
			dir = filepath.Join(home, ".docker")
		}
		if dir != "" {
			env = append(env, "DOCKER_CERT_PATH="+dir)
		}
	}
	key, args := l.server, []string{"login", "--username=" + l.user, "--password-stdin"}
	if l.server == "docker.io" {
		key = hubKey
	} else {
		args = append(args, "--", l.server)
	}
	// An auths entry stops the CLI from picking a credential helper, which would keep the password.
	seed, _ := json.Marshal(map[string]any{"auths": map[string]any{key: map[string]string{}}})
	p, err := c.TempFile("config.json", seed)
	if err != nil {
		return nil, err
	}
	env = append(env, "DOCKER_CONFIG="+filepath.Dir(p))
	task.Log("Signing in to %s as %s", l.server, l.user)
	if _, err := c.Read(cmdrun.Cmd{Argv: args, Stdin: l.pass, Env: env}); err != nil {
		return nil, fmt.Errorf("sign in to %s: %w", l.server, err)
	}
	return env, nil
}
