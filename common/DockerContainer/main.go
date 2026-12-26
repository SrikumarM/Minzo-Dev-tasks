// SPDX-License-Identifier: Apache-2.0

// DockerContainer creates, updates, recreates, starts, stops and removes a Docker container through the
// docker CLI, comparing every option given with the container that exists.
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/textdiff"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

// sleep waits between state reads (removal and health waits); tests replace it.
var sleep = time.Sleep

// inspect reads one object as decoded JSON (numbers kept as written); found is false when it is missing.
func inspect(c *docker.Client, object, name string) (map[string]any, bool, error) {
	raw, found, err := docker.Inspect[json.RawMessage](c, object, name)
	if err != nil || !found {
		return nil, false, err
	}
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		return nil, false, fmt.Errorf("read the %s %s: %w", object, name, err)
	}
	return m, true, nil
}

// container reads the container named name. Docker also matches an ID prefix, so the name must match.
func container(c *docker.Client, name string) (map[string]any, bool, error) {
	m, found, err := inspect(c, "container", name)
	if found && text(m["Name"]) != "/"+name {
		return nil, false, nil
	}
	return m, found, err
}

func cmd(args ...string) cmdrun.Cmd { return cmdrun.Cmd{Argv: args} }

// run does the task; exec nil is the real docker CLI.
func run(r *task.Run, exec docker.ExecFunc) error {
	s, err := read()
	if err != nil {
		return err
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	task.SetOutput("status", "")
	cur, found, err := container(c, s.name)
	if err != nil {
		return err
	}
	st := &view{c: cur}
	before := ""
	if found {
		before = s.describe(st, text(at(cur, "State.Status")), text(at(cur, "Config.Image")), false)
	}
	running := found && at(cur, "State.Running") == true
	if s.state == "absent" {
		if found {
			if err := s.remove(c, r, s.name, running, at(cur, "HostConfig.AutoRemove") == true); err != nil {
				return err
			}
		}
		s.logDiff(before, "")
		task.SetOutput("container", "")
		return nil
	}

	// The image: read it, pull it as the pull input says.
	var img map[string]any
	imgKnown := true
	if s.image != "" {
		if img, imgKnown, err = s.pullImage(c, r); err != nil {
			return err
		}
	} else if !found {
		return fmt.Errorf("the input image is required to create the container %s", s.name)
	}
	if found {
		if st.cim, _, err = inspect(c, "image", text(cur["Image"])); err != nil {
			return err
		}
	}
	st.img = img
	// image=ignore keeps the container on its own image, so that image's env, labels and ports count.
	if (s.imageCurrent || s.mode("image") == "ignore") && found || img == nil {
		st.img = st.cim
	}
	if err := s.checkImageLabels(st); err != nil {
		return err
	}
	if found {
		if err := s.readPeers(c, st); err != nil {
			return err
		}
	}

	// Compare: what differs is updated in place where docker update can, else the container is recreated.
	var reasons, updated []string
	var update []string
	var netOps []netOp
	if found {
		if s.recreate {
			reasons = append(reasons, "recreate is true")
		}
		if s.image != "" && s.mode("image") != "ignore" {
			switch {
			case !imgKnown:
				reasons = append(reasons, "the image would be pulled")
			case text(img["Id"]) != text(cur["Image"]):
				reasons = append(reasons, "image "+s.image+" is a different image")
			case !s.nameIgnore && normImage(text(at(cur, "Config.Image"))) != normImage(s.image):
				reasons = append(reasons, "image name "+text(at(cur, "Config.Image"))+", not "+s.image)
			}
		}
		for _, it := range s.items {
			if !it.differs(st, s.mode(it.key)) {
				continue
			}
			if it.update != nil && !cpuConflict(it.key, cur) {
				update, updated = append(update, it.update...), append(updated, it.key)
			} else if !slices.Contains(reasons, it.key) {
				reasons = append(reasons, it.key)
			}
		}
		var recreateNets bool
		netOps, recreateNets = s.networkOps(cur)
		if recreateNets {
			reasons = append(reasons, "networks")
		}
	}

	if !found || len(reasons) > 0 || len(netOps) > 0 {
		if err := s.checkNetworks(c); err != nil {
			return err
		}
	}
	created, wasRunning := false, running
	// gone says, in a start error after a recreate, that the old container is no longer there to fall back to.
	gone := func(err error) error {
		if err != nil && found && created {
			return fmt.Errorf("%w (the old container %s was removed when it was created again)", err, s.name)
		}
		return err
	}
	if !found || len(reasons) > 0 {
		image := s.image
		if image == "" {
			image = text(cur["Image"])
		}
		if found {
			task.Log("The container %s differs: %s", s.name, strings.Join(reasons, ", "))
			if err := s.replace(c, r, image, running, at(cur, "HostConfig.AutoRemove") == true); err != nil {
				return err
			}
		} else if err := s.createAndConnect(c, r, image, false); err != nil {
			return err
		}
		created, running = true, false
	} else {
		update = s.swapWithMemory(cur, updated, update)
		if len(update) > 0 {
			if _, err := c.Run(r, fmt.Sprintf("update the container %s (%s)", s.name, strings.Join(updated, ", ")),
				cmd(append(append([]string{"update"}, update...), "--", s.name)...)); err != nil {
				return err
			}
		}
		for _, op := range netOps {
			if err := op(c, r); err != nil {
				return err
			}
		}
	}

	// The run state.
	paused := !created && at(cur, "State.Paused") == true
	status := ""
	switch {
	case s.state == "started" && !s.detach:
		if status, err = s.attach(c, r, gone); err != nil {
			return err
		}
		running = false
	case (s.state == "started" || s.state == "healthy") && !running:
		if _, err := c.Run(r, "start the container "+s.name, cmd("start", "--", s.name)); err != nil {
			return gone(err)
		}
		running = true
	case s.state == "started" || s.state == "healthy":
		if s.restart && !paused {
			args := []string{"restart"}
			if s.stopTimeout != "" {
				args = append(args, "--time="+s.stopTimeout)
			}
			if _, err := c.Run(r, "restart the container "+s.name, cmd(append(args, "--", s.name)...)); err != nil {
				return err
			}
		}
	case s.state == "stopped" && running:
		if err := s.stop(c, r, s.name); err != nil {
			return err
		}
		running = false
	case s.state == "present" && created && wasRunning:
		if _, err := c.Run(r, "start the container "+s.name+" again", cmd("start", "--", s.name)); err != nil {
			return gone(err)
		}
		running = true
	}
	if s.paused != nil && running {
		switch {
		case *s.paused && !paused:
			_, err = c.Run(r, "pause the container "+s.name, cmd("pause", "--", s.name))
		case !*s.paused && paused:
			_, err = c.Run(r, "unpause the container "+s.name, cmd("unpause", "--", s.name))
		}
		if err != nil {
			return err
		}
	}
	if s.state == "healthy" && !r.CheckOnly {
		if err := s.waitHealthy(c); err != nil {
			return err
		}
	}

	// The diff: nothing changed, the container as it is now, or (checkOnly) the wanted options.
	after := before
	switch {
	case r.Changed && r.CheckOnly:
		after = s.describe(st, s.state, s.image, true)
	case r.Changed:
		if cur, found, err = container(c, s.name); err != nil {
			return err
		}
		after = ""
		if found {
			after = s.describe(&view{c: cur}, text(at(cur, "State.Status")), text(at(cur, "Config.Image")), false)
		}
	}
	s.logDiff(before, after)
	task.SetOutput("status", status)
	return setContainer(cur, found)
}

// pullImage reads the image and pulls it as the pull input says. known is false in a checkOnly run that
// would pull a missing image: its ID is not known yet.
func (s *spec) pullImage(c *docker.Client, r *task.Run) (img map[string]any, known bool, err error) {
	img, have, err := inspect(c, "image", s.image)
	if err != nil {
		return nil, false, err
	}
	if have && s.platform != "" && !platformIs(img, s.platform) {
		task.Log("The image %s on the agent is not for %s", s.image, s.platform)
		have = false
	}
	pull := []string{"pull"}
	if s.platform != "" {
		pull = append(pull, "--platform="+s.platform)
	}
	pull = append(pull, "--", s.image)
	switch {
	case !have && s.pull == "never" && img != nil:
		return nil, false, fmt.Errorf("the image %s on the agent is for %s, not %s, and pull is never", s.image,
			strings.Trim(text(img["Os"])+"/"+text(img["Architecture"])+"/"+text(img["Variant"]), "/"), s.platform)
	case !have && s.pull == "never":
		return nil, false, fmt.Errorf("the image %s is not on the agent and pull is never", s.image)
	case !have:
		if _, err := c.Run(r, "pull the image "+s.image, cmd(pull...)); err != nil || r.CheckOnly {
			return nil, false, err
		}
		if img, have, err = inspect(c, "image", s.image); err == nil && !have {
			err = fmt.Errorf("the image %s is still not on the agent after the pull", s.image)
		}
		return img, true, err
	case s.pull == "always" && r.CheckOnly:
		if s.pullCheckAlways {
			_ = r.Change("pull the image "+s.image+" (a newer one may be there)", nil)
		}
		return img, true, nil
	case s.pull == "always":
		// A pull that finds the same image changes nothing, so it is a read; a new image ID is a change.
		if _, err := c.Read(cmd(pull...)); err != nil {
			return nil, false, err
		}
		was := text(img["Id"])
		if img, have, err = inspect(c, "image", s.image); err == nil && !have {
			err = fmt.Errorf("the image %s is not on the agent after the pull", s.image)
		}
		if err == nil && text(img["Id"]) != was {
			r.Changed = true
			task.Log("Pulled a newer image %s", s.image)
		}
		return img, true, err
	}
	return img, true, nil
}

// checkImageLabels fails, with imageLabelMismatch fail, when the image has labels that labels does not give.
func (s *spec) checkImageLabels(st *view) error {
	if !s.labelFail || st.img == nil || s.mode("labels") != "strict" {
		return nil
	}
	var want map[string]string
	for _, it := range s.items {
		if it.key == "labels" {
			want = it.want.(map[string]string)
		}
	}
	var extra []string
	for k := range textMap(at(st.img, "Config.Labels")) {
		if _, ok := want[k]; !ok {
			extra = append(extra, k)
		}
	}
	if len(extra) > 0 {
		slices.Sort(extra)
		return fmt.Errorf("the image has labels the input labels does not give (%s) and imageLabelMismatch is fail", strings.Join(extra, ", "))
	}
	return nil
}

func normImage(s string) string {
	if !strings.Contains(s, "@") && !strings.Contains(s[strings.LastIndex(s, "/")+1:], ":") && !strings.HasPrefix(s, "sha256:") {
		s += ":latest"
	}
	return strings.TrimPrefix(strings.TrimPrefix(s, "docker.io/"), "library/")
}

// create runs docker create with every option given. The env file is written only when it runs.
func (s *spec) create(c *docker.Client, r *task.Run, image string, again bool) error {
	// --pull=never: the task pulls (or refuses to) itself, as the pull input says.
	args := []string{"create", "--name=" + s.name, "--pull=never"}
	if s.platform != "" {
		args = append(args, "--platform="+s.platform)
	}
	for _, it := range s.items {
		args = append(args, it.flags...)
	}
	if s.createNet != "" {
		args = append(args, "--network="+s.createNet)
	}
	for _, n := range s.nets {
		if netFlag(n) == s.createNet {
			for _, l := range n.links {
				args = append(args, "--link="+l)
			}
		}
	}
	if s.entrypoint != "" {
		args = append(args, "--entrypoint="+s.entrypoint)
	}
	if s.env != nil {
		file := "(env file)"
		if !r.CheckOnly {
			var err error
			if file, err = c.TempFile("env", envFileText(s.env)); err != nil {
				return err
			}
		}
		args = append(args, "--env-file="+file)
	}
	args = append(append(args, "--", image), s.args...)
	if !r.CheckOnly { // networks too: the others are connected right after
		s.warnArgv(slices.Sorted(maps.Keys(s.argv))...)
	}
	what := "create the container " + s.name
	if again {
		what += " again"
	}
	_, err := c.Run(r, what, cmd(args...))
	return err
}

// createAndConnect creates the container and connects it to the networks after the first.
func (s *spec) createAndConnect(c *docker.Client, r *task.Run, image string, again bool) error {
	if err := s.create(c, r, image, again); err != nil {
		return err
	}
	for _, n := range s.connect {
		if err := s.connectNet(c, r, n); err != nil {
			return err
		}
	}
	return nil
}

// replace creates the container again. A real run first renames the old one aside and removes it only once
// the new one is created and connected, so a create that fails (a bad option) or an old container that
// cannot be removed puts the old one back. Missing networks fail before this (checkNetworks).
// shortcut: a start that fails after this (a port another container holds) cannot bring the old one back,
// and the error says it was removed. Keeping it stopped until the new one runs (stop old, start new, then
// remove old, or remove new and restart old) would; upgrade when failed starts after a recreate matter.
func (s *spec) replace(c *docker.Client, r *task.Run, image string, running, autoRemove bool) error {
	if r.CheckOnly {
		if err := s.remove(c, r, s.name, running, autoRemove); err != nil {
			return err
		}
		return s.createAndConnect(c, r, image, true)
	}
	old := s.name + "-mz-old"
	if _, err := c.Run(r, "rename the container "+s.name+" to "+old, cmd("rename", "--", s.name, old)); err != nil {
		return err
	}
	err := s.createAndConnect(c, r, image, true)
	if err == nil {
		if err = s.remove(c, r, old, running, autoRemove); err == nil {
			return nil
		}
		if _, found, ierr := container(c, old); ierr != nil || !found {
			return err // the old one is gone: keep the new one
		}
	}
	// The new container never started: its anonymous volumes go with it.
	if _, found, ierr := container(c, s.name); ierr == nil && found {
		_, _ = c.Run(r, "remove the new container "+s.name, cmd("rm", "--force", "--volumes", "--", s.name))
	}
	if _, rerr := c.Run(r, "rename the container "+old+" back to "+s.name, cmd("rename", "--", old, s.name)); rerr != nil {
		return fmt.Errorf("%w; the old container is still there as %s", err, old)
	}
	return err
}

// stop stops the container name, or kills it with forceKill.
func (s *spec) stop(c *docker.Client, r *task.Run, name string) error {
	args := []string{"stop"}
	what := "stop the container " + name
	if s.forceKill {
		args, what = []string{"kill"}, "kill the container "+name
		if s.killSignal != "" {
			args = append(args, "--signal="+s.killSignal)
		}
	} else if s.stopTimeout != "" {
		args = append(args, "--time="+s.stopTimeout)
	}
	_, err := c.Run(r, what, cmd(append(args, "--", name)...))
	return err
}

// remove stops and removes the container name, then waits until it is gone.
func (s *spec) remove(c *docker.Client, r *task.Run, name string, running, autoRemove bool) error {
	if running {
		if err := s.stop(c, r, name); err != nil {
			return err
		}
	}
	// --force: a container sent another kill signal may still be running.
	args := []string{"rm", "--force"}
	if !s.keepVolumes {
		args = append(args, "--volumes")
	}
	res, err := c.Run(r, "remove the container "+name, cmd(append(args, "--", name)...))
	if e := strings.ToLower(res.Stderr); err != nil && !(autoRemove && (strings.Contains(e, "no such container") || strings.Contains(e, "already in progress"))) {
		return err
	}
	if r.CheckOnly {
		return nil
	}
	for i := 0; ; i++ {
		_, found, err := container(c, name)
		if err != nil || !found {
			return err
		}
		if time.Duration(i)*time.Second >= s.removalWait {
			return fmt.Errorf("the container %s was still there %s after its removal", name, s.removalWait)
		}
		sleep(time.Second)
	}
}

// attach starts the container, waits for it to end (detach false) and returns its exit code. gone adds to the
// error of a container that never ran that a recreate removed the old one.
func (s *spec) attach(c *docker.Client, r *task.Run, gone func(error) error) (string, error) {
	start := cmd("start", "--attach", "--", s.name)
	what := "start the container " + s.name + " and wait for it to end"
	var res cmdrun.Result
	var err error
	if s.outputLogs {
		res, err = c.Run(r, what, start)
	} else {
		res, err = c.RunQuiet(r, what, start)
	}
	if r.CheckOnly {
		return "", nil
	}
	if err != nil && res.RC <= 0 {
		return "", err
	}
	code := strconv.Itoa(res.RC)
	cur, found, ierr := container(c, s.name)
	if ierr != nil {
		return "", ierr
	}
	why := ""
	if found {
		code = text(at(cur, "State.ExitCode"))
		if e := text(at(cur, "State.Error")); e != "" {
			why = ": " + e
		}
	}
	if !found || text(at(cur, "State.Status")) != "created" { // it ran: its exit says nothing of the old one
		gone = func(err error) error { return err }
	}
	if code == "0" && err != nil {
		return "", gone(err) // the CLI failed (a lost connection) while the container ran on or ended well
	}
	if s.cleanup && found {
		if err := s.remove(c, r, s.name, false, at(cur, "HostConfig.AutoRemove") == true); err != nil {
			return code, err
		}
	}
	if code != "0" {
		task.SetOutput("status", code)
		return code, gone(fmt.Errorf("the container %s ended with exit code %s%s", s.name, code, why))
	}
	return code, nil
}

// waitHealthy waits until the container's health check says healthy.
func (s *spec) waitHealthy(c *docker.Client) error {
	for i := 0; ; i++ {
		cur, found, err := container(c, s.name)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the container %s is gone", s.name)
		}
		h := text(at(cur, "State.Health.Status"))
		switch {
		case at(cur, "State.Running") != true:
			return fmt.Errorf("the container %s stopped before it was healthy", s.name)
		case h == "":
			task.Log("The container %s has no health check, so it counts as healthy once it runs", s.name)
			return nil
		case h == "healthy":
			return nil
		case time.Duration(i)*time.Second >= s.healthyWait:
			return fmt.Errorf("the container %s was not healthy within %s (its health is %s)", s.name, s.healthyWait, h)
		}
		sleep(time.Second)
	}
}

