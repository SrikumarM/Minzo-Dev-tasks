// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"minzo.dev/plugins/internal/cmdrun"
)

// old is how a recreate ends: the running container, renamed aside, is stopped and removed.
const old = "stop -- web-mz-old|rm --force -- web-mz-old"

func in(kv ...string) map[string]string {
	m := map[string]string{"NAME": "web", "IMAGE": "nginx:1.27"}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

// changes runs the task and returns the changing commands, without the global flags, joined by |.
func changes(t *testing.T, d *daemon, m map[string]string, checkOnly bool) (string, string, bool) {
	t.Helper()
	d.f.Changes = nil
	r, log, err := try(t, d, m, checkOnly)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, log)
	}
	return strings.Join(d.f.Changes, "|"), log, r.Changed
}

// twice runs the task, checks its changes, then checks a second run changes nothing.
func twice(t *testing.T, d *daemon, m map[string]string, want string) string {
	t.Helper()
	got, log, changed := changes(t, d, m, false)
	if got != want || changed != (want != "") {
		t.Fatalf("changes\n%q, want\n%q (changed %v)\n%s", got, want, changed, log)
	}
	got, log2, changed := changes(t, d, m, false)
	if got != "" || changed {
		t.Fatalf("second run changed %q\n%s", got, log2)
	}
	return log
}

func TestCreateStartAndKeep(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("LABELS", "app=web", "HOSTNAME", "web1", "MEMORY", "512m", "CAPABILITIES", "net_admin",
		"PUBLISHEDPORTS", "8080:80, 127.0.0.1:8443:443/tcp", "VOLUMES", "/srv/www:/usr/share/nginx/html:ro",
		"RESTARTPOLICY", "on-failure", "RESTARTRETRIES", "3", "COMMAND", `nginx -g "daemon off;"`),
		"create --name=web --pull=never --hostname=web1 --memory=512m --cap-add=net_admin --label=app=web --restart=on-failure:3 "+
			"--publish=8080:80/tcp --publish=127.0.0.1:8443:443/tcp --volume=/srv/www:/usr/share/nginx/html:ro -- nginx:1.27 nginx -g daemon off;"+
			"|start -- web")
	if d.ctrs["web"]["State"].(map[string]any)["Running"] != true {
		t.Error("not started")
	}
}

func TestCheckOnlyChangesNothing(t *testing.T) {
	d := newDaemon()
	got, log, changed := changes(t, d, in(), true)
	if got != "" || !changed || !strings.Contains(log, "Would create the container web") || !strings.Contains(log, "Would start") {
		t.Errorf("changes %q changed %v\n%s", got, changed, log)
	}
	if len(d.ctrs) != 0 {
		t.Error("checkOnly created a container")
	}
	// An image that is missing: the pull is reported, nothing runs.
	got, log, changed = changes(t, d, in("IMAGE", "redis:7"), true)
	if got != "" || !changed || !strings.Contains(log, "Would pull the image redis:7") {
		t.Errorf("missing image: %q %v\n%s", got, changed, log)
	}
	// An existing container that differs: the recreate is reported only.
	twice(t, d, in(), "create --name=web --pull=never -- nginx:1.27|start -- web")
	got, log, changed = changes(t, d, in("LABELS", "app=db"), true)
	if got != "" || !changed || !strings.Contains(log, "Would remove the container web") || !strings.Contains(log, "Would create the container web again") {
		t.Errorf("recreate: %q %v\n%s", got, changed, log)
	}
	if d.ctrs["web"]["Config"].(map[string]any)["Labels"].(map[string]any)["app"] != nil {
		t.Error("checkOnly changed the container")
	}
}

func TestRecreateWhenAnOptionDiffers(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("LABELS", "app=web"), "create --name=web --pull=never --label=app=web -- nginx:1.27|start -- web")
	log := twice(t, d, in("LABELS", "app=db"), "rename -- web web-mz-old|create --name=web --pull=never --label=app=db -- nginx:1.27|"+old+"|start -- web")
	if !strings.Contains(log, "differs: labels") {
		t.Errorf("no reason logged:\n%s", log)
	}
	// Given options only: no labels input leaves the labels alone.
	twice(t, d, in(), "")
	// An extra label on the container: strict recreates, allow_more_present keeps it. Image labels are fine.
	d.ctrs["web"]["Config"].(map[string]any)["Labels"].(map[string]any)["extra"] = "1"
	twice(t, d, in("LABELS", "app=db", "COMPARISONS", "labels=allow_more_present"), "")
	twice(t, d, in("LABELS", "app=x", "COMPARISONS", "*=ignore"), "")
	twice(t, d, in("LABELS", "app=db"), "rename -- web web-mz-old|create --name=web --pull=never --label=app=db -- nginx:1.27|"+old+"|start -- web")
	// recreate true recreates every run.
	for range 2 {
		if got, _, _ := changes(t, d, in("RECREATE", "true"), false); got != "rename -- web web-mz-old|create --name=web --pull=never -- nginx:1.27|"+old+"|start -- web" {
			t.Errorf("recreate: %q", got)
		}
	}
}

func TestUpdateInPlace(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("MEMORY", "512m", "USER", "nginx"), "create --name=web --pull=never --user=nginx --memory=512m -- nginx:1.27|start -- web")
	twice(t, d, in("MEMORY", "1g", "USER", "nginx", "RESTARTPOLICY", "always"), "update --memory=1g --restart=always --memory-swap=2147483648 -- web")
	// One option that cannot change in place recreates the container with all of them.
	twice(t, d, in("MEMORY", "2g", "USER", "root"), "rename -- web web-mz-old|create --name=web --pull=never --user=root --memory=2g -- nginx:1.27|"+old+"|start -- web")
}

