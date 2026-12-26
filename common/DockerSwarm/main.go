// SPDX-License-Identifier: Apache-2.0

// DockerSwarm creates, joins, updates or leaves a Docker swarm, or removes a node from it, through the docker CLI.
package main

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textdiff"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	address   = regexp.MustCompile(`^[A-Za-z0-9\[][A-Za-z0-9_.:%\[\]-]{0,253}$`) // ip, [ipv6], interface, each with an optional :port
	nodeName  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	joinToken = regexp.MustCompile(`^SWMTKN-1-[A-Za-z0-9-]{1,300}$`)
)

// specSetting is one integer of the swarm spec that both swarm init and swarm update take.
type specSetting struct {
	input, flag string
	duration    bool  // the input is nanoseconds, the flag a Go duration
	min         int64 // the daemon ignores a lower value and keeps the old one
	get         func(*cluster) int64
}

var settings = []specSetting{
	{"taskHistoryRetentionLimit", "--task-history-limit", false, 0, func(c *cluster) int64 { return c.Spec.Orchestration.TaskHistoryRetentionLimit }},
	{"keepOldSnapshots", "--max-snapshots", false, 0, func(c *cluster) int64 { return c.Spec.Raft.KeepOldSnapshots }},
	{"snapshotInterval", "--snapshot-interval", false, 1, func(c *cluster) int64 { return c.Spec.Raft.SnapshotInterval }},
	{"dispatcherHeartbeatPeriod", "--dispatcher-heartbeat", true, 1, func(c *cluster) int64 { return c.Spec.Dispatcher.HeartbeatPeriod }},
	{"nodeCertExpiry", "--cert-expiry", true, int64(time.Hour), func(c *cluster) int64 { return c.Spec.CAConfig.NodeCertExpiry }},
}

// swarmInfo is the Swarm part of docker info.
type swarmInfo struct {
	NodeID           string
	LocalNodeState   string
	ControlAvailable bool
	Cluster          json.RawMessage
}

// cluster is what the task compares of docker info's Swarm.Cluster.
type cluster struct {
	Spec struct {
		Orchestration    struct{ TaskHistoryRetentionLimit int64 }
		Raft             struct{ SnapshotInterval, KeepOldSnapshots int64 }
		Dispatcher       struct{ HeartbeatPeriod int64 }
		CAConfig         struct{ NodeCertExpiry, ForceRotate int64 }
		EncryptionConfig struct{ AutoLockManagers bool }
	}
	TLSInfo struct{ TrustRoot string }
}

// maxForceRotations caps the CA rotations one run makes to reach caForceRotate.
const maxForceRotations = 20

// inputs are the checked inputs.
type inputs struct {
	state                               string
	force, diff, tokens                 bool
	advertise, listen, dataAddr, nodeID string
	dataPort, subnetSize                int
	pools, remotes                      []string
	ints                                map[string]int64
	autolock, autolockSet               bool
	caForce                             int64
	caForceSet                          bool
	signCert, signKey, token            string
	rotateWorker, rotateManager         bool
}

