package kube

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestParseOpenAPI(t *testing.T) {
	raw := []byte(`{"components":{"schemas":{
	  "io.k8s.api.apps.v1.Deployment":{"type":"object","x-kubernetes-group-version-kind":[{"group":"apps","version":"v1","kind":"Deployment"}],
	    "properties":{"spec":{"description":"Spec of it.","allOf":[{"$ref":"#/components/schemas/io.k8s.api.apps.v1.DeploymentSpec"}]}}},
	  "io.k8s.api.apps.v1.DeploymentSpec":{"type":"object","required":["template"],"description":"generic",
	    "properties":{"replicas":{"type":"integer","description":"Number of pods."},
	      "template":{"$ref":"#/components/schemas/io.k8s.api.core.v1.PodTemplateSpec"},
	      "strategy":{"type":"object","properties":{"type":{"type":"string","enum":["Recreate","RollingUpdate"]}}},
	      "labels":{"type":"object","additionalProperties":{"type":"string"}}}},
	  "io.k8s.api.core.v1.PodTemplateSpec":{"type":"object","properties":{"spec":{"type":"object","properties":{
	      "containers":{"type":"array","items":{"$ref":"#/components/schemas/io.k8s.api.core.v1.Container"}}}}}},
	  "io.k8s.api.core.v1.Container":{"type":"object","required":["name"],"properties":{"name":{"type":"string"},
	      "ports":{"type":"array","items":{"type":"object","properties":{"containerPort":{"type":"integer"}}}},
	      "port":{"x-kubernetes-int-or-string":true}}}
	}}}`)
	doc, err := parseOpenAPI(raw)
	if err != nil {
		t.Fatal(err)
	}
	name := doc.byGVK[schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}]
	s := doc.build(name)
	spec := s.Lookup([]string{"spec"})
	if spec == nil || spec.Description != "Spec of it." || !spec.IsRequired("template") {
		t.Fatalf("spec %+v", spec)
	}
	c := s.Lookup([]string{"spec", "template", "spec", "containers", "[]"})
	if c == nil || !c.IsRequired("name") {
		t.Fatalf("container %+v", c)
	}
	if got := s.Lookup([]string{"spec", "template", "spec", "containers"}).TypeName(); got != "<[]Object>" {
		t.Errorf("containers type %s", got)
	}
	if got := s.Lookup([]string{"spec", "labels"}).TypeName(); got != "<map[string]string>" {
		t.Errorf("labels type %s", got)
	}
	if got := c.Lookup([]string{"port"}).TypeName(); got != "<IntOrString>" {
		t.Errorf("port type %s", got)
	}
	if !spec.Unknown("replicaz") || spec.Unknown("replicas") || s.Lookup([]string{"spec", "labels"}).Unknown("x") {
		t.Error("unknown field detection")
	}
	exp := Explain("Deployment.spec", spec)
	for _, want := range []string{"FIELD: Deployment.spec <Object>", "Spec of it.", "template", "-required-", "replicas"} {
		if !strings.Contains(exp, want) {
			t.Errorf("explain lacks %q:\n%s", want, exp)
		}
	}
}