func TestImage(t *testing.T) {
	d := newDaemon()
	twice(t, d, in(), "create --name=web --pull=never -- nginx:1.27|start -- web")
	// The same image ID under another name: recreate, unless imageNameMismatch is ignore.
	d.images["docker.io/library/nginx:1.27"] = d.images["nginx:1.27"]
	twice(t, d, in("IMAGE", "docker.io/library/nginx:1.27"), "")
	d.images["mirror/nginx:1.27"] = d.images["nginx:1.27"]
	twice(t, d, in("IMAGE", "mirror/nginx:1.27", "IMAGENAMEMISMATCH", "ignore"), "")
	twice(t, d, in("IMAGE", "mirror/nginx:1.27"), "rename -- web web-mz-old|create --name=web --pull=never -- mirror/nginx:1.27|"+old+"|start -- web")
	// A newer image arrives with pull always: changed, recreated; the same image again: nothing.
	d.pulled["mirror/nginx:1.27"] = map[string]any{"Id": "sha256:bbb", "Os": "linux", "Architecture": "amd64",
		"Config": d.images["nginx:1.27"]["Config"]}
	got, log, changed := changes(t, d, in("IMAGE", "mirror/nginx:1.27", "PULL", "always"), false)
	if got != "rename -- web web-mz-old|create --name=web --pull=never -- mirror/nginx:1.27|"+old+"|start -- web" || !changed || !strings.Contains(log, "Pulled a newer image") {
		t.Errorf("pull always: %q %v\n%s", got, changed, log)
	}
	twice(t, d, in("IMAGE", "mirror/nginx:1.27", "PULL", "always"), "")
	// comparisons image=ignore keeps a container on another image.
	twice(t, d, in("COMPARISONS", "image=ignore"), "")
	// A missing image is pulled; pull never fails.
	if _, _, err := try(t, d, in("IMAGE", "redis:7", "PULL", "never"), false); err == nil || !strings.Contains(err.Error(), "pull is never") {
		t.Errorf("pull never: %v", err)
	}
	d.pulled["redis:7"] = map[string]any{"Id": "sha256:ccc", "Config": map[string]any{"Env": []any{}, "Labels": map[string]any{}}}
	twice(t, d, in("NAME", "cache", "IMAGE", "redis:7"), "pull -- redis:7|create --name=cache --pull=never -- redis:7|start -- cache")
	// pullCheckModeBehavior always reports a pull in checkOnly runs.
	got, log, changed = changes(t, d, in("NAME", "cache", "IMAGE", "redis:7", "PULL", "always", "PULLCHECKMODEBEHAVIOR", "always"), true)
	if got != "" || !changed || !strings.Contains(log, "Would pull") {
		t.Errorf("pull check: %q %v\n%s", got, changed, log)
	}
	got, _, changed = changes(t, d, in("NAME", "cache", "IMAGE", "redis:7", "PULL", "always"), true)
	if got != "" || changed {
		t.Errorf("pull check image_not_present: %q %v", got, changed)
	}
	// No image and no container.
	if _, _, err := try(t, d, map[string]string{"NAME": "nothing"}, false); err == nil || !strings.Contains(err.Error(), "input image is required") {
		t.Errorf("no image: %v", err)
	}
	// imageLabelMismatch fail: the image carries maintainer, which labels does not give.
	if _, _, err := try(t, d, in("LABELS", "app=web", "IMAGELABELMISMATCH", "fail"), false); err == nil || !strings.Contains(err.Error(), "(maintainer)") {
		t.Errorf("label mismatch: %v", err)
	}
}

func TestStates(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("STATE", "present"), "create --name=web --pull=never -- nginx:1.27")
	twice(t, d, in("STATE", "started"), "start -- web")
	twice(t, d, in("STATE", "stopped", "STOPTIMEOUT", "5"), "rename -- web web-mz-old|create --name=web --pull=never --stop-timeout=5 -- nginx:1.27|stop --time=5 -- web-mz-old|rm --force -- web-mz-old")
	twice(t, d, in("STATE", "started", "STOPTIMEOUT", "5", "PAUSED", "true"), "start -- web|pause -- web")
	twice(t, d, in("STATE", "started", "STOPTIMEOUT", "5", "PAUSED", "false"), "unpause -- web")
	got, _, _ := changes(t, d, in("STOPTIMEOUT", "5", "RESTART", "true"), false)
	if got != "restart --time=5 -- web" {
		t.Errorf("restart: %q", got)
	}
	got, _, _ = changes(t, d, in("STATE", "stopped", "STOPTIMEOUT", "5", "FORCEKILL", "true", "KILLSIGNAL", "SIGINT"), false)
	if got != "kill --signal=SIGINT -- web" {
		t.Errorf("kill: %q", got)
	}
	twice(t, d, in("STATE", "started", "STOPTIMEOUT", "5"), "start -- web")
	// A recreated container with state present runs again when it ran before.
	twice(t, d, in("STATE", "present", "LABELS", "a=b"), "rename -- web web-mz-old|create --name=web --pull=never --label=a=b -- nginx:1.27|"+old+"|start -- web")
	twice(t, d, map[string]string{"NAME": "web", "STATE": "absent", "KEEPVOLUMES": "false"}, "stop -- web|rm --force --volumes -- web")
	twice(t, d, map[string]string{"NAME": "web", "STATE": "absent"}, "")
}

func TestHealthy(t *testing.T) {
	d := newDaemon()
	d.health = []string{"starting", "starting", "healthy"}
	twice(t, d, in("STATE", "healthy"), "create --name=web --pull=never -- nginx:1.27|start -- web")
	d.health = []string{"unhealthy", "unhealthy", "unhealthy", "unhealthy", "unhealthy"}
	if _, _, err := try(t, d, in("STATE", "healthy", "HEALTHYWAITTIMEOUT", "2"), false); err == nil || !strings.Contains(err.Error(), "not healthy within 2s") {
		t.Errorf("timeout: %v", err)
	}
	delete(d.ctrs["web"]["State"].(map[string]any), "Health")
	d.health = nil
	_, log, err := try(t, d, in("STATE", "healthy"), false)
	if err != nil || !strings.Contains(log, "has no health check") {
		t.Errorf("no health check: %v\n%s", err, log)
	}
}