// checkNetworks fails when a network that networkMode or networks names does not exist: docker create takes
// it all the same and only the start fails, after a recreate has removed the old container.
func (s *spec) checkNetworks(c *docker.Client) error {
	names := map[string]string{} // network -> the input that names it
	// Exact: Docker takes Bridge or Host as a network name, not as the built-in mode.
	if m := s.networkMode; m != "" && !slices.Contains([]string{"bridge", "host", "none", "default"}, m) && !strings.HasPrefix(m, "container:") {
		names[s.networkMode] = "networkMode"
	}
	for _, n := range s.nets {
		names[n.name] = "networks"
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if _, found, err := inspect(c, "network", name); err != nil || found {
			if err != nil {
				return err
			}
			continue
		}
		// A swarm worker sees an attachable overlay network only once a container there uses it, yet can join it.
		res, err := c.Read(cmd("info", "--format={{.Swarm.LocalNodeState}} {{.Swarm.ControlAvailable}}"))
		if err == nil && strings.TrimSpace(res.Stdout) == "active false" {
			task.Warning(fmt.Sprintf("The network %s in the input %s is not on this swarm worker; it counts as a swarm overlay network", name, names[name]))
			continue
		}
		return fmt.Errorf("the network %s in the input %s does not exist", name, names[name])
	}
	return nil
}

