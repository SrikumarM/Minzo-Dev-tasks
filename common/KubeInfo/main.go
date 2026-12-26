// SPDX-License-Identifier: Apache-2.0

// KubeInfo reads Kubernetes objects of one kind with kubectl, optionally waiting until they are ready, and
// changes nothing.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
	"minzo.dev/plugins/internal/yamlite"
)

func main() { infoout.Main(func() error { return run(nil) }) }

var (
	kindName   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,62}$`)
	apiVersion = regexp.MustCompile(`^([a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?/)?v[0-9]+((alpha|beta)[0-9]+)?$`)
	// Object names: DNS names, and the : and @ of RBAC names such as system:node.
	objName   = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.:@]{0,251}[A-Za-z0-9])?$`)
	namespace = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	labelSel  = regexp.MustCompile(`^[A-Za-z0-9!][A-Za-z0-9_./=!,() -]*$`)
	fieldSel  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_./=!,:-]*$`)

	// The clock, replaced in tests.
	now   = time.Now
	sleep = time.Sleep
)

// stdoutCap is what cmdrun keeps of kubectl's output; a result that long was cut.
const stdoutCap = 1 << 20

type condition struct{ Type, Status, Reason string }

// seg is one step of a hiddenFields path: a key, and the list index it names (-1 when not a number).
type seg struct {
	key   string
	index int
}

// run reads the objects; exec nil is the real kubectl.
func run(exec kube.ExecFunc) error {
	kind, err := task.Required("kind")
	if err != nil {
		return err
	}
	if !kindName.MatchString(kind) {
		return fmt.Errorf("the input kind %q is not a kind such as Pod or Deployment", kind)
	}
	version := task.Input("apiVersion")
	if version == "" {
		version = "v1"
	}
	if !apiVersion.MatchString(version) {
		return fmt.Errorf("the input apiVersion %q is not an API version such as v1 or apps/v1", version)
	}
	name, ns := task.Input("name"), task.Input("namespace")
	if name != "" && !objName.MatchString(name) {
		return fmt.Errorf("the input name %q is not an object name: letters, digits and - _ . : @, at most 253", name)
	}
	if ns != "" && !namespace.MatchString(ns) {
		return fmt.Errorf("the input namespace %q is not a namespace name: lower-case letters, digits and -, at most 63", ns)
	}
	labels, err := selectors("labelSelectors", labelSel)
	if err != nil {
		return err
	}
	fields, err := selectors("fieldSelectors", fieldSel)
	if err != nil {
		return err
	}
	var hidden [][]seg
	for _, l := range lines("hiddenFields") {
		p, err := parsePath(l)
		if err != nil {
			return fmt.Errorf("the input hiddenFields line %q: %v", l, err)
		}
		hidden = append(hidden, p)
	}
	metaOnly, _, err := task.Bool("metadataOnly")
	if err != nil {
		return err
	}
	wait, _, err := task.Bool("wait")
	if err != nil {
		return err
	}
	cond, err := parseCondition()
	if err != nil {
		return err
	}
	waitSleep, err := task.Int("waitSleep", 5)
	if err == nil && (waitSleep < 1 || waitSleep > 3600) {
		err = fmt.Errorf("the input waitSleep is %d: give 1 to 3600 seconds", waitSleep)
	}
	if err != nil {
		return err
	}
	waitTimeout, err := task.Int("waitTimeout", 120)
	if err == nil && (waitTimeout < 1 || waitTimeout > 86400) {
		err = fmt.Errorf("the input waitTimeout is %d: give 1 to 86400 seconds", waitTimeout)
	}
	if err != nil {
		return err
	}
	c, err := kube.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	group, ver, ok := strings.Cut(version, "/")
	if !ok {
		group, ver = "", version
	}
	// Kind.version.group, with a trailing dot for the core group. kubectl may still resolve a core-group
	// name to another group (Deployment.v1.), so fetch also checks the apiVersion of what comes back.
	argv := []string{"get", kind + "." + ver + "." + group}
	switch {
	case name != "" && (labels != "" || fields != ""):
		// kubectl takes no name with selectors: the name becomes a field selector.
		fields = strings.Trim(fields+",metadata.name="+name, ",")
	case name != "":
		argv = append(argv, name, "--ignore-not-found")
	}
	if ns != "" {
		argv = append(argv, "--namespace="+ns)
	} else if name == "" {
		argv = append(argv, "--all-namespaces")
	}
	if labels != "" {
		argv = append(argv, "--selector="+labels)
	}
	if fields != "" {
		argv = append(argv, "--field-selector="+fields)
	}
	argv = append(argv, "-o", "json")

	deadline := now().Add(time.Duration(waitTimeout) * time.Second)
	var items []any
	apiFound := true
	for {
		items, apiFound, err = fetch(c, argv, version)
		if err != nil {
			return err
		}
		if !wait {
			break
		}
		why := notReady(items, cond)
		if !apiFound { // its CRD may still be on the way
			why = "the cluster does not serve the kind " + kind + " in " + version
		}
		if why == "" {
			break
		}
		left := deadline.Sub(now())
		if left <= 0 {
			return fmt.Errorf("waited %d seconds: %s", waitTimeout, why)
		}
		task.Log("Waiting: %s", why)
		sleep(min(time.Duration(waitSleep)*time.Second, left))
	}

	for i, it := range items {
		hideCredentials(it) // by the object's kind, as the input may be written secrets or secret
		if metaOnly {
			m, _ := it.(map[string]any)
			it = map[string]any{"apiVersion": m["apiVersion"], "kind": m["kind"], "metadata": m["metadata"]}
		}
		for _, p := range hidden {
			it = hide(it, p)
		}
		items[i] = it
	}
	if items == nil {
		items = []any{}
	}
	return infoout.Write("KubeInfo", map[string]any{"apiFound": apiFound, "resources": items},
		map[string]string{"apiFound": strconv.FormatBool(apiFound), "count": strconv.Itoa(len(items))})
}

// fetch runs the get; apiFound is false when the cluster has no such kind in that API version.
func fetch(c *kube.Client, argv []string, version string) (items []any, apiFound bool, err error) {
	// KeepEnds: output cut at the cap is then exactly the cap long, never a few line breaks short.
	res, err := c.Kubectl(cmdrun.Cmd{Argv: argv, KeepEnds: true})
	if err != nil {
		if strings.Contains(res.Stderr, "doesn't have a resource type") || strings.Contains(res.Stderr, "no matches for kind") {
			return nil, false, nil
		}
		return nil, false, err
	}
	if len(res.Stdout) >= stdoutCap {
		return nil, true, errors.New("the result is over 1 MiB, more than this task can read: narrow it with namespace, labelSelectors or fieldSelectors")
	}
	if strings.TrimSpace(res.Stdout) == "" {
		return nil, true, nil // --ignore-not-found: no such object
	}
	d := json.NewDecoder(strings.NewReader(res.Stdout))
	d.UseNumber()
	var v map[string]any
	if err := d.Decode(&v); err != nil {
		return nil, true, fmt.Errorf("kubectl get gave no JSON object: %v", err)
	}
	items = []any{v}
	if list, ok := v["items"].([]any); ok && strings.HasSuffix(fmt.Sprint(v["kind"]), "List") {
		items = list
	}
	for _, it := range items {
		if av, _ := dig(it, "apiVersion").(string); av != "" && av != version {
			return nil, false, nil // kubectl found the kind in another API version than the one asked for
		}
	}
	return items, true, nil
}

// notReady says why the objects are not yet what wait waits for; empty when they are.
func notReady(items []any, cond *condition) string {
	if len(items) == 0 {
		return "no object matches yet"
	}
	for _, it := range items {
		m, _ := it.(map[string]any)
		id := fmt.Sprintf("%v %v", m["kind"], dig(m, "metadata", "name"))
		if cond != nil {
			if !hasCondition(m, cond) {
				why := fmt.Sprintf("%s has no condition %s=%s", id, cond.Type, cond.Status)
				if cond.Reason != "" {
					why += " with reason " + cond.Reason
				}
				return why
			}
			continue
		}
		if !ready(m) {
			return id + " is not ready"
		}
	}
	return ""
}

func hasCondition(m map[string]any, c *condition) bool {
	conds, _ := dig(m, "status", "conditions").([]any)
	for _, x := range conds {
		x, _ := x.(map[string]any)
		if x["type"] == c.Type && x["status"] == c.Status && (c.Reason == "" || x["reason"] == c.Reason) {
			return true
		}
	}
	return false
}

// ready is the default readiness of Deployments, DaemonSets and Pods; any other kind is ready once it exists.
func ready(m map[string]any) bool {
	gen := num(dig(m, "metadata", "generation"))
	switch m["kind"] {
	case "Deployment":
		want := int64(1)
		if r := dig(m, "spec", "replicas"); r != nil {
			want = num(r)
		}
		st := func(k string) int64 { return num(dig(m, "status", k)) }
		return st("observedGeneration") >= gen && st("replicas") == want && st("updatedReplicas") == want && st("availableReplicas") == want
	case "DaemonSet":
		st := func(k string) int64 { return num(dig(m, "status", k)) }
		want := st("desiredNumberScheduled")
		return dig(m, "status") != nil && st("observedGeneration") >= gen && st("numberReady") == want && st("updatedNumberScheduled") == want
	case "Pod":
		switch dig(m, "status", "phase") {
		case "Succeeded":
			return true
		case "Running":
			cs, _ := dig(m, "status", "containerStatuses").([]any)
			for _, c := range cs {
				if c, _ := c.(map[string]any); c["ready"] != true {
					return false
				}
			}
			return len(cs) > 0
		}
		return false
	}
	return true
}

func dig(v any, keys ...string) any {
	for _, k := range keys {
		m, ok := v.(map[string]any)
		if !ok {
			return nil
		}
		v = m[k]
	}
	return v
}

func num(v any) int64 {
	n, _ := v.(json.Number)
	i, _ := n.Int64()
	return i
}

// lastApplied is where kubectl keeps the applied object, values and all.
const lastApplied = "kubectl.kubernetes.io/last-applied-configuration"

// hideCredentials replaces with "(hidden)", keeping the key names, what can be a credential: of a Secret
// every data, stringData and annotation value (other tools keep their own copies of the data there); of a
// StorageClass every parameter value; of any object kubectl's last-applied annotation and what
// hideCommands hides. The agent masks the log but not output variables, so the values must not reach the
// json output or the result file.
func hideCredentials(it any) {
	a, _ := dig(it, "metadata", "annotations").(map[string]any)
	if _, ok := a[lastApplied]; ok {
		a[lastApplied] = "(hidden)"
	}
	switch dig(it, "kind") {
	case "Secret":
		hideValues(dig(it, "data"), dig(it, "stringData"), a)
	case "StorageClass":
		hideValues(dig(it, "parameters"))
	}
	hideCommands(it)
}

// hideValues replaces every value of the mappings with "(hidden)".
func hideValues(maps ...any) {
	for _, m := range maps {
		m, _ := m.(map[string]any)
		for key := range m {
			m[key] = "(hidden)"
		}
	}
}

// hideCommands hides, at any depth (containers, pod templates, probes, lifecycle hooks, volumes), env
// values, args, command items after the first, csi volumeAttributes and flexVolume options values, and the
// value after = of each mountOptions item (an SMB password=... can be one).
func hideCommands(v any) {
	switch x := v.(type) {
	case map[string]any:
		for k, c := range x {
			l, isList := c.([]any)
			switch {
			case (k == "csi" || k == "flexVolume") && !isList:
				hideValues(dig(c, "volumeAttributes"), dig(c, "options"))
				hideCommands(c)
			case k == "mountOptions" && isList:
				for j, o := range l {
					if s, ok := o.(string); ok {
						if key, _, ok := strings.Cut(s, "="); ok {
							l[j] = key + "=(hidden)"
						}
					}
				}
			case k == "env" && isList:
				for _, e := range l {
					if m, ok := e.(map[string]any); ok && m["value"] != nil {
						m["value"] = "(hidden)"
					}
				}
			case (k == "command" || k == "args") && isList:
				for j := range l {
					if j > 0 || k == "args" { // in Kubernetes args never starts with the program
						l[j] = "(hidden)"
					}
				}
			default:
				hideCommands(c)
			}
		}
	case []any:
		for _, c := range x {
			hideCommands(c)
		}
	}
}

// lines is a multiLine input's non-empty lines, trimmed.
func lines(name string) []string {
	var out []string
	for _, l := range strings.Split(task.Input(name), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// selectors joins a selector input's lines with commas; a line may itself hold commas, as in env in (a,b).
func selectors(name string, re *regexp.Regexp) (string, error) {
	ls := lines(name)
	for _, l := range ls {
		if !re.MatchString(l) {
			return "", fmt.Errorf("the input %s line %q is not a selector such as app=web or status.phase=Running", name, l)
		}
	}
	return strings.Join(ls, ","), nil
}

// parseCondition reads waitCondition: a mapping of type, status (True, False or Unknown) and reason, or a
// type alone. Nil when not given or its type is empty.
func parseCondition() (*condition, error) {
	in := task.Input("waitCondition")
	if in == "" {
		return nil, nil
	}
	bad := func(why string) error { return fmt.Errorf("the input waitCondition %s", why) }
	v, err := yamlite.Parse([]byte(in))
	if err != nil {
		var ye *yamlite.Error
		if errors.As(err, &ye) {
			return nil, bad(fmt.Sprintf("is not valid YAML (line %d)", ye.Line))
		}
		return nil, bad("is not valid YAML")
	}
	c := &condition{Status: "True"}
	switch v := v.(type) {
	case string:
		c.Type = v
	case map[string]any:
		for k, x := range v {
			if b, ok := x.(bool); ok && k == "status" {
				x = map[bool]string{true: "True", false: "False"}[b] // status: True unquoted is a YAML boolean
			}
			s, ok := x.(string)
			if !ok && x != nil {
				return nil, bad("needs text for " + k)
			}
			switch k {
			case "type":
				c.Type = s
			case "status":
				if s != "" {
					c.Status = s
				}
			case "reason":
				c.Reason = s
			default:
				return nil, bad("has the key " + strconv.Quote(k) + ": use type, status and reason")
			}
		}
	default:
		return nil, bad("must be a mapping of type, status and reason, such as {type: Ready, status: \"True\"}")
	}
	switch c.Status {
	case "True", "False", "Unknown":
	default:
		return nil, bad("status must be True, False or Unknown")
	}
	for _, s := range []string{c.Type, c.Reason} {
		if strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return nil, bad("holds a control character")
		}
	}
	if c.Type == "" {
		return nil, nil
	}
	return c, nil
}

// parsePath reads a field path such as spec.containers[0].env or metadata.annotations[example.com/key].
func parsePath(s string) ([]seg, error) {
	var p []seg
	for i := 0; i < len(s); {
		switch {
		case s[i] == '[':
			j := strings.IndexByte(s[i:], ']')
			if j < 2 {
				return nil, errors.New("a [ needs a key or index and a ]")
			}
			in := s[i+1 : i+j]
			sg := seg{key: in, index: -1} // [0] on a mapping is the key "0"
			if n, err := strconv.Atoi(in); err == nil && n >= 0 && in == strconv.Itoa(n) {
				sg.index = n
			}
			p = append(p, sg)
			i += j + 1
			if i < len(s) && s[i] != '.' && s[i] != '[' {
				return nil, errors.New("a ] must be followed by . or [")
			}
			if i < len(s) && s[i] == '.' {
				i++
				if i == len(s) {
					return nil, errors.New("the path ends with .")
				}
			}
		default:
			j := strings.IndexAny(s[i:], ".[")
			if j < 0 {
				j = len(s) - i
			}
			if j == 0 {
				return nil, errors.New("a field name is empty")
			}
			p = append(p, seg{key: s[i : i+j], index: -1})
			i += j
			if i < len(s) && s[i] == '.' {
				i++
				if i == len(s) {
					return nil, errors.New("the path ends with .")
				}
			}
		}
	}
	for _, x := range p {
		if strings.ContainsFunc(x.key, func(r rune) bool { return r < ' ' || r == 0x7f || r == ']' }) {
			return nil, errors.New("a field name holds a control character or ]")
		}
	}
	return p, nil
}

// hide returns v without the field at path p, when it is there.
func hide(v any, p []seg) any {
	if len(p) == 0 {
		return v
	}
	s := p[0]
	switch x := v.(type) {
	case map[string]any:
		c, ok := x[s.key]
		switch {
		case !ok:
		case len(p) == 1:
			delete(x, s.key)
		default:
			x[s.key] = hide(c, p[1:])
		}
	case []any:
		if s.index < 0 || s.index >= len(x) {
			return v
		}
		if len(p) == 1 {
			return append(x[:s.index:s.index], x[s.index+1:]...)
		}
		x[s.index] = hide(x[s.index], p[1:])
	}
	return v
}
