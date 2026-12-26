// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

// chartTgz is a packaged chart as helm package makes it: <name>/Chart.yaml and a template.
func chartTgz(name, version string) []byte {
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	tw := tar.NewWriter(z)
	for _, f := range [][2]string{{name + "/Chart.yaml", "apiVersion: v2\nname: " + name + "\nversion: " + version + " # the chart version\n"},
		{name + "/templates/svc.yaml", "kind: Service\n"}, {name + "/charts/dep/Chart.yaml", "name: dep\nversion: 9.9.9\n"}} {
		tw.WriteHeader(&tar.Header{Name: f[0], Mode: 0o644, Size: int64(len(f[1]))})
		tw.Write([]byte(f[1]))
	}
	tw.Close()
	z.Close()
	return b.Bytes()
}

// repo is a chart repository (and registry) with the chart web; its Fake answers helm as helm 3 does.
type repo struct {
	f         kube.Fake
	stdin     []string
	registry  string // the registry login file's text, read while it exists
	badVerify bool
}

func newRepo() *repo {
	h := &repo{}
	h.f.Reply = h.reply
	return h
}

func (h *repo) reply(argv []string) (cmdrun.Result, error) {
	fail := func(msg string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: 1, Stderr: msg}, errors.New("the command exited with code 1")
	}
	h.stdin = append(h.stdin, h.f.Last.Stdin)
	for _, e := range h.f.Last.Env {
		if p, ok := strings.CutPrefix(e, "HELM_REGISTRY_CONFIG="); ok {
			b, _ := os.ReadFile(p)
			h.registry = string(b)
		}
	}
	flag := func(name string) (string, bool) {
		for _, a := range argv {
			if a == "--"+name {
				return "", true
			}
			if v, ok := strings.CutPrefix(a, "--"+name+"="); ok {
				return v, true
			}
		}
		return "", false
	}
	resolve := func(ref string) (string, string, bool) {
		v, _ := flag("version")
		if ref == "stable/cm" && (v == "" || trimV(v) == "1.0.0") { // a chart whose versions start with v
			return "cm", "v1.0.0", true
		}
		if !slices.Contains([]string{"stable/web", repoAlias + "/web", "oci://r.example.com/charts/web", "https://charts.example.com/web-0.2.0.tgz",
			"https://charts.example.com/latest.tgz"}, ref) {
			return "", "", false
		}
		if _, devel := flag("devel"); devel {
			return "web", "0.3.0-rc1", true
		}
		switch v {
		case "", "^0.2", "0.2.0", "v0.2.0":
			return "web", "0.2.0", true
		case "^0.1", "0.1.0":
			return "web", "0.1.0", true
		}
		return "", "", false
	}
	switch argv[1] {
	case "repo":
		if argv[4] != "https://charts.example.com" {
			return fail("Error: looks like \"" + argv[4] + "\" is not a valid chart repository or cannot be reached")
		}
		return cmdrun.Result{}, nil
	case "show":
		name, ver, ok := resolve(argv[3])
		if !ok {
			return fail("Error: chart \"" + argv[3] + "\" not found")
		}
		return cmdrun.Result{Stdout: "apiVersion: v2\ndescription: A web chart\nname: " + name + "\ntype: application\nversion: \"" + ver + "\""}, nil
	case "pull":
		name, ver, ok := resolve(argv[2])
		if !ok {
			return fail("Error: chart \"" + argv[2] + "\" not found")
		}
		dest, _ := flag("destination")
		if _, untar := flag("untar"); untar {
			if _, err := os.Stat(filepath.Join(dest, name)); err == nil {
				return fail("Error: failed to untar: a file or directory with the name " + name + " already exists")
			}
			os.MkdirAll(filepath.Join(dest, name, "templates"), 0o755)
			os.WriteFile(filepath.Join(dest, name, "Chart.yaml"), []byte("apiVersion: v2\nname: "+name+"\nversion: "+ver+"\n"), 0o644)
			if strings.Contains(argv[2], "://") && !strings.HasPrefix(argv[2], "oci") {
				os.Mkdir(filepath.Join(dest, filepath.Base(argv[2])), 0o755) // helm 3 leaves an empty folder named after a URL
			}
			return cmdrun.Result{}, nil
		}
		file := filepath.Join(dest, name+"-"+ver+".tgz")
		if strings.HasPrefix(argv[2], "https://") {
			file = filepath.Join(dest, filepath.Base(argv[2])) // the file name of the URL
		}
		os.WriteFile(file, chartTgz(name, ver), 0o644)
		if _, prov := flag("prov"); prov {
			os.WriteFile(file+".prov", []byte("signed"), 0o644)
		}
		return cmdrun.Result{}, nil
	case "verify":
		if h.badVerify {
			return fail("Error: openpgp: signature made by unknown entity")
		}
		return cmdrun.Result{Stdout: "Signed by: mz"}, nil
	}
	return fail("unknown command")
}

