// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/task"
)

// inputNames are every input of task.yaml, as environment names.
var inputNames = func() []string {
	b, err := os.ReadFile("task.yaml")
	if err != nil {
		panic(err)
	}
	var out []string
	for _, m := range regexp.MustCompile(`(?m)^  - name: (\w+)$`).FindAllStringSubmatch(string(b), -1) {
		out = append(out, task.EnvName(m[1]))
	}
	return out
}()

// try runs the task once with the inputs on d and returns the log.
func try(t testing.TB, d *daemon, in map[string]string, checkOnly bool) (*task.Run, string, error) {
	t.Helper()
	for _, k := range inputNames {
		if k != "CHECKONLY" {
			t.Setenv("INPUT_"+k, in[k])
		}
	}
	t.Setenv("MZ_TEMP", t.TempDir())
	t.Setenv("DOCKER_HOST", "")
	wait = 0
	var out bytes.Buffer
	task.Out = &out
	defer func() { task.Out = io.Discard }()
	r := &task.Run{CheckOnly: checkOnly}
	d.f.Calls, d.f.Changes = nil, nil
	err := run(r, d.f.Exec)
	return r, out.String(), err
}

func changes(d *daemon) string { return strings.Join(d.f.Changes, "|") }

// outVar is the value of an output variable in a log, as the logging command escapes it.
func outVar(log, name string) string {
	m := regexp.MustCompile(`##mz\[task\.setvariable variable=` + name + `;isOutput=true\](.*)`).FindStringSubmatch(log)
	if m == nil {
		return "<unset>"
	}
	return m[1]
}

const upd = "service update --detach --no-resolve-image "