// netOp is one network change on an existing container.
type netOp func(c *docker.Client, r *task.Run) error

// networkOps lists the network changes an existing container needs; recreate is true when one can only
// be made by creating the container again (a MAC address on its first network).
func (s *spec) networkOps(cur map[string]any) (ops []netOp, recreate bool) {
	mode := s.mode("networks")
	if mode == "ignore" || len(s.nets) == 0 {
		return nil, false
	}
	nets, _ := at(cur, "NetworkSettings.Networks").(map[string]any)
	hostLinks := pathList("HostConfig.Links", normLink)(&view{c: cur}).([]string)
	want := map[string]bool{}
	for _, n := range s.nets {
		want[n.name] = true
	}
	if mode == "strict" {
		for _, name := range slices.Sorted(maps.Keys(nets)) {
			if !want[name] && name != s.networkMode {
				ops = append(ops, s.disconnect(name))
			}
		}
	}
	for _, n := range s.nets {
		ep, ok := nets[n.name].(map[string]any)
		switch {
		case !ok:
			if n.mac != "" {
				return nil, true
			}
			ops = append(ops, func(c *docker.Client, r *task.Run) error { return s.connectNet(c, r, n) })
		case netDiffers(n, ep, hostLinks):
			if n.mac != "" {
				return nil, true
			}
			ops = append(ops, s.disconnect(n.name), func(c *docker.Client, r *task.Run) error { return s.connectNet(c, r, n) })
		}
	}
	return ops, false
}

