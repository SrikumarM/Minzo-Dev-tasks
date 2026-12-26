// SPDX-License-Identifier: Apache-2.0

// KubeDrain drains, cordons or uncordons a Kubernetes node with kubectl, only when the node is not
// that way already.
package main

import (
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var nodeName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)

const maxSeconds = 31536000 // a year

type node struct {
	Spec struct {
		Unschedulable bool `json:"unschedulable"`
	} `json:"spec"`
}

// seconds reads a whole number of seconds; set is false when the input is empty.
func seconds(name string) (n int, set bool, err error) {
	if task.Input(name) == "" {
		return 0, false, nil
	}
	n, err = task.Int(name, 0)
	if err == nil && (n < 0 || n > maxSeconds) {
		err = fmt.Errorf("the input %s %d must be 0 to %d seconds", name, n, maxSeconds)
	}
	return n, true, err
}

// run does the task; exec nil is the real kubectl.
func run(r *task.Run, exec kube.ExecFunc) error {
	name, err := task.Required("name")
	if err != nil {
		return err
	}
	if !nodeName.MatchString(name) {
		return fmt.Errorf("the input name %q is not a node name: lower-case letters, digits, - and ., at most 253", name)
	}
	state, err := task.Choice("state", "drain", "cordon", "uncordon")
	if err != nil {
		return err
	}
	if state == "" {
		state = "drain"
	}
	args := []string{"drain", name}
	for _, b := range []struct{ input, flag string }{{"force", "--force"}, {"ignoreDaemonsets", "--ignore-daemonsets"},
		{"deleteEmptydirData", "--delete-emptydir-data"}, {"disableEviction", "--disable-eviction"}} {
		v, _, err := task.Bool(b.input)
		if err != nil {
			return err
		}
		if v {
			args = append(args, b.flag)
		}
	}
	if n, set, err := seconds("terminateGracePeriod"); err != nil {
		return err
	} else if set {
		args = append(args, "--grace-period="+strconv.Itoa(n))
	}
	if n, set, err := seconds("waitTimeout"); err != nil {
		return err
	} else if set {
		args = append(args, "--timeout="+strconv.Itoa(n)+"s")
	}
	// One selector per line: a comma belongs to the selector (env in (a,b)), and the lines must all match.
	var sels []string
	for _, s := range strings.Split(os.Getenv("INPUT_PODSELECTORS"), "\n") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, "-") || strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return fmt.Errorf("the input podSelectors line %q starts with - or holds a control character", s)
		}
		sels = append(sels, s)
	}
	if len(sels) > 0 {
		args = append(args, "--pod-selector="+strings.Join(sels, ","))
	}

	c, err := kube.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	n, found, err := kube.Get[node](c, "node", name)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("the node %s was not found", name)
	}
	cordoned := n.Spec.Unschedulable
	var result string
	switch {
	case state == "cordon" && cordoned, state == "uncordon" && !cordoned:
		result = "node " + name + " is already " + state + "ed"
	case state != "drain":
		if _, err := c.KubectlRun(r, state+" node "+name, cmdrun.Cmd{Argv: []string{state, name}}); err != nil {
			return err
		}
		result = "node " + name + " " + state + "ed"
		if r.CheckOnly { // nothing ran
			result = "node " + name + " would be " + state + "ed"
		}
	default:
		// kubectl's own dry run picks the pods and fails on the ones it cannot remove, before the node is cordoned.
		res, err := c.Kubectl(cmdrun.Cmd{Argv: append(append([]string{}, args...), "--dry-run=client")})
		if err != nil {
			return err
		}
		pods := 0
		for _, line := range strings.Split(res.Stdout, "\n") {
			// Every line but the node's own is counted as a pod, so new wording drains once more, never less.
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "node/") {
				pods++
			}
		}
		if cordoned && pods == 0 {
			result = "node " + name + " is already drained"
			break
		}
		if _, err := c.KubectlRun(r, fmt.Sprintf("drain node %s (%d pods to remove)", name, pods), cmdrun.Cmd{Argv: args}); err != nil {
			return err
		}
		result = fmt.Sprintf("node %s drained, %d pods removed", name, pods)
		if r.CheckOnly {
			result = fmt.Sprintf("node %s would be drained, %d pods to remove", name, pods)
		}
	}
	task.SetOutput("result", result)
	return nil
}