func read() (in inputs, err error) {
	// Mask the secrets before anything can fail and log.
	in.token = task.Input("joinToken")
	in.signKey = task.Input("signingCaKey")
	docker.Secret(in.token)
	docker.Secret(in.signKey)
	if in.state, err = task.Choice("state", "present", "join", "absent", "remove", "inspect"); err != nil {
		return in, err
	}
	if in.state == "" {
		in.state = "present"
	}
	for _, b := range []struct {
		name string
		v    *bool
	}{{"force", &in.force}, {"diff", &in.diff}, {"returnTokens", &in.tokens}, {"rotateWorkerToken", &in.rotateWorker}, {"rotateManagerToken", &in.rotateManager}} {
		if *b.v, _, err = task.Bool(b.name); err != nil {
			return in, err
		}
	}
	if in.autolock, in.autolockSet, err = task.Bool("autolockManagers"); err != nil {
		return in, err
	}
	for _, a := range []struct {
		name string
		v    *string
	}{{"advertiseAddr", &in.advertise}, {"listenAddr", &in.listen}, {"dataPathAddr", &in.dataAddr}} {
		if *a.v = task.Input(a.name); *a.v != "" && !address.MatchString(*a.v) {
			return in, fmt.Errorf("the input %s %q is not an address, interface name or address:port", a.name, *a.v)
		}
	}
	in.remotes = task.List("remoteAddrs")
	for _, a := range in.remotes {
		if !address.MatchString(a) {
			return in, fmt.Errorf("the input remoteAddrs holds %q, not an address:port", a)
		}
	}
	for _, p := range task.List("defaultAddrPool") {
		if _, _, err := net.ParseCIDR(p); err != nil || strings.ContainsAny(p, " \t") {
			return in, fmt.Errorf("the input defaultAddrPool holds %q, not a network such as 10.10.0.0/16", p)
		}
		in.pools = append(in.pools, p)
	}
	if in.dataPort, err = task.Int("dataPathPort", 0); err != nil {
		return in, err
	}
	if in.dataPort != 0 && (in.dataPort < 1024 || in.dataPort > 49151) {
		return in, fmt.Errorf("the input dataPathPort is %d, not 1024 to 49151", in.dataPort)
	}
	if in.subnetSize, err = task.Int("subnetSize", 0); err != nil {
		return in, err
	}
	if in.subnetSize < 0 || in.subnetSize > 32 {
		return in, fmt.Errorf("the input subnetSize is %d, not 1 to 32 (or 0 for Docker's default)", in.subnetSize)
	}
	in.ints = map[string]int64{}
	for _, s := range settings {
		if task.Input(s.input) == "" {
			continue
		}
		n, err := task.Int(s.input, 0)
		if err != nil {
			return in, err
		}
		if int64(n) < s.min {
			return in, fmt.Errorf("the input %s is %d, below its minimum %d", s.input, n, s.min)
		}
		in.ints[s.input] = int64(n)
	}
	if in.caForceSet = task.Input("caForceRotate") != ""; in.caForceSet {
		n, err := task.Int("caForceRotate", 0)
		if err != nil {
			return in, err
		}
		if n < 0 {
			return in, fmt.Errorf("the input caForceRotate is %d, below 0", n)
		}
		in.caForce = int64(n)
	}
	in.signCert = task.Input("signingCaCert")
	if (in.signCert == "") != (in.signKey == "") {
		return in, errors.New("the inputs signingCaCert and signingCaKey go together: give both or neither")
	}
	if in.signCert != "" {
		if derOf(in.signCert) == nil {
			return in, errors.New("the input signingCaCert is not PEM certificate text")
		}
		if b, _ := pem.Decode([]byte(in.signKey)); b == nil {
			return in, errors.New("the input signingCaKey is not PEM key text") // never the value
		}
	}
	if in.nodeID = task.Input("nodeId"); in.nodeID != "" && !nodeName.MatchString(in.nodeID) {
		return in, fmt.Errorf("the input nodeId %q is not a node ID or hostname", in.nodeID)
	}
	switch in.state {
	case "join":
		if in.token == "" {
			return in, errors.New("the input joinToken is required when state is join")
		}
		if !joinToken.MatchString(in.token) {
			return in, errors.New("the input joinToken is not a swarm join token (SWMTKN-1-...)") // never the value
		}
		if len(in.remotes) == 0 {
			return in, errors.New("the input remoteAddrs is required when state is join")
		}
	case "remove":
		if in.nodeID == "" {
			return in, errors.New("the input nodeId is required when state is remove")
		}
	}
	return in, nil
}

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	in, err := read()
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	info, cl, err := readSwarm(c)
	if err != nil {
		return err
	}
	if in.state == "absent" {
		return leave(r, c, in, info)
	}
	if info.LocalNodeState != "inactive" && info.LocalNodeState != "active" {
		return fmt.Errorf("the node's swarm state is %q: it must be active or inactive (unlock a locked node first)", info.LocalNodeState)
	}
	manager := info.LocalNodeState == "active" && info.ControlAvailable
	switch in.state {
	case "present":
		if info.LocalNodeState == "active" && !manager {
			return errors.New("this node is a swarm worker: run the task on a manager")
		}
		if err = present(r, c, in, info, cl); err != nil {
			return err
		}
	case "join":
		if info.LocalNodeState == "active" {
			task.Log("The node is already in a swarm")
		} else if err = join(r, c, in); err != nil {
			return err
		}
	case "remove":
		if !manager {
			return errors.New("removing a node needs a swarm manager: run the task on one")
		}
		if err = remove(r, c, in); err != nil {
			return err
		}
	}
	if r.Changed && !r.CheckOnly {
		if info, _, err = readSwarm(c); err != nil {
			return err
		}
		manager = info.LocalNodeState == "active" && info.ControlAvailable
	}
	return outputs(c, in, info, manager)
}

