// SPDX-License-Identifier: Apache-2.0

// HelmPull downloads a helm chart into a folder on the agent, as a .tgz or unpacked, unless that version is there.
package main

import (
	"archive/tar"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	chartName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}(/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99})?$`)
	// A version or a range such as ^1.2, >=1.0 <2.0 or 1.x || 2.x.
	versionRange = regexp.MustCompile(`^[A-Za-z0-9.^~<>=*,| +-]{1,100}$`)
	plainName    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*$`)
	exact        = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	// A version the repository gives, safe in a file name on Linux and Windows (no : of an alternate stream).
	fileVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,99}$`)

	rename = os.Rename // replaced in tests
)

// repoAlias is the name the repoUrl gets in the step's own temporary repository list.
const repoAlias = "mz-pull"

func control(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}

func trimV(s string) string { return strings.TrimPrefix(s, "v") }

// plainHost says whether u is reached unencrypted across the network: a host other than this machine.
func plainHost(u *url.URL) bool {
	ip := net.ParseIP(u.Hostname())
	return !strings.EqualFold(u.Hostname(), "localhost") && (ip == nil || !ip.IsLoopback())
}

// checkURL parses a URL of one of the schemes; a user:password in it would reach the command line.
func checkURL(name, s string, schemes ...string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err == nil && u.User != nil || err != nil && strings.Contains(s, "@") { // first, so a password is not in the other message
		return nil, fmt.Errorf("the input %s holds a user name or password: give them in repoUsername and repoPassword", name)
	}
	if err != nil || u.Host == "" || !slices.Contains(schemes, u.Scheme) || control(s) || strings.Contains(s, " ") {
		return nil, fmt.Errorf("the input %s %q must be a %s URL", name, s, strings.Join(schemes, " or "))
	}
	return u, nil
}

// file reads an optional input naming a file on the agent.
func file(name string) (string, error) {
	p := task.Input(name)
	if p == "" {
		return "", nil
	}
	if fi, err := os.Stat(p); control(p) || err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("the input %s %q is not a file on this machine", name, p)
	}
	return p, nil
}

// run does the task; exec nil is the real helm.
func run(r *task.Run, exec kube.ExecFunc) error {
	password := task.Input("repoPassword")
	kube.Secret(password)
	ref, err := task.Required("chartRef")
	if err != nil {
		return err
	}
	repoURL := task.Input("repoUrl")
	var repo *url.URL
	if repoURL != "" {
		if repo, err = checkURL("repoUrl", repoURL, "http", "https"); err != nil {
			return err
		}
	}
	var oci *url.URL
	switch {
	case strings.HasPrefix(ref, "oci://"):
		if oci, err = checkURL("chartRef", ref, "oci"); err != nil {
			return err
		}
		if strings.Trim(oci.Path, "/") == "" {
			return fmt.Errorf("the input chartRef %q names no chart after the registry", ref)
		}
	case strings.Contains(ref, "://"):
		if _, err := checkURL("chartRef", ref, "http", "https"); err != nil {
			return err
		}
	case !chartName.MatchString(ref) || strings.Contains("/"+ref+"/", "/../") || strings.Contains("/"+ref+"/", "/./"):
		return fmt.Errorf("the input chartRef %q is not a chart: use repo/chart, a chart name with repoUrl, oci://registry/path/chart or an http(s) URL of a .tgz", ref)
	case repoURL == "" && !strings.Contains(ref, "/"):
		return fmt.Errorf("the input chartRef %q is a chart name alone: give repoUrl too, or write it as repo/chart", ref)
	}
	if repoURL != "" && (strings.Contains(ref, "://") || strings.Contains(ref, "/")) {
		return errors.New("the input chartRef must be a chart name alone when repoUrl is given")
	}
	ver := task.Input("chartVersion")
	if ver != "" && (!versionRange.MatchString(ver) || strings.HasPrefix(ver, "-") || strings.Contains(strings.ReplaceAll(ver, "||", ""), "|")) {
		return fmt.Errorf("the input chartVersion %q is not a version or a range such as 1.2.3 or ^1.2", ver)
	}
	bools := map[string]bool{}
	for _, b := range []string{"chartDevel", "passCredentials", "skipTlsCertsCheck", "plainHttp", "untarChart", "verifyChart", "provenance", "force"} {
		if bools[b], _, err = task.Bool(b); err != nil {
			return err
		}
	}
	if ver != "" && bools["chartDevel"] {
		return errors.New("the inputs chartVersion and chartDevel exclude each other: chartDevel takes the newest version, also a pre-release")
	}
	user := task.Input("repoUsername")
	switch {
	case control(user):
		return errors.New("the input repoUsername holds a control character")
	case control(password):
		return errors.New("the input repoPassword holds a control character")
	case (user == "") != (password == ""):
		return errors.New("the inputs repoUsername and repoPassword go together: give both or neither")
	case user != "" && repoURL == "" && oci == nil:
		return errors.New("the inputs repoUsername and repoPassword need repoUrl or an oci:// chartRef")
	case oci != nil && strings.Contains(user, ":"):
		return errors.New("the input repoUsername cannot hold a colon for a registry login")
	case user != "" && repo != nil && repo.Scheme == "http" && plainHost(repo):
		return errors.New("the inputs repoUsername and repoPassword need an https repoUrl: over http the login would cross the network unencrypted")
	case user != "" && oci != nil && bools["plainHttp"] && plainHost(oci):
		return errors.New("the inputs repoUsername and repoPassword cannot go with plainHttp: the registry login would cross the network unencrypted")
	}
	files := map[string]string{}
	for _, f := range []string{"chartCaCert", "chartSslCertFile", "chartSslKeyFile", "verifyChartKeyring"} {
		if files[f], err = file(f); err != nil {
			return err
		}
	}
	if (files["chartSslCertFile"] == "") != (files["chartSslKeyFile"] == "") {
		return errors.New("the inputs chartSslCertFile and chartSslKeyFile go together: give both or neither")
	}
	dest, err := task.Required("destination")
	if err != nil {
		return err
	}
	if control(dest) || !filepath.IsAbs(dest) {
		return fmt.Errorf("the input destination %q must be an absolute folder path on the agent", dest)
	}
	if fi, err := os.Stat(dest); err == nil && !fi.IsDir() {
		return fmt.Errorf("the input destination %q is a file, not a folder", dest)
	}

	// The flags helm repo add, show chart and pull share.
	var tls []string
	for _, f := range [][2]string{{"--ca-file=", "chartCaCert"}, {"--cert-file=", "chartSslCertFile"}, {"--key-file=", "chartSslKeyFile"}} {
		if files[f[1]] != "" {
			tls = append(tls, f[0]+files[f[1]])
		}
	}
	if bools["skipTlsCertsCheck"] {
		tls = append(tls, "--insecure-skip-tls-verify")
	}
	if bools["passCredentials"] {
		tls = append(tls, "--pass-credentials")
	}
	sel := append([]string{}, tls...)
	if ver != "" {
		sel = append(sel, "--version="+ver)
	}
	if bools["chartDevel"] {
		sel = append(sel, "--devel")
	}
	if bools["plainHttp"] {
		sel = append(sel, "--plain-http")
	}

	c, err := kube.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	var env []string
	ready := false
	// setup points helm at a private repository list or registry login for the repoUrl and the credentials.
	setup := func() error {
		if ready {
			return nil
		}
		ready = true
		if repoURL != "" {
			repos, err := c.TempFile("repositories.yaml", nil)
			if err != nil {
				return err
			}
			env = append(env, "HELM_REPOSITORY_CONFIG="+repos, "HELM_REPOSITORY_CACHE="+filepath.Join(filepath.Dir(repos), "cache"))
			cmd := cmdrun.Cmd{Argv: append([]string{"repo", "add", repoAlias, repoURL}, tls...), Env: env}
			if user != "" {
				cmd.Argv, cmd.Stdin = append(cmd.Argv, "--username="+user, "--password-stdin"), password
			}
			if _, err := c.Helm(cmd); err != nil {
				return err
			}
			ref = repoAlias + "/" + ref
		} else if oci != nil && user != "" {
			auth := base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
			kube.Secret(auth)
			b, _ := json.Marshal(map[string]any{"auths": map[string]any{oci.Host: map[string]string{"auth": auth}}})
			p, err := c.TempFile("registry.json", b)
			if err != nil {
				return err
			}
			env = append(env, "HELM_REGISTRY_CONFIG="+p)
		}
		return nil
	}

	// The chart's name chartRef asks for; empty for the URL of a .tgz, which can hold any chart.
	asked := path.Base(ref)
	if oci != nil {
		asked, _, _ = strings.Cut(asked, "@")
		asked, _, _ = strings.Cut(asked, ":")
	} else if strings.Contains(ref, "://") {
		asked = ""
	}
	// The chart's name and version: from chartRef and an exact chartVersion, else as helm resolves them.
	name, version := "", ""
	if base := path.Base(ref); exact.MatchString(ver) && (oci != nil || !strings.Contains(ref, "://")) && plainName.MatchString(base) && !strings.HasSuffix(base, ".tgz") {
		name, version = path.Base(ref), trimV(ver)
	} else {
		if err := setup(); err != nil {
			return err
		}
		res, err := c.Helm(cmdrun.Cmd{Argv: append([]string{"show", "chart", ref}, sel...), Env: env})
		if err != nil {
			return err
		}
		if name, version = chartMeta([]byte(res.Stdout)); name == "" || version == "" {
			return fmt.Errorf("helm show chart %s gave no chart name and version", ref)
		}
		// The repository picks them, and they name the file or folder in destination.
		if !plainName.MatchString(name) || !fileVersion.MatchString(version) {
			return fmt.Errorf("helm show chart %s gave the chart name %q and version %q, which cannot name a file", ref, name, version)
		}
		// Else a repository could name another chart in destination, which force would then replace.
		if asked != "" && name != asked {
			return fmt.Errorf("helm show chart %s gave the chart %s, not the chart %s asked for", ref, name, asked)
		}
	}
	untar := bools["untarChart"]
	target := filepath.Join(dest, name) // the unpacked folder
	if !untar {
		target = filepath.Join(dest, name+"-"+version+".tgz") // helm's usual file name; another name holding this chart counts too
	}
	outputs := func(p string) {
		task.SetOutput("chartName", name)
		task.SetOutput("chartVersion", version)
		task.SetOutput("chartPath", p)
	}

	if !bools["force"] {
		if have := upToDate(c, env, dest, target, name, version, untar, bools["verifyChart"], bools["provenance"], files["verifyChartKeyring"]); have != "" {
			task.Log("The chart %s %s is already in %s", name, version, have)
			outputs(have)
			return nil
		}
	}
	if untar {
		if n, v := readChart(target); n != "" && (!bools["force"] || n != name) {
			if n != name {
				return fmt.Errorf("the folder %s holds the chart %s, not %s: it is never replaced", target, n, name)
			}
			return fmt.Errorf("the folder %s holds the chart %s %s: set force to true to replace it with %s", target, n, v, version)
		} else if n == "" && exists(target) {
			return fmt.Errorf("%s exists and is not a chart folder: it is never replaced", target)
		}
	} else if !bools["force"] {
		// The file names the pulled chart can get (with and without v); upToDate found none of them good.
		for _, v := range []string{trimV(version), "v" + trimV(version)} {
			for _, p := range []string{filepath.Join(dest, name+"-"+v+".tgz"), filepath.Join(dest, name+"-"+v+".tgz.prov")} {
				if exists(p) {
					return fmt.Errorf("%s is there but is not the chart %s %s as asked for (or misses its .prov, or fails helm verify): set force to true to replace it", p, name, version)
				}
			}
		}
	}
	what := "pull the chart " + name + " " + version + " into " + dest
	if untar {
		what += " and unpack it"
	}
	if r.CheckOnly {
		outputs(target)
		return r.Change(what, nil)
	}
	if err := setup(); err != nil {
		return err
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return fmt.Errorf("make the folder %s: %w", dest, err)
	}
	// Pull into a fresh folder beside the target, so a failed pull leaves the old chart in place.
	staging, err := os.MkdirTemp(dest, ".mz-pull-")
	if err != nil {
		return fmt.Errorf("make a folder in %s: %w", dest, err)
	}
	defer os.RemoveAll(staging)
	argv := append([]string{"pull", ref, "--destination=" + staging}, sel...)
	for _, b := range [][2]string{{"--untar", "untarChart"}, {"--verify", "verifyChart"}, {"--prov", "provenance"}} {
		if bools[b[1]] {
			argv = append(argv, b[0])
		}
	}
	if files["verifyChartKeyring"] != "" {
		argv = append(argv, "--keyring="+files["verifyChartKeyring"])
	}
	if _, err := c.HelmRun(r, what, cmdrun.Cmd{Argv: argv, Env: env}); err != nil {
		return err
	}
	got, err := os.ReadDir(staging)
	if err != nil {
		return err
	}
	pulled := ""
	for _, e := range got {
		from := filepath.Join(staging, e.Name())
		// helm can leave more beside the chart (a folder named after a .tgz URL, files a repository picks): only
		// the chart asked for moves, under the name this task gives it, never helm's.
		n, v := readChart(from)
		if n != name || pulled != "" || untar != e.IsDir() || !untar && (!strings.HasSuffix(e.Name(), ".tgz") || trimV(v) != trimV(version)) {
			continue
		}
		to := target
		if untar {
			// Missing, or this chart with force (checked above): moved aside, and back when the new one cannot take its place.
			if exists(to) {
				old := filepath.Join(staging, ".mz-old")
				if err := rename(to, old); err != nil {
					return fmt.Errorf("move the old chart %s aside: %w", to, err)
				}
				defer func() {
					if !exists(to) {
						rename(old, to)
					}
				}()
			}
		} else {
			to = filepath.Join(dest, name+"-"+v+".tgz") // the chart's own version, which a .prov names
			if !bools["force"] && (exists(to) || exists(to+".prov")) {
				return fmt.Errorf("helm pull: %s appeared meanwhile: set force to true to replace it", to)
			}
		}
		if err := rename(from, to); err != nil {
			return fmt.Errorf("move the pulled chart into %s: %w", dest, err)
		}
		if !untar && exists(from+".prov") {
			if err := rename(from+".prov", to+".prov"); err != nil {
				return fmt.Errorf("move the provenance file into %s: %w", dest, err)
			}
		}
		pulled = to
	}
	if pulled == "" {
		return fmt.Errorf("helm pull left no chart %s %s in %s", name, version, dest)
	}
	outputs(pulled)
	return nil
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// upToDate is the path of the chart of that name and version in dest (the folder target when unpacked, else any
// .tgz, verified and with its provenance file when those are asked for); empty when there is none.
func upToDate(c *kube.Client, env []string, dest, target, name, version string, untar, verify, prov bool, keyring string) string {
	if untar {
		if n, v := readChart(target); n == name && trimV(v) == trimV(version) {
			return target
		}
		return ""
	}
	es, _ := os.ReadDir(dest)
	for _, e := range es {
		p := filepath.Join(dest, e.Name())
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tgz") {
			continue
		}
		if n, v := readChart(p); n != name || trimV(v) != trimV(version) || prov && !exists(p+".prov") {
			continue
		}
		if verify {
			argv := []string{"verify", p}
			if keyring != "" {
				argv = append(argv, "--keyring="+keyring)
			}
			if _, err := c.Helm(cmdrun.Cmd{Argv: argv, Env: env}); err != nil {
				task.Log("The chart %s is there but does not pass helm verify", p)
				continue
			}
		}
		return p
	}
	return ""
}

// readChart reads name and version from the Chart.yaml of a chart folder or .tgz; empty when it has none.
func readChart(p string) (name, version string) {
	fi, err := os.Stat(p)
	if err != nil {
		return "", ""
	}
	if fi.IsDir() {
		b, err := os.ReadFile(filepath.Join(p, "Chart.yaml"))
		if err != nil {
			return "", ""
		}
		return chartMeta(b)
	}
	f, err := os.Open(p)
	if err != nil {
		return "", ""
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		return "", ""
	}
	tr := tar.NewReader(z)
	for {
		h, err := tr.Next()
		if err != nil {
			return "", ""
		}
		if dir, base := path.Split(h.Name); base == "Chart.yaml" && strings.Count(strings.Trim(dir, "/"), "/") == 0 && dir != "" {
			b, _ := io.ReadAll(io.LimitReader(tr, 1<<20))
			return chartMeta(b)
		}
	}
}

// chartMeta reads the top-level name and version of a Chart.yaml.
func chartMeta(b []byte) (name, version string) {
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(strings.TrimRight(line, "\r"), ":")
		if v, _, _ = strings.Cut(v, " #"); ok {
			v = strings.Trim(strings.TrimSpace(v), `"'`)
		}
		switch {
		case !ok:
		case k == "name":
			name = v
		case k == "version":
			version = v
		}
	}
	return name, version
}