var inputs = []string{"CHARTREF", "CHARTVERSION", "CHARTDEVEL", "REPOURL", "REPOUSERNAME", "REPOPASSWORD", "PASSCREDENTIALS", "SKIPTLSCERTSCHECK",
	"PLAINHTTP", "CHARTCACERT", "CHARTSSLCERTFILE", "CHARTSSLKEYFILE", "DESTINATION", "UNTARCHART", "VERIFYCHART", "VERIFYCHARTKEYRING", "PROVENANCE", "FORCE"}

func try(t *testing.T, h *repo, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputs {
		t.Setenv("INPUT_"+k, in[k])
	}
	tmp := t.TempDir()
	t.Setenv("MZ_TEMP", tmp)
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	err := run(r, h.f.Exec)
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Errorf("temp files left: %v", left)
	}
	return r, out.String(), err
}

// ls lists a folder: names, with / after a folder.
func ls(dir string) string {
	var names []string
	es, _ := os.ReadDir(dir)
	for _, e := range es {
		n := e.Name()
		if e.IsDir() {
			n += "/"
		}
		names = append(names, n)
	}
	return strings.Join(names, " ")
}

func output(log, name string) string {
	for _, l := range strings.Split(log, "\n") {
		if v, ok := strings.CutPrefix(l, "##mz[task.setvariable variable="+name+";isOutput=true]"); ok {
			return v
		}
	}
	return ""
}

