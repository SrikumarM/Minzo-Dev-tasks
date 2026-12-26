// SPDX-License-Identifier: Apache-2.0

// KubeClusterInfo reads a Kubernetes cluster's version and the API resources it serves, changing nothing.
package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"minzo.dev/plugins/internal/cmdrun"
	"minzo.dev/plugins/internal/infoout"
	"minzo.dev/plugins/internal/kube"
	"minzo.dev/plugins/internal/task"
)

func main() { infoout.Main(func() error { return run(nil) }) }

// groupVersion is what a server may name in its discovery; anything else is never put in a kubectl argument.
var groupVersion = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?/[a-z0-9]{1,63}$`)

// resource is one API resource as the result shows it.
type resource struct {
	Name         string   `json:"name"`
	SingularName string   `json:"singularName"`
	Namespaced   bool     `json:"namespaced"`
	Preferred    bool     `json:"preferred"`
	ShortNames   []string `json:"shortNames"`
	Categories   []string `json:"categories"`
}

type result struct {
	Version struct {
		Client string          `json:"client"`
		Server json.RawMessage `json:"server"`
	} `json:"version"`
	Apis       map[string]map[string]resource `json:"apis"`
	Connection map[string]any                 `json:"connection"`
}

// run reads the cluster; exec nil is the real kubectl.
func run(exec kube.ExecFunc) error {
	c, err := kube.Open(exec)
	if err != nil {
		return err
	}
	defer c.Close()
	raw := func(path string, v any) error {
		res, err := c.Kubectl(cmdrun.Cmd{Argv: []string{"get", "--raw=" + path}})
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(res.Stdout), v); err != nil {
			return fmt.Errorf("kubectl get --raw=%s gave no JSON: %v", path, err)
		}
		return nil
	}

	var res result
	var ver struct {
		ClientVersion struct{ GitVersion string } `json:"clientVersion"`
		ServerVersion json.RawMessage             `json:"serverVersion"`
	}
	out, err := c.Kubectl(cmdrun.Cmd{Argv: []string{"version", "-o", "json"}})
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(out.Stdout), &ver); err != nil || ver.ServerVersion == nil {
		return fmt.Errorf("kubectl version gave no server version: %v", err)
	}
	var server struct{ GitVersion string }
	json.Unmarshal(ver.ServerVersion, &server)
	res.Version.Client, res.Version.Server = ver.ClientVersion.GitVersion, ver.ServerVersion

	// The group versions to read, and whether each is its group's preferred one.
	var core struct{ Versions []string }
	if err := raw("/api", &core); err != nil {
		return err
	}
	preferred := map[string]bool{}
	var gvs []string
	for _, v := range core.Versions {
		gvs, preferred[v] = append(gvs, v), v == "v1"
	}
	var groups struct {
		Groups []struct {
			Versions         []struct{ GroupVersion string }
			PreferredVersion struct{ GroupVersion string }
		}
	}
	if err := raw("/apis", &groups); err != nil {
		return err
	}
	for _, g := range groups.Groups {
		for _, v := range g.Versions {
			gvs, preferred[v.GroupVersion] = append(gvs, v.GroupVersion), v.GroupVersion == g.PreferredVersion.GroupVersion
		}
	}

	res.Apis = map[string]map[string]resource{}
	for _, gv := range gvs {
		path := "/apis/" + gv
		if !strings.Contains(gv, "/") {
			path = "/api/" + gv
		} else if !groupVersion.MatchString(gv) {
			task.Warning(fmt.Sprintf("Skipped the API group version %q: not a valid name", gv))
			continue
		}
		var list struct {
			Resources []struct {
				Name, SingularName, Kind string
				Namespaced               bool
				ShortNames, Categories   []string
			}
		}
		// One group that does not answer (an aggregated API whose service is down) does not fail the step.
		if err := raw(path, &list); err != nil {
			task.Warning(fmt.Sprintf("Skipped the API group version %s: %v", gv, err))
			continue
		}
		kinds := map[string]resource{}
		for _, r := range list.Resources {
			if strings.Contains(r.Name, "/") { // a subresource such as pods/log
				continue
			}
			kinds[r.Kind] = resource{Name: r.Name, SingularName: r.SingularName, Namespaced: r.Namespaced,
				Preferred: preferred[gv], ShortNames: nonNil(r.ShortNames), Categories: nonNil(r.Categories)}
		}
		res.Apis[gv] = kinds
	}

	// Where the cluster is, without credentials: config view hides them and only these fields are kept.
	var cfg struct {
		Clusters []struct {
			Cluster map[string]any `json:"cluster"`
		} `json:"clusters"`
	}
	res.Connection = map[string]any{}
	if v, err := c.Kubectl(cmdrun.Cmd{Argv: []string{"config", "view", "--minify", "-o", "json"}}); err == nil &&
		json.Unmarshal([]byte(v.Stdout), &cfg) == nil && len(cfg.Clusters) == 1 {
		for _, k := range []string{"server", "proxy-url", "insecure-skip-tls-verify", "tls-server-name"} {
			x, ok := cfg.Clusters[0].Cluster[k]
			if s, isText := x.(string); isText && k != "tls-server-name" {
				x = bare(s)
			}
			if ok {
				res.Connection[k] = x
			}
		}
	}
	host, _ := res.Connection["server"].(string)
	return infoout.Write("KubeClusterInfo", res, map[string]string{
		"clientVersion": res.Version.Client, "serverVersion": server.GitVersion, "host": host})
}

// bare is a server or proxy URL without user name, password, query and fragment, any of which can hold a
// credential; empty when it does not parse, or parses without a host but holds an @ (user:pw@proxy:3128).
func bare(s string) string {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" && strings.Contains(s, "@") {
		return ""
	}
	u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
	return u.String()
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
