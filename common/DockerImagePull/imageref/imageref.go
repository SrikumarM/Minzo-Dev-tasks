// SPDX-License-Identifier: Apache-2.0

// Package imageref checks and reads Docker image references for the DockerImage* tasks: a name with its
// tag, an image ID, the registry an image comes from, a platform, and an image's inspect data.
package imageref

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"

	"minzo.dev/plugins/internal/docker"
)

var (
	userinfoRe  = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/?#\s]*@`)
	idRe        = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	tagRe       = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$`)
	pathRe      = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)
	hostRe      = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)*(?::[0-9]{1,5})?$`)
	platformRe  = regexp.MustCompile(`^[A-Za-z0-9_.]+[A-Za-z0-9_.-]*(?:/[A-Za-z0-9_.-]+){0,2}$`)
	hubHosts    = map[string]bool{"docker.io": true, "index.docker.io": true, "registry-1.docker.io": true}
	errNotImage = "the input %s %q is not an image name such as alpine, alpine:3.22, registry.example.com:5000/team/app:1.0 or name@sha256:<digest>"
)

// Image is the part of `docker image inspect` the tasks read.
type Image struct {
	ID           string `json:"Id"`
	RepoTags     []string
	RepoDigests  []string
	Os           string
	Architecture string
	Variant      string
}

// IsID says whether s is a full image ID, sha256:<64 hex>. A short ID is not taken: it could also be a name.
func IsID(s string) bool { return idRe.MatchString(s) }

// Tag checks a tag input; empty means latest.
func Tag(input, tag string) (string, error) {
	if tag == "" {
		return "latest", nil
	}
	if !tagRe.MatchString(tag) {
		return "", fmt.Errorf("the input %s %q is not a tag: letters, digits and _ . -, up to 128, not starting with . or -", input, tag)
	}
	return tag, nil
}

// Full checks the image name in input and gives the reference the CLI gets: an image ID as it is, a name
// with a tag or digest as it is, else the name with :tag (latest when tag is empty).
func Full(input, name, tag string) (string, error) {
	t, err := Tag("tag", tag)
	if err != nil {
		return "", err
	}
	if IsID(name) {
		return name, nil
	}
	repo, hasTag, hasDigest, err := split(name)
	if err != nil {
		return "", fmt.Errorf(errNotImage, input, name)
	}
	if hasTag || hasDigest {
		return name, nil
	}
	return repo + ":" + t, nil
}

// Target checks a new name to tag an image as (no ID, no digest) and gives it with its tag.
func Target(input, name, tag string) (string, error) {
	if IsID(name) || strings.Contains(name, "@") {
		return "", fmt.Errorf("the input %s %q must be a name with an optional tag, not an image ID or digest", input, name)
	}
	return Full(input, name, tag)
}

// split checks a name and parts it into the repository, whether a tag follows, and whether a digest does.
func split(name string) (repo string, hasTag, hasDigest bool, err error) {
	repo = name
	if r, d, ok := strings.Cut(name, "@"); ok {
		if !idRe.MatchString(d) {
			return "", false, false, fmt.Errorf("bad digest")
		}
		repo, hasDigest = r, true
	}
	// The tag is after the last slash: localhost:5000/app has a port, not a tag.
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		if !tagRe.MatchString(repo[i+1:]) {
			return "", false, false, fmt.Errorf("bad tag")
		}
		repo, hasTag = repo[:i], true
	}
	if repo == "" || len(repo) > 255 {
		return "", false, false, fmt.Errorf("bad length")
	}
	parts := strings.Split(repo, "/")
	for i, p := range parts {
		ok := pathRe.MatchString(p)
		if i == 0 && len(parts) > 1 && isHost(p) {
			ok = hostRe.MatchString(p)
		}
		if !ok {
			return "", false, false, fmt.Errorf("bad part")
		}
	}
	return repo, hasTag, hasDigest, nil
}

// isHost says whether the first part of a name is a registry host, as the docker CLI decides it.
func isHost(p string) bool {
	return strings.ContainsAny(p, ".:") || p == "localhost" || strings.ToLower(p) != p
}

// Registry is the registry host of a checked name, docker.io for Docker Hub.
func Registry(name string) string {
	first, _, ok := strings.Cut(name, "/")
	if !ok || !isHost(first) {
		return "docker.io"
	}
	return HubHost(first)
}

// HubHost lowers a host and maps Docker Hub's other host names to docker.io.
func HubHost(h string) string {
	h = strings.ToLower(h)
	if hubHosts[h] {
		return "docker.io"
	}
	return h
}