func (s *spec) disconnect(name string) netOp {
	return func(c *docker.Client, r *task.Run) error {
		_, err := c.Run(r, "disconnect the container "+s.name+" from the network "+name, cmd("network", "disconnect", "--", name, s.name))
		return err
	}
}

func (s *spec) connectNet(c *docker.Client, r *task.Run, n netWant) error {
	args := []string{"network", "connect"}
	for _, a := range n.aliases {
		args = append(args, "--alias="+a)
	}
	if n.ipv4 != "" {
		args = append(args, "--ip="+n.ipv4)
	}
	if n.ipv6 != "" {
		args = append(args, "--ip6="+n.ipv6)
	}
	for _, l := range n.links {
		args = append(args, "--link="+l)
	}
	for _, k := range slices.Sorted(maps.Keys(n.driverOpts)) {
		args = append(args, "--driver-opt="+k+"="+n.driverOpts[k])
	}
	if n.gwPriority != "" {
		args = append(args, "--gw-priority="+n.gwPriority)
	}
	if !r.CheckOnly && len(n.driverOpts) > 0 {
		s.warnArgv("networks")
	}
	_, err := c.Run(r, "connect the container "+s.name+" to the network "+n.name, cmd(append(args, "--", n.name, s.name)...))
	return err
}

// netDiffers compares the settings given for a network with the container's endpoint on it.
func netDiffers(n netWant, ep map[string]any, hostLinks []string) bool {
	gw := text(ep["GwPriority"])
	if gw == "" {
		gw = "0"
	}
	if n.ipv4 != "" && text(at(ep, "IPAMConfig.IPv4Address")) != n.ipv4 ||
		n.ipv6 != "" && text(at(ep, "IPAMConfig.IPv6Address")) != n.ipv6 ||
		n.mac != "" && strings.ToLower(text(ep["MacAddress"])) != n.mac ||
		n.gwPriority != "" && gw != n.gwPriority {
		return true
	}
	aliases := set(append(textList(ep["Aliases"]), textList(ep["DNSNames"])...))
	for _, a := range n.aliases {
		if !aliases[a] {
			return true
		}
	}
	links := set(hostLinks)
	for _, l := range textList(ep["Links"]) {
		links[normLink(l)] = true
	}
	for _, l := range n.links {
		if !links[l] {
			return true
		}
	}
	opts := textMap(ep["DriverOpts"])
	for k, v := range n.driverOpts {
		if opts[k] != v {
			return true
		}
	}
	return false
}

