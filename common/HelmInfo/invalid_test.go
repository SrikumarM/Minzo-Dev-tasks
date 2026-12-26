// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break, a NUL byte and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "x\x00y", "-x", "--x"}

// Every bad input fails with an error naming it, before helm runs at all.
func TestInvalid(t *testing.T) {
	base := map[string]string{"RELEASENAME": "web", "RELEASENAMESPACE": "apps"}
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
		{"name missing", w("RELEASENAME", ""), "releaseName is required"},
		{"name spaces", w("RELEASENAME", "  "), "releaseName is required"},
		{"name newline only", w("RELEASENAME", "\n"), "releaseName is required"},
		{"name upper", w("RELEASENAME", "Web"), "input releaseName"},
		{"name too long", w("RELEASENAME", strings.Repeat("a", 54)), "input releaseName"},
		{"name slash", w("RELEASENAME", "../web"), "input releaseName"},
		{"name regex", w("RELEASENAME", "web.*"), "input releaseName"},
		{"namespace missing", w("RELEASENAMESPACE", ""), "releaseNamespace is required"},
		{"namespace dot", w("RELEASENAMESPACE", "a.b"), "input releaseNamespace"},
		{"namespace too long", w("RELEASENAMESPACE", strings.Repeat("a", 64)), "input releaseNamespace"},
		{"state unknown", w("RELEASESTATE", "deployed\nremoved"), "releaseState holds \"removed\""},
		{"state injection", w("RELEASESTATE", "--all;echo INJECTED"), "input releaseState"},
		{"all values yes", w("GETALLVALUES", "yes"), "input getAllValues"},
		{"validateCerts 1", w("VALIDATECERTS", "1"), "input validateCerts"},
		{"connection and kubeconfig", w("CONNECTION", "prod", "KUBECONFIG", "/etc/kube"), "connection cannot go with"},
		{"connection not delivered", w("CONNECTION", "prod"), "did not reach the step"},
		{"kubeconfig missing", w("KUBECONFIG", "/no/such/kubeconfig"), "input kubeconfig"},
		{"kubeconfig dotdot", w("KUBECONFIG", "../../../../no/x"), "input kubeconfig"},
		{"apiKey without host", w("APIKEY", "abc"), "need host"},
		{"host not a URL", w("HOST", "10.0.0.1:6443"), "input host"},
		{"host injection", w("HOST", "https://h;echo INJECTED"), "input host"},
		{"context with host", w("HOST", "https://h:6443", "CONTEXT", "x"), "context needs a kubeconfig"},
		{"context newline", w("CONTEXT", "a\nb"), "input context"},
		{"caCert not PEM", w("HOST", "https://h:6443", "CACERT", "/no/such/ca.pem"), "input caCert"},
	}
	for _, p := range injections {
		cases = append(cases, tcase{"name " + p, w("RELEASENAME", p), "input releaseName"}, tcase{"namespace " + p, w("RELEASENAMESPACE", p), "input releaseNamespace"},
			tcase{"state " + p, w("RELEASESTATE", p), "input releaseState"})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			for _, v := range c.in {
				if strings.ContainsRune(v, 0) {
					return // an environment variable cannot hold a NUL byte, so the agent cannot pass one
				}
			}
			cl := newCluster(web)
			_, err := try(t, cl, c.in)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one holding %q", err, c.want)
			}
			if len(cl.f.Calls) != 0 {
				t.Errorf("calls %q", cl.f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic; an invalid name or namespace never reaches helm; an error comes before helm or from it.
func FuzzInputs(f *testing.F) {
	f.Add("web", "apps", "", "")
	f.Add("web", "apps", "all", "true")
	f.Add("web.app", "apps", "uninstalled,superseded", "false")
	for _, p := range injections {
		f.Add(p, p, p, p)
	}
	f.Fuzz(func(t *testing.T, name, ns, state, all string) {
		in := map[string]string{"RELEASENAME": name, "RELEASENAMESPACE": ns, "RELEASESTATE": state, "GETALLVALUES": all}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		c := newCluster(web)
		_, err := try(t, c, in)
		n := strings.TrimSpace(name)
		if (!releaseName.MatchString(n) || len(n) > 53 || !namespace.MatchString(strings.TrimSpace(ns))) && len(c.f.Calls) > 0 {
			t.Fatalf("invalid name %q or namespace %q reached helm: %q", name, ns, c.f.Calls)
		}
		if err != nil && len(c.f.Calls) > 0 {
			t.Fatalf("error %v after helm ran %q", err, c.f.Calls)
		}
	})
}