// readSwarm reads docker info's Swarm part; cl is nil when this node holds no cluster facts (not a manager).
func readSwarm(c *docker.Client) (info swarmInfo, cl *cluster, err error) {
	res, err := c.Read(cmdrun.Cmd{Argv: []string{"info", "--format", "{{json .Swarm}}"}})
	if err != nil {
		return info, nil, err
	}
	if err := json.Unmarshal([]byte(res.Stdout), &info); err != nil {
		return info, nil, fmt.Errorf("read the swarm state from docker info: %w", err)
	}
	if info.LocalNodeState == "" { // an older CLI renders the template empty and exits 0 when the daemon is down
		return info, nil, fmt.Errorf("docker info gave no swarm state: %s", strings.TrimSpace(res.Stderr))
	}
	if len(info.Cluster) > 0 && string(info.Cluster) != "null" {
		cl = &cluster{}
		if err := json.Unmarshal(info.Cluster, cl); err != nil {
			return info, nil, fmt.Errorf("read the swarm cluster from docker info: %w", err)
		}
	}
	return info, cl, nil
}

func leave(r *task.Run, c *docker.Client, in inputs, info swarmInfo) error {
	if info.LocalNodeState == "inactive" {
		return outputs(c, in, info, false)
	}
	if (info.ControlAvailable || info.LocalNodeState != "active") && !in.force {
		return fmt.Errorf("the node is a swarm manager or its swarm state is %s: leaving needs force", info.LocalNodeState)
	}
	argv := []string{"swarm", "leave"}
	if in.force {
		argv = append(argv, "--force")
	}
	if _, err := c.Run(r, "leave the swarm", cmdrun.Cmd{Argv: argv}); err != nil {
		return err
	}
	if r.CheckOnly { // the node has not left: the outputs stay as they are now, as with the other states
		return outputs(c, in, info, info.LocalNodeState == "active" && info.ControlAvailable)
	}
	return outputs(c, in, swarmInfo{LocalNodeState: "inactive"}, false)
}