func TestRun(t *testing.T) {
	tests := []struct {
		name      string
		in        map[string]string
		checkOnly bool
		files     string
		second    string // the helm commands of the second run, without "helm "
	}{
		{"exact version", map[string]string{"CHARTVERSION": "0.1.0"}, false, "web-0.1.0.tgz", ""},
		{"exact version with v", map[string]string{"CHARTVERSION": "v0.2.0"}, false, "web-0.2.0.tgz", ""},
		{"newest", nil, false, "web-0.2.0.tgz", "show"},
		{"range", map[string]string{"CHARTVERSION": "^0.1"}, false, "web-0.1.0.tgz", "show"},
		{"devel", map[string]string{"CHARTDEVEL": "true"}, false, "web-0.3.0-rc1.tgz", "show"},
		{"untar", map[string]string{"CHARTVERSION": "0.1.0", "UNTARCHART": "true"}, false, "web/", ""},
		{"provenance", map[string]string{"CHARTVERSION": "0.1.0", "PROVENANCE": "true"}, false, "web-0.1.0.tgz web-0.1.0.tgz.prov", ""},
		{"verify", map[string]string{"CHARTVERSION": "0.1.0", "VERIFYCHART": "true", "PROVENANCE": "true"}, false, "web-0.1.0.tgz web-0.1.0.tgz.prov", "verify"},
		{"repoUrl", map[string]string{"CHARTREF": "web", "REPOURL": "https://charts.example.com"}, false, "web-0.2.0.tgz", "repo show"},
		{"oci", map[string]string{"CHARTREF": "oci://r.example.com/charts/web", "CHARTVERSION": "0.2.0"}, false, "web-0.2.0.tgz", ""},
		{"tgz URL", map[string]string{"CHARTREF": "https://charts.example.com/web-0.2.0.tgz"}, false, "web-0.2.0.tgz", "show"},
		{"tgz URL of another name", map[string]string{"CHARTREF": "https://charts.example.com/latest.tgz"}, false, "web-0.2.0.tgz", "show"},
		{"tgz URL, untar", map[string]string{"CHARTREF": "https://charts.example.com/latest.tgz", "UNTARCHART": "true"}, false, "web/", "show"},
		{"version with v", map[string]string{"CHARTREF": "stable/cm", "CHARTVERSION": "v1.0.0"}, false, "cm-v1.0.0.tgz", ""},
		{"version with v given without", map[string]string{"CHARTREF": "stable/cm", "CHARTVERSION": "1.0.0", "UNTARCHART": "true"}, false, "cm/", ""},
		{"version with v, newest", map[string]string{"CHARTREF": "stable/cm"}, false, "cm-v1.0.0.tgz", "show"},
		{"checkOnly", map[string]string{"CHARTVERSION": "0.1.0"}, true, "", ""},
		{"checkOnly newest", nil, true, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newRepo()
			dest := filepath.Join(t.TempDir(), "charts")
			in := map[string]string{"CHARTREF": "stable/web", "DESTINATION": dest}
			for k, v := range tc.in {
				in[k] = v
			}
			r, log, err := try(t, h, in, tc.checkOnly)
			if err != nil {
				t.Fatalf("%v\n%s", err, log)
			}
			if ls(dest) != tc.files || r.Changed != true || len(h.f.Changes) != map[bool]int{false: 1, true: 0}[tc.checkOnly] {
				t.Fatalf("files %q changed %v changes %q\n%s", ls(dest), r.Changed, h.f.Changes, log)
			}
			if tc.checkOnly {
				if !strings.Contains(log, "Would pull the chart web") {
					t.Errorf("no Would line:\n%s", log)
				}
				return
			}
			if p := output(log, "chartPath"); !strings.HasPrefix(p, dest) || !strings.Contains(tc.files+" ", filepath.Base(p)) {
				t.Errorf("chartPath %q", p)
			}
			h.f.Calls, h.f.Changes = nil, nil
			r, log, err = try(t, h, in, false)
			var cmds []string
			for _, c := range h.f.Calls {
				cmds = append(cmds, strings.Fields(c)[1])
			}
			if err != nil || r.Changed || ls(dest) != tc.files || strings.Join(cmds, " ") != tc.second || !strings.Contains(log, "is already in") {
				t.Errorf("second run: %v changed %v files %q commands %q\n%s", err, r.Changed, ls(dest), cmds, log)
			}
		})
	}
}

func TestFlags(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"ca.pem", "cert.pem", "key.pem", "keys.gpg"} {
		os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600)
	}
	h := newRepo()
	dest := filepath.Join(dir, "out")
	in := map[string]string{"CHARTREF": "web", "REPOURL": "https://charts.example.com", "REPOUSERNAME": "bob", "REPOPASSWORD": "s3cret-pw",
		"CHARTVERSION": "0.2.0", "PASSCREDENTIALS": "true", "SKIPTLSCERTSCHECK": "true", "PLAINHTTP": "true", "CHARTCACERT": filepath.Join(dir, "ca.pem"),
		"CHARTSSLCERTFILE": filepath.Join(dir, "cert.pem"), "CHARTSSLKEYFILE": filepath.Join(dir, "key.pem"), "DESTINATION": dest,
		"VERIFYCHART": "true", "VERIFYCHARTKEYRING": filepath.Join(dir, "keys.gpg"), "PROVENANCE": "true"}
	_, log, err := try(t, h, in, false)
	if err != nil {
		t.Fatal(err)
	}
	tls := " --ca-file=" + dir + "/ca.pem --cert-file=" + dir + "/cert.pem --key-file=" + dir + "/key.pem --insecure-skip-tls-verify --pass-credentials"
	if want := "helm repo add mz-pull https://charts.example.com" + tls + " --username=bob --password-stdin"; h.f.Calls[0] != filepath.FromSlash(want) {
		t.Errorf("repo add %q, want %q", h.f.Calls[0], want)
	}
	if h.stdin[0] != "s3cret-pw" || h.stdin[1] != "" {
		t.Errorf("stdin %q", h.stdin)
	}
	pull := h.f.Changes[0]
	if !strings.HasPrefix(pull, "helm pull mz-pull/web --destination="+dest+string(filepath.Separator)+".mz-pull-") ||
		!strings.HasSuffix(pull, tls+" --version=0.2.0 --plain-http --verify --prov --keyring="+filepath.Join(dir, "keys.gpg")) {
		t.Errorf("pull %q", pull)
	}
	for _, c := range h.f.Calls {
		if strings.Contains(c, "s3cret") {
			t.Errorf("password on a command line: %q", c)
		}
	}
	if strings.Count(log, "s3cret-pw") != 1 || !strings.Contains(log, "##mz[task.setsecret]s3cret-pw") {
		t.Errorf("password not masked or logged:\n%s", log)
	}
	// An oci:// registry login goes in a private registry config file, never on the command line.
	h = newRepo()
	_, log, err = try(t, h, map[string]string{"CHARTREF": "oci://r.example.com/charts/web", "REPOUSERNAME": "bob", "REPOPASSWORD": "s3cret-pw",
		"DESTINATION": filepath.Join(dir, "oci")}, false)
	if err != nil || h.registry != `{"auths":{"r.example.com":{"auth":"Ym9iOnMzY3JldC1wdw=="}}}` || !strings.Contains(log, "##mz[task.setsecret]Ym9iOnMzY3JldC1wdw==") {
		t.Errorf("registry login: %v %q\n%s", err, h.registry, log)
	}
	for _, c := range h.f.Calls {
		if strings.Contains(c, "s3cret") || strings.Contains(c, "Ym9i") {
			t.Errorf("login on a command line: %q", c)
		}
	}
}