// ServerHost reads the host[:port] of a registry connection URL such as https://registry.example.com/v2/
// or registry.example.com:5000.
func ServerHost(raw string) (string, error) {
	s := raw
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || !hostRe.MatchString(u.Host) {
		if strings.Contains(raw, "@") { // not quoted: a user:password@ part would reach the error
			return "", fmt.Errorf("it is not a registry host such as registry.example.com, and a user name or password belongs in the connection's own fields")
		}
		return "", fmt.Errorf("%q is not a registry host", raw)
	}
	// The sign-in sends the password: plain http only to this machine, as HelmRepository does.
	if n := u.Hostname(); u.Scheme != "https" && !(u.Scheme == "http" && (strings.EqualFold(n, "localhost") || net.ParseIP(n).IsLoopback())) {
		return "", fmt.Errorf("%q is not an https registry URL: a sign-in over %s:// would send the password in clear text (plain http only to a loopback host)", raw, u.Scheme)
	}
	return HubHost(u.Host), nil
}

// Normal is a tag for comparing: without docker.io/ and library/, as docker shows Hub images.
func Normal(ref string) string {
	ref = strings.TrimPrefix(strings.TrimPrefix(ref, "docker.io/"), "index.docker.io/")
	return strings.TrimPrefix(ref, "library/")
}

// Platform checks a platform input such as linux/amd64 or linux/arm64/v8; empty is fine.
func Platform(input, p string) error {
	if p != "" && !platformRe.MatchString(p) {
		return fmt.Errorf("the input %s %q is not a platform such as linux/amd64 or linux/arm/v7", input, p)
	}
	return nil
}

// Matches says whether an image is for platform p (os[/arch[/variant]], or an arch alone).
func Matches(p string, img Image) bool {
	arch := func(a string) string {
		switch a = strings.ToLower(a); a {
		case "x86_64", "x86-64":
			return "amd64"
		case "aarch64":
			return "arm64"
		}
		return a
	}
	parts := strings.Split(strings.ToLower(p), "/")
	if len(parts) == 1 {
		return parts[0] == strings.ToLower(img.Os) || arch(parts[0]) == arch(img.Architecture)
	}
	if parts[0] != strings.ToLower(img.Os) || arch(parts[1]) != arch(img.Architecture) {
		return false
	}
	return len(parts) < 3 || parts[2] == strings.ToLower(img.Variant)
}

// Inspect reads one image: its fields, its inspect JSON with what can hold a credential hidden (see
// Redact), and whether it exists.
func Inspect(c *docker.Client, ref string) (Image, json.RawMessage, bool, error) {
	var img Image
	raw, found, err := docker.Inspect[json.RawMessage](c, "image", ref)
	if err != nil || !found {
		return img, nil, found, err
	}
	if err := json.Unmarshal(raw, &img); err != nil || img.ID == "" {
		return img, nil, false, fmt.Errorf("read the image %s: no image ID in docker image inspect", ref)
	}
	if raw, err = Redact(raw); err != nil {
		return img, nil, false, fmt.Errorf("read the image %s: %w", ref, err)
	}
	return img, raw, true, nil
}

// Redact hides what image inspect JSON can hold a credential in, as the outputs are readable by every
// later step: each env value, every command word after the program (the first Entrypoint word, or the
// first Cmd word when there is no Entrypoint), the health-check test after its first word, and label values
// that look like a credential. It covers Config and ContainerConfig.
func Redact(raw json.RawMessage) (json.RawMessage, error) {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		return nil, fmt.Errorf("decode docker image inspect: %w", err)
	}
	for _, k := range []string{"Config", "ContainerConfig"} {
		cfg, _ := m[k].(map[string]any)
		if cfg == nil {
			continue
		}
		if env, ok := cfg["Env"].([]any); ok {
			for i, e := range env {
				name, _, _ := strings.Cut(fmt.Sprint(e), "=")
				env[i] = name + "=(hidden)"
			}
		}
		ep, _ := cfg["Entrypoint"].([]any)
		hideAfter(ep, 1)
		cmd, _ := cfg["Cmd"].([]any)
		if len(ep) > 0 {
			hideAfter(cmd, 0) // the arguments of the entrypoint
		} else {
			hideAfter(cmd, 1)
		}
		if hc, ok := cfg["Healthcheck"].(map[string]any); ok {
			t, _ := hc["Test"].([]any)
			hideAfter(t, 1)
		}
		if labels, ok := cfg["Labels"].(map[string]any); ok {
			for lk, lv := range labels {
				if sensitive(lk, fmt.Sprint(lv)) {
					labels[lk] = "(hidden)"
				}
			}
		}
	}
	return json.Marshal(m)
}

// hideAfter replaces every element of l from index n on with (hidden).
func hideAfter(l []any, n int) {
	for i := n; i < len(l); i++ {
		l[i] = "(hidden)"
	}
}

// sensitive says whether a key=value looks like a credential: it names a password, token, secret, key,
// credential or auth, or holds a URL with a user part.
func sensitive(k, v string) bool {
	s := strings.ToLower(k + "=" + v)
	for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return userinfoRe.MatchString(s)
}
