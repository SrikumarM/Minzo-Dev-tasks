// SPDX-License-Identifier: Apache-2.0

package imageref

import (
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
)

func TestFull(t *testing.T) {
	id := "sha256:" + strings.Repeat("ab", 32)
	good := []struct{ name, tag, want, registry string }{
		{"alpine", "", "alpine:latest", "docker.io"},
		{"alpine", "3.22", "alpine:3.22", "docker.io"},
		{"alpine:3.21", "3.22", "alpine:3.21", "docker.io"},
		{"library/alpine", "", "library/alpine:latest", "docker.io"},
		{"localhost:5000/app", "1", "localhost:5000/app:1", "localhost:5000"},
		{"localhost/app", "", "localhost/app:latest", "localhost"},
		{"Registry.Example.com/team/my-app_x", "", "Registry.Example.com/team/my-app_x:latest", "registry.example.com"},
		{"index.docker.io/library/alpine", "", "index.docker.io/library/alpine:latest", "docker.io"},
		{"app@" + id, "", "app@" + id, "docker.io"},
		{"app:1@" + id, "", "app:1@" + id, "docker.io"},
		{id, "x", id, "docker.io"},
	}
	for _, g := range good {
		got, err := Full("name", g.name, g.tag)
		if err != nil || got != g.want || Registry(got) != g.registry {
			t.Errorf("Full(%q, %q) = %q, %v, registry %q; want %q %q", g.name, g.tag, got, err, Registry(got), g.want, g.registry)
		}
	}
	for _, bad := range []string{"", "-x", "Alpine", "a b", "a//b", "a/", "/a", "a:", "a:-x", "a@sha256:12", "a@md5:" + strings.Repeat("a", 64),
		"x;echo INJECTED", "$(echo INJECTED)", "`x`", "a|b", "a&b", "a'b", `a"b`, "a\nb", "../etc", "a/../b", "cafe:" + strings.Repeat("t", 129),
		strings.Repeat("a", 256), "-registry.example.com/a", "registry.example.com:abc/a"} {
		if got, err := Full("name", bad, ""); err == nil {
			t.Errorf("Full(%q) = %q, want an error", bad, got)
		}
	}
	if _, err := Full("name", "a", "-x"); err == nil || !strings.Contains(err.Error(), "input tag") {
		t.Errorf("bad tag: %v", err)
	}
	if _, err := Target("repository", "a@"+id, ""); err == nil {
		t.Error("a digest target passed")
	}
	if _, err := Target("repository", id, ""); err == nil {
		t.Error("an ID target passed")
	}
}

func TestServerHostAndPlatform(t *testing.T) {
	for in, want := range map[string]string{"https://registry.example.com/v2/": "registry.example.com", "registry.example.com:5000": "registry.example.com:5000",
		"https://index.docker.io/v1/": "docker.io", "Docker.io": "docker.io", "http://localhost:5000": "localhost:5000", "http://127.0.0.1:5000/v2/": "127.0.0.1:5000"} {
		if got, err := ServerHost(in); err != nil || got != want {
			t.Errorf("ServerHost(%q) = %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"", "https://user:Zq9@r.example.com", "https://", "r.example.com:x", "a b", "https://u:Zq9 w@r", "http://registry.example.com", "http://127.0.0.1.example.com", "ftp://registry.example.com"} {
		if _, err := ServerHost(bad); err == nil {
			t.Errorf("ServerHost(%q) passed", bad)
		} else if strings.Contains(err.Error(), "Zq9") {
			t.Errorf("ServerHost(%q): the password reached the error %q", bad, err)
		}
	}
	img := Image{Os: "linux", Architecture: "arm", Variant: "v7"}
	for p, want := range map[string]bool{"linux/arm/v7": true, "linux/arm": true, "linux/arm/v6": false, "linux/amd64": false, "windows/arm": false, "arm": true, "linux": true} {
		if Matches(p, img) != want {
			t.Errorf("Matches(%q) != %v", p, want)
		}
	}
	if !Matches("linux/x86_64", Image{Os: "linux", Architecture: "amd64"}) {
		t.Error("x86_64 alias")
	}
	for _, bad := range []string{"-linux", "linux/amd64/v1/x", "linux amd64", "linux;x"} {
		if Platform("platform", bad) == nil {
			t.Errorf("Platform(%q) passed", bad)
		}
	}
	if Normal("docker.io/library/alpine:3") != "alpine:3" || Normal("r.example.com/a:1") != "r.example.com/a:1" {
		t.Error("Normal")
	}
}

// The outputs carry image inspect JSON: env values, command arguments, the health-check command and
// credential-like labels are hidden; programs, label keys and plain labels stay.
func TestRedact(t *testing.T) {
	raw := `{"Id":"sha256:1","Size":12345678901,"Config":{"Env":["PATH=/bin","DB_PASSWORD=Zq9a"],"Entrypoint":["/run.sh","--token=Zq9b"],` +
		`"Cmd":["serve","Zq9c"],"Healthcheck":{"Test":["CMD-SHELL","curl -u u:Zq9d http://x"]},` +
		`"Labels":{"app":"web","db.password":"Zq9e","repo":"https://u:Zq9f@git.example.com/x","tag":"ok"}},` +
		`"ContainerConfig":{"Env":["K=Zq9g"],"Entrypoint":null,"Cmd":["/bin/sh","-c","echo Zq9h"]}}`
	out, err := Redact([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "Zq9") {
		t.Errorf("a credential is left: %s", s)
	}
	for _, want := range []string{`"PATH=(hidden)"`, `"Entrypoint":["/run.sh","(hidden)"]`, `"Cmd":["(hidden)","(hidden)"]`,
		`"Test":["CMD-SHELL","(hidden)"]`, `"app":"web"`, `"tag":"ok"`, `"Cmd":["/bin/sh","(hidden)","(hidden)"]`, `"Entrypoint":null`, `12345678901`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s in %s", want, s)
		}
	}
	if _, err := Redact([]byte("[")); err == nil {
		t.Error("bad JSON passed")
	}
}

// Every DockerImage* task outputs the raw JSON Inspect gives, so Inspect itself hides the env values.
func TestInspectRedacts(t *testing.T) {
	for _, k := range []string{"DOCKERHOST", "TLS", "VALIDATECERTS", "CAPATH", "CLIENTCERT", "CLIENTKEY", "APIVERSION", "TIMEOUT", "DEBUG"} {
		t.Setenv("INPUT_"+k, "")
	}
	t.Setenv("DOCKER_HOST", "")
	f := docker.Fake{Reply: func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{Stdout: `[{"Id":"sha256:1","Config":{"Env":["API_TOKEN=Zq9x"]}}]`}, nil
	}}
	c, err := docker.Open(f.Exec)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	img, raw, found, err := Inspect(c, "app:1")
	if err != nil || !found || img.ID != "sha256:1" || strings.Contains(string(raw), "Zq9x") || !strings.Contains(string(raw), "API_TOKEN=(hidden)") {
		t.Errorf("Inspect = %v %s %v %v", img, raw, found, err)
	}
}