func TestRun(t *testing.T) {
	base := map[string]string{"NAME": "app", "IMAGE": "nginx:1.27"}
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
	all := w("COMMAND", `sh -c "echo it's up; sleep 1d"`, "ENV", "A=1\nB=two", "MOUNTS", "[{source: data, target: /data, type: volume, labels: {k: v}}, {target: /tmp/x, type: tmpfs, tmpfsSize: 64m, tmpfsMode: '1777'}, {source: /etc/hosts, target: /h, readonly: true, propagation: rprivate}]",
		"NETWORKS", "[web, {name: backend, aliases: [api, b], options: {o: '1'}}]", "PUBLISH", "[{publishedPort: 8080, targetPort: 80}, {targetPort: 53, protocol: udp, mode: host}]",
		"MODE", "replicated", "REPLICAS", "2", "PLACEMENT", "{constraints: [node.role==manager], preferences: [{spread: node.labels.zone}], replicasMaxPerNode: 1}",
		"LIMITS", "{cpus: 0.5, memory: 512m}", "RESERVATIONS", "{cpus: 0.25, memory: 64m}", "RESTARTCONFIG", "{condition: on-failure, delay: 5s, maxAttempts: 3, window: 1m}",
		"UPDATECONFIG", "{parallelism: 1, delay: 10s, failureAction: rollback, monitor: 5s, maxFailureRatio: 0.1, order: start-first}",
		"ROLLBACKCONFIG", "{parallelism: 2, failureAction: continue, order: stop-first}", "HEALTHCHECK", "{test: curl -f http://localhost/, interval: 30s, timeout: 3s, retries: 3, startPeriod: 10s}",
		"LABELS", "team=web", "CONTAINERLABELS", "c=1", "SECRETS", "[{secretName: db-pass, secretId: sec000001, mode: '0400'}]", "CONFIGS", "[{configName: app-conf, filename: /etc/app.conf}]",
		"USER", "101:101", "WORKINGDIR", "/srv", "HOSTNAME", "{{.Service.Name}}-{{.Task.Slot}}", "HOSTS", "db=10.0.0.5", "DNS", "1.1.1.1, 8.8.8.8", "DNSSEARCH", "example.com",
		"DNSOPTIONS", "ndots:2", "GROUPS", "staff", "CAPADD", "net_admin", "CAPDROP", "MKNOD", "SYSCTLS", "net.core.somaxconn=1024", "INIT", "true", "READONLY", "false", "TTY", "false",
		"STOPGRACEPERIOD", "20s", "STOPSIGNAL", "SIGQUIT", "ENDPOINTMODE", "vip", "LOGGING", "{driver: json-file, options: {max-size: 10m}}", "ARGS", "-x")
	tests := []struct {
		name      string
		setup     func(t *testing.T, d *daemon)
		in        map[string]string
		checkOnly bool
		changes   string // "*" only checks a change was made
		again     bool   // a second run changes nothing
	}{
		{"create", nil, base, false, "service create --detach --name=app --no-resolve-image -- nginx:1.27", true},
		{"create, checkOnly", nil, base, true, "", false},
		{"create with every option", nil, all, false, "*", true},
		{"same, kept", func(t *testing.T, d *daemon) { seed(t, d, all) }, all, false, "", true},
		{"stored digest is not compared", func(t *testing.T, d *daemon) {
			seed(t, d, base)
			d.svcs["app"].cs().Image = "docker.io/library/nginx:1.27@sha256:abc"
		}, base, false, "", true},
		{"digest given differs", func(t *testing.T, d *daemon) { seed(t, d, base) }, w("IMAGE", "nginx:1.27@sha256:abc"), false, upd + "--image=nginx:1.27@sha256:abc -- app", true},
		{"image differs", func(t *testing.T, d *daemon) { seed(t, d, base) }, w("IMAGE", "nginx:1.28"), false, upd + "--image=nginx:1.28 -- app", true},
		{"replicas, checkOnly", func(t *testing.T, d *daemon) { seed(t, d, base) }, w("REPLICAS", "3"), true, "", false},
		{"replicas", func(t *testing.T, d *daemon) { seed(t, d, base) }, w("REPLICAS", "3"), false, upd + "--replicas=3 -- app", true},
		{"replicas -1 leaves it", func(t *testing.T, d *daemon) { seed(t, d, w("REPLICAS", "4")) }, w("REPLICAS", "-1"), false, "", true},
		{"mode recreates", func(t *testing.T, d *daemon) { seed(t, d, w("REPLICAS", "2")) }, w("MODE", "global"), false,
			"service rm -- app|service create --detach --name=app --no-resolve-image --mode=global -- nginx:1.27", true},
		{"published port moves", func(t *testing.T, d *daemon) {
			seed(t, d, w("PUBLISH", "[{publishedPort: 8080, targetPort: 80}, {publishedPort: 9000, targetPort: 9000}]"))
		},
			w("PUBLISH", "[{publishedPort: 8081, targetPort: 80}, {publishedPort: 9000, targetPort: 9000}]"), false,
			upd + `--publish-rm=target=80,protocol=tcp,mode=ingress --publish-add=published=8081,target=80,protocol=tcp,mode=ingress -- app`, true},
		{"mount changes on its target", func(t *testing.T, d *daemon) {
			seed(t, d, w("MOUNTS", "[{source: a, target: /d, type: volume}, {source: /x, target: /x}]"))
		},
			w("MOUNTS", "[{source: b, target: /d, type: volume}]"), false, upd + "--mount-rm=/x --mount-add=type=volume,source=b,target=/d -- app", true},
		{"network alias", func(t *testing.T, d *daemon) { seed(t, d, w("NETWORKS", "[web, {name: backend, aliases: [a]}]")) },
			w("NETWORKS", "[web, {name: backend, aliases: [b]}]"), false,
			upd + "--network-rm=netweb000001 --network-rm=netback00002 --network-add=name=netweb000001 --network-add=name=netback00002,alias=b -- app", true},
		{"network with capitals", func(t *testing.T, d *daemon) { d.nets["Front"] = "netfront0003" }, w("NETWORKS", "[{name: Front, aliases: [Api]}]"), false,
			"service create --detach --name=app --no-resolve-image --network=name=netfront0003,alias=api -- nginx:1.27", true},
		{"networks [] removes them", func(t *testing.T, d *daemon) { seed(t, d, w("NETWORKS", "[web]")) }, w("NETWORKS", "[]"), false, upd + "--network-rm=netweb000001 -- app", true},
		{"two ports on one target, one goes", func(t *testing.T, d *daemon) {
			seed(t, d, w("PUBLISH", "[{publishedPort: 8080, targetPort: 80}, {publishedPort: 8081, targetPort: 80}]"))
		}, w("PUBLISH", "[{publishedPort: 8080, targetPort: 80}]"), false,
			upd + "--publish-rm=target=80,protocol=tcp,mode=ingress -- app|" + upd + "--publish-add=published=8080,target=80,protocol=tcp,mode=ingress -- app", true},
		{"duplicate constraint", func(t *testing.T, d *daemon) { seed(t, d, w("PLACEMENT", "{constraints: [a==b]}")) }, w("PLACEMENT", "{constraints: [a==b, a==b]}"), false, "", true},
		{"job replicas recreate", func(t *testing.T, d *daemon) { seed(t, d, w("MODE", "replicated-job", "REPLICAS", "2")) }, w("MODE", "replicated-job", "REPLICAS", "3"), false,
			"service rm -- app|service create --detach --name=app --no-resolve-image --mode=replicated-job --replicas=3 -- nginx:1.27", true},
		{"network by ID kept", func(t *testing.T, d *daemon) { seed(t, d, w("NETWORKS", "web")) }, w("NETWORKS", "[netweb000001]"), false, "", true},
		{"label value", func(t *testing.T, d *daemon) { seed(t, d, w("LABELS", "a=1\nb=2")) }, w("LABELS", "a=2"), false, upd + "--label-rm=b --label-add=a=2 -- app", true},
		{"sysctl", func(t *testing.T, d *daemon) { seed(t, d, w("SYSCTLS", "a=1")) }, w("SYSCTLS", "a=2\nb=1"), false, upd + "--sysctl-add=a=2 --sysctl-add=b=1 -- app", true},
		{"secret target", func(t *testing.T, d *daemon) {
			seed(t, d, w("SECRETS", "[{secretName: db-pass}, {secretName: api-key}]"))
		},
			w("SECRETS", "[{secretName: db-pass, filename: pw}, {secretName: api-key}]"), false,
			upd + "--secret-rm=db-pass --secret-rm=api-key --secret-add=source=db-pass,target=pw,uid=0,gid=0,mode=0444 --secret-add=source=api-key,target=api-key,uid=0,gid=0,mode=0444 -- app", true},
		{"config mode", func(t *testing.T, d *daemon) { seed(t, d, w("CONFIGS", "[{configName: app-conf}]")) }, w("CONFIGS", "[{configName: app-conf, mode: 440}]"), false, "*", true},
		{"host IP", func(t *testing.T, d *daemon) { seed(t, d, w("HOSTS", "a=10.0.0.1\nb=10.0.0.2")) }, w("HOSTS", "a=10.0.0.9\nb=10.0.0.2"), false,
			upd + "--host-rm=a:10.0.0.1 --host-rm=b:10.0.0.2 --host-add=a:10.0.0.9 --host-add=b:10.0.0.2 -- app", true},
		{"dns and groups", func(t *testing.T, d *daemon) { seed(t, d, w("DNS", "1.1.1.1\n8.8.8.8", "GROUPS", "a")) }, w("DNS", "9.9.9.9, 1.1.1.1", "GROUPS", "b,a"), false,
			upd + "--dns-rm=8.8.8.8 --dns-add=9.9.9.9 --group-add=b -- app", true},
		{"constraints", func(t *testing.T, d *daemon) { seed(t, d, w("PLACEMENT", "{constraints: [node.role==manager, a==b]}")) }, w("PLACEMENT", "{constraints: [node.role==worker, a==b]}"), false,
			upd + "--constraint-rm=node.role==manager --constraint-add=node.role==worker -- app", true},
		{"caps", func(t *testing.T, d *daemon) { seed(t, d, w("CAPADD", "NET_ADMIN", "CAPDROP", "MKNOD")) }, w("CAPADD", "MKNOD, SYS_TIME"), false,
			upd + "--cap-add=RESET --cap-add=CAP_MKNOD --cap-add=CAP_SYS_TIME --cap-drop=RESET -- app", true},
		{"cap drop only", func(t *testing.T, d *daemon) { seed(t, d, w("CAPADD", "NET_ADMIN")) }, w("CAPDROP", "ALL"), false, "*", true},
		{"cap drop of an added one", func(t *testing.T, d *daemon) { seed(t, d, w("CAPADD", "NET_ADMIN,SYS_TIME")) }, w("CAPDROP", "NET_ADMIN"), false,
			upd + "--cap-add=RESET --cap-add=CAP_SYS_TIME --cap-drop=RESET --cap-drop=CAP_NET_ADMIN -- app", true},
		{"log option", func(t *testing.T, d *daemon) {
			seed(t, d, w("LOGGING", "{driver: json-file, options: {max-size: 10m}}"))
		},
			w("LOGGING", "{driver: json-file, options: {max-size: 20m, max-file: '3'}}"), false, upd + "--log-driver=json-file --log-opt=max-file=3 --log-opt=max-size=20m -- app", true},
		{"health check on again", func(t *testing.T, d *daemon) { seed(t, d, w("HEALTHCHECK", "{test: [NONE]}")) }, w("HEALTHCHECK", "{test: [CMD-SHELL, 'true'], retries: 2}"), false,
			upd + "--health-cmd=true --health-retries=2 -- app", true},
		{"health check off", func(t *testing.T, d *daemon) { seed(t, d, w("HEALTHCHECK", "{test: 'true'}")) }, w("HEALTHCHECK", "{test: NONE}"), false, upd + "--no-healthcheck -- app", true},
		{"policies", func(t *testing.T, d *daemon) { seed(t, d, base) }, w("RESTARTCONFIG", "{delay: 90}", "UPDATECONFIG", "{maxFailureRatio: 0.2}"), false,
			upd + "--restart-delay=1m30s --update-max-failure-ratio=0.2 -- app", true},
		{"command and args", func(t *testing.T, d *daemon) { seed(t, d, w("COMMAND", "a b", "ARGS", "c")) }, w("COMMAND", "[a, 'b c']", "ARGS", "x 'y z'"), false,
			upd + "--entrypoint='a' 'b c' --args='x' 'y z' -- app", true},
		{"command as args", nil, w("COMMAND", "serve --port 80", "COMMANDASARGS", "true"), false,
			"service create --detach --name=app --no-resolve-image -- nginx:1.27 serve --port 80", true},
		{"scalars", func(t *testing.T, d *daemon) { seed(t, d, base) }, w("USER", "app", "INIT", "false", "TTY", "true", "ENDPOINTMODE", "dnsrr"), false,
			upd + "--user=app --endpoint-mode=dnsrr --init=false --tty=true -- app", true},
		{"vip is the default", func(t *testing.T, d *daemon) { seed(t, d, base) }, w("ENDPOINTMODE", "vip"), false, "", true},
		{"force update", func(t *testing.T, d *daemon) { seed(t, d, base) }, w("FORCEUPDATE", "true"), false, upd + "--force -- app", false},
		{"resolve image", func(t *testing.T, d *daemon) { seed(t, d, base); d.digest = "sha256:d1" }, w("IMAGE", "nginx:2", "RESOLVEIMAGE", "true"), false,
			"service update --detach --image=nginx:2 -- app", true},
		{"resolve image, tag moved", func(t *testing.T, d *daemon) {
			d.digest = "sha256:d1"
			seed(t, d, w("RESOLVEIMAGE", "true"))
			d.digest = "sha256:d2"
		}, w("RESOLVEIMAGE", "true"), false, "service update --detach --image=nginx:1.27 -- app", true},
		{"absent", func(t *testing.T, d *daemon) { seed(t, d, base) }, map[string]string{"NAME": "app", "STATE": "absent"}, false, "service rm -- app", true},
		{"absent, checkOnly", func(t *testing.T, d *daemon) { seed(t, d, base) }, map[string]string{"NAME": "app", "STATE": "absent"}, true, "", false},
		{"absent, missing", nil, map[string]string{"NAME": "app", "STATE": "absent"}, false, "", true},
		{"only name, exists", func(t *testing.T, d *daemon) { seed(t, d, base) }, map[string]string{"NAME": "app"}, false, "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon()
			if tc.setup != nil {
				tc.setup(t, d)
			}
			before := len(d.svcs)
			r, log, err := try(t, d, tc.in, tc.checkOnly)
			if err != nil {
				t.Fatalf("error %v\n%s", err, log)
			}
			got := changes(d)
			if tc.changes == "*" && got == "" || tc.changes != "*" && got != tc.changes {
				t.Errorf("changes\n%s\nwant\n%s", got, tc.changes)
			}
			if r.Changed != (tc.changes != "" || tc.checkOnly && strings.Contains(log, "Would ")) {
				t.Errorf("changed %v", r.Changed)
			}
			if tc.checkOnly && (len(d.svcs) != before || !strings.Contains(log, "Would ")) {
				t.Errorf("checkOnly changed the daemon or logged no Would:\n%s", log)
			}
			if tc.again {
				r, log, err := try(t, d, tc.in, false)
				if err != nil || r.Changed || len(d.f.Changes) > 0 {
					t.Errorf("second run: changed %v, %v, %q\n%s", r.Changed, err, d.f.Changes, log)
				}
			}
		})
	}
}

