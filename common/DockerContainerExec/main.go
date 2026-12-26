// SPDX-License-Identifier: Apache-2.0

// DockerContainerExec runs one command in a running container through docker exec, with no shell.
package main

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/docker"
	"minzo.dev/plugins/internal/task"
)

func main() { task.Main(func(r *task.Run) error { return run(r, nil) }) }

var (
	containerName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,254}$`)
	userName      = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,255}(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,255})?$`)
	envName       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// run does the task; exec nil is the real docker CLI. A real run always counts as a change, as the
// task cannot know what the command does.
func run(r *task.Run, exec docker.ExecFunc) error {
	container, err := task.Required("container")
	if err != nil {
		return err
	}
	if !containerName.MatchString(container) {
		return fmt.Errorf("the input container %q is not a container name or ID: use letters, digits and _ . -, starting with a letter or digit", container)
	}
	words, err := commandWords()
	if err != nil {
		return err
	}
	chdir := task.Input("chdir")
	if strings.ContainsFunc(chdir, isControl) || strings.HasPrefix(chdir, "-") {
		return errors.New("the input chdir must be one line and must not start with -")
	}
	if chdir != "" && !strings.HasPrefix(chdir, "/") && !winAbs(chdir) {
		return fmt.Errorf("the input chdir %q must be an absolute path in the container", chdir)
	}
	user := task.Input("user")
	if user != "" && !userName.MatchString(user) {
		return fmt.Errorf("the input user %q is not a user name or ID, with an optional :group", user)
	}
	envFile, err := envLines()
	if err != nil {
		return err
	}
	stdin, err := stdinText()
	if err != nil {
		return err
	}
	strip, stripSet, err := task.Bool("stripEmptyEnds")
	if err != nil {
		return err
	}
	tty, _, err := task.Bool("tty")
	if err != nil {
		return err
	}
	detach, _, err := task.Bool("detach")
	if err != nil {
		return err
	}
	switch {
	case stdin != "" && detach:
		return errors.New("the input stdin cannot go to a command that runs in the background (detach)")
	case stdin != "" && tty:
		// The CLI refuses -i with -t when its own input is not a terminal, as on an agent.
		return errors.New("the input stdin cannot be used with tty: the agent has no terminal to pass it through")
	}
	c, err := docker.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()

	argv := []string{"exec"}
	if detach {
		argv = append(argv, "--detach")
	}
	if stdin != "" {
		argv = append(argv, "--interactive")
	}
	if tty {
		argv = append(argv, "--tty")
	}
	if chdir != "" {
		argv = append(argv, "--workdir="+chdir)
	}
	if user != "" {
		argv = append(argv, "--user="+user)
	}
	if envFile != "" && !r.CheckOnly { // nothing runs: the values need not reach the disk
		p, err := c.TempFile("env", []byte(envFile))
		if err != nil {
			return err
		}
		argv = append(argv, "--env-file="+p)
	}
	argv = append(append(argv, "--", container), words...)
	what := fmt.Sprintf("run %s in the container %s", words[0], container)
	if detach {
		what += " in the background"
	}
	res, err := c.Run(r, what, cmdrun.Cmd{Argv: argv, Stdin: stdin, KeepEnds: stripSet && !strip})
	if !detach {
		cmdrun.SetOutputs(res)
	}
	return err
}

// commandWords reads argv or command: the program and its arguments.
func commandWords() ([]string, error) {
	argvText, line := task.Input("argv"), task.Input("command")
	var words []string
	input := "argv"
	switch {
	case argvText != "" && line != "":
		return nil, errors.New("give the input argv or the input command, not both")
	case argvText != "":
		for _, l := range strings.Split(argvText, "\n") {
			if l = strings.TrimSuffix(l, "\r"); strings.TrimSpace(l) != "" {
				words = append(words, l)
			}
		}
	case line != "":
		input = "command"
		if strings.ContainsAny(line, "\r\n") {
			return nil, errors.New("the input command must be one line: use argv for arguments that hold line breaks")
		}
		var err error
		if words, err = split(line); err != nil {
			return nil, fmt.Errorf("the input command: %w", err)
		}
	default:
		return nil, errors.New("the input argv or the input command is required")
	}
	switch {
	case len(words) == 0:
		return nil, fmt.Errorf("the input %s holds no program", input)
	case words[0] == "" || strings.HasPrefix(words[0], "-"):
		return nil, fmt.Errorf("the input %s: the program %q is empty or starts with -", input, words[0])
	}
	for _, w := range words {
		if strings.ContainsRune(w, 0) {
			return nil, fmt.Errorf("the input %s holds a NUL byte", input)
		}
	}
	return words, nil
}

