// SPDX-License-Identifier: Apache-2.0

package main

import (
	"path/filepath"
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x"}

// Every bad input fails with an error naming it, before kubectl runs at all.
func TestInvalid(t *testing.T) {
	dir, file, _ := files(t)
	base := map[string]string{"NAMESPACE": "ns1", "POD": "p1", "LOCALPATH": file, "REMOTEPATH": "/tmp/f.txt", "STATE": "to_pod"}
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
		{"namespace missing", w("NAMESPACE", ""), "namespace is required"},
		{"namespace spaces", w("NAMESPACE", "  "), "namespace is required"},
		{"namespace newline only", w("NAMESPACE", "\n"), "namespace is required"},
		{"namespace upper", w("NAMESPACE", "Prod"), "input namespace"},
		{"namespace dot", w("NAMESPACE", "a.b"), "input namespace"},
		{"namespace too long", w("NAMESPACE", strings.Repeat("a", 64)), "input namespace"},
		{"pod missing", w("POD", ""), "pod is required"},
		{"pod slash", w("POD", "ns/p1"), "input pod"},
		{"pod colon", w("POD", "p1:x"), "input pod"},
		{"pod too long", w("POD", strings.Repeat("a", 254)), "input pod"},
		{"container upper", w("CONTAINER", "App"), "input container"},
		{"container dash", w("CONTAINER", "-c"), "input container"},
		{"remotePath missing", w("REMOTEPATH", ""), "remotePath is required"},
		{"remotePath whitespace", w("REMOTEPATH", " \t "), "remotePath is required"},
		{"remotePath dash", w("REMOTEPATH", "-C/"), "input remotePath"},
		{"remotePath newline", w("REMOTEPATH", "/tmp/a\nb"), "input remotePath"},
		{"state unknown", w("STATE", "both"), "input state"},
		{"noPreserve yes", w("NOPRESERVE", "yes"), "input noPreserve"},
		{"copyTimeout abc", w("COPYTIMEOUT", "abc"), "input copyTimeout"},
		{"copyTimeout -1", w("COPYTIMEOUT", "-1"), "input copyTimeout"},
		{"copyTimeout huge", w("COPYTIMEOUT", "99999999999999999999"), "input copyTimeout"},
		{"copyTimeout too long", w("COPYTIMEOUT", "31536001"), "input copyTimeout"},
		{"neither local nor content", w("LOCALPATH", ""), "localPath or content is required"},
		{"content and localPath", w("CONTENT", "x"), "content cannot go with localPath"},
		{"content from pod", w("LOCALPATH", "", "CONTENT", "x", "STATE", "from_pod"), "content works only with state to_pod"},
		{"content to a path ending in /", w("LOCALPATH", "", "CONTENT", "x", "REMOTEPATH", "/tmp/new/"), "ends with /"},
		{"from pod without localPath", w("LOCALPATH", "", "STATE", "from_pod"), "localPath is required when state is from_pod"},
		{"localPath missing file", w("LOCALPATH", filepath.Join(dir, "nope")), "input localPath"},
		{"localPath relative missing", w("LOCALPATH", "nope.txt"), "input localPath"},
		{"localPath dotdot", w("LOCALPATH", "../../../../no/such"), "input localPath"},
		{"localPath root", w("LOCALPATH", "/"), "root of a drive"},
		{"localPath colon", w("LOCALPATH", filepath.Join(dir, "a:b")), "colon"},
		{"localPath glob", w("LOCALPATH", filepath.Join(dir, "app[1].txt")), "pattern"},
		{"localPath star", w("LOCALPATH", filepath.Join(dir, "*.txt")), "pattern"},
		{"localPath newline", w("LOCALPATH", file+"\nx"), "input localPath"},
		{"from pod, folder missing", w("STATE", "from_pod", "LOCALPATH", filepath.Join(dir, "no", "x")), "does not exist"},
		{"from pod, root", w("STATE", "from_pod", "LOCALPATH", "/"), "root of a drive"},
		{"connection and kubeconfig", w("CONNECTION", "prod", "KUBECONFIG", "/etc/kube"), "connection cannot go with"},
		{"connection not delivered", w("CONNECTION", "prod"), "did not reach the step"},
		{"kubeconfig missing", w("KUBECONFIG", "/no/such/kubeconfig"), "input kubeconfig"},
		{"apiKey without host", w("APIKEY", "abc"), "need host"},
		{"host injection", w("HOST", "https://h;echo INJECTED"), "input host"},
		{"validateCerts 1", w("VALIDATECERTS", "1"), "input validateCerts"},
		{"proxy bad", w("PROXY", "proxy"), "input proxy"},
		{"impersonate dash", w("IMPERSONATEUSER", "--x"), "impersonateUser"},
	}
	for _, p := range injections {
		cases = append(cases, tcase{"namespace " + p, w("NAMESPACE", p), "input namespace"}, tcase{"pod " + p, w("POD", p), "input pod"},
			tcase{"container " + p, w("CONTAINER", p), "input container"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				cl := newCluster("app")
				r, _, err := try(t, cl, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if r.Changed || len(cl.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, cl.f.Calls)
				}
			})
		}
	}
}