// seed makes the service as a first run with these inputs would.
func seed(t *testing.T, d *daemon, in map[string]string) {
	t.Helper()
	if _, log, err := try(t, d, in, false); err != nil || d.svcs[in["NAME"]] == nil {
		t.Fatalf("setup: %v\n%s", err, log)
	}
}

// Env values go to the service through a 0600 file on create and the CLI's environment on update,
// never a command line, the log, the diff or the output.
func TestEnvSecret(t *testing.T) {
	d := newDaemon()
	in := map[string]string{"NAME": "app", "IMAGE": "nginx:1.27", "ENV": "TOKEN=s3cr3t-one\nKEEP=same-value", "DIFF": "true"}
	_, log, err := try(t, d, in, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(changes(d), "--env-file=") || strings.Contains(strings.Join(d.f.Calls, " "), "s3cr3t") {
		t.Fatalf("create %q", d.f.Changes)
	}
	if d.envFile != "KEEP=same-value\nTOKEN=s3cr3t-one\n" {
		t.Errorf("env file %q", d.envFile)
	}
	if !strings.Contains(log, "##mz[task.setsecret]s3cr3t-one") || strings.Contains(strings.ReplaceAll(log, "##mz[task.setsecret]s3cr3t-one", ""), "s3cr3t") {
		t.Errorf("log shows the value or does not mask it:\n%s", log)
	}
	if out := outVar(log, "swarmService"); !strings.Contains(out, "TOKEN=(hidden)") || strings.Contains(out, "s3cr3t") {
		t.Errorf("swarmService %s", out)
	}

	in["ENV"] = "TOKEN=s3cr3t-two\nKEEP=same-value"
	_, log, err = try(t, d, in, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := changes(d); got != upd+"--env-add=TOKEN -- app" {
		t.Errorf("update %q", got)
	}
	if strings.Contains(strings.Join(d.f.Calls, " "), "s3cr3t") || !strings.Contains(strings.Join(d.svcs["app"].cs().Env, " "), "TOKEN=s3cr3t-two") {
		t.Errorf("env after update %q", d.svcs["app"].cs().Env)
	}
	if strings.Contains(strings.ReplaceAll(log, "##mz[task.setsecret]s3cr3t-two", ""), "s3cr3t") || !strings.Contains(log, "env: KEEP=(hidden") {
		t.Errorf("log or diff shows a value:\n%s", log)
	}

	in["ENV"] = "KEEP=same-value"
	if _, _, err = try(t, d, in, false); err != nil || changes(d) != upd+"--env-rm=TOKEN -- app" {
		t.Errorf("remove: %v %q", err, changes(d))
	}
	if r, _, _ := try(t, d, in, false); r.Changed {
		t.Errorf("third run changed")
	}

	in["ENV"] = "KEEP=same-value\nGOOGLE_CLOUD_PROJECT=p1"
	if _, _, err = try(t, d, in, false); err != nil || changes(d) != upd+"--env-add=GOOGLE_CLOUD_PROJECT -- app" {
		t.Errorf("GOOGLE_ must update in place: %v %q", err, changes(d))
	}
	for _, checkOnly := range []bool{true, false} {
		in["ENV"] = "KEEP=same-value\nGOOGLE_CLOUD_PROJECT=p1\nHttp_Proxy=http://p:3128"
		r, log, err := try(t, d, in, checkOnly)
		if err == nil || !strings.Contains(err.Error(), "env changes Http_Proxy") || len(d.f.Changes) > 0 || r.Changed {
			t.Errorf("a proxy variable must fail: %v %q\n%s", err, changes(d), log)
		}
	}
}

// A volume driver option that looks like a password is masked, and hidden in the diff and the output.
func TestVolumeOptionSecret(t *testing.T) {
	d := newDaemon()
	in := map[string]string{"NAME": "app", "IMAGE": "x", "DIFF": "true",
		"MOUNTS": "[{source: share, target: /s, type: volume, driverConfig: {name: local, options: {type: cifs, o: 'user=u,password=hunter2-pw'}}}]"}
	_, log, err := try(t, d, in, false)
	if err != nil {
		t.Fatal(err)
	}
	rest := strings.ReplaceAll(log, "##mz[task.setsecret]user=u,password=hunter2-pw", "")
	if !strings.Contains(log, "##mz[task.setsecret]user=u,password=hunter2-pw") || strings.Contains(rest, "hunter2") || !strings.Contains(rest, "o=(hidden") {
		t.Errorf("log:\n%s", log)
	}
	if r, _, err := try(t, d, in, false); err != nil || r.Changed {
		t.Errorf("second run changed: %v %q", err, d.f.Changes)
	}
}

// An env value over the agent's 32 KiB logging command is not masked: the agent would refuse the line.
func TestEnvValueOverALogLine(t *testing.T) {
	d := newDaemon()
	big := strings.Repeat("v", 40<<10)
	_, log, err := try(t, d, map[string]string{"NAME": "app", "IMAGE": "x", "ENV": "BIG=" + big + "\nTOKEN=s3cr3t-one"}, false)
	if err != nil || !strings.Contains(d.envFile, "BIG="+big+"\n") || !strings.Contains(log, "##mz[task.setsecret]s3cr3t-one") {
		t.Fatalf("%v %d", err, len(d.envFile))
	}
	for _, l := range strings.Split(log, "\n") {
		if len(l) > 32<<10 {
			t.Errorf("a log line of %d bytes", len(l))
		}
	}
}

// The env value of an update reaches the CLI only through Cmd.Env.
func TestEnvUpdateCmd(t *testing.T) {
	d := newDaemon()
	in := map[string]string{"NAME": "app", "IMAGE": "nginx:1.27", "ENV": "A=one"}
	seed(t, d, in)
	var upd cmdrun.Cmd
	reply := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if strings.Contains(strings.Join(args, " "), "service update") {
			upd = d.f.Last
		}
		return reply(args)
	}
	in["ENV"] = "A=two-secret"
	if _, _, err := try(t, d, in, false); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(upd.Argv, " "), "two-secret") || strings.Join(upd.Env, " ") != "A=two-secret" {
		t.Errorf("argv %q env %q", upd.Argv, upd.Env)
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   map[string]string
		want string
	}{
		{"no image to create", map[string]string{"NAME": "app"}, "image is required"},
		{"missing network", map[string]string{"NAME": "app", "IMAGE": "x", "NETWORKS": "ghost"}, "network ghost in networks does not exist"},
		{"secret ID differs", map[string]string{"NAME": "app", "IMAGE": "x", "SECRETS": "[{secretName: db-pass, secretId: other}]"}, "has the ID"},
		{"missing secret with ID", map[string]string{"NAME": "app", "IMAGE": "x", "SECRETS": "[{secretName: nope, secretId: abc}]"}, "secret nope"},
		{"resolve without buildx", map[string]string{"NAME": "app", "IMAGE": "x", "RESOLVEIMAGE": "true"}, "needs the docker buildx plugin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newDaemon()
			_, _, err := try(t, d, tc.in, false)
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(d.f.Changes) > 0 {
				t.Errorf("error %v, changes %q", err, d.f.Changes)
			}
		})
	}
	t.Run("not a manager", func(t *testing.T) {
		d := newDaemon()
		d.f.Reply = func([]string) (cmdrun.Result, error) {
			return fail("Error response from daemon: This node is not a swarm manager. Use \"docker swarm init\" or \"docker swarm join\" to connect this node to swarm and try again.")
		}
		_, _, err := try(t, d, map[string]string{"NAME": "app", "IMAGE": "x"}, false)
		if err == nil || !strings.Contains(err.Error(), "not a swarm manager") {
			t.Errorf("error %v", err)
		}
	})
	t.Run("no CLI", func(t *testing.T) {
		d := newDaemon()
		d.f.Reply = func([]string) (cmdrun.Result, error) { return cmdrun.Result{}, exec.ErrNotFound }
		_, _, err := try(t, d, map[string]string{"NAME": "app", "IMAGE": "x"}, false)
		if err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
			t.Errorf("error %v", err)
		}
	})
	t.Run("a rebuild that cannot write the env file keeps the service", func(t *testing.T) {
		d := newDaemon()
		seed(t, d, map[string]string{"NAME": "app", "IMAGE": "x"})
		in := map[string]string{"NAME": "app", "IMAGE": "x", "MODE": "global", "ENV": "A=b"}
		for _, k := range inputNames {
			if k != "CHECKONLY" {
				t.Setenv("INPUT_"+k, in[k])
			}
		}
		t.Setenv("MZ_TEMP", filepath.Join(t.TempDir(), "missing"))
		d.f.Calls, d.f.Changes = nil, nil
		if err := run(&task.Run{}, d.f.Exec); err == nil || len(d.f.Changes) > 0 || d.svcs["app"] == nil {
			t.Errorf("error %v, changes %q", err, d.f.Changes)
		}
	})
	t.Run("a rebuild with a missing secret name keeps the service", func(t *testing.T) {
		d := newDaemon()
		seed(t, d, map[string]string{"NAME": "app", "IMAGE": "x"})
		d.f.Calls, d.f.Changes = nil, nil
		_, _, err := try(t, d, map[string]string{"NAME": "app", "IMAGE": "x", "MODE": "global", "SECRETS": "[{secretName: db-pas}]"}, false)
		if err == nil || !strings.Contains(err.Error(), "secret db-pas in secrets does not exist") || len(d.f.Changes) > 0 || d.svcs["app"] == nil {
			t.Errorf("error %v, changes %q", err, d.f.Changes)
		}
	})
	t.Run("other name by ID", func(t *testing.T) {
		d := newDaemon()
		d.raw["app"] = `[{"ID":"x","Spec":{"Name":"application"}}]`
		_, _, err := try(t, d, map[string]string{"NAME": "app", "STATE": "absent"}, false)
		if err != nil || len(d.f.Changes) > 0 {
			t.Errorf("removed another service: %v %q", err, d.f.Changes)
		}
	})
}