// envLines reads the env input as the text of a docker --env-file: NAME=value lines. Every line needs
// an =, as a bare NAME would make the CLI copy the agent's own variable. Values never reach an error.
func envLines() (string, error) {
	var b strings.Builder
	seen := map[string]bool{}
	for n, line := range strings.Split(os.Getenv("INPUT_ENV"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		k, v, ok := strings.Cut(strings.TrimLeft(line, " \t"), "=")
		switch {
		case !ok || !envName.MatchString(k):
			return "", fmt.Errorf("the input env line %d needs the form NAME=value, with a name of letters, digits and _", n+1)
		case strings.ContainsFunc(v, func(r rune) bool { return r == '\r' || r == 0 }):
			return "", fmt.Errorf("the input env line %d (%s): the value holds a control character", n+1, k)
		case !utf8.ValidString(v):
			return "", fmt.Errorf("the input env line %d (%s): the value is not valid UTF-8", n+1, k)
		case seen[k]:
			return "", fmt.Errorf("the input env gives %s twice", k)
		}
		seen[k] = true
		if len(v) >= 4 { // masking a value such as 1 or true would hide it everywhere in the log
			docker.Secret(v)
		}
		b.WriteString(k + "=" + v + "\n")
	}
	return b.String(), nil
}

// stdinText reads the stdin input as it is, without its trailing line breaks, plus one line break when
// stdinAddNewline is true (the default).
func stdinText() (string, error) {
	add, set, err := task.Bool("stdinAddNewline")
	if err != nil {
		return "", err
	}
	raw := os.Getenv("INPUT_STDIN") // task.Input would trim the spaces the text starts with
	if strings.TrimSpace(raw) == "" {
		return "", nil
	}
	s := strings.TrimRight(raw, "\r\n")
	if add || !set {
		s += "\n"
	}
	return s, nil
}

func isControl(r rune) bool { return r < ' ' || r == 0x7f }

// winAbs is a Windows container path such as C:\app.
func winAbs(p string) bool {
	return len(p) >= 3 && ('A' <= p[0] && p[0] <= 'Z' || 'a' <= p[0] && p[0] <= 'z') && p[1] == ':' && (p[2] == '\\' || p[2] == '/')
}

// split breaks a command line into words as a POSIX shell would, with no expansion: blanks
// separate words, '...' keeps everything, "..." keeps everything but a \ before $ ` " \ or a
// line break, and a \ outside quotes keeps the next character. The same on every agent OS.
func split(line string) ([]string, error) {
	var words []string
	var w strings.Builder
	inWord := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; c {
		case ' ', '\t':
			if inWord {
				words = append(words, w.String())
				w.Reset()
				inWord = false
			}
		case '\\':
			if i++; i == len(line) {
				return nil, errors.New("the command line ends with a \\")
			}
			w.WriteByte(line[i])
			inWord = true
		case '\'':
			end := strings.IndexByte(line[i+1:], '\'')
			if end < 0 {
				return nil, errors.New("the command line has a ' that is not closed")
			}
			w.WriteString(line[i+1 : i+1+end])
			i += end + 1
			inWord = true
		case '"':
			inWord = true
			for i++; ; i++ {
				if i == len(line) {
					return nil, errors.New(`the command line has a " that is not closed`)
				}
				if line[i] == '"' {
					break
				}
				if line[i] == '\\' && i+1 < len(line) && strings.IndexByte("$`\"\\", line[i+1]) >= 0 {
					i++
				}
				w.WriteByte(line[i])
			}
		default:
			w.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, w.String())
	}
	return words, nil
}