func present(r *task.Run, c *docker.Client, in inputs, info swarmInfo, cl *cluster) (err error) {
	// The unlock key is printed only by the command that turns locking on, and RunQuiet keeps it out of the log.
	locks := in.autolockSet && in.autolock && (cl == nil || in.force || !cl.Spec.EncryptionConfig.AutoLockManagers)
	if locks && !in.tokens {
		defer func() {
			if err == nil && r.Changed && !r.CheckOnly {
				task.Warning("Managers are now locked: read the unlock key with docker swarm unlock-key (or set returnTokens) before a manager restarts")
			}
		}()
	}
	before, after := "", describe(in, nil)
	if info.LocalNodeState == "active" && cl != nil {
		before, after = describe(inputs{}, cl), describe(in, cl)
	}
	if in.diff {
		defer textdiff.Log("swarm", []byte(before), []byte(after))
	}
	if in.force && info.LocalNodeState == "active" && cl != nil && cl.Spec.EncryptionConfig.AutoLockManagers {
		// Docker 27 then fails with "Swarm is encrypted and needs to be unlocked" and leaves the node inactive.
		return errors.New("force cannot start a new cluster while managers are autolocked: Docker would leave this node out of the swarm. Set autolockManagers false in an earlier run first")
	}
	if info.LocalNodeState == "inactive" || in.force {
		argv := []string{"swarm", "init"}
		what := "create a swarm"
		if info.LocalNodeState == "active" {
			argv, what = append(argv, "--force-new-cluster"), "force a new swarm cluster from this manager"
		}
		for _, f := range []struct{ flag, v string }{{"--advertise-addr", in.advertise}, {"--listen-addr", in.listen}, {"--data-path-addr", in.dataAddr}} {
			if f.v != "" {
				argv = append(argv, f.flag+"="+f.v)
			}
		}
		if in.dataPort != 0 {
			argv = append(argv, "--data-path-port="+strconv.Itoa(in.dataPort))
		}
		for _, p := range in.pools {
			argv = append(argv, "--default-addr-pool="+p)
		}
		if in.subnetSize != 0 {
			argv = append(argv, "--default-addr-pool-mask-length="+strconv.Itoa(in.subnetSize))
		}
		argv = append(argv, specFlags(in, nil)...)
		if _, err := c.RunQuiet(r, what, cmdrun.Cmd{Argv: argv}); err != nil {
			return err
		}
		cl = &cluster{} // check-only: a new swarm's CA differs from any given one
		if !r.CheckOnly {
			var err error
			if _, cl, err = readSwarm(c); err != nil {
				return err
			}
			if cl == nil {
				return errors.New("docker info shows no swarm cluster after swarm init")
			}
		}
	} else if cl == nil {
		return errors.New("docker info shows no swarm cluster on this manager")
	} else if flags := specFlags(in, cl); len(flags) > 0 {
		if _, err := c.RunQuiet(r, "update the swarm ("+strings.Join(flags, " ")+")", cmdrun.Cmd{Argv: append([]string{"swarm", "update"}, flags...)}); err != nil {
			return err
		}
	}
	if err := rotateCA(r, c, in, cl); err != nil {
		return err
	}
	for _, t := range []struct {
		kind string
		on   bool
	}{{"worker", in.rotateWorker}, {"manager", in.rotateManager}} {
		if t.on {
			if _, err := c.RunQuiet(r, "rotate the "+t.kind+" join token", cmdrun.Cmd{Argv: []string{"swarm", "join-token", "--rotate", "--quiet", t.kind}}); err != nil {
				return err
			}
		}
	}
	return nil
}

// specFlags are the init/update flags for the spec inputs; with cl, only those that differ from it.
func specFlags(in inputs, cl *cluster) []string {
	var f []string
	for _, s := range settings {
		v, ok := in.ints[s.input]
		if !ok || cl != nil && s.get(cl) == v {
			continue
		}
		val := strconv.FormatInt(v, 10)
		if s.duration {
			val = time.Duration(v).String()
		}
		f = append(f, s.flag+"="+val)
	}
	if in.autolockSet && (cl == nil || cl.Spec.EncryptionConfig.AutoLockManagers != in.autolock) {
		f = append(f, "--autolock="+strconv.FormatBool(in.autolock))
	}
	return f
}

// rotateCA rotates the swarm CA until its rotation counter reaches caForceRotate (the CLI raises it by one
// for each rotation, with new keys), then to the signing certificate when it is not the root, or no longer is.
func rotateCA(r *task.Run, c *docker.Client, in inputs, cl *cluster) error {
	rotated := false
	if in.caForceSet {
		cur := cl.Spec.CAConfig.ForceRotate
		switch {
		case in.caForce < cur:
			task.Warning(fmt.Sprintf("The swarm's CA rotation counter is %d, above caForceRotate %d, and cannot go down: nothing rotated", cur, in.caForce))
		case in.caForce-cur > maxForceRotations:
			return fmt.Errorf("the input caForceRotate is %d, more than %d above the swarm's counter %d: raise it by fewer", in.caForce, maxForceRotations, cur)
		}
		for n := cur; n < in.caForce; n++ {
			if _, err := c.Run(r, fmt.Sprintf("rotate the swarm CA (counter %d to %d)", n, n+1), cmdrun.Cmd{Argv: []string{"swarm", "ca", "--rotate", "--quiet"}}); err != nil {
				return err
			}
			rotated = true
		}
	}
	if in.signCert == "" || !rotated && bytes.Equal(derOf(cl.TLSInfo.TrustRoot), derOf(in.signCert)) {
		return nil
	}
	cert, err := c.TempFile("signing-ca.pem", []byte(in.signCert+"\n"))
	if err != nil {
		return err
	}
	key, err := c.TempFile("signing-ca-key.pem", []byte(in.signKey+"\n"))
	if err != nil {
		return err
	}
	_, err = c.Run(r, "rotate the swarm CA to the given signing certificate", cmdrun.Cmd{Argv: []string{"swarm", "ca", "--rotate", "--quiet", "--ca-cert=" + cert, "--ca-key=" + key}})
	return err
}