// A service as docker 27 prints it: the same options give no change.
func TestRealShape(t *testing.T) {
	d := newDaemon()
	d.raw["app"] = `[{"ID":"k2l7x","Version":{"Index":21},"Spec":{"Name":"app","Labels":{"team":"web"},
"TaskTemplate":{"ContainerSpec":{"Image":"nginx:1.27@sha256:0f04e4f646a3f14bf31d8bc8d885b6c951fdcf42589d06845f64d18aec6a3c4d",
"Args":["nginx","-g","daemon off;"],"Env":["A=1"],"Init":true,"StopGracePeriod":20000000000,
"Mounts":[{"Type":"volume","Source":"data","Target":"/data"}],"Hosts":["10.0.0.5 db"],
"Healthcheck":{"Test":["CMD-SHELL","curl -f http://localhost/"],"Interval":30000000000,"Retries":3},
"DNSConfig":{"Nameservers":["1.1.1.1"]},"Secrets":[{"File":{"Name":"db-pass","UID":"0","GID":"0","Mode":292},"SecretID":"sec000001","SecretName":"db-pass"}],
"CapabilityAdd":["CAP_NET_ADMIN"],"Isolation":"default"},
"Resources":{"Limits":{"NanoCPUs":500000000,"MemoryBytes":536870912},"Reservations":{}},
"RestartPolicy":{"Condition":"on-failure","Delay":5000000000,"MaxAttempts":3},
"Placement":{"Constraints":["node.role==manager"],"Platforms":[{"Architecture":"amd64","OS":"linux"}]},
"Networks":[{"Target":"netweb000001","Aliases":["api"]}],"LogDriver":{"Name":"json-file","Options":{"max-size":"10m"}},"ForceUpdate":0,"Runtime":"container"},
"Mode":{"Replicated":{"Replicas":2}},"UpdateConfig":{"Parallelism":1,"FailureAction":"pause","Monitor":5000000000,"MaxFailureRatio":0,"Order":"stop-first"},
"RollbackConfig":{"Parallelism":1,"FailureAction":"pause","Monitor":5000000000,"MaxFailureRatio":0,"Order":"stop-first"},
"EndpointSpec":{"Mode":"vip","Ports":[{"Protocol":"tcp","TargetPort":80,"PublishedPort":8080,"PublishMode":"ingress"}]}},
"Endpoint":{"Spec":{}},"UpdateStatus":{"State":"completed"}}]`
	in := map[string]string{"NAME": "app", "IMAGE": "nginx:1.27", "ARGS": `nginx -g "daemon off;"`, "ENV": "A=1", "INIT": "true", "STOPGRACEPERIOD": "20s",
		"MOUNTS": "[{source: data, target: /data, type: volume}]", "HOSTS": "db=10.0.0.5", "HEALTHCHECK": "{test: curl -f http://localhost/, interval: 30s, retries: 3}",
		"DNS": "1.1.1.1", "SECRETS": "[{secretName: db-pass}]", "CAPADD": "net_admin", "LIMITS": "{cpus: 0.5, memory: 512m}", "LABELS": "team=web",
		"RESTARTCONFIG": "{condition: on-failure, delay: 5s, maxAttempts: 3}", "PLACEMENT": "{constraints: [node.role==manager]}",
		"NETWORKS": "[{name: web, aliases: [api]}]", "LOGGING": "{driver: json-file, options: {max-size: 10m}}", "MODE": "replicated", "REPLICAS": "2",
		"UPDATECONFIG": "{parallelism: 1, failureAction: pause, order: stop-first}", "ENDPOINTMODE": "vip", "PUBLISH": "[{publishedPort: 8080, targetPort: 80}]"}
	r, log, err := try(t, d, in, false)
	if err != nil || r.Changed {
		t.Fatalf("changed %v %v %q\n%s", r.Changed, err, d.f.Changes, log)
	}
	if out := outVar(log, "swarmService"); !strings.Contains(out, `"A=(hidden)"`) || !strings.Contains(out, `"k2l7x"`) {
		t.Errorf("swarmService %s", out)
	}
}

