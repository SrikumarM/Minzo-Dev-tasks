// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// Every bad cluster input fails with an error naming it, before kubectl runs.
func TestInvalid(t *testing.T) {
	cases := []struct {
		name string
		in   map[string]string
		want string
	}{
		{"validateCerts yes", map[string]string{"VALIDATECERTS": "yes"}, "input validateCerts"},
		{"connection and kubeconfig", map[string]string{"CONNECTION": "prod", "KUBECONFIG": "/etc/kube"}, "connection cannot go with"},
		{"connection not delivered", map[string]string{"CONNECTION": "prod"}, "did not reach the step"},
		{"kubeconfig missing", map[string]string{"KUBECONFIG": "/no/such/kubeconfig"}, "input kubeconfig"},
		{"kubeconfig relative", map[string]string{"KUBECONFIG": "kubeconfig"}, "input kubeconfig"},
		{"kubeconfig dotdot", map[string]string{"KUBECONFIG": "../../../../no/x"}, "input kubeconfig"},
		{"kubeconfig root", map[string]string{"KUBECONFIG": "/"}, "input kubeconfig"},
		{"kubeconfig newline", map[string]string{"KUBECONFIG": "/a\nb"}, "input kubeconfig"},
		{"apiKey without host", map[string]string{"APIKEY": "abc"}, "need host"},
		{"clientCert without key", map[string]string{"HOST": "https://h:6443", "CLIENTCERT": "-----BEGIN CERTIFICATE-----\nx\n-----END CERTIFICATE-----"}, "go together"},
		{"caCert not PEM", map[string]string{"HOST": "https://h:6443", "CACERT": "/no/such/ca.pem"}, "input caCert"},
		{"host not a URL", map[string]string{"HOST": "10.0.0.1:6443"}, "input host"},
		{"host ftp", map[string]string{"HOST": "ftp://h"}, "input host"},
		{"host injection", map[string]string{"HOST": "https://h;echo INJECTED"}, "input host"},
		{"host subshell", map[string]string{"HOST": "https://$(echo INJECTED)"}, "input host"},
		{"host with user", map[string]string{"HOST": "https://u:p@h"}, "input host"},
		{"context with host", map[string]string{"HOST": "https://h:6443", "CONTEXT": "x"}, "context needs a kubeconfig"},
		{"context newline", map[string]string{"CONTEXT": "a\nb"}, "input context"},
		{"proxy bad", map[string]string{"PROXY": "proxy"}, "input proxy"},
		{"proxy injection", map[string]string{"PROXY": "`echo INJECTED`"}, "input proxy"},
		{"impersonate dash", map[string]string{"IMPERSONATEUSER": "--x"}, "impersonateUser"},
		{"groups without user", map[string]string{"IMPERSONATEGROUPS": "ops"}, "needs impersonateUser"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := fake()
			_, err := try(t, f, c.in)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("error %v, want one holding %q", err, c.want)
			}
			if len(f.Calls) != 0 {
				t.Errorf("calls %q", f.Calls)
			}
		})
	}
}

// FuzzInputs: no panic, never a change, and an error from the inputs means kubectl never ran.
func FuzzInputs(f *testing.F) {
	for _, s := range [][4]string{
		{"", "", "", ""},
		{"https://10.0.0.1:6443", "tok", "", ""},
		{"https://h;echo INJECTED", "", "x", "proxy"},
		{"", "", "a\nb", "http://u:p@proxy:3128"},
		{"10.0.0.1:6443", "$(echo INJECTED)", "-x", "`x`"},
	} {
		f.Add(s[0], s[1], s[2], s[3])
	}
	f.Fuzz(func(t *testing.T, host, apiKey, ctx, proxy string) {
		in := map[string]string{"HOST": host, "APIKEY": apiKey, "CONTEXT": ctx, "PROXY": proxy}
		for _, v := range in {
			if strings.ContainsRune(v, 0) {
				return // an environment variable cannot hold a NUL byte
			}
		}
		k := fake()
		_, err := try(t, k, in)
		if len(k.Changes) != 0 {
			t.Fatalf("changes %q", k.Changes)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "kubectl") && len(k.Calls) != 0 {
			t.Fatalf("input error %v after calls %q", err, k.Calls)
		}
	})
}
