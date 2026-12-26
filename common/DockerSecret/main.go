// SPDX-License-Identifier: Apache-2.0

// DockerSecret creates, recreates or removes a Docker swarm secret through the docker CLI. Swarm never
// gives secret data back, so a salted hash of the data is kept in a label and compared on later runs.
package main

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

const (
	kind    = "secret"
	maxData = 500 * 1024 // swarm takes secret data shorter than this
	hashKey = "dev.minzo.data-hash"
	verKey  = "dev.minzo.version"
	// inspectFormat leaves out nothing the task needs and holds no data.
	inspectFormat = `{"ID":{{json .ID}},"Spec":{"Name":{{json .Spec.Name}},"Labels":{{json .Spec.Labels}},"Templating":{{json .Spec.Templating}}}}`
	// usedFormat lists the secret IDs a service uses; a plugin service has no ContainerSpec.
	usedFormat = `{{with .Spec.TaskTemplate.ContainerSpec}}{{range .Secrets}}{{.SecretID}} {{end}}{{end}}`
)

var (
	objName    = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9_.-]*[A-Za-z0-9])?$`)
	iterations = 210000 // PBKDF2 rounds for a new hash label; tests lower it
)

type object struct {
	ID   string
	Spec struct {
		Name       string
		Labels     map[string]string
		Templating *struct{ Name string }
	}
}

type version struct {
	id, name string
	n        int
}

type inputs struct {
	name, state, tmpl string
	data              []byte
	labels            map[string]string
	force, rolling    bool
	keep              int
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

	var cur *object
	var old []version // every version, oldest first (rollingVersions only)
	if in.rolling {
		if old, err = versions(c, in.name); err != nil {
			return err
		}
		if len(old) > 0 {
			if cur, err = get(c, old[len(old)-1].id); err != nil {
				return err
			}
		}
	} else if cur, err = get(c, in.name); err != nil {
		return err
	}

	if in.state == "absent" {
		task.SetOutput(kind+"Id", "")
		task.SetOutput(kind+"Name", "")
		if in.rolling {
			var errs []error
			for _, v := range old { // one in use does not stop the others: a re-run retries only what is left
				if _, err := c.Run(r, "remove the "+kind+" "+v.name, rm(v.id)); err != nil {
					errs = append(errs, err)
				}
			}
			return errors.Join(errs...)
		} else if cur != nil {
			_, err = c.Run(r, "remove the "+kind+" "+in.name, rm(cur.ID))
		}
		return err
	}

	newName, next := in.name, 0
	if in.rolling {
		next = 1
		if len(old) > 0 {
			next = old[len(old)-1].n + 1
		}
		newName = in.name + "_v" + strconv.Itoa(next)
	}
	var why []string
	if cur != nil {
		why = differences(cur, in)
		if in.force {
			why = append(why, "force is true")
		}
	}
	id, name, created := "", in.name, false
	if cur != nil {
		id, name = cur.ID, cur.Spec.Name
	}
	if cur == nil || len(why) > 0 {
		if len(newName) > 64 {
			return fmt.Errorf("the %s name %s is longer than 64 characters: use a shorter input name", kind, newName)
		}
		labels, tmpl := map[string]string{}, in.tmpl
		if cur != nil {
			maps.Copy(labels, cur.Spec.Labels) // labels not given are kept
			if tmpl == "" && cur.Spec.Templating != nil {
				tmpl = cur.Spec.Templating.Name
			}
		}
		maps.Copy(labels, in.labels)
		delete(labels, verKey)
		create, err := createCmd(in.data, labels, newName, next, tmpl, r.CheckOnly)
		if err != nil {
			return err
		}
		what := "create the " + kind + " " + newName
		if cur != nil {
			what += " (" + strings.Join(why, ", ") + ")"
		}
		replace := cur != nil && !in.rolling
		if replace {
			if !r.CheckOnly {
				if err := probe(c, create); err != nil {
					return err
				}
			}
			if _, err := c.Run(r, "remove the "+kind+" "+in.name+" to create it again", rm(cur.ID)); err != nil {
				return err
			}
		}
		res, err := c.Run(r, what, create)
		if err != nil {
			if replace {
				return fmt.Errorf("%w (the old %s %s was removed already)", err, kind, in.name)
			}
			return err
		}
		id, name, created = strings.TrimSpace(res.Stdout), newName, true
	}
	task.SetOutput(kind+"Id", id)
	task.SetOutput(kind+"Name", name)

	// Old versions beyond versionsToKeep go, the newest (perhaps just made) counting as one.
	keep := max(in.keep, 1)
	if created {
		keep--
	}
	if !in.rolling || in.keep < 0 || len(old) <= keep {
		return nil
	}
	used, err := usedIDs(c)
	if err != nil {
		return err
	}
	for _, v := range old[:len(old)-keep] {
		if used[v.id] {
			task.Warning(fmt.Sprintf("The old version %s is still in use by a service, so it is kept", v.name))
			continue
		}
		was := r.Changed // a service may start to use it after the read: the rm then says in use
		if _, err := c.Run(r, "remove the old version "+v.name, rm(v.id)); err != nil {
			if !strings.Contains(strings.ToLower(err.Error()), "in use") {
				return err
			}
			task.Warning(fmt.Sprintf("The old version %s is still in use by a service, so it is kept", v.name))
			r.Changed = was
		}
	}
	return nil
}

func rm(id string) cmdrun.Cmd { return cmdrun.Cmd{Argv: []string{kind, "rm", "--", id}} }

// probe runs create under a spare name and removes that again, so that a create the daemon or CLI refuses
// fails while the old object is still there. Reads: the swarm ends as it was, and checkOnly never calls it.
func probe(c *docker.Client, create cmdrun.Cmd) error {
	b := make([]byte, 4)
	rand.Read(b)
	suffix := fmt.Sprintf("-mz-new-%x", b)
	name := create.Argv[len(create.Argv)-2]
	p := name[:min(len(name), 64-len(suffix))] + suffix
	cmd := create
	cmd.Argv = slices.Clone(create.Argv)
	cmd.Argv[len(cmd.Argv)-2] = p
	task.Log("Checking that the new %s %s can be created: creating it as %s, then removing that", kind, name, p)
	_, err := c.Read(cmd)
	// By name, also after a failed create: a CLI that timed out may have made it all the same.
	_, rerr := c.Read(rm(p))
	if s := strings.ToLower(fmt.Sprint(rerr)); rerr != nil && (err == nil || !strings.Contains(s, "not found") && !strings.Contains(s, "no such")) {
		if err != nil {
			rerr = fmt.Errorf("%w; %w", err, rerr)
		}
		return fmt.Errorf("the %s %s, made to check the create, could not be removed: remove it by hand (the old %s %s is kept): %w", kind, p, kind, name, rerr)
	}
	if err != nil {
		return fmt.Errorf("the new %s %s cannot be created, so the old one is kept: %w", kind, name, err)
	}
	return nil
}

// usedIDs is the IDs of the objects that services use. It is read before old versions go, so that a
// checkOnly run, which cannot try the removal, predicts the real one.
func usedIDs(c *docker.Client) (map[string]bool, error) {
	used := map[string]bool{}
	res, err := c.Read(cmdrun.Cmd{Argv: []string{"service", "ls", "--quiet"}})
	if ids := strings.Fields(res.Stdout); err != nil || len(ids) == 0 {
		return used, err
	}
	res, err = c.Read(cmdrun.Cmd{Argv: append([]string{"service", "inspect", "--format=" + usedFormat, "--"}, strings.Fields(res.Stdout)...)})
	for _, id := range strings.Fields(res.Stdout) {
		used[id] = true
	}
	return used, err
}

// createCmd is the create command, with the data on stdin. In checkOnly the hash is not worked out.
func createCmd(data []byte, labels map[string]string, name string, n int, tmpl string, checkOnly bool) (cmdrun.Cmd, error) {
	h := ""
	if !checkOnly {
		var err error
		if h, err = hash(data); err != nil {
			return cmdrun.Cmd{}, err
		}
	}
	labels[hashKey] = h
	if n > 0 {
		labels[verKey] = strconv.Itoa(n)
	}
	argv := []string{kind, "create"}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		argv = append(argv, "--label="+k+"="+labels[k])
	}
	if tmpl != "" {
		argv = append(argv, "--template-driver="+tmpl)
	}
	return cmdrun.Cmd{Argv: append(argv, "--", name, "-"), Stdin: string(data)}, nil
}

// get reads one object by name or ID; nil when there is none of exactly that name or ID.
func get(c *docker.Client, ref string) (*object, error) {
	res, err := c.Read(cmdrun.Cmd{Argv: []string{kind, "inspect", "--format=" + inspectFormat, "--", ref}})
	if err != nil {
		s := strings.ToLower(strings.NewReplacer(`"`, "", "'", "").Replace(res.Stderr))
		if strings.Contains(s, "no such "+kind) || strings.Contains(s, kind+" "+strings.ToLower(ref)+" not found") {
			return nil, nil
		}
		return nil, err
	}
	var o object
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Stdout)), &o); err != nil {
		return nil, fmt.Errorf("docker %s inspect %s gave no JSON object (%v)", kind, ref, err)
	}
	if o.Spec.Name != ref && o.ID != ref { // inspect also takes an ID prefix
		return nil, nil
	}
	return &o, nil
}

