// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x"}

// Every bad input fails with an error naming it, before helm runs at all and with no file written.
func TestInvalid(t *testing.T) {
	dir := t.TempDir()
	afile := filepath.Join(dir, "a.pem")
	os.WriteFile(afile, []byte("x"), 0o600)
	dest := filepath.Join(dir, "charts")
	base := map[string]string{"CHARTREF": "stable/web", "DESTINATION": dest}
	w := func(kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	type tcase = struct {
		name string
		in   map[string]string
		want string
	}
	cases := []tcase{
		{"ref missing", w("CHARTREF", ""), "chartRef is required"},
		{"ref spaces", w("CHARTREF", "  "), "chartRef is required"},
		{"ref newline only", w("CHARTREF", "\n"), "chartRef is required"},
		{"ref name alone", w("CHARTREF", "web"), "chart name alone"},
		{"ref three parts", w("CHARTREF", "a/b/c"), "input chartRef"},
		{"ref dotdot", w("CHARTREF", "../web"), "input chartRef"},
		{"ref dot", w("CHARTREF", "./web"), "input chartRef"},
		{"ref ftp login", w("CHARTREF", "ftp://bob:pw@h/web.tgz"), "chartRef holds a user name"}, // the password is not shown
		{"repoUrl ftp login", w("CHARTREF", "web", "REPOURL", "ftp://bob:pw@h"), "repoUrl holds a user name"},
		{"ref login not parsed", w("CHARTREF", "https://bob:hunter2%zz@h/x.tgz"), "chartRef holds a user name"},
		{"repoUrl login not parsed", w("CHARTREF", "web", "REPOURL", "https://bob:hunter2^@h"), "repoUrl holds a user name"},
		{"repoUrl login after #", w("CHARTREF", "web", "REPOURL", "https://bob:hunter2#@h"), "repoUrl holds a user name"},
		{"ref absolute path", w("CHARTREF", "/tmp/web"), "input chartRef"},
		{"ref ftp", w("CHARTREF", "ftp://h/web.tgz"), "input chartRef"},
		{"ref file", w("CHARTREF", "file:///etc/passwd"), "input chartRef"},
		{"ref login", w("CHARTREF", "https://bob:pw@h/web.tgz"), "chartRef holds a user name"},
		{"ref oci login", w("CHARTREF", "oci://bob:pw@r.example.com/web"), "chartRef holds a user name"},
		{"ref oci no chart", w("CHARTREF", "oci://r.example.com/"), "names no chart"},
		{"ref with repoUrl", w("CHARTREF", "stable/web", "REPOURL", "https://charts.example.com"), "chart name alone when repoUrl"},
		{"url with repoUrl", w("CHARTREF", "https://h/web.tgz", "REPOURL", "https://charts.example.com"), "chart name alone when repoUrl"},
		{"repoUrl oci", w("CHARTREF", "web", "REPOURL", "oci://r.example.com"), "input repoUrl"},
		{"repoUrl login", w("CHARTREF", "web", "REPOURL", "https://bob:pw@charts.example.com"), "repoUrl holds a user name"},
		{"repoUrl relative", w("CHARTREF", "web", "REPOURL", "charts"), "input repoUrl"},
		{"version dash", w("CHARTVERSION", "-1"), "input chartVersion"},
		{"version odd", w("CHARTVERSION", "1.0;x"), "input chartVersion"},
		{"version and devel", w("CHARTVERSION", "1.0.0", "CHARTDEVEL", "true"), "exclude each other"},
		{"devel yes", w("CHARTDEVEL", "yes"), "input chartDevel"},
		{"untar 1", w("UNTARCHART", "1"), "input untarChart"},
		{"force maybe", w("FORCE", "maybe"), "input force"},
		{"verify on", w("VERIFYCHART", "on"), "input verifyChart"},
		{"plainHttp x", w("PLAINHTTP", "x"), "input plainHttp"},
		{"user without password", w("CHARTREF", "web", "REPOURL", "https://c", "REPOUSERNAME", "bob"), "go together"},
		{"password without user", w("CHARTREF", "web", "REPOURL", "https://c", "REPOPASSWORD", "pw"), "go together"},
		{"login without repo", w("REPOUSERNAME", "bob", "REPOPASSWORD", "pw"), "need repoUrl or an oci"},
		{"password newline", w("CHARTREF", "web", "REPOURL", "https://c", "REPOUSERNAME", "bob", "REPOPASSWORD", "a\nb"), "repoPassword holds a control"},
		{"oci user colon", w("CHARTREF", "oci://r.example.com/web", "REPOUSERNAME", "a:b", "REPOPASSWORD", "pw"), "cannot hold a colon"},
		{"ca missing", w("CHARTCACERT", "/no/such/ca.pem"), "input chartCaCert"},
		{"ca folder", w("CHARTCACERT", dir), "input chartCaCert"},
		{"cert without key", w("CHARTSSLCERTFILE", afile), "go together"},
		{"key missing", w("CHARTSSLKEYFILE", "../no/key"), "input chartSslKeyFile"},
		{"keyring missing", w("VERIFYCHARTKEYRING", "/no/keys"), "input verifyChartKeyring"},
		{"destination missing", w("DESTINATION", ""), "destination is required"},
		{"destination relative", w("DESTINATION", "charts"), "input destination"},
		{"destination dotdot", w("DESTINATION", "../charts"), "input destination"},
		{"destination a file", w("DESTINATION", afile), "is a file"},
		{"destination newline", w("DESTINATION", dir+"/a\nb"), "input destination"},
	}
	for _, p := range injections {
		cases = append(cases, tcase{"ref " + p, w("CHARTREF", p), "input chartRef"}, tcase{"version " + p, w("CHARTVERSION", p), "input chartVersion"},
			tcase{"repoUrl " + p, w("CHARTREF", "web", "REPOURL", p), "input repoUrl"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				h := newRepo()
				r, _, err := try(t, h, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if r.Changed || len(h.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, h.f.Calls)
				}
				if _, err := os.Stat(dest); err == nil {
					t.Error("the destination was made")
				}
			})
		}
	}
}