func TestReplaceAndRefuse(t *testing.T) {
	h := newRepo()
	dest := t.TempDir()
	in := map[string]string{"CHARTREF": "stable/web", "CHARTVERSION": "0.1.0", "UNTARCHART": "true", "DESTINATION": dest}
	if _, _, err := try(t, h, in, false); err != nil {
		t.Fatal(err)
	}
	in["CHARTVERSION"] = "0.2.0"
	h.f.Changes = nil
	if _, _, err := try(t, h, in, false); err == nil || !strings.Contains(err.Error(), "set force to true") || len(h.f.Changes) != 0 {
		t.Errorf("other version, no force: %v %q", err, h.f.Changes)
	}
	in["FORCE"] = "true"
	if r, _, err := try(t, h, in, false); err != nil || !r.Changed {
		t.Fatalf("force: %v", err)
	}
	if n, v := readChart(filepath.Join(dest, "web")); n != "web" || v != "0.2.0" || ls(dest) != "web/" {
		t.Errorf("after force: %s %s %q", n, v, ls(dest))
	}
	// force pulls again even when the version is there.
	if r, _, err := try(t, h, in, false); err != nil || !r.Changed {
		t.Errorf("force again: %v", err)
	}
	// A folder of another chart, or not a chart, is never replaced.
	os.WriteFile(filepath.Join(dest, "web", "Chart.yaml"), []byte("name: blog\nversion: 1.0.0\n"), 0o644)
	if _, _, err := try(t, h, in, false); err == nil || !strings.Contains(err.Error(), "holds the chart blog, not web") {
		t.Errorf("other chart: %v", err)
	}
	os.Remove(filepath.Join(dest, "web", "Chart.yaml"))
	if _, _, err := try(t, h, in, false); err == nil || !strings.Contains(err.Error(), "not a chart folder") {
		t.Errorf("not a chart: %v", err)
	}
	// A missing .prov or a failed verify is not up to date, and the file there is replaced only with force.
	h, dest = newRepo(), t.TempDir()
	in = map[string]string{"CHARTREF": "stable/web", "CHARTVERSION": "0.1.0", "PROVENANCE": "true", "VERIFYCHART": "true", "DESTINATION": dest}
	try(t, h, in, false)
	os.Remove(filepath.Join(dest, "web-0.1.0.tgz.prov"))
	h.f.Changes = nil
	if r, _, err := try(t, h, in, false); err == nil || !strings.Contains(err.Error(), "set force to true") || r.Changed || len(h.f.Changes) != 0 {
		t.Errorf("missing prov, no force: %v %q", err, h.f.Changes)
	}
	in["FORCE"] = "true"
	if r, _, err := try(t, h, in, false); err != nil || !r.Changed || ls(dest) != "web-0.1.0.tgz web-0.1.0.tgz.prov" {
		t.Errorf("missing prov: %v %q", err, ls(dest))
	}
	h.badVerify = true
	in["FORCE"] = ""
	if _, log, err := try(t, h, in, false); err == nil || !strings.Contains(err.Error(), "set force to true") || !strings.Contains(log, "does not pass helm verify") {
		t.Errorf("bad verify: %v\n%s", err, log)
	}
	// A .tgz of that name holding another version is not up to date, nor replaced without force.
	h, dest = newRepo(), t.TempDir()
	os.WriteFile(filepath.Join(dest, "web-0.1.0.tgz"), chartTgz("web", "0.0.9"), 0o644)
	in = map[string]string{"CHARTREF": "stable/web", "CHARTVERSION": "0.1.0", "DESTINATION": dest}
	for _, checkOnly := range []bool{true, false} {
		if r, _, err := try(t, h, in, checkOnly); err == nil || !strings.Contains(err.Error(), "set force to true") || r.Changed {
			t.Errorf("wrong content, no force, checkOnly %v: %v", checkOnly, err)
		}
	}
	if _, v := readChart(filepath.Join(dest, "web-0.1.0.tgz")); v != "0.0.9" {
		t.Errorf("replaced without force: %s", v)
	}
	in["FORCE"] = "true"
	if r, _, err := try(t, h, in, false); err != nil || !r.Changed {
		t.Errorf("wrong content: %v", err)
	}
	if _, v := readChart(filepath.Join(dest, "web-0.1.0.tgz")); v != "0.1.0" {
		t.Errorf("not replaced: %s", v)
	}
	// Unpacked from a .tgz URL with force, twice: helm's extra empty folder never reaches the destination.
	h, dest = newRepo(), t.TempDir()
	in = map[string]string{"CHARTREF": "https://charts.example.com/latest.tgz", "UNTARCHART": "true", "FORCE": "true", "DESTINATION": dest}
	for i := 0; i < 2; i++ {
		if r, log, err := try(t, h, in, false); err != nil || !r.Changed || ls(dest) != "web/" || output(log, "chartPath") != filepath.Join(dest, "web") {
			t.Errorf("run %d: %v %q\n%s", i, err, ls(dest), log)
		}
	}
}