func TestDetachFalse(t *testing.T) {
	d := newDaemon()
	got, log, _ := changes(t, d, in("DETACH", "false", "OUTPUTLOGS", "true"), false)
	if got != "create --name=web --pull=never -- nginx:1.27|start --attach -- web" ||
		!strings.Contains(log, "variable=status;isOutput=true]0") {
		t.Errorf("%q\n%s", got, log)
	}
	d.exitCode = 3
	d.f.Changes = nil
	_, log, err := try(t, d, in("DETACH", "false", "CLEANUP", "true"), false)
	if err == nil || !strings.Contains(err.Error(), "exit code 3") || !strings.Contains(log, "variable=status;isOutput=true]3") {
		t.Errorf("exit 3: %v\n%s", err, log)
	}
	if d.ctrs["web"] != nil {
		t.Error("cleanup left the container")
	}
}

func TestEnvSecrets(t *testing.T) {
	d := newDaemon()
	file := filepath.Join(t.TempDir(), "app.env")
	// A file saved by a Windows editor may start with a byte order mark.
	if err := os.WriteFile(file, []byte("\ufeff# comment\nDB_HOST=db\nTOKEN=from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := in("ENV", "TOKEN=s3cr3t-value\nMODE=prod", "ENVFILE", file, "DIFF", "true")
	got, log, _ := changes(t, d, m, false)
	if !strings.HasPrefix(got, "create --name=web --pull=never --env-file=") || strings.Contains(got, "s3cr3t") {
		t.Errorf("create: %q", got)
	}
	if d.envFile != "DB_HOST=db\nMODE=prod\nTOKEN=s3cr3t-value\n" || d.envMode != 0o600 {
		t.Errorf("env file %q mode %v", d.envFile, d.envMode)
	}
	if !strings.Contains(log, "##mz[task.setsecret]s3cr3t-value") || !strings.Contains(log, "##mz[task.setsecret]prod") {
		t.Errorf("value not masked:\n%s", log)
	}
	// Under 4 characters a value is not masked, as that would hide it all over the log; the output still hides it.
	if strings.Contains(log, "setsecret]db\n") || !strings.Contains(log, `"DB_HOST=(hidden)"`) {
		t.Errorf("short value db:\n%s", log)
	}
	if strings.Count(log, "s3cr3t") != 1 {
		t.Errorf("the secret shows outside its mask line:\n%s", log)
	}
	if !strings.Contains(log, "env TOKEN=(hidden)") || !strings.Contains(log, `"TOKEN=(hidden)"`) {
		t.Errorf("diff or output does not hide env:\n%s", log)
	}
	if got, _, _ = changes(t, d, m, false); got != "" {
		t.Errorf("second run: %q", got)
	}
	// Image env (PATH, NGINX_VERSION) is fine under strict; another value recreates.
	got, _, _ = changes(t, d, in("ENV", "TOKEN=new\nMODE=prod", "ENVFILE", file), false)
	if !strings.HasPrefix(got, "rename -- web web-mz-old|create --name=web --pull=never --env-file=") || !strings.HasSuffix(got, old+"|start -- web") {
		t.Errorf("env change: %q", got)
	}
}

func TestNetworks(t *testing.T) {
	d := newDaemon()
	nets := "- {name: app, aliases: [web], ipv4Address: 10.1.0.5}\n- name: backend\n  aliases: [api]"
	twice(t, d, in("NETWORKS", nets), "create --name=web --pull=never --network=name=app,alias=web,ip=10.1.0.5 -- nginx:1.27"+
		"|network connect --alias=api -- backend web|start -- web")
	// A network left out is kept (allow_more_present), or left with strict.
	twice(t, d, in("NETWORKS", "- app"), "")
	twice(t, d, in("NETWORKS", "- app", "COMPARISONS", "networks=strict"), "network disconnect -- backend web")
	// A new network is connected in place; changed settings reconnect.
	twice(t, d, in("NETWORKS", "- app\n- name: backend\n  ipv4Address: 10.2.0.9"), "network connect --ip=10.2.0.9 -- backend web")
	twice(t, d, in("NETWORKS", "- app\n- name: backend\n  ipv4Address: 10.2.0.10"),
		"network disconnect -- backend web|network connect --ip=10.2.0.10 -- backend web")
}

func TestMountsAndHealthcheck(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("MOUNTS", "- {type: bind, source: /srv, target: /data, readOnly: true}\n- {type: tmpfs, target: /run, tmpfsSize: 64m}",
		"HEALTHCHECK", "{test: [CMD, curl, -f, 'http://localhost/'], interval: 10s, retries: 3}"),
		"create --name=web --pull=never --mount=type=bind,source=/srv,target=/data,readonly=true --mount=type=tmpfs,target=/run,tmpfs-size=67108864 "+
			"--health-cmd=curl -f http://localhost/ --health-interval=10000ms --health-retries=3 -- nginx:1.27|start -- web")
	got, _, _ := changes(t, d, in("MOUNTS", "- {type: bind, source: /srv, target: /data}\n- {type: tmpfs, target: /run, tmpfsSize: 64m}"), false)
	if !strings.HasPrefix(got, "rename -- web web-mz-old|create") {
		t.Errorf("mount change: %q", got)
	}
}

func TestEntrypoint(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("ENTRYPOINT", `["/bin/sh", "-c"]`, "COMMAND", "echo hi"),
		"create --name=web --pull=never --entrypoint=/bin/sh -- nginx:1.27 -c echo hi|start -- web")
	got, _, _ := changes(t, d, in("COMMAND", "echo bye"), false)
	if !strings.Contains(got, "create --name=web --pull=never -- nginx:1.27 echo bye") {
		t.Errorf("command change: %q", got)
	}
}

func TestOutputAndDiff(t *testing.T) {
	d := newDaemon()
	_, log, _ := changes(t, d, in("LABELS", "app=web", "DIFF", "true"), false)
	if !strings.Contains(log, `variable=container;isOutput=true]{`) || !strings.Contains(log, `"Name":"/web"`) {
		t.Errorf("container output missing:\n%s", log)
	}
	if !strings.Contains(log, "+labels app=web") || !strings.Contains(log, "+state running") {
		t.Errorf("diff missing:\n%s", log)
	}
	_, log, _ = changes(t, d, map[string]string{"NAME": "web", "STATE": "absent"}, false)
	if !strings.Contains(log, "variable=container;isOutput=true]\n") {
		t.Errorf("absent: container output not empty:\n%s", log)
	}
}