// versions lists the objects named <name>_v<n> that carry the version label, oldest first.
func versions(c *docker.Client, name string) ([]version, error) {
	res, err := c.Read(cmdrun.Cmd{Argv: []string{kind, "ls", "--filter=label=" + verKey, "--format={{.ID}} {{.Name}}"}})
	if err != nil {
		return nil, err
	}
	re := regexp.MustCompile(`^` + regexp.QuoteMeta(name) + `_v([1-9][0-9]{0,8})$`)
	var vs []version
	for _, line := range strings.Split(res.Stdout, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		if m := re.FindStringSubmatch(f[1]); m != nil {
			n, _ := strconv.Atoi(m[1])
			vs = append(vs, version{f[0], f[1], n})
		}
	}
	slices.SortFunc(vs, func(a, b version) int { return a.n - b.n })
	return vs, nil
}

// differences lists why the existing object is not as the inputs ask.
func differences(cur *object, in inputs) []string {
	var d []string
	if h, ok := cur.Spec.Labels[hashKey]; !ok {
		if !in.force {
			task.Warning(fmt.Sprintf("The %s %s has no %s label, so its data cannot be compared and is left as it is: set force true to replace it", kind, cur.Spec.Name, hashKey))
		}
	} else if !sameData(h, in.data) {
		d = append(d, "the data differs")
	}
	for _, k := range slices.Sorted(maps.Keys(in.labels)) {
		if v, ok := cur.Spec.Labels[k]; !ok || v != in.labels[k] {
			d = append(d, "label "+k)
		}
	}
	if in.tmpl != "" && (cur.Spec.Templating == nil || cur.Spec.Templating.Name != in.tmpl) {
		d = append(d, "template driver")
	}
	return d
}