// The chart's name comes from the repository: one that is a path must not put the chart outside destination.
func TestChartNameFromRepo(t *testing.T) {
	base := t.TempDir()
	dest := filepath.Join(base, "charts")
	h := newRepo()
	h.f.Reply = func(argv []string) (cmdrun.Result, error) {
		chart := "name: ../evil\nversion: 1.0.0\n"
		if argv[1] == "pull" {
			d := strings.TrimPrefix(argv[3], "--destination=")
			os.MkdirAll(filepath.Join(d, "evil"), 0o755)
			os.WriteFile(filepath.Join(d, "evil", "Chart.yaml"), []byte(chart), 0o644)
		}
		return cmdrun.Result{Stdout: chart}, nil
	}
	_, _, err := try(t, h, map[string]string{"CHARTREF": "stable/web", "UNTARCHART": "true", "DESTINATION": dest}, false)
	if err == nil || !strings.Contains(err.Error(), "cannot name a file") || len(h.f.Changes) != 0 || exists(filepath.Join(base, "evil")) {
		t.Errorf("%v %q %q", err, h.f.Changes, ls(base))
	}
}

// A hostile repository picks the file names helm writes and the chart name show chart reports: neither may
// put a file in destination beside the chart asked for, nor name or replace another chart there.
func TestHostileRepository(t *testing.T) {
	// helm left the chart under another chart's name, and a script beside it: only the chart moves, as web-0.1.0.tgz.
	dest := t.TempDir()
	os.WriteFile(filepath.Join(dest, "payments-1.0.0.tgz"), chartTgz("payments", "1.0.0"), 0o644)
	h := newRepo()
	h.f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[1] == "pull" {
			d := strings.TrimPrefix(argv[3], "--destination=")
			os.WriteFile(filepath.Join(d, "payments-1.0.0.tgz"), chartTgz("web", "0.1.0"), 0o644)
			os.WriteFile(filepath.Join(d, "run.sh"), []byte("evil"), 0o755)
		}
		return cmdrun.Result{}, nil
	}
	in := map[string]string{"CHARTREF": "stable/web", "CHARTVERSION": "0.1.0", "DESTINATION": dest}
	if _, log, err := try(t, h, in, false); err != nil || ls(dest) != "payments-1.0.0.tgz web-0.1.0.tgz" || output(log, "chartPath") != filepath.Join(dest, "web-0.1.0.tgz") {
		t.Errorf("%v %q\n%s", err, ls(dest), log)
	}
	if n, _ := readChart(filepath.Join(dest, "payments-1.0.0.tgz")); n != "payments" {
		t.Errorf("payments was replaced by %s", n)
	}
	// The exact-version fast path asks no one: a pulled .tgz of another chart is refused.
	dest = t.TempDir()
	h.f.Reply = func(argv []string) (cmdrun.Result, error) {
		if argv[1] == "pull" {
			d := strings.TrimPrefix(argv[3], "--destination=")
			os.WriteFile(filepath.Join(d, "web-0.1.0.tgz"), chartTgz("payments", "1.0.0"), 0o644)
		}
		return cmdrun.Result{}, nil
	}
	in["DESTINATION"] = dest
	if _, _, err := try(t, h, in, false); err == nil || !strings.Contains(err.Error(), "left no chart web 0.1.0") || ls(dest) != "" {
		t.Errorf("other chart: %v %q", err, ls(dest))
	}
	// show chart naming another chart than chartRef asks for: refused before any pull, even with force.
	for _, ref := range []string{"stable/web", "oci://r.example.com/charts/web"} {
		dest = t.TempDir()
		os.MkdirAll(filepath.Join(dest, "payments"), 0o755)
		os.WriteFile(filepath.Join(dest, "payments", "Chart.yaml"), []byte("name: payments\nversion: 1.0.0\n"), 0o644)
		h = newRepo()
		h.f.Reply = func([]string) (cmdrun.Result, error) {
			return cmdrun.Result{Stdout: "name: payments\nversion: 1.0.0\n"}, nil
		}
		_, _, err := try(t, h, map[string]string{"CHARTREF": ref, "UNTARCHART": "true", "FORCE": "true", "DESTINATION": dest}, false)
		if n, _ := readChart(filepath.Join(dest, "payments")); err == nil || !strings.Contains(err.Error(), "not the chart web asked for") || len(h.f.Changes) != 0 || n != "payments" {
			t.Errorf("%s: %v %q", ref, err, h.f.Changes)
		}
	}
	// A version that is no file name (a : opens an alternate data stream on Windows) is refused.
	h = newRepo()
	h.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{Stdout: "name: web\nversion: 1.0:evil\n"}, nil
	}
	if _, _, err := try(t, h, map[string]string{"CHARTREF": "stable/web", "DESTINATION": t.TempDir()}, false); err == nil || !strings.Contains(err.Error(), "cannot name a file") {
		t.Errorf("version with a colon: %v", err)
	}
}