func TestBigOutputGoesToAFile(t *testing.T) {
	d := newDaemon()
	twice(t, d, in(), "create --name=web --pull=never -- nginx:1.27|start -- web")
	d.ctrs["web"]["Config"].(map[string]any)["Labels"].(map[string]any)["big"] = strings.Repeat("x", 20000)
	_, log, err := try(t, d, in(), false)
	if err != nil || !strings.Contains(log, "variable=container;isOutput=true]\n") || !strings.Contains(log, "variable=resultFile;") {
		t.Errorf("%v\n%s", err, log)
	}
}

func TestIDPrefixIsNotTheContainer(t *testing.T) {
	d := newDaemon()
	d.ctrs["web"] = map[string]any{"Id": "web123", "Name": "/other", "Image": "sha256:aaa", "State": map[string]any{"Running": true}}
	_, _, err := try(t, d, map[string]string{"NAME": "web", "STATE": "absent"}, false)
	if err != nil || len(d.f.Changes) != 0 {
		t.Errorf("touched another container: %v %q", err, d.f.Changes)
	}
}

func TestErrors(t *testing.T) {
	d := newDaemon()
	d.down = true
	for _, state := range []string{"started", "absent"} {
		if _, _, err := try(t, d, in("STATE", state), false); err == nil || !strings.Contains(err.Error(), "Cannot connect") {
			t.Errorf("daemon down, %s: %v", state, err)
		}
	}
	d = newDaemon()
	d.f.Reply = func([]string) (cmdrun.Result, error) {
		return cmdrun.Result{RC: -1}, &exec.Error{Name: "docker", Err: exec.ErrNotFound}
	}
	if _, _, err := try(t, d, in(), false); err == nil || !strings.Contains(err.Error(), "docker CLI is not on PATH") {
		t.Errorf("no CLI: %v", err)
	}
	d = newDaemon()
	if _, _, err := try(t, d, in("TTY", "true"), false); err == nil || !strings.Contains(err.Error(), "unknown flag: --tty") {
		t.Errorf("a create error is passed on: %v", err)
	}
}

func TestDaemonInputsReachTheCLI(t *testing.T) {
	d := newDaemon()
	d.f.Reply = nil
	_, _, err := try(t, d, in("DOCKERHOST", "tcp://10.0.0.5:2376", "TLS", "true", "TIMEOUT", "60", "STATE", "absent"), false)
	if err == nil { // the nil reply gives no JSON for inspect
		t.Fatal("want an inspect error")
	}
	if got := d.f.Calls[0]; got != "--host=tcp://10.0.0.5:2376 --tls --tlscacert= container inspect -- web" || d.f.Last.Timeout.Seconds() != 60 {
		t.Errorf("call %q timeout %v", got, d.f.Last.Timeout)
	}
}

// Every option an item is built for can be named in comparisons, and every comparisons key has an item.
func TestComparableKeys(t *testing.T) {
	full := in("COMMAND", "a", "ENV", "A=1", "LABELS", "a=b", "PUBLISHEDPORTS", "80", "EXPOSEDPORTS", "81", "VOLUMES", "/a",
		"MOUNTS", "- {target: /m}", "NETWORKMODE", "bridge", "HEALTHCHECK", "{test: x}", "RESTARTPOLICY", "always",
		"MACADDRESS", "02:42:ac:11:00:02", "LINKS", "db", "DEVICES", "/dev/null", "ULIMITS", "nofile=1", "DEVICEREADBPS", "/dev/sda:1m",
		"DEVICEREADIOPS", "/dev/sda:1", "DEVICEWRITEBPS", "/dev/sda:1m", "DEVICEWRITEIOPS", "/dev/sda:1",
		"DEVICEREQUESTS", "- {count: all}", "TMPFS", "/t", "ETCHOSTS", "h=1.2.3.4", "CAPABILITIES", "x", "CAPDROP", "y",
		"DNSSERVERS", "1.1.1.1", "DNSOPTS", "ndots:1", "DNSSEARCHDOMAINS", "x.y", "GROUPS", "g", "SECURITYOPTS", "s",
		"DEVICECGROUPRULES", "c 1:3 mr", "VOLUMESFROM", "v", "SYSCTLS", "a=1", "STORAGEOPTS", "a=1", "LOGOPTIONS", "a=1",
		"HOSTNAME", "h", "DOMAINNAME", "d", "USER", "u", "WORKINGDIR", "/w", "STOPSIGNAL", "TERM", "IPCMODE", "host",
		"PIDMODE", "host", "UTS", "host", "USERNSMODE", "host", "CGROUPNSMODE", "host", "CGROUPPARENT", "p", "RUNTIME", "runc",
		"VOLUMEDRIVER", "local", "LOGDRIVER", "local", "CPUSETCPUS", "0", "CPUSETMEMS", "0", "MEMORY", "1g",
		"MEMORYRESERVATION", "1g", "MEMORYSWAP", "-1", "SHMSIZE", "1m", "CPUPERIOD", "1", "CPUQUOTA", "1", "CPUSHARES", "1",
		"BLKIOWEIGHT", "10", "OOMSCOREADJ", "1", "MEMORYSWAPPINESS", "1", "PIDSLIMIT", "1", "STOPTIMEOUT", "1", "CPUS", "1",
		"AUTOREMOVE", "true", "INIT", "true", "INTERACTIVE", "true", "TTY", "true", "PRIVILEGED", "true",
		"PUBLISHALLPORTS", "true", "READONLY", "true", "OOMKILLER", "true", "PLATFORM", "linux/amd64")
	for _, k := range allInputs {
		t.Setenv("INPUT_"+k, full[k])
	}
	s, err := read()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, it := range s.items {
		if !slices.Contains(comparable, it.key) {
			t.Errorf("item %s is not in comparable", it.key)
		}
		seen[it.key] = true
	}
	for _, k := range comparable {
		if !seen[k] && k != "image" && k != "networks" && k != "entrypoint" {
			t.Errorf("comparable %s has no item in the full run", k)
		}
	}
}