// hash is the label value for data: pbkdf2-sha512:<rounds>:<salt>:<key>, so a short secret is not
// easily guessed from a label anyone with docker access can read.
func hash(data []byte) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := pbkdf2.Key(sha512.New, string(data), salt, iterations, 64)
	if err != nil {
		return "", fmt.Errorf("hash the %s data: %w", kind, err)
	}
	b := base64.RawStdEncoding
	return "pbkdf2-sha512:" + strconv.Itoa(iterations) + ":" + b.EncodeToString(salt) + ":" + b.EncodeToString(key), nil
}

// sameData says whether label h was made from data; a label in another form is never the same.
func sameData(h string, data []byte) bool {
	p := strings.Split(h, ":")
	if len(p) != 4 || p[0] != "pbkdf2-sha512" {
		return false
	}
	n, err := strconv.Atoi(p[1])
	salt, err1 := base64.RawStdEncoding.DecodeString(p[2])
	want, err2 := base64.RawStdEncoding.DecodeString(p[3])
	if err != nil || err1 != nil || err2 != nil || n < 1 || n > 10_000_000 || len(want) != 64 { // a label someone edited
		return false
	}
	key, err := pbkdf2.Key(sha512.New, string(data), salt, n, 64)
	return err == nil && subtle.ConstantTimeCompare(key, want) == 1
}