func TestDiffAndCheckOnly(t *testing.T) {
	d := newDaemon()
	seed(t, d, map[string]string{"NAME": "app", "IMAGE": "nginx:1.27", "REPLICAS": "1"})
	_, log, err := try(t, d, map[string]string{"NAME": "app", "IMAGE": "nginx:1.27", "REPLICAS": "3", "DIFF": "true"}, true)
	if err != nil || len(d.f.Changes) > 0 || !strings.Contains(log, "Would update the service app (replicas)") || !strings.Contains(log, "+replicas: 3") {
		t.Errorf("%v %q\n%s", err, d.f.Changes, log)
	}
	if outVar(log, "changes") != task.Escape(`["replicas"]`) || outVar(log, "rebuilt") != "false" {
		t.Errorf("outputs\n%s", log)
	}
}

// The agent user's registry login goes to the daemon only when withRegistryAuth asks for it.
func TestRegistryAuthOptIn(t *testing.T) {
	d := newDaemon()
	in := map[string]string{"NAME": "app", "IMAGE": "nginx:1.27"}
	if _, _, err := try(t, d, in, false); err != nil || strings.Contains(changes(d), "registry-auth") {
		t.Errorf("default create: %v %q", err, changes(d))
	}
	in["WITHREGISTRYAUTH"], in["IMAGE"] = "true", "nginx:2"
	if _, _, err := try(t, d, in, false); err != nil || changes(d) != "service update --detach --with-registry-auth --no-resolve-image --image=nginx:2 -- app" {
		t.Errorf("update: %v %q", err, changes(d))
	}
	d = newDaemon()
	if _, _, err := try(t, d, in, false); err != nil || !strings.HasPrefix(changes(d), "service create --detach --with-registry-auth --name=app") {
		t.Errorf("create: %v %q", err, changes(d))
	}
}