func TestParsers(t *testing.T) {
	for v, want := range map[string]int64{"512": 512, "64k": 65536, "1.5g": 1610612736, "2GB": 2 << 30, "10m": 10 << 20} {
		if n, err := bytesOf("x", v); err != nil || n != want {
			t.Errorf("bytesOf(%q) = %d %v, want %d", v, n, err, want)
		}
	}
	t.Setenv("INPUT_COMMAND", `sh -c 'echo "a b"' x\ y "q\"q"`)
	w, err := words("command")
	if b, _ := json.Marshal(w); err != nil || string(b) != `["sh","-c","echo \"a b\"","x y","q\"q"]` {
		t.Errorf("words: %s %v", b, err)
	}
	if got := shellQuote([]string{"curl", "-f", "http://x/?a=1&b"}); got != `curl -f 'http://x/?a=1&b'` {
		t.Errorf("shellQuote: %s", got)
	}
	if got := normImage("docker.io/library/nginx"); got != "nginx:latest" {
		t.Errorf("normImage: %s", got)
	}
	if got := normLink("/db:/web/database"); got != "db:database" {
		t.Errorf("normLink: %s", got)
	}
}

func TestOptionSecrets(t *testing.T) {
	d := newDaemon()
	got, log, _ := changes(t, d, in("LOGOPTIONS", "splunk-token=tok-12345\nmax-size=10m", "DIFF", "true"), false)
	if got != "create --name=web --pull=never --log-opt=max-size=10m --log-opt=splunk-token=tok-12345 -- nginx:1.27|start -- web" {
		t.Errorf("create: %q", got)
	}
	if !strings.Contains(log, "##mz[task.setsecret]tok-12345") || strings.Contains(log, "##mz[task.setsecret]10m") {
		t.Errorf("masking:\n%s", log)
	}
	// The CLI takes it on its command line only: the step warns, once, naming the input.
	const onArgv = ": the value is on the docker command line, where other local users can see it in the process list"
	if strings.Count(log, "type=warning]logOptions"+onArgv) != 1 || strings.Count(log, onArgv) != 1 {
		t.Errorf("argv warning:\n%s", log)
	}
	d.ctrs["web"]["HostConfig"].(map[string]any)["LogConfig"] = map[string]any{"Type": "splunk",
		"Config": map[string]any{"splunk-token": "tok-12345", "max-size": "10m"}}
	_, log, _ = changes(t, d, in("LOGOPTIONS", "splunk-token=tok-67890", "DIFF", "true"), true)
	if strings.Count(log, "tok-") != 1 || !strings.Contains(log, "logOptions splunk-token=(hidden)") || strings.Contains(log, onArgv) {
		t.Errorf("token shown, or a warning in checkOnly:\n%s", log)
	}
	_, log, _ = changes(t, d, in("LOGOPTIONS", "splunk-token=tok-12345"), false)
	if !strings.Contains(log, `"splunk-token":"(hidden)"`) || strings.Count(log, "tok-12345") != 1 || strings.Contains(log, onArgv) {
		t.Errorf("output not redacted, or a warning with nothing run:\n%s", log)
	}
	// Mount and network driver options too; a plain option does not warn. (The fake refuses volume-opt.)
	_, log, _ = try(t, d, in("NAME", "db", "MOUNTS", "- {type: volume, source: v, target: /m, volumeOptions: {o: 'password=pw1234'}}",
		"NETWORKS", "- app\n- {name: back, driverOpts: {com.example.token: tk5678}}\n- {name: third, driverOpts: {mtu: '1400'}}"), false)
	if strings.Count(log, "]mounts"+onArgv) != 1 || strings.Count(log, "]networks"+onArgv) != 1 || strings.Count(log, onArgv) != 2 {
		t.Errorf("mount and network warnings:\n%s", log)
	}
	// A credential-like label too, masked; a plain one does not warn.
	_, log, _ = try(t, d, in("NAME", "lb", "LABELS", "app=web\napi.token=tk2468"), false)
	if strings.Count(log, "]labels"+onArgv) != 1 || strings.Count(log, onArgv) != 1 || !strings.Contains(log, "##mz[task.setsecret]tk2468") {
		t.Errorf("label warning:\n%s", log)
	}
	if _, log, _ = try(t, d, in("NAME", "lc", "LABELS", "app=web"), false); strings.Contains(log, onArgv) {
		t.Errorf("a plain label warns:\n%s", log)
	}
}

// Docker does not switch a container between cpus and cpuQuota in place: that recreates it.
func TestCPUSwitch(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("CPUQUOTA", "50000"), "create --name=web --pull=never --cpu-quota=50000 -- nginx:1.27|start -- web")
	twice(t, d, in("CPUQUOTA", "70000"), "update --cpu-quota=70000 -- web")
	twice(t, d, in("CPUS", "0.5"), "rename -- web web-mz-old|create --name=web --pull=never --cpus=0.5 -- nginx:1.27|"+old+"|start -- web")
	twice(t, d, in("CPUS", "1.5"), "update --cpus=1.5 -- web")
	twice(t, d, in("CPUQUOTA", "60000"), "rename -- web web-mz-old|create --name=web --pull=never --cpu-quota=60000 -- nginx:1.27|"+old+"|start -- web")
}

// Docker keeps container:<id> for a namespace joined by name: that is no difference.
func TestPeerNamespaces(t *testing.T) {
	d := newDaemon()
	twice(t, d, in(), "create --name=web --pull=never -- nginx:1.27|start -- web")
	twice(t, d, in("NAME", "side", "NETWORKMODE", "container:web", "IPCMODE", "container:web", "PIDMODE", "container:web"),
		"create --name=side --pull=never --ipc=container:web --pid=container:web --network=container:web -- nginx:1.27|start -- side")
}