// describe is the state, image and every option given, as lines for the diff: the container's values,
// or the wanted ones when want is true.
func (s *spec) describe(st *view, state, image string, want bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "state %s\n", state)
	if image != "" {
		fmt.Fprintf(&b, "image %s\n", image)
	}
	for _, it := range s.items {
		v := it.want
		if !want {
			v = it.shown(st)
		}
		b.WriteString(it.describe(v))
	}
	nets, _ := at(st.c, "NetworkSettings.Networks").(map[string]any)
	for _, n := range s.nets {
		if _, ok := nets[n.name]; ok || want {
			fmt.Fprintf(&b, "network %s\n", n.name)
		}
	}
	return b.String()
}

func (s *spec) logDiff(before, after string) {
	if s.showDiff {
		textdiff.Log("container "+s.name, []byte(before), []byte(after))
	}
}

// setContainer sets the container output: the inspect JSON with every env value hidden (any may be a
// secret), or the resultFile when it is too big for an output.
func setContainer(cur map[string]any, found bool) error {
	if !found {
		task.SetOutput("container", "")
		return nil
	}
	// Log, storage, volume and network driver options can hold credentials too, and so can command
	// arguments, health checks and their output, and labels.
	for _, p := range []string{"HostConfig.LogConfig.Config", "HostConfig.StorageOpt"} {
		stars(at(cur, p))
	}
	mounts, _ := at(cur, "HostConfig.Mounts").([]any)
	for _, m := range mounts {
		mm, _ := m.(map[string]any)
		stars(at(mm, "VolumeOptions.DriverConfig.Options"))
		hideLabels(at(mm, "VolumeOptions.Labels"))
	}
	nets, _ := at(cur, "NetworkSettings.Networks").(map[string]any)
	for _, ep := range nets {
		em, _ := ep.(map[string]any)
		stars(at(em, "DriverOpts"))
	}
	hideAfter(cur["Args"], 0) // Path is the program
	if cfg, ok := cur["Config"].(map[string]any); ok {
		var env []any
		for _, e := range textList(cfg["Env"]) {
			k, _, _ := strings.Cut(e, "=")
			env = append(env, k+"=(hidden)")
		}
		if env != nil {
			cfg["Env"] = env
		}
		ep, _ := cfg["Entrypoint"].([]any)
		hideAfter(ep, 1)
		if len(ep) > 0 {
			hideAfter(cfg["Cmd"], 0) // every word is an argument of the entrypoint
		} else {
			hideAfter(cfg["Cmd"], 1)
		}
		hideAfter(at(cfg, "Healthcheck.Test"), 1)
		hideLabels(cfg["Labels"])
	}
	runs, _ := at(cur, "State.Health.Log").([]any)
	for _, h := range runs {
		if hm, ok := h.(map[string]any); ok {
			hm["Output"] = "(hidden)"
		}
	}
	b, err := json.Marshal(cur)
	if err != nil {
		return fmt.Errorf("encode the container: %w", err)
	}
	if len(task.Escape(string(b))) <= infoout.JSONMax {
		task.SetOutput("container", string(b))
		return nil
	}
	task.SetOutput("container", "")
	return infoout.Write("container", cur, nil)
}

