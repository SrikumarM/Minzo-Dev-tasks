// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
)

// injections are harmless marker payloads: shell syntax, quotes, a line break and options.
var injections = []string{"x;echo INJECTED", "$(echo INJECTED)", "`echo INJECTED`", "x|echo INJECTED", "x&&echo INJECTED",
	"x'y", `x"y`, "x\necho INJECTED", "-x", "--x"}

// Every bad input fails with an error naming it, before the docker CLI runs at all.
func TestInvalid(t *testing.T) {
	join := map[string]string{"STATE": "join", "JOINTOKEN": goodToken, "REMOTEADDRS": "mgr1:2377"}
	w := func(base map[string]string, kv ...string) map[string]string {
		m := map[string]string{}
		for k, v := range base {
			m[k] = v
		}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i]] = kv[i+1]
		}
		return m
	}
	p := map[string]string{}
	type tc struct {
		name string
		in   map[string]string
		want string
	}
	cases := []tc{
		{"state unknown", w(p, "STATE", "started"), "input state"},
		{"state injection", w(p, "STATE", "present;echo INJECTED"), "input state"},
		{"force yes", w(p, "FORCE", "yes"), "input force"},
		{"diff 1", w(p, "DIFF", "1"), "input diff"},
		{"autolock maybe", w(p, "AUTOLOCKMANAGERS", "maybe"), "input autolockManagers"},
		{"rotate yes", w(p, "ROTATEWORKERTOKEN", "yes"), "input rotateWorkerToken"},
		{"tokens yes", w(p, "RETURNTOKENS", "Y"), "input returnTokens"},
		{"advertise space", w(p, "ADVERTISEADDR", "10.0.0.1 x"), "input advertiseAddr"},
		{"listen dash", w(p, "LISTENADDR", "-x"), "input listenAddr"},
		{"data addr slash", w(p, "DATAPATHADDR", "../x"), "input dataPathAddr"},
		{"port word", w(p, "DATAPATHPORT", "abc"), "input dataPathPort"},
		{"port low", w(p, "DATAPATHPORT", "80"), "input dataPathPort"},
		{"port huge", w(p, "DATAPATHPORT", strings.Repeat("9", 25)), "input dataPathPort"},
		{"subnet 33", w(p, "SUBNETSIZE", "33"), "input subnetSize"},
		{"subnet -1", w(p, "SUBNETSIZE", "-1"), "input subnetSize"},
		{"pool not cidr", w(p, "DEFAULTADDRPOOL", "10.0.0.0"), "input defaultAddrPool"},
		{"pool injection", w(p, "DEFAULTADDRPOOL", "10.0.0.0/8;echo INJECTED"), "input defaultAddrPool"},
		{"history -1", w(p, "TASKHISTORYRETENTIONLIMIT", "-1"), "input taskHistoryRetentionLimit"},
		{"snapshots word", w(p, "KEEPOLDSNAPSHOTS", "two"), "input keepOldSnapshots"},
		{"interval float", w(p, "SNAPSHOTINTERVAL", "1.5"), "input snapshotInterval"},
		{"heartbeat duration", w(p, "DISPATCHERHEARTBEATPERIOD", "5s"), "input dispatcherHeartbeatPeriod"},
		{"expiry -1", w(p, "NODECERTEXPIRY", "-1"), "input nodeCertExpiry"},
		{"expiry under an hour", w(p, "NODECERTEXPIRY", "3599999999999"), "minimum 3600000000000"},
		{"interval 0", w(p, "SNAPSHOTINTERVAL", "0"), "input snapshotInterval"},
		{"heartbeat 0", w(p, "DISPATCHERHEARTBEATPERIOD", "0"), "input dispatcherHeartbeatPeriod"},
		{"snapshots -1", w(p, "KEEPOLDSNAPSHOTS", "-1"), "input keepOldSnapshots"},
		{"ca rotate -1", w(p, "CAFORCEROTATE", "-1"), "input caForceRotate"},
		{"ca rotate word", w(p, "CAFORCEROTATE", "x"), "input caForceRotate"},
		{"cert without key", w(p, "SIGNINGCACERT", caPEM), "go together"},
		{"key without cert", w(p, "SIGNINGCAKEY", keyPEM), "go together"},
		{"cert not pem", w(p, "SIGNINGCACERT", "/etc/ca.pem", "SIGNINGCAKEY", keyPEM), "signingCaCert is not PEM"},
		{"cert bad base64", w(p, "SIGNINGCACERT", "-----BEGIN CERTIFICATE-----\n!!\n-----END CERTIFICATE-----", "SIGNINGCAKEY", keyPEM), "signingCaCert is not PEM"},
		{"cert is a key", w(p, "SIGNINGCACERT", keyPEM, "SIGNINGCAKEY", keyPEM), "signingCaCert is not PEM"},
		{"key not pem", w(p, "SIGNINGCACERT", caPEM, "SIGNINGCAKEY", "-----BEGIN KEY secret-value-123"), "signingCaKey is not PEM"},
		{"node id slash", w(p, "NODEID", "a/b"), "input nodeId"},
		{"remove without node", w(p, "STATE", "remove"), "input nodeId is required"},
		{"remove node spaces", w(p, "STATE", "remove", "NODEID", "   "), "input nodeId is required"},
		{"join without token", w(join, "JOINTOKEN", ""), "input joinToken is required"},
		{"join token newline only", w(join, "JOINTOKEN", "\n"), "input joinToken is required"},
		{"join token bad", w(join, "JOINTOKEN", "secret-value-123"), "input joinToken is not"},
		{"join without remotes", w(join, "REMOTEADDRS", " \n "), "input remoteAddrs is required"},
		{"remote bad", w(join, "REMOTEADDRS", "mgr1:2377,-x"), "input remoteAddrs"},
		{"host ssh", w(p, "DOCKERHOST", "ssh://root@db"), "ssh://"},
		{"host http", w(p, "DOCKERHOST", "http://db:2375"), "dockerHost"},
		{"tls yes", w(p, "TLS", "yes"), "input tls"},
		{"ca dotdot", w(p, "CAPATH", "../../../../etc/none.pem", "VALIDATECERTS", "true"), "input caPath"},
		{"timeout negative", w(p, "TIMEOUT", "-1"), "input timeout"},
		{"api version", w(p, "APIVERSION", "v1.47"), "input apiVersion"},
	}
	for _, s := range injections {
		cases = append(cases, tc{"advertise " + s, w(p, "ADVERTISEADDR", s), "input advertiseAddr"},
			tc{"node " + s, w(p, "STATE", "remove", "NODEID", s), "input nodeId"},
			tc{"remote " + s, w(join, "REMOTEADDRS", s), "input remoteAddrs"},
			tc{"token " + s, w(join, "JOINTOKEN", "x"+s), "input joinToken"})
	}
	for _, c := range cases {
		for _, checkOnly := range []bool{false, true} {
			t.Run(c.name, func(t *testing.T) {
				d := newDaemon("active", true)
				r, _, err := try(t, d, c.in, checkOnly)
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Errorf("error %v, want one holding %q", err, c.want)
				}
				if err != nil && strings.Contains(err.Error(), "secret-value-123") {
					t.Errorf("the token reached the error: %v", err)
				}
				if r.Changed || len(d.f.Calls) != 0 {
					t.Errorf("changed %v, calls %q", r.Changed, d.f.Calls)
				}
			})
		}
	}
}