// FuzzInputs: no panic; a check-only run changes nothing, a failed run changed nothing unless helm pull failed,
// the password never reaches a command line, and a second run after success changes nothing.
func FuzzInputs(f *testing.F) {
	for _, s := range [][6]string{
		{"stable/web", "0.1.0", "", "", "", "false"},
		{"stable/web", "", "", "", "", "true"},
		{"web", "^0.1", "https://charts.example.com", "bob", "pw", "false"},
		{"oci://r.example.com/charts/web", "0.2.0", "", "bob", "pw", "true"},
		{"a/b/c", "-1", "oci://x", "bob", "", "yes"},
		{"x;echo INJECTED", "$(echo INJECTED)", "https://bob:pw@h", "-u", "a\nb", ""},
	} {
		f.Add(s[0], s[1], s[2], s[3], s[4], s[5], false)
	}
	f.Fuzz(func(t *testing.T, ref, ver, repoURL, user, password, untar string, checkOnly bool) {
		dest := filepath.Join(t.TempDir(), "charts")
		in := map[string]string{"CHARTREF": ref, "CHARTVERSION": ver, "REPOURL": repoURL, "REPOUSERNAME": user, "REPOPASSWORD": password,
			"UNTARCHART": untar, "DESTINATION": dest}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		h := newRepo()
		_, _, err := try(t, h, in, checkOnly)
		if checkOnly && (len(h.f.Changes) > 0 || ls(dest) != "") {
			t.Fatalf("a check-only run changed %q %q", h.f.Changes, ls(dest))
		}
		if err != nil && (len(h.f.Changes) > 0 && !strings.Contains(err.Error(), "helm pull") || ls(dest) != "" && len(h.f.Changes) == 0) {
			t.Fatalf("error %v after changes %q files %q", err, h.f.Changes, ls(dest))
		}
		if p := strings.TrimSpace(password); len(p) > 2 {
			for _, c := range h.f.Calls {
				if strings.Contains(c, p) && !strings.Contains(ref+ver+repoURL+user+dest, p) {
					t.Fatalf("password on a command line: %q", c)
				}
			}
		}
		if err == nil && !checkOnly {
			h.f.Changes = nil
			if r, _, err := try(t, h, in, false); err != nil || r.Changed {
				t.Fatalf("second run: %v changed %v", err, r != nil && r.Changed)
			}
		}
	})
}