// A credential the task masks but must put on the CLI's command line gives one warning per input, only
// when it is really sent.
func TestArgvWarning(t *testing.T) {
	const warn = ": the value is on the docker command line, where other local users can see it in the process list"
	d := newDaemon()
	in := map[string]string{"NAME": "app", "IMAGE": "x", "LOGGING": "{driver: splunk, options: {splunk-token: tok-123456, splunk-url: 'https://h', auth-note: ''}}",
		"MOUNTS":   `[{source: share, target: /s, type: volume, driverConfig: {name: local, options: {o: 'user=u,password=hun"ter2-pw'}}}]`,
		"NETWORKS": "[{name: web, options: {token: abcd1234}}]"}
	if _, log, _ := try(t, d, in, true); strings.Contains(log, warn) {
		t.Errorf("check-only warned:\n%s", log)
	}
	_, log, err := try(t, d, in, false)
	if err != nil || strings.Count(log, "logging"+warn) != 1 || strings.Count(log, "mounts"+warn) != 1 || strings.Count(log, "networks"+warn) != 1 {
		t.Errorf("create: %v\n%s", err, log)
	}
	// A blank credential-like option is on no command line: no warning.
	if _, log, err = try(t, newDaemon(), map[string]string{"NAME": "app", "IMAGE": "x", "LOGGING": "{driver: splunk, options: {splunk-token: ''}}"}, false); err != nil || strings.Contains(log, warn) {
		t.Errorf("blank option: %v\n%s", err, log)
	}
	if _, log, _ = try(t, d, in, false); strings.Contains(log, warn) {
		t.Errorf("no change, yet a warning:\n%s", log)
	}
	in["LOGGING"] = "{driver: splunk, options: {splunk-token: tok-654321}}"
	if _, log, err = try(t, d, in, false); err != nil || strings.Count(log, "logging"+warn) != 1 || strings.Contains(log, "mounts"+warn) {
		t.Errorf("update: %v %q\n%s", err, changes(d), log)
	}
}