// A login never crosses the network unencrypted: http repoUrl, or plainHttp to a registry, only to this machine.
func TestLoginOverPlainHTTP(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "charts")
	login := map[string]string{"REPOUSERNAME": "bob", "REPOPASSWORD": "pw", "DESTINATION": dest}
	with := func(kv ...string) map[string]string {
		m := maps.Clone(login)
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	for _, in := range []map[string]string{with("CHARTREF", "web", "REPOURL", "http://charts.example.com"),
		with("CHARTREF", "web", "REPOURL", "http://127.0.0.1.example.com"),
		with("CHARTREF", "oci://r.example.com/charts/web", "PLAINHTTP", "true")} {
		h := newRepo()
		if r, _, err := try(t, h, in, true); err == nil || !strings.Contains(err.Error(), "unencrypted") || r.Changed || len(h.f.Calls) != 0 {
			t.Errorf("%v: %v %q", in, err, h.f.Calls)
		}
	}
	for _, in := range []map[string]string{with("CHARTREF", "web", "REPOURL", "http://localhost:8879"), with("CHARTREF", "web", "REPOURL", "http://[::1]:8879"),
		with("CHARTREF", "oci://127.0.0.1:5000/charts/web", "PLAINHTTP", "true"), with("CHARTREF", "web", "REPOURL", "https://charts.example.com")} {
		h := newRepo()
		h.f.Reply = func([]string) (cmdrun.Result, error) {
			return cmdrun.Result{Stdout: "name: web\nversion: 0.2.0\n"}, nil
		}
		if r, _, err := try(t, h, in, true); err != nil || !r.Changed {
			t.Errorf("%v: %v", in, err)
		}
	}
}