// derOf is the DER bytes of the first certificate in PEM text, so line endings and wrapping do not count; nil
// when there is none.
func derOf(s string) []byte {
	b, _ := pem.Decode([]byte(s))
	if b == nil || b.Type != "CERTIFICATE" {
		return nil
	}
	return b.Bytes
}

func join(r *task.Run, c *docker.Client, in inputs) error {
	var argv []string
	for _, f := range []struct{ flag, v string }{{"--advertise-addr", in.advertise}, {"--listen-addr", in.listen}, {"--data-path-addr", in.dataAddr}} {
		if f.v != "" {
			argv = append(argv, f.flag+"="+f.v)
		}
	}
	// shortcut: docker swarm join takes the token only on its command line, so other users of the agent's
	// machine can see it in the process list while the join runs; it is masked in the log. Use the
	// Engine API instead if that matters.
	if !r.CheckOnly {
		task.Warning("joinToken: the value is on the docker command line, where other local users can see it in the process list")
	}
	var errs []error
	for _, addr := range in.remotes {
		cmd := cmdrun.Cmd{Argv: append(append([]string{"swarm", "join", "--token=" + in.token}, argv...), "--", addr)}
		_, err := c.RunQuiet(r, "join the swarm through "+addr, cmd)
		if err == nil || r.CheckOnly {
			return err
		}
		errs = append(errs, err)
		// A join that timed out can go on in the background: stop when the node is no longer inactive.
		info, _, rerr := readSwarm(c)
		if rerr != nil {
			return errors.Join(append(errs, rerr)...)
		}
		if info.LocalNodeState == "active" {
			return nil
		}
		if info.LocalNodeState != "inactive" {
			return errors.Join(append(errs, fmt.Errorf("the node's swarm state is now %s", info.LocalNodeState))...)
		}
	}
	return errors.Join(errs...)
}

func remove(r *task.Run, c *docker.Client, in inputs) error {
	node, found, err := docker.Inspect[struct {
		ID          string
		Description struct{ Hostname string }
		Status      struct{ State string }
	}](c, "node", in.nodeID)
	if err != nil {
		return err
	}
	// Docker also matches an ID prefix: a node found by one counts as missing, so the wrong node is never removed.
	if !found || node.ID != in.nodeID && node.Description.Hostname != in.nodeID {
		task.Log("The node %s is not in the swarm", in.nodeID)
		return nil
	}
	if node.Status.State != "down" && !in.force {
		return fmt.Errorf("the node %s is %s, not down: stop it first or set force", in.nodeID, node.Status.State)
	}
	argv := []string{"node", "rm"}
	if in.force {
		argv = append(argv, "--force")
	}
	_, err = c.Run(r, "remove the node "+in.nodeID+" from the swarm", cmdrun.Cmd{Argv: append(argv, "--", node.ID)})
	return err
}

// outputs sets the swarm facts and, when asked, the join tokens and unlock key as secret outputs.
func outputs(c *docker.Client, in inputs, info swarmInfo, manager bool) error {
	facts := ""
	if manager && len(info.Cluster) > 0 && string(info.Cluster) != "null" {
		facts = redact(info.Cluster)
	}
	task.SetOutput("swarmFacts", facts)
	task.SetOutput("nodeId", info.NodeID)
	if !in.tokens {
		return nil
	}
	if !manager {
		task.Warning("Join tokens and the unlock key come only from a swarm manager: none set")
		return nil
	}
	for _, t := range []struct{ out, kind string }{{"workerJoinToken", "worker"}, {"managerJoinToken", "manager"}} {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{"swarm", "join-token", "--quiet", t.kind}})
		if err != nil {
			return err
		}
		secretOutput(t.out, strings.TrimSpace(res.Stdout))
	}
	var cl cluster
	if json.Unmarshal(info.Cluster, &cl) == nil && cl.Spec.EncryptionConfig.AutoLockManagers {
		res, err := c.Read(cmdrun.Cmd{Argv: []string{"swarm", "unlock-key", "--quiet"}})
		if err != nil {
			return err
		}
		secretOutput("unlockKey", strings.TrimSpace(res.Stdout))
	}
	return nil
}