// Parse errors of structured inputs and bad option entries never show the text of a value.
func TestErrorsHideValues(t *testing.T) {
	for _, tc := range []struct{ in map[string]string }{
		{map[string]string{"LOGGING": `{driver: splunk, options: {splunk-token: "ab"SECRETPART"}}`}},
		{map[string]string{"MOUNTS": "[{target: /d, type: volume, driverConfig: {name: local, options: {type: cifs, o: username=svc,password=SECRETPART}}}]"}},
		{map[string]string{"MOUNTS": "[{target: /d, type: volume, driverConfig: {name: local, password=SECRETPART}}]"}},
		{map[string]string{"COMMAND": `["sh", "-c", "x"SECRETPART"]`}},
	} {
		tc.in["NAME"], tc.in["IMAGE"] = "app", "x"
		d := newDaemon()
		_, log, err := try(t, d, tc.in, false)
		if err == nil || strings.Contains(err.Error(), "SECRETPART") || strings.Contains(log, "SECRETPART") || len(d.f.Calls) > 0 {
			t.Errorf("%v: %v\n%s", tc.in, err, log)
		}
	}
}

// Env names and values must be UTF-8: the CLI's env-file error would print the bytes of a bad line.
func TestEnvNotUTF8(t *testing.T) {
	file := filepath.Join(t.TempDir(), "app.env")
	os.WriteFile(file, []byte("A=1\nPASSWORD=caf\xe9-pw\n"), 0o600)
	for _, in := range []map[string]string{{"ENV": "PASSWORD=caf\xe9-pw"}, {"ENV": "N\xe9=1"}, {"ENVFILES": file}} {
		in["NAME"], in["IMAGE"] = "app", "x"
		d := newDaemon()
		if _, _, err := try(t, d, in, false); err == nil || !strings.Contains(err.Error(), "not valid UTF-8") || strings.Contains(err.Error(), "caf") || len(d.f.Calls) > 0 {
			t.Errorf("%q: %v %q", in, err, d.f.Calls)
		}
	}
}