func TestUpdateEdges(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("MEMORY", "512m"), "create --name=web --pull=never --memory=512m -- nginx:1.27|start -- web")
	d.ctrs["web"]["HostConfig"].(map[string]any)["MemorySwap"] = int64(1 << 30) // Docker's default: twice the memory
	twice(t, d, in("MEMORY", "1g"), "update --memory=1g --memory-swap=2147483648 -- web")
	// 0 means "leave it" to docker update, so going back to no limit recreates.
	twice(t, d, in("MEMORY", "0"), "rename -- web web-mz-old|create --name=web --pull=never --memory=0 -- nginx:1.27|"+old+"|start -- web")
	// Without limits (swap 0) or with swap -1, Docker refuses a memory update that does not set swap too.
	twice(t, d, in("MEMORY", "256m"), "update --memory=256m --memory-swap=536870912 -- web")
	d.ctrs["web"]["HostConfig"].(map[string]any)["MemorySwap"] = int64(-1)
	twice(t, d, in("MEMORY", "512m"), "update --memory=512m --memory-swap=-1 -- web")
	// cpuset 0 is CPU 0, not docker update's "leave it".
	twice(t, d, in("CPUSETCPUS", "0"), "update --cpuset-cpus=0 -- web")
}

// The daemon's own forms of some options must not recreate the container on every run.
func TestNormalisedForms(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("SECURITYOPTS", "seccomp=/etc/profile.json\nno-new-privileges"),
		"create --name=web --pull=never --security-opt=seccomp=/etc/profile.json --security-opt=no-new-privileges -- nginx:1.27|start -- web")
	twice(t, d, in("NAME", "app", "LINKS", "web:front", "NETWORKS", "- appnet"),
		"create --name=app --pull=never --link=web:front --network=appnet -- nginx:1.27|start -- app")
	twice(t, d, in("NAME", "gpu", "DEVICEREQUESTS", "- {driver: nvidia, count: all, capabilities: [gpu, utility]}"),
		"create --name=gpu --pull=never --gpus=driver=nvidia,count=all,\"capabilities=gpu,utility\" -- nginx:1.27|start -- gpu")
	wd, _ := os.Getwd()
	got, _, _ := changes(t, d, in("NAME", "vol", "VOLUMES", "./data:/data"), false)
	if !strings.Contains(got, "--volume="+filepath.Join(wd, "data")+":/data") {
		t.Errorf("relative volume: %q", got)
	}
}

func TestDiffOnAnUnchangedRun(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("LABELS", "app=web"), "create --name=web --pull=never --label=app=web -- nginx:1.27|start -- web")
	_, log, _ := changes(t, d, in("LABELS", "app=web", "DIFF", "true"), false)
	for _, l := range strings.Split(log, "\n") {
		if strings.HasPrefix(l, "+") || strings.HasPrefix(l, "-") {
			t.Errorf("diff line on an unchanged run: %q\n%s", l, log)
		}
	}
	// A real change shows the container before and after, both as Docker reports them.
	_, log, _ = changes(t, d, in("LABELS", "app=db", "DIFF", "true"), false)
	if !strings.Contains(log, "-labels app=web") || !strings.Contains(log, "+labels app=db") || strings.Contains(log, "state started") {
		t.Errorf("diff:\n%s", log)
	}
}

// A recreate whose create or network connect fails puts the old container back as it was.
func TestFailedRecreateKeepsTheOldContainer(t *testing.T) {
	d := newDaemon()
	twice(t, d, in("LABELS", "app=web"), "create --name=web --pull=never --label=app=web -- nginx:1.27|start -- web")
	check := func(m map[string]string, want, wantChanges string) {
		t.Helper()
		d.f.Changes = nil
		_, log, err := try(t, d, m, false)
		got := strings.Join(d.f.Changes, "|")
		if err == nil || !strings.Contains(err.Error(), want) || !strings.HasSuffix(got, wantChanges) {
			t.Fatalf("error %v, changes %q\n%s", err, got, log)
		}
		w := d.ctrs["web"]
		if w == nil || d.ctrs["web-mz-old"] != nil || w["Config"].(map[string]any)["Labels"].(map[string]any)["app"] != "web" ||
			w["State"].(map[string]any)["Running"] != true {
			t.Fatalf("the old container is not back as it was: %v", d.ctrs)
		}
	}
	// The fake daemon refuses --dns, as a real one refuses a bad option.
	check(in("LABELS", "app=db", "DNSSERVERS", "10.0.0.1"), "unknown flag",
		"rename -- web web-mz-old|create --name=web --pull=never --dns=10.0.0.1 --label=app=db -- nginx:1.27|rename -- web-mz-old web")
	// It refuses --link on network connect too: the new container is removed first.
	check(in("LABELS", "app=db", "NETWORKS", "- app\n- {name: back, links: [db]}"), "unknown flag",
		"|network connect --link=db:db -- back web|rm --force --volumes -- web|rename -- web-mz-old web")
	// The old container cannot be stopped: the new one goes and the old one is back.
	reply := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if strings.Join(args, " ") == "stop -- web-mz-old" {
			return fail("Error response from daemon: cannot stop container")
		}
		return reply(args)
	}
	check(in("LABELS", "app=db"), "cannot stop",
		"create --name=web --pull=never --label=app=db -- nginx:1.27|stop -- web-mz-old|rm --force --volumes -- web|rename -- web-mz-old web")
}

// A YAML error names the line only: the parser quotes the text, which may be a password not masked yet.
func TestYAMLErrorHidesTheText(t *testing.T) {
	d := newDaemon()
	_, log, err := try(t, d, in("MOUNTS", `- {target: /m, volumeOptions: {o: "x"y,password=hunter2}}`), false)
	if err == nil || !strings.Contains(err.Error(), "input mounts") || strings.Contains(err.Error()+log, "hunter2") {
		t.Errorf("error %v\n%s", err, log)
	}
	// A command list that does not parse, as a quote inside a secret breaks it, names the line only.
	for _, k := range []string{"COMMAND", "ENTRYPOINT"} {
		_, log, err = try(t, d, in(k, `["sh", "-c", "mysql -p"hunter2 app"]`), false)
		if err == nil || !strings.Contains(err.Error(), "input "+strings.ToLower(k)) || strings.Contains(err.Error()+log, "hunter2") {
			t.Errorf("%s: error %v\n%s", k, err, log)
		}
	}
}

