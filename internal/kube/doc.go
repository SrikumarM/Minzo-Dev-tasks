// SPDX-License-Identifier: Apache-2.0

// Package kube runs kubectl and helm for the Kube* and Helm* tasks: the cluster inputs every such task
// shares, a kubeconfig in a private temp file passed in KUBECONFIG, quiet state reads, changes that keep
// the checkOnly rule, kubectl get as JSON, and a fake for tests.
//
// # Inputs Open reads (declare those your task needs in its task.yaml, with these names)
//
// Where the cluster comes from, one of:
//   - connection (connection:kubernetes): a kubernetes service connection. Its MZ_CONNECTION_CONNECTION_*
//     values: SCHEME kubeconfig (AUTH_KUBECONFIG, the whole file) or token (URL, AUTH_TOKEN, and
//     DATA_CACERT PEM or DATA_INSECURE true). Written as a 0600 kubeconfig in a temp folder (MZ_TEMP, else
//     the OS temp folder) that Close removes. Another scheme, or a connection whose values did not reach
//     the step, is an error.
//   - kubeconfig (filePath): a kubeconfig file on the agent, used where it is (KUBECONFIG names it; it is
//     never copied or removed, so its relative paths keep working).
//   - host (string): the API server URL, with apiKey (string, a bearer token, masked), caCert, clientCert
//     and clientKey (filePath: each a PEM file on the agent or the PEM text itself; clientCert and
//     clientKey go together; a clientKey given as text is masked). Built into a 0600 kubeconfig as for a
//     token connection. A token (apiKey, or a token connection's) over plain http is refused unless the
//     server is this machine (PlainHTTP).
//   - none of them: kubectl's and helm's own default (the agent user's ~/.kube/config, KUBECONFIG, or the
//     in-cluster account).
//
// connection, kubeconfig and host exclude each other; apiKey, caCert, clientCert and clientKey need host.
// The other inputs work with any of them:
//   - context (string): the kubeconfig context; refused with a token connection or host, which have one.
//   - validateCerts (boolean): false skips the API server certificate check (empty or true keeps it).
//     With host it cannot go with caCert.
//   - proxy (string), noProxy (string): HTTPS_PROXY and HTTP_PROXY, and NO_PROXY, for the tools.
//   - impersonateUser (string), impersonateGroups (multiLine, one per line or comma-separated): act as that
//     user and groups (kubectl --as/--as-group, helm --kube-as-user/--kube-as-group). Groups need the
//     user. A password in the proxy URL is masked.
//
// # API
//
//	c, err := kube.Open(exec)  // exec nil = the real tools; tests pass (&kube.Fake{...}).Exec
//	defer c.Close()            // inside the func given to task.Main: task.Fail exits the process
//	res, err := c.Kubectl(cmdrun.Cmd{Argv: []string{"get", "ns"}})            // a state read
//	res, err := c.KubectlRun(r, "label node x", cmdrun.Cmd{Argv: ...})       // a change
//	res, err := c.Helm(cmd) / c.HelmRun(r, what, cmd)
//	c.KubectlRunQuiet / c.HelmRunQuiet(r, what, cmd) // a change whose output may hold a secret
//	v, found, err := kube.Get[T](c, "node", name)  // kubectl get node <name> -o json --ignore-not-found
//	path, err := c.TempFile("values.yaml", data)   // 0600, removed by Close: values, pull-secret files
//	kube.Secret(s)                                 // mask s in the step log (##mz[task.setsecret]); blank s is skipped
//
// Argv never holds "kubectl" or "helm": the client adds the program and its flags (context, insecure,
// impersonation), each as --flag=value, before the args. KUBECONFIG and the proxy variables go in the
// environment; with connection, kubeconfig or host, helm also gets HELM_KUBEAPISERVER, HELM_KUBETOKEN and
// the other HELM_KUBE* cluster variables empty, so the agent's own cannot point it elsewhere. Stdin (kubectl apply -f -), Dir, Env and Timeout of the Cmd are kept. Never put a secret in
// Argv: use Stdin or a TempFile.
//
// The reads (Kubectl, Helm, Get) run in checkOnly runs too and log nothing: a get can show a Secret. The
// changes (KubectlRun, HelmRun) go through r.Change: in checkOnly they only log "Would <what>"; else
// "Changing: <what>" and the output line by line. Both keep at most 1 MiB of each stream (cmdrun).
//
// A failed command's error is "kubectl <first two args>: <stderr, every Secret value replaced by ***, then cut at 500 bytes on a rune boundary>" (helm alike; after
// the reason when it timed out or was stopped), and
// the Result still holds RC, Stdout and Stderr. A missing tool fails the first command with "kubectl is
// not on PATH ..." or "helm is not on PATH ...": there is no separate check.
//
// Get decodes kubectl's JSON into T (json.RawMessage keeps it raw); found is false when kubectl prints
// nothing (--ignore-not-found). Give a namespace as extra args: Get[T](c, "deploy", name, "-n", ns).
//
// Fake records every command (Calls) and the changing ones (Changes) as the full argv joined by spaces,
// program first ("kubectl get ...", "helm list ..."), and the last
// Cmd in full (Last). Reply answers each command; nil Reply means success with no output. The kubeconfig
// file exists while the fake runs, so Reply can read the KUBECONFIG named in Last.Env.
package kube