// platformIs says whether an image is for platform (os/arch[/variant]).
func platformIs(img map[string]any, platform string) bool {
	want := normPlatform(platform)
	p := []string{text(img["Os"]), text(img["Architecture"]), text(img["Variant"])}
	return normPlatform(strings.Join(p[:len(strings.Split(want, "/"))], "/")) == want
}

// cpuConflict says whether docker update refuses the change of key: Docker does not switch a container
// between cpus and cpuPeriod/cpuQuota in place ("Conflicting options"), so that takes a recreate.
func cpuConflict(key string, cur map[string]any) bool {
	set := func(path string) bool { n, _ := strconv.ParseInt(text(at(cur, path)), 10, 64); return n > 0 }
	switch key {
	case "cpus":
		return set("HostConfig.CpuPeriod") || set("HostConfig.CpuQuota")
	case "cpuPeriod", "cpuQuota":
		return set("HostConfig.NanoCpus")
	}
	return false
}

// readPeers reads the IDs of the containers whose namespaces networkMode, ipcMode and pidMode join: Docker
// keeps container:<id>, the inputs name the container.
func (s *spec) readPeers(c *docker.Client, st *view) error {
	for _, it := range s.items {
		w, _ := it.want.(string)
		name, ok := strings.CutPrefix(w, "container:")
		if !ok || (it.key != "networkMode" && it.key != "ipcMode" && it.key != "pidMode") {
			continue
		}
		p, found, err := inspect(c, "container", name)
		if err != nil {
			return err
		}
		if found {
			if st.peers == nil {
				st.peers = map[string]string{}
			}
			st.peers[text(p["Id"])] = name
		}
	}
	return nil
}

