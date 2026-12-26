// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
)

// Fake stands in for the docker CLI in task tests; pass f.Exec to Open. See the package doc.
type Fake struct {
	// Reply answers a command by its args after "docker" (the global flags first). Nil: success, no output.
	Reply func(args []string) (cmdrun.Result, error)
	// Calls holds every command, Changes only those run through Run, each as its args joined by spaces.
	Calls, Changes []string
	// Last is the last command in full, with the program name, Env and Stdin.
	Last cmdrun.Cmd
}

// Exec is the ExecFunc.
func (f *Fake) Exec(c cmdrun.Cmd, change bool) (cmdrun.Result, error) {
	f.Last = c
	args := strings.Join(c.Argv[1:], " ")
	f.Calls = append(f.Calls, args)
	if change {
		f.Changes = append(f.Changes, args)
	}
	if f.Reply == nil {
		return cmdrun.Result{}, nil
	}
	return f.Reply(c.Argv[1:])
}