// With diff, the service's own command, args, healthcheck and labels show no credential, old or new.
func TestDiffHidesServiceValues(t *testing.T) {
	d := newDaemon()
	in := map[string]string{"NAME": "app", "IMAGE": "x", "COMMAND": "redis-server --requirepass OLDPASS1",
		"ARGS":        `--api-token=OLDTOKEN1 --port 80 "--header=Authorization: Bearer OLDBEARER"`,
		"HEALTHCHECK": `{test: 'curl -f http://u:OLDPW1@localhost/ -H "Authorization: Bearer OLDHC"'}`,
		"LABELS":      "traefik.basicauth=OLDHASH1\nteam=web\nhook=https://u:OLDURL1@h/x\nauth.header=Basic OLDB64X",
		"LOGGING":     "{driver: loki, options: {loki-url: 'https://u:OLDLOKI@logs/push'}}"}
	seed(t, d, in)
	in2 := map[string]string{"NAME": "app", "IMAGE": "x", "DIFF": "true", "COMMAND": "redis-server --requirepass NEWPASS2",
		"ARGS":        `--api-token=NEWTOKEN2 --port 81 "--header=Authorization: Bearer NEWBEARER"`,
		"HEALTHCHECK": `{test: 'curl -f http://u:NEWPW2@localhost/ -H "Authorization: Bearer NEWHC"'}`,
		"LABELS":      "traefik.basicauth=NEWHASH2\nteam=web\nhook=https://u:NEWURL2@h/x\nauth.header=Basic NEWB64X",
		"LOGGING":     "{driver: loki, options: {loki-url: 'https://u:NEWLOKI@logs/push'}}"}
	_, log, err := try(t, d, in2, false)
	if err != nil {
		t.Fatal(err)
	}
	// The new values are masked in the log by the agent; drop those lines to see what the diff shows.
	log = regexp.MustCompile(`(?m)^##mz\[task\.setsecret\].*\n`).ReplaceAllString(log, "")
	for _, s := range []string{"OLDPASS1", "OLDTOKEN1", "OLDPW1", "OLDHASH1", "OLDURL1", "NEWPASS2", "NEWTOKEN2", "NEWPW2", "NEWHASH2", "NEWURL2",
		"OLDBEARER", "NEWBEARER", "OLDHC", "NEWHC", "OLDB64X", "NEWB64X", "OLDLOKI", "NEWLOKI"} {
		if strings.Contains(log, s) {
			t.Errorf("the log shows %s:\n%s", s, log)
		}
	}
	for _, s := range []string{"-args: --api-token=(hidden ", "   --port\n", "+  81\n", "redis-server", "team=web", "traefik.basicauth=(hidden "} {
		if !strings.Contains(log, s) {
			t.Errorf("the diff lacks %q:\n%s", s, log)
		}
	}
}

// The swarmService output hides every driver option value, env values, command words after the program,
// credential-like labels and URL users and queries.
func TestOutputHidden(t *testing.T) {
	d := newDaemon()
	d.raw["app"] = `[{"ID":"k2l7x","Spec":{"Name":"app","Labels":{"team":"web","basicauth":"HASH1","hook":"https://u:URLPW@h/x","hook2":"https://h/x?sig=QSIG2"},
"TaskTemplate":{"ContainerSpec":{"Image":"redis:7","Command":["redis-server","--requirepass","CMDPW"],"Args":["ARGPW1","--db-password=ARGPW"],
"Env":["A=ENVV"],"Labels":{"x.token":"CLTOK"},"Healthcheck":{"Test":["CMD-SHELL","curl -u a:HCPW http://h/"]},
"Mounts":[{"Type":"volume","Target":"/d","VolumeOptions":{"Labels":{"pass":"VLPW"},"DriverConfig":{"Name":"local","Options":{"o":"addr=x,VOLPW"}}}}],
"DNSConfig":{"Options":["ndots:2"]}},
"PluginSpec":{"Env":["P=PLUGENV"]},
"Networks":[{"Target":"n1","DriverOpts":{"k":"NETOPT"}}],"LogDriver":{"Name":"loki","Options":{"loki-url":"https://u:LOKIKEY@logs/push"}}}},
"PreviousSpec":{"Name":"app","TaskTemplate":{"ContainerSpec":{"Args":["--old=PREVARG"]}}},
"Endpoint":{"VirtualIPs":[{"Addr":"https://u:EPPW@h/?sig=QSIG"}]}}]`
	_, log, err := try(t, d, map[string]string{"NAME": "app"}, false)
	if err != nil {
		t.Fatal(err)
	}
	out := outVar(log, "swarmService")
	for _, s := range []string{"HASH1", "URLPW", "CMDPW", "ARGPW", "ENVV", "CLTOK", "HCPW", "VLPW", "VOLPW", "PLUGENV", "NETOPT", "LOKIKEY", "PREVARG", "EPPW", "QSIG", "QSIG2", "--requirepass"} {
		if strings.Contains(out, s) {
			t.Errorf("swarmService shows %s: %s", s, out)
		}
	}
	for _, s := range []string{`"team":"web"`, `"redis-server"`, `"CMD-SHELL"`, `"A=(hidden)"`, `"loki-url":"(hidden)"`, `"ndots:2"`, `"https://h/"`} {
		if !strings.Contains(out, s) {
			t.Errorf("swarmService lacks %s: %s", s, out)
		}
	}
}

// The env file and TLS files are gone after the run.
func TestTempFilesRemoved(t *testing.T) {
	d := newDaemon()
	if _, _, err := try(t, d, map[string]string{"NAME": "app", "IMAGE": "x", "ENV": "A=b"}, false); err != nil || d.envFile == "" {
		t.Fatal(err)
	}
	if m, _ := filepath.Glob(filepath.Join(os.Getenv("MZ_TEMP"), "mz-docker-*")); len(m) > 0 {
		t.Errorf("left %q", m)
	}
}