// The container output and the diff hide what can hold a credential: command arguments, the health check
// and its output, and labels that look like one; plain values stay.
func TestOutputAndDiffHideCredentials(t *testing.T) {
	d := newDaemon()
	m := in("COMMAND", `["redis-server", "--requirepass", "s3cr3t-cmd"]`, "LABELS", "app=web\ndb.token=s3cr3t-label\nsrc=https://u:s3cr3t-url@git.example.com",
		"HEALTHCHECK", "{test: [CMD-SHELL, 'redis-cli --pass s3cr3t-hc ping'], retries: 3}", "DIFF", "true")
	// The masking lines name the label values on purpose (the agent hides them from then on).
	leaks := func(log string) bool {
		return strings.Contains(regexp.MustCompile(`(?m)^##mz\[task\.setsecret\].*$`).ReplaceAllString(log, ""), "s3cr3t")
	}
	_, log, _ := changes(t, d, m, false)
	if leaks(log) || !strings.Contains(log, "+labels app=web") || !strings.Contains(log, "+labels db.token=(hidden)") ||
		!strings.Contains(log, "+command (hidden)") {
		t.Errorf("first run:\n%s", log)
	}
	// The old values in the diff of a change, and of a removal, are hidden too.
	for _, m2 := range []map[string]string{in("COMMAND", "redis-server", "LABELS", "app=web", "DIFF", "true"), {"NAME": "web", "STATE": "absent", "DIFF": "true",
		"COMMAND": "x", "LABELS": "app=web", "HEALTHCHECK": "{test: [CMD, x]}"}} {
		changes(t, d, m, false) // back to the values with credentials
		st := d.ctrs["web"]["State"].(map[string]any)
		st["Health"] = map[string]any{"Status": "healthy", "Log": []any{map[string]any{"ExitCode": 0, "Output": "s3cr3t-probe"}}}
		d.ctrs["web"]["Path"], d.ctrs["web"]["Args"] = "redis-server", []any{"--requirepass", "s3cr3t-args"}
		_, log, _ = changes(t, d, m, false)
		if leaks(log) || !strings.Contains(log, `"Path":"redis-server"`) || !strings.Contains(log, `"Args":["(hidden)","(hidden)"`) ||
			!strings.Contains(log, `"Cmd":["redis-server","(hidden)","(hidden)"`) || !strings.Contains(log, `"Output":"(hidden)"`) ||
			!strings.Contains(log, `"Test":["CMD-SHELL","(hidden)"`) || !strings.Contains(log, `"app":"web"`) {
			t.Errorf("output:\n%s", log)
		}
		_, log, _ = changes(t, d, m2, false)
		if leaks(log) || !strings.Contains(log, "-command (hidden)") || !strings.Contains(log, "-labels db.token=(hidden)") {
			t.Errorf("diff of %v:\n%s", m2, log)
		}
	}
}

// detach false: a CLI that fails while the container still runs is an error, and is not cleaned up; cleanup
// removes the anonymous volumes with keepVolumes false.
func TestDetachFalseEdges(t *testing.T) {
	d := newDaemon()
	reply := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if strings.Join(args, " ") == "start --attach -- web" {
			d.ctrs["web"]["State"].(map[string]any)["Running"] = true
			return cmdrun.Result{RC: 1, Stderr: "error during connect"}, errors.New("the command exited with code 1")
		}
		return reply(args)
	}
	_, _, err := try(t, d, in("DETACH", "false", "CLEANUP", "true"), false)
	if err == nil || !strings.Contains(err.Error(), "error during connect") || d.ctrs["web"] == nil {
		t.Errorf("lost connection: %v, container %v", err, d.ctrs["web"] != nil)
	}
	d = newDaemon()
	got, _, _ := changes(t, d, in("DETACH", "false", "CLEANUP", "true", "KEEPVOLUMES", "false"), false)
	if got != "create --name=web --pull=never -- nginx:1.27|start --attach -- web|rm --force --volumes -- web" || d.ctrs["web"] != nil {
		t.Errorf("cleanup: %q", got)
	}
}

// state healthy: a container without a health check that exits at once is not healthy.
func TestHealthyNeedsARunningContainer(t *testing.T) {
	d := newDaemon()
	reply := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		res, err := reply(args)
		if args[0] == "start" {
			d.ctrs["web"]["State"].(map[string]any)["Running"] = false
		}
		return res, err
	}
	if _, _, err := try(t, d, in("STATE", "healthy"), false); err == nil || !strings.Contains(err.Error(), "stopped before it was healthy") {
		t.Errorf("exited container: %v", err)
	}
}

// What Docker or the docker CLI adds by itself must not recreate the container on every run.
func TestAddedByDocker(t *testing.T) {
	d := newDaemon()
	// The CLI adds the proxies of ~/.docker/config.json to the env.
	if got, _, _ := changes(t, d, in("ENV", "A=1"), false); !strings.HasPrefix(got, "create --name=web --pull=never --env-file=") {
		t.Fatalf("create: %q", got)
	}
	cfg := d.ctrs["web"]["Config"].(map[string]any)
	cfg["Env"] = append(cfg["Env"].([]any), "HTTP_PROXY=http://proxy:3128", "no_proxy=localhost")
	twice(t, d, in("ENV", "A=1"), "")
	cfg["Env"] = append(cfg["Env"].([]any), "OTHER=1")
	if got, _, _ := changes(t, d, in("ENV", "A=1"), false); !strings.HasPrefix(got, "rename -- web") {
		t.Errorf("another env name: %q", got)
	}
	// The daemon adds its default log-opts.
	twice(t, d, in("LOGOPTIONS", "max-size=10m"), "rename -- web web-mz-old|create --name=web --pull=never --log-opt=max-size=10m -- nginx:1.27|"+old+"|start -- web")
	d.ctrs["web"]["HostConfig"].(map[string]any)["LogConfig"].(map[string]any)["Config"].(map[string]any)["max-file"] = "3"
	twice(t, d, in("LOGOPTIONS", "max-size=10m"), "")
	// Links of a network show with the links input.
	twice(t, d, in("NAME", "app", "LINKS", "web:front", "NETWORKS", "- {name: appnet, links: [db]}"),
		"create --name=app --pull=never --link=web:front --network=appnet --link=db:db -- nginx:1.27|start -- app")
}

