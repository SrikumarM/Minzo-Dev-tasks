// SPDX-License-Identifier: Apache-2.0

// KubeTaint adds or removes taints on a Kubernetes node with kubectl, changing only those that differ.
package main

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	nodeName  = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	keyPrefix = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	keyName   = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
	value     = regexp.MustCompile(`^([A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?)?$`)
	effects   = []string{"NoSchedule", "PreferNoSchedule", "NoExecute"}
)

// taint is one node taint as the API has it.
type taint struct {
	Key       string `json:"key"`
	Value     string `json:"value,omitempty"`
	Effect    string `json:"effect"`
	TimeAdded string `json:"timeAdded,omitempty"`
}

func (t taint) String() string {
	s := t.Key
	if t.Value != "" {
		s += "=" + t.Value
	}
	if t.Effect != "" {
		s += ":" + t.Effect
	}
	return s
}

type node struct {
	Metadata struct {
		ResourceVersion string `json:"resourceVersion"`
	} `json:"metadata"`
	Spec struct {
		Taints []taint `json:"taints"`
	} `json:"spec"`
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
	state, err := task.Choice("state", "present", "absent")
	if err != nil {
		return err
	}
	if state == "" {
		state = "present"
	}
	replace, _, err := task.Bool("replace")
	if err != nil {
		return err
	}
	if _, err := task.Required("taints"); err != nil {
		return err
	}
	want, err := parseTaints(state == "present")
	if err != nil {
		return err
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
	cur := n.Spec.Taints
	next := append([]taint{}, cur...)
	var what []string
	if state == "present" {
		for _, w := range want {
			i := indexOf(next, w)
			switch {
			case i < 0:
				next = append(next, w)
				what = append(what, "add "+w.String())
			case next[i].Value == w.Value:
			case !replace:
				return fmt.Errorf("the node %s has the taint %s, not %s: set replace to true to change its value", name, next[i], w)
			default:
				what = append(what, "change "+next[i].String()+" to "+w.String())
				next[i].Value = w.Value
			}
		}
	} else {
		kept := next[:0:0]
		for _, t := range next {
			if m := matches(t, want); m {
				what = append(what, "remove "+t.String())
			} else {
				kept = append(kept, t)
			}
		}
		next = kept
	}
	if len(what) > 0 {
		// The test of resourceVersion makes the patch fail, not overwrite, when the node changed since the read.
		patch, _ := json.Marshal([]map[string]any{
			{"op": "test", "path": "/metadata/resourceVersion", "value": n.Metadata.ResourceVersion},
			{"op": "add", "path": "/spec/taints", "value": next},
		})
		_, err = c.KubectlRun(r, "taints of node "+name+": "+strings.Join(what, ", "),
			cmdrun.Cmd{Argv: []string{"patch", "node", name, "--type=json", "--patch=" + string(patch)}})
		if err != nil {
			return err
		}
	}
	out, _ := json.Marshal(next)
	if next == nil {
		out = []byte("[]")
	}
	task.SetOutput("taints", string(out))
	return nil
}

// indexOf finds the taint with w's key and effect.
func indexOf(ts []taint, w taint) int {
	for i, t := range ts {
		if t.Key == w.Key && t.Effect == w.Effect {
			return i
		}
	}
	return -1
}

// matches says whether t is one to remove: same key, and the value and effect when given.
func matches(t taint, want []taint) bool {
	for _, w := range want {
		if t.Key == w.Key && (w.Effect == "" || w.Effect == t.Effect) && (w.Value == "" || w.Value == t.Value) {
			return true
		}
	}
	return false
}

// parseTaints reads the taints input: key[=value][:Effect] per line.
func parseTaints(needEffect bool) ([]taint, error) {
	var ts []taint
	for n, line := range strings.Split(task.Input("taints"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Only the part before the first =: an entry's value is not shown.
		shown, _, _ := strings.Cut(line, "=")
		bad := func(why string) error { return fmt.Errorf("the input taints line %d %q: %s", n+1, shown, why) }
		rest, effect, hasEffect := strings.Cut(line, ":")
		key, val, _ := strings.Cut(rest, "=")
		var t taint
		if hasEffect {
			for _, e := range effects {
				if strings.EqualFold(e, effect) {
					t.Effect = e
				}
			}
			if t.Effect == "" {
				return nil, bad("the effect must be NoSchedule, PreferNoSchedule or NoExecute")
			}
		} else if needEffect {
			return nil, bad("needs an effect, as key=value:NoSchedule")
		}
		prefix, base, slash := strings.Cut(key, "/")
		if !slash {
			prefix, base = "", key
		}
		if !keyName.MatchString(base) || slash && !keyPrefix.MatchString(prefix) {
			return nil, bad("the key must be a name of letters, digits, - _ ., with an optional DNS prefix and /")
		}
		if !value.MatchString(val) {
			return nil, bad("the value must be at most 63 letters, digits, - _ ., starting and ending with a letter or digit")
		}
		t.Key, t.Value = key, val
		if needEffect && indexOf(ts, t) >= 0 {
			return nil, bad("the key and effect are given twice")
		}
		ts = append(ts, t)
	}
	return ts, nil
}
