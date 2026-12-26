// SPDX-License-Identifier: Apache-2.0

package main

import (
	"strings"
	"testing"
	"text/template"
)

// usedFormat runs on every service, as docker service inspect does: a plugin service has no ContainerSpec.
func TestUsedFormatPluginService(t *testing.T) {
	type ref struct{ ConfigID string }
	type cs struct{ Configs []ref }
	type svc struct {
		Spec struct{ TaskTemplate struct{ ContainerSpec *cs } }
	}
	tmpl := template.Must(template.New("").Parse(usedFormat))
	var plugin, container svc
	container.Spec.TaskTemplate.ContainerSpec = &cs{[]ref{{"id1"}, {"id2"}}}
	var b strings.Builder
	for _, s := range []svc{plugin, container} {
		if err := tmpl.Execute(&b, s); err != nil {
			t.Fatal(err)
		}
	}
	if b.String() != "id1 id2 " {
		t.Errorf("got %q", b.String())
	}
}