// read reads and checks every input of the task's own; docker.Open checks the daemon inputs.
func read() (inputs, error) {
	var in inputs
	var err error
	if in.data, err = readData(); err != nil {
		return in, err
	}
	if in.name, err = task.Required("name"); err != nil {
		return in, err
	}
	if len(in.name) > 64 || !objName.MatchString(in.name) {
		return in, fmt.Errorf("the input name %q is not a %s name: at most 64 letters, digits and _ . -, starting and ending with a letter or digit", in.name, kind)
	}
	if in.state, err = task.Choice("state", "present", "absent"); err != nil {
		return in, err
	}
	if in.state == "" {
		in.state = "present"
	}
	if in.state == "present" && in.data == nil {
		return in, errors.New("the input data or the input dataSrc is required when state is present")
	}
	if in.labels, err = pairs("labels"); err != nil {
		return in, err
	}
	for _, k := range []string{hashKey, verKey} {
		if _, ok := in.labels[k]; ok {
			return in, fmt.Errorf("the input labels sets %s, which the task keeps itself", k)
		}
	}
	if in.force, _, err = task.Bool("force"); err != nil {
		return in, err
	}
	if in.rolling, _, err = task.Bool("rollingVersions"); err != nil {
		return in, err
	}
	if in.keep, err = task.Int("versionsToKeep", 5); err != nil {
		return in, err
	}
	if in.keep < -1 {
		return in, fmt.Errorf("the input versionsToKeep is %d, not -1 (keep all) or more", in.keep)
	}
	if in.tmpl, err = task.Choice("templateDriver", "golang"); err != nil {
		return in, err
	}
	return in, nil
}

// readData reads data or dataSrc; nil when neither is given. The data is masked before any check.
func readData() ([]byte, error) {
	raw := os.Getenv("INPUT_DATA") // as it is: task.Input would trim it
	if strings.TrimSpace(raw) == "" {
		raw = ""
	}
	mask(raw)
	src := task.Input("dataSrc")
	b64, _, err := task.Bool("dataIsB64")
	switch {
	case err != nil:
		return nil, err
	case raw != "" && src != "":
		return nil, errors.New("give the input data or the input dataSrc, not both")
	case b64 && src != "":
		return nil, errors.New("the input dataIsB64 applies to the input data only, not to dataSrc")
	case raw != "":
		data := []byte(raw)
		if b64 {
			if data, err = base64.StdEncoding.DecodeString(strings.Join(strings.Fields(raw), "")); err != nil {
				return nil, errors.New("the input data is not valid base64 (dataIsB64 is true)")
			}
			mask(string(data))
		}
		return data, size("data", len(data))
	case src == "":
		return nil, nil
	case strings.ContainsFunc(src, func(r rune) bool { return r < ' ' || r == 0x7f }):
		return nil, errors.New("the input dataSrc must be one line")
	case !filepath.IsAbs(src):
		return nil, fmt.Errorf("the input dataSrc %q must be an absolute path", src)
	}
	f, err := os.Open(src)
	if err != nil {
		return nil, fmt.Errorf("the input dataSrc: cannot read the file %q: %v", src, errors.Unwrap(err))
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("the input dataSrc %q is not a file", src)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxData))
	if err != nil {
		return nil, fmt.Errorf("the input dataSrc: cannot read the file %q: %v", src, err)
	}
	mask(string(data))
	return data, size("dataSrc", len(data))
}

func size(input string, n int) error {
	if n == 0 {
		return fmt.Errorf("the input %s gives no data", input)
	}
	if n >= maxData {
		return fmt.Errorf("the input %s gives %d bytes or more: a %s holds less than %d bytes", input, maxData, kind, maxData)
	}
	return nil
}

// maxMask is the most escaped data a mask line holds: the agent refuses a logging command over 32 KiB
// with an error issue on the step.
const maxMask = 32<<10 - len("##mz[task.setsecret]\n")

// mask masks text data; binary data cannot be in a logging command, and neither it nor data too long
// to mask ever reaches the log anyway: the data goes only to the CLI's stdin.
func mask(s string) {
	if strings.TrimSpace(s) != "" && utf8.ValidString(s) && !strings.ContainsRune(s, 0) && len(task.Escape(s)) <= maxMask {
		docker.Secret(s)
	}
}

// pairs reads a multiLine input of key=value lines. Not task.List: a value may hold commas.
func pairs(name string) (map[string]string, error) {
	m := map[string]string{}
	for n, line := range strings.Split(task.Input(name), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		switch {
		case !ok || k == "":
			return nil, fmt.Errorf("the input %s line %d needs the form key=value", name, n+1)
		case strings.ContainsFunc(line, func(r rune) bool { return r < ' ' && r != '\t' || r == 0x7f }):
			return nil, fmt.Errorf("the input %s line %d holds a control character", name, n+1)
		case strings.HasPrefix(k, "-"):
			return nil, fmt.Errorf("the input %s line %d: the key %q starts with -", name, n+1, k)
		}
		if _, dup := m[k]; dup {
			return nil, fmt.Errorf("the input %s gives the key %s twice", name, k)
		}
		m[k] = v
	}
	return m, nil
}
