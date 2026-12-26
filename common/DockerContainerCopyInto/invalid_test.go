// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x", "../etc", "/", "x y"}

type invalidCase struct {
	name string
	in   map[string]string
	want string
}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	base := map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc/x"}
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
	cases := []invalidCase{
		{"container missing", w("CONTAINER", ""), "container is required"},
		{"container spaces", w("CONTAINER", "  "), "container is required"},
		{"container newline", w("CONTAINER", "\n"), "container is required"},
		{"container path missing", w("CONTAINERPATH", ""), "containerPath is required"},
		{"container path whitespace", w("CONTAINERPATH", " \n "), "containerPath is required"},
		{"container path relative", w("CONTAINERPATH", "etc/x"), "input containerPath"},
		{"container path dotdot relative", w("CONTAINERPATH", "../x"), "input containerPath"},
		{"container path root", w("CONTAINERPATH", "/"), "input containerPath"},
		{"container path root by dotdot", w("CONTAINERPATH", "/etc/.."), "input containerPath"},
		{"container path two lines", w("CONTAINERPATH", "/a\n/b"), "input containerPath"},
		{"container path tab", w("CONTAINERPATH", "/a\tb"), "input containerPath"},
		{"container path dash", w("CONTAINERPATH", "-x"), "input containerPath"},
		{"no source", w("CONTENT", ""), "path or the input content is required"},
		{"both sources", w("PATH", "/etc/hosts"), "not both"},
		{"path missing file", w("CONTENT", "", "PATH", "/no/such/file"), "input path"},
		{"path a folder", w("CONTENT", "", "PATH", "."), "input path"},
		{"path root", w("CONTENT", "", "PATH", "/"), "input path"},
		{"path relative dotdot", w("CONTENT", "", "PATH", "../../../../no/such"), "input path"},
		{"path two lines", w("CONTENT", "", "PATH", "/etc/hosts\n/etc/passwd"), "input path"},
		{"base64 bad", w("CONTENT", "not base64!", "CONTENTISB64", "true"), "input content"},
		{"base64 yes", w("CONTENTISB64", "yes"), "input contentIsB64"},
		{"mode word", w("MODE", "rw-r--r--"), "input mode"},
		{"mode 8", w("MODE", "0648"), "input mode"},
		{"mode too long", w("MODE", "007777"), "input mode"},
		{"mode negative", w("MODE", "-644"), "input mode"},
		{"owner alone", w("OWNERID", "1000"), "go together"},
		{"group alone", w("GROUPID", "1000"), "go together"},
		{"owner word", w("OWNERID", "root", "GROUPID", "0"), "input ownerId"},
		{"owner negative", w("OWNERID", "-1", "GROUPID", "0"), "input ownerId"},
		{"group huge", w("OWNERID", "0", "GROUPID", strings.Repeat("9", 25)), "input groupId"},
		{"force unknown", w("FORCE", "true"), "input force"},
		{"force injection", w("FORCE", "always;echo INJECTED"), "input force"},
		{"follow 1", w("FOLLOW", "1"), "input follow"},
		{"localFollow no", w("LOCALFOLLOW", "no"), "input localFollow"},
		{"diff yes", w("DIFF", "yes"), "input diff"},
		{"host ssh", w("DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w("DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"cert without key", w("CLIENTCERT", "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"), "go together"},
		{"timeout word", w("TIMEOUT", "abc"), "input timeout"},
		{"timeout negative", w("TIMEOUT", "-1"), "input timeout"},
		{"api version", w("APIVERSION", "1"), "input apiVersion"},
	}
	for _, p := range injections {
		cases = append(cases, invalidCase{"container " + p, w("CONTAINER", p), "input container"})
		if !strings.HasPrefix(p, "/") || strings.ContainsAny(p, "\n\x00") {
			cases = append(cases, invalidCase{"containerPath " + p, w("CONTAINERPATH", p), "input containerPath"})
		}
		cases = append(cases, invalidCase{"mode " + p, w("MODE", p), "input mode"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				for _, v := range c.in {
					if strings.ContainsRune(v, 0) {
						return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
					}
				}
				b := newBox()
				r, _, err := try(t, b, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if r.Changed || len(b.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, b.f.Calls)
				}
			})
		}
	}
}

// Shell markers in a file name in the container are plain text in one docker cp argument.
func TestInjectionInPathIsPlainText(t *testing.T) {
	b := newBox()
	twice(t, b, map[string]string{"CONTAINER": "web", "CONTENT": "x", "CONTAINERPATH": "/etc/x;echo INJECTED $(id)"})
	if _, ok := b.files["/etc/x;echo INJECTED $(id)"]; !ok {
		t.Errorf("files %v", b.files)
	}
}