// platform linux/arm64/v8 is linux/arm64: images often leave the v8 variant out.
func TestPlatformArm64(t *testing.T) {
	d := newDaemon()
	d.images["nginx:1.27"]["Architecture"] = "arm64"
	twice(t, d, in("PLATFORM", "linux/arm64/v8"), "create --name=web --pull=never --platform=linux/arm64/v8 -- nginx:1.27|start -- web")
}

// A relative bind source is made absolute, as the docker CLI keeps it.
func TestMountRelativeSource(t *testing.T) {
	d := newDaemon()
	wd, _ := os.Getwd()
	twice(t, d, in("MOUNTS", "- {type: bind, source: ./data, target: /data}"),
		"create --name=web --pull=never --mount=type=bind,source="+filepath.Join(wd, "data")+",target=/data -- nginx:1.27|start -- web")
}

// comparisons image=ignore: the env of the container's own image counts, not that of a newer image.
func TestImageIgnoreKeepsItsImageDefaults(t *testing.T) {
	d := newDaemon()
	changes(t, d, in("ENV", "A=1"), false) // creates the container on sha256:aaa
	d.images["old"] = d.images["nginx:1.27"]
	d.addImage("nginx:1.27", "sha256:bbb", map[string]any{"Env": []any{"PATH=/usr/bin", "NGINX_VERSION=1.28"},
		"Labels": map[string]any{}, "ExposedPorts": map[string]any{}})
	twice(t, d, in("ENV", "A=1", "COMPARISONS", "image=ignore"), "")
}

// docker create takes a network that does not exist and only the start fails: the task checks first, so the
// old container stays as it was, also in checkOnly. On a swarm worker an overlay network may not show yet.
func TestMissingNetworkFailsFirst(t *testing.T) {
	d := newDaemon()
	twice(t, d, in(), "create --name=web --pull=never -- nginx:1.27|start -- web")
	for _, tc := range []struct{ name, input, value, want string }{
		{"web", "NETWORKMODE", "missingnet", "the network missingnet in the input networkMode does not exist"},
		{"web", "NETWORKMODE", "Bridge", "the network Bridge in the input networkMode does not exist"}, // not the built-in bridge
		{"web", "NETWORKS", "- app\n- missingb", "the network missingb in the input networks does not exist"},
		{"new", "NETWORKS", "- missingc", "the network missingc in the input networks does not exist"},
	} {
		for _, checkOnly := range []bool{true, false} {
			d.f.Changes = nil
			r, _, err := try(t, d, in("NAME", tc.name, tc.input, tc.value), checkOnly)
			if err == nil || err.Error() != tc.want || r.Changed || len(d.f.Changes) != 0 || len(d.ctrs) != 1 ||
				d.ctrs["web"]["State"].(map[string]any)["Running"] != true {
				t.Errorf("%s %s checkOnly %v: %v changed %v %q", tc.name, tc.value, checkOnly, err, r.Changed, d.f.Changes)
			}
		}
	}
	twice(t, d, in("NETWORKMODE", "bridge"), "")
	reply := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if args[0] == "info" {
			return cmdrun.Result{Stdout: "active false\n"}, nil
		}
		return reply(args)
	}
	if _, log, err := try(t, d, in("NAME", "w2", "NETWORKMODE", "missingov"), false); err != nil || !strings.Contains(log, "counts as a swarm overlay network") {
		t.Errorf("swarm worker: %v\n%s", err, log)
	}
}

// A start that fails after a recreate (a port another container holds) says the old container is gone.
func TestFailedStartAfterRecreateSaysSo(t *testing.T) {
	d := newDaemon()
	twice(t, d, in(), "create --name=web --pull=never -- nginx:1.27|start -- web")
	reply := d.f.Reply
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if args[0] == "start" {
			return fail("Error response from daemon: Bind for 0.0.0.0:8080 failed: port is already allocated")
		}
		return reply(args)
	}
	_, _, err := try(t, d, in("LABELS", "app=db"), false)
	if err == nil || !strings.Contains(err.Error(), "port is already allocated") || !strings.Contains(err.Error(), "the old container web was removed") {
		t.Errorf("recreate: %v", err)
	}
	// A first create has no old container to name.
	if _, _, err = try(t, d, in("NAME", "new"), false); err == nil || strings.Contains(err.Error(), "old container") {
		t.Errorf("first create: %v", err)
	}
	// detach false: a start refused says so too; a job that ran and failed says nothing of the old container.
	d.f.Reply = reply
	d.ctrs = map[string]map[string]any{}
	twice(t, d, in(), "create --name=web --pull=never -- nginx:1.27|start -- web")
	d.f.Reply = func(args []string) (cmdrun.Result, error) {
		if strings.Join(args, " ") == "start --attach -- web" {
			return fail("Error response from daemon: Bind for 0.0.0.0:8080 failed: port is already allocated")
		}
		return reply(args)
	}
	if _, _, err = try(t, d, in("LABELS", "app=db", "DETACH", "false"), false); err == nil || !strings.Contains(err.Error(), "the old container web was removed") {
		t.Errorf("detach false, start refused: %v", err)
	}
	d.f.Reply, d.exitCode = reply, 3
	if _, _, err = try(t, d, in("LABELS", "app=x", "DETACH", "false"), false); err == nil || !strings.Contains(err.Error(), "exit code 3") || strings.Contains(err.Error(), "old container") {
		t.Errorf("detach false, exit 3: %v", err)
	}
}

// With pull never, an image on the agent for another platform is named as such, not as missing.
func TestPlatformMismatchPullNever(t *testing.T) {
	d := newDaemon()
	_, _, err := try(t, d, in("PLATFORM", "linux/arm64", "PULL", "never"), false)
	if err == nil || err.Error() != "the image nginx:1.27 on the agent is for linux/amd64, not linux/arm64, and pull is never" {
		t.Errorf("%v", err)
	}
}
