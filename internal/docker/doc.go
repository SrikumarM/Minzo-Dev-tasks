// SPDX-License-Identifier: Apache-2.0

// Package docker runs the docker CLI for the Docker* tasks: the daemon inputs every Docker task shares,
// TLS files in a private temp folder, quiet state reads, changes that keep the checkOnly rule, JSON
// inspect, and a fake for tests.
//
// # Inputs Open reads (declare those your task needs in its task.yaml, with these names)
//
//   - dockerHost (string): unix:///path, npipe:////./pipe/name or tcp://host:port. Empty keeps the CLI's
//     own default (DOCKER_HOST, the current context, the local socket or pipe). ssh:// is refused, in the
//     input and in an inherited DOCKER_HOST: the agent runs on the Docker machine. Passed as --host.
//   - tls (boolean): TLS without checking the daemon's certificate (--tls).
//   - validateCerts (boolean): TLS that checks the daemon's certificate (--tlsverify). Without caPath the
//     CLI uses the agent user's ~/.docker/ca.pem.
//   - caPath, clientCert, clientKey (filePath): each a PEM file on the agent, or the PEM text itself (a
//     value starting with -----BEGIN, such as a secret variable). Written 0600 as ca.pem, cert.pem and
//     key.pem in a temp folder (MZ_TEMP, else the OS temp folder) that Close removes. clientCert and
//     clientKey go together. Any of them turns TLS on. caPath works with plain tls too: the CLI reads a CA
//     file even when it does not check it; without caPath plain tls passes an empty --tlscacert, as the
//     CLI fails on a missing ~/.docker/ca.pem. TLS needs a tcp:// dockerHost when one is given. TLS without
//     validateCerts logs one warning that the daemon's certificate is not checked.
//     A clientKey given as text is masked first. Values never appear in an error.
//   - apiVersion (string): auto (or empty) or a version such as 1.47, as DOCKER_API_VERSION.
//   - timeout (int): seconds each command may run, 1 to 86400; empty or 0 means no limit. There is no
//     default on purpose: a pull or build can take long.
//   - debug (boolean): --debug.
//
// # API
//
//	c, err := docker.Open(exec)   // exec nil = the real CLI; tests pass (&docker.Fake{...}).Exec
//	defer c.Close()               // inside the func given to task.Main: task.Fail exits the process
//	res, err := c.Read(cmdrun.Cmd{Argv: []string{"volume", "ls"}})          // a state read
//	res, err := c.Run(r, "create volume x", cmdrun.Cmd{Argv: []string{...}}) // a change
//	res, err := c.RunQuiet(r, what, cmd) // a change whose output may hold a secret (swarm init, join-token)
//	v, found, err := docker.Inspect[T](c, "volume", name)
//	path, err := c.TempFile("env", data) // 0600, removed by Close: env files, passwords for --password-stdin
//	docker.Secret(s)                    // mask s in the step log (##mz[task.setsecret]); blank s is skipped
//
// Argv never holds "docker" itself: the client adds it and the global flags. Stdin, Dir, Env and Timeout
// of the Cmd are kept (a Cmd Timeout wins over the timeout input). Never put a secret in Argv: use Stdin
// (docker login --password-stdin) or a TempFile (--env-file).
//
// Read runs in checkOnly runs too and logs nothing: inspect output can hold container env values. Run
// goes through r.Change: in checkOnly it only logs "Would <what>" and runs nothing; else it logs
// "Changing: <what>" and the command's output line by line (RunQuiet: not the output). All keep at most 1 MiB of each stream
// (cmdrun), so read big lists with --format or filters.
//
// A failed command's error is "docker <first two args>: <stderr, every Secret value replaced by ***, then
// cut at 500 bytes on a rune boundary>" (after the reason
// when it timed out or was stopped), and the Result
// still holds RC, Stdout and Stderr. A missing CLI fails the first command with "the docker CLI is not
// on PATH ...": there is no separate check.
//
// Inspect runs `docker <object> inspect -- <name>` and decodes the one element of its JSON array into T
// (use json.RawMessage to keep the raw text). found is false only when the CLI says "no such <object>"
// or "<object> <name> not found"; any other failure (a stopped daemon, "no such host", a missing CA file)
// is an error.
//
// Fake records every command (Calls) and the changing ones (Changes) as their args after "docker",
// joined by spaces, and the last Cmd in full (Last, with the program name and env). Reply answers each
// command; nil Reply means success with no output. Assert len(Changes) == 0 after a validation error:
// every change goes through Run, so a checkOnly run never reaches the fake with a change.
package docker
