package ui

import (
	"strings"
	"testing"

	"github.com/dedo1911/kube-periscope/internal/editor"
	"github.com/dedo1911/kube-periscope/internal/kube"
)

func fakeDeploymentSchema() *kube.Schema {
	str := &kube.Schema{Type: "string"}
	container := &kube.Schema{Type: "object", Required: []string{"name"}, Properties: map[string]*kube.Schema{
		"name": str, "image": str,
		"imagePullPolicy": {Type: "string", Enum: []string{"Always", "IfNotPresent", "Never"}},
	}}
	podSpec := &kube.Schema{Type: "object", Properties: map[string]*kube.Schema{
		"containers": {Type: "array", Items: container},
	}}
	return &kube.Schema{Type: "object", Required: []string{"spec"}, Properties: map[string]*kube.Schema{
		"apiVersion": str, "kind": str,
		"metadata": {Type: "object", Properties: map[string]*kube.Schema{
			"name": str, "labels": {Type: "object", Additional: str},
		}},
		"spec": {Type: "object", Required: []string{"template"}, Properties: map[string]*kube.Schema{
			"replicas":             {Type: "integer"},
			"revisionHistoryLimit": {Type: "integer"},
			"paused":               {Type: "boolean"},
			"template": {Type: "object", Properties: map[string]*kube.Schema{
				"spec": podSpec,
			}},
		}},
	}}
}

func newTestEditTab(text string) *editTab {
	t := &editTab{res: kube.Resource{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true},
		ed: editor.New(text), schema: fakeDeploymentSchema()}
	t.original = t.ed.Text()
	return t
}

func labels(items []editor.Item) string {
	var out []string
	for _, it := range items {
		out = append(out, it.Label)
	}
	return strings.Join(out, ",")
}

func TestEditorSchemaCompletion(t *testing.T) {
	et := newTestEditTab("spec:\n  replicas: 1\n  r")
	et.ed.SetCursor(editor.Pos{Row: 2, Col: 3})
	et.ed.Key("A")
	et.complete(nil, false)
	if got := labels(et.ed.Items); got != "revisionHistoryLimit" {
		t.Errorf("keys for 'r' (replicas already set): %q", got)
	}

	et = newTestEditTab("spec:\n  template:\n    spec:\n      containers:\n      - name: web\n        imagePullPolicy: ")
	et.ed.SetCursor(editor.Pos{Row: 5, Col: 25})
	et.ed.Key("A")
	et.complete(nil, false)
	if got := labels(et.ed.Items); got != "Always,IfNotPresent,Never" {
		t.Errorf("enum values: %q", got)
	}

	et = newTestEditTab("spec:\n  template:\n    spec:\n      containers:\n      - name: web\n        ")
	et.ed.SetCursor(editor.Pos{Row: 5, Col: 8})
	et.ed.Key("A")
	et.complete(nil, true)
	if got := labels(et.ed.Items); got != "image,imagePullPolicy" {
		t.Errorf("container fields: %q", got)
	}
	if got := et.fieldInfo(); got != "spec.template.spec.containers[] <Object>" {
		t.Errorf("field info %q", got)
	}
}

func TestEditorUnknownKeysAndTemplate(t *testing.T) {
	et := newTestEditTab("metadata:\n  name: x\n  labels:\n    anything: ok\nspec:\n  replicaz: 1\n  replicas: 2\n")
	u := et.unknownKeys(0, 10)
	if !u[5] || u[6] || u[3] {
		t.Errorf("unknown keys: %v", u)
	}
	tmpl := templateFor(kube.Resource{Group: "example.com", Version: "v1", Kind: "Widget", Name: "widgets", Namespaced: true}, "ns1", fakeDeploymentSchema())
	for _, want := range []string{"apiVersion: example.com/v1", "kind: Widget", "  namespace: ns1", "spec:\n  template: {}"} {
		if !strings.Contains(tmpl, want) {
			t.Errorf("template lacks %q:\n%s", want, tmpl)
		}
	}
	if !strings.Contains(templateFor(kube.Resource{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true}, "web", nil), "namespace: web") {
		t.Error("curated template without namespace")
	}
}