// redact is the cluster facts JSON, compact, with what can hold a credential hidden (see clean); "" when
// it is not JSON.
func redact(raw []byte) string {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	clean(v)
	b, _ := json.Marshal(v)
	return string(b)
}

// sensitive says whether a key or value names a password, token, secret, key or auth.
func sensitive(k, v string) bool {
	s := strings.ToLower(k + "=" + v)
	for _, w := range []string{"pass", "secret", "token", "key", "cred", "auth"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}

var userinfoRe = regexp.MustCompile(`://[^/\s]*@`)

// userinfo says whether s holds a URL with a user (and maybe a password) before its host.
func userinfo(s string) bool { return userinfoRe.MatchString(s) }

// clean hides, anywhere in v: every driver option value (Options and DriverOpts mappings: the default
// log driver's, an external CA's), every Env value, every word of Args, Command and Healthcheck Test but a
// first one that is a plain program name, label values that look like credentials or hold a URL user;
// and it drops the user and query of every other URL. The same rule as the other Docker tasks' outputs.
func clean(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			m, isMap := c.(map[string]any)
			l, isList := c.([]any)
			switch {
			case isMap && (k == "Options" || k == "DriverOpts"):
				for mk := range m {
					m[mk] = "(hidden)"
				}
			case isMap && k == "Labels":
				for mk, mv := range m {
					if s := fmt.Sprint(mv); sensitive(mk, s) || userinfo(s) {
						m[mk] = "(hidden)"
					} else {
						m[mk] = cleanURL(mv)
					}
				}
			case isList && k == "Env":
				for i, e := range l {
					name, _, _ := strings.Cut(fmt.Sprint(e), "=")
					l[i] = name + "=(hidden)"
				}
			case isList && (k == "Args" || k == "Command" || k == "Test"):
				for i, w := range l {
					if s := fmt.Sprint(w); i > 0 || strings.HasPrefix(s, "-") || sensitive(s, "") || userinfo(s) {
						l[i] = "(hidden)"
					}
				}
			default:
				x[k] = cleanURL(c)
			}
		}
	case []any:
		for i, c := range x {
			x[i] = cleanURL(c)
		}
	}
}

// cleanURL is c without the user and query of a URL it is; any other value is cleaned in place.
func cleanURL(c any) any {
	s, ok := c.(string)
	if !ok {
		clean(c)
		return c
	}
	if !strings.Contains(s, "://") {
		return s
	}
	u, err := url.Parse(s)
	if err != nil {
		if userinfo(s) {
			return "(hidden)"
		}
		return s
	}
	if u.User == nil && u.RawQuery == "" && !u.ForceQuery {
		return s
	}
	u.User, u.RawQuery, u.ForceQuery = nil, "", false
	return u.String()
}

// secretOutput masks v and sets it as a secret output.
func secretOutput(name, v string) {
	docker.Secret(v)
	fmt.Fprintf(task.Out, "##mz[task.setvariable variable=%s;isOutput=true;isSecret=true]%s\n", name, task.Escape(v))
}

// describe lists the spec settings as text lines for the diff: cl's values, overridden by the inputs.
func describe(in inputs, cl *cluster) string {
	s := ""
	for _, st := range settings {
		v, ok := in.ints[st.input]
		if !ok && cl != nil {
			v, ok = st.get(cl), true
		}
		if ok {
			s += st.input + " " + strconv.FormatInt(v, 10) + "\n"
		}
	}
	if in.autolockSet {
		s += "autolockManagers " + strconv.FormatBool(in.autolock) + "\n"
	} else if cl != nil {
		s += "autolockManagers " + strconv.FormatBool(cl.Spec.EncryptionConfig.AutoLockManagers) + "\n"
	}
	return s
}