// swapWithMemory adds --memory-swap to an in-place memory change when memorySwap is not given: Docker refuses
// memory above the container's swap value (also 0, no limits, and -1), unless the update sets swap too. -1 stays
// -1; otherwise swap becomes twice the memory, as a new container would get.
func (s *spec) swapWithMemory(cur map[string]any, updated, update []string) []string {
	if !slices.Contains(updated, "memory") {
		return update
	}
	var mem string
	for _, it := range s.items {
		switch it.key {
		case "memorySwap":
			return update
		case "memory":
			mem = it.want.(string)
		}
	}
	n, _ := strconv.ParseInt(mem, 10, 64)
	if n <= 0 {
		return update
	}
	if text(at(cur, "HostConfig.MemorySwap")) == "-1" {
		return append(update, "--memory-swap=-1")
	}
	return append(update, "--memory-swap="+strconv.FormatInt(2*n, 10))
}

// stars replaces every value of a decoded JSON object with (hidden).
func stars(v any) {
	if m, ok := v.(map[string]any); ok {
		for k := range m {
			m[k] = "(hidden)"
		}
	}
}

// hideAfter replaces every element of a decoded JSON list from index n on with (hidden).
func hideAfter(v any, n int) {
	l, _ := v.([]any)
	for i := n; i < len(l); i++ {
		l[i] = "(hidden)"
	}
}

// hideLabels replaces the values of a decoded label object that look like a credential with (hidden).
func hideLabels(v any) {
	if m, ok := v.(map[string]any); ok {
		for k, x := range m {
			if sensitive(k, text(x)) {
				m[k] = "(hidden)"
			}
		}
	}
}