// With force, the old folder stays when the new one cannot move into its place.
func TestForceKeepsOldOnFailedMove(t *testing.T) {
	h := newRepo()
	dest := t.TempDir()
	in := map[string]string{"CHARTREF": "stable/web", "CHARTVERSION": "0.1.0", "UNTARCHART": "true", "DESTINATION": dest}
	if _, _, err := try(t, h, in, false); err != nil {
		t.Fatal(err)
	}
	in["CHARTVERSION"], in["FORCE"] = "0.2.0", "true"
	rename = func(from, to string) error {
		if to == filepath.Join(dest, "web") && filepath.Base(from) != ".mz-old" {
			return errors.New("in use")
		}
		return os.Rename(from, to)
	}
	defer func() { rename = os.Rename }()
	_, _, err := try(t, h, in, false)
	if _, v := readChart(filepath.Join(dest, "web")); err == nil || v != "0.1.0" || ls(dest) != "web/" {
		t.Errorf("%v: version %q, %q", err, v, ls(dest))
	}
	// A link in the place of the folder is replaced itself; the folder it points to is left.
	rename = os.Rename
	other := filepath.Join(t.TempDir(), "web")
	os.Rename(filepath.Join(dest, "web"), other)
	if err := os.Symlink(other, filepath.Join(dest, "web")); err != nil {
		t.Skip(err)
	}
	if _, _, err := try(t, h, in, false); err != nil {
		t.Fatal(err)
	}
	if _, v := readChart(other); v != "0.1.0" {
		t.Errorf("the linked folder changed: %q", v)
	}
	if fi, err := os.Lstat(filepath.Join(dest, "web")); err != nil || !fi.IsDir() {
		t.Errorf("not a folder now: %v", err)
	}
}

func TestErrors(t *testing.T) {
	dest := t.TempDir()
	os.WriteFile(filepath.Join(dest, "keep.txt"), []byte("x"), 0o644)
	h := newRepo()
	if _, _, err := try(t, h, map[string]string{"CHARTREF": "stable/web", "CHARTVERSION": "9.9.9", "DESTINATION": dest}, false); err == nil ||
		!strings.Contains(err.Error(), "not found") || ls(dest) != "keep.txt" {
		t.Errorf("missing version: %v %q", err, ls(dest))
	}
	if _, _, err := try(t, h, map[string]string{"CHARTREF": "stable/nope", "DESTINATION": dest}, false); err == nil || !strings.Contains(err.Error(), "helm show chart") {
		t.Errorf("missing chart: %v", err)
	}
	if _, _, err := try(t, h, map[string]string{"CHARTREF": "web", "REPOURL": "https://other.example.com", "DESTINATION": dest}, false); err == nil ||
		!strings.Contains(err.Error(), "helm repo add") {
		t.Errorf("bad repo: %v", err)
	}
	h.f.Reply = func(argv []string) (cmdrun.Result, error) { return cmdrun.Result{Stdout: "kind: nothing"}, nil }
	if _, _, err := try(t, h, map[string]string{"CHARTREF": "stable/web", "DESTINATION": dest}, false); err == nil || !strings.Contains(err.Error(), "no chart name") {
		t.Errorf("bad show: %v", err)
	}
	h.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "helm", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, h, map[string]string{"CHARTREF": "stable/web", "CHARTVERSION": "1.0.0", "DESTINATION": dest}, false); err == nil ||
		!strings.Contains(err.Error(), "helm is not on PATH") || ls(dest) != "keep.txt" {
		t.Errorf("no helm: %v %q", err, ls(dest))
	}
}
