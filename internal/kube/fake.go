// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
)

// Fake stands in for kubectl and helm in task tests; pass f.Exec to Open. See the package doc.
type Fake struct {
	// Reply answers a command by its full argv ("kubectl", flags, args). Nil: success, no output.
	Reply func(argv []string) (cmdrun.Result, error)
	// Calls holds every command, Changes only those run through KubectlRun or HelmRun, each as its full
	// argv joined by spaces.
	Calls, Changes []string
	// Last is the last command in full, with Env and Stdin.
	Last cmdrun.Cmd
}

// Exec is the ExecFunc.
func (f *Fake) Exec(c cmdrun.Cmd, change bool) (cmdrun.Result, error) {
	f.Last = c
	argv := strings.Join(c.Argv, " ")
	f.Calls = append(f.Calls, argv)
	if change {
		f.Changes = append(f.Changes, argv)
	}
	if f.Reply == nil {
		return cmdrun.Result{}, nil
	}
	return f.Reply(c.Argv)
}
