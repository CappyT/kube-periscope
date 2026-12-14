package kube

import (
	"context"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/yaml"
)

func fromYAML(t *testing.T, s string) unstructured.Unstructured {
	t.Helper()
	var obj map[string]any
	if err := yaml.Unmarshal([]byte(s), &obj); err != nil {
		t.Fatal(err)
	}
	return unstructured.Unstructured{Object: obj}
}

func TestParseReport(t *testing.T) {
	// per-resource report (scope), as Kyverno writes them
	scoped := fromYAML(t, `
apiVersion: wgpolicyk8s.io/v1alpha2
kind: PolicyReport
metadata: {name: 1234-uid, namespace: web}
scope: {apiVersion: apps/v1, kind: Deployment, name: api, namespace: web, uid: d-uid}
results:
- {policy: require-labels, rule: autogen-check-labels, result: fail, message: label app is required, severity: medium}
- {policy: disallow-latest, rule: autogen-tag, result: pass}
`)
	rs := ParseReport(scoped)
	if len(rs) != 2 || rs[0].Kind != "Deployment" || rs[0].UID != "d-uid" || rs[0].Namespace != "web" || rs[0].Severity != "medium" {
		t.Fatalf("scoped = %+v", rs)
	}
	// older aggregated report: resources in each result, namespace from the report
	agg := fromYAML(t, `
apiVersion: wgpolicyk8s.io/v1alpha2
kind: PolicyReport
metadata: {name: polr-ns-web, namespace: web}
results:
- policy: require-labels
  rule: check-labels
  result: fail
  resources:
  - {apiVersion: v1, kind: Pod, name: a}
  - {apiVersion: v1, kind: Pod, name: b, uid: b-uid}
`)
	rs = ParseReport(agg)
	if len(rs) != 2 || rs[0].Name != "a" || rs[0].Namespace != "web" || rs[1].UID != "b-uid" {
		t.Fatalf("aggregated = %+v", rs)
	}
	if got := ResultsAbout(rs, "Pod", "web", "a", ""); len(got) != 1 {
		t.Errorf("about a = %+v", got)
	}
	if got := ResultsAbout(rs, "Pod", "web", "b", "b-uid"); len(got) != 1 || got[0].Name != "b" {
		t.Errorf("about b by uid = %+v", got)
	}
	all := append(ParseReport(scoped), rs...)
	SortResults(all)
	if all[0].Result != "fail" || all[len(all)-1].Result != "pass" {
		t.Errorf("sort = %+v", all)
	}
	var sum ReportSummary
	for _, r := range all {
		sum.Add(r.Result)
	}
	if sum.Fail != 3 || sum.Pass != 1 {
		t.Errorf("summary = %+v", sum)
	}
}

func TestPolicyMode(t *testing.T) {
	for want, y := range map[string]string{
		"Audit":         `spec: {rules: [{name: a, validate: {pattern: {}}}]}`, // Kyverno's default
		"Enforce":       `spec: {validationFailureAction: enforce, rules: [{name: a, validate: {}}]}`,
		"Enforce+Audit": `spec: {validationFailureAction: Audit, rules: [{name: a, validate: {failureAction: Enforce}}, {name: b, validate: {}}]}`,
		"":              `spec: {rules: [{name: m, mutate: {}}]}`,
		"Enforce ":      `spec: {validationActions: [Deny, Warn]}`,
		"Audit ":        `spec: {validationActions: [Audit]}`,
	} {
		if got := PolicyMode(fromYAML(t, y).Object); got != strings.TrimSpace(want) {
			t.Errorf("PolicyMode(%s) = %q, want %q", y, got, strings.TrimSpace(want))
		}
	}
}

func TestModePatchApplies(t *testing.T) {
	cpol := Resource{Group: "kyverno.io", Version: "v1", Name: "clusterpolicies", Kind: "ClusterPolicy"}
	vpol := Resource{Group: "policies.kyverno.io", Version: "v1", Name: "validatingpolicies", Kind: "ValidatingPolicy"}
	objs := []runtime.Object{
		&unstructured.Unstructured{Object: fromYAML(t, `
apiVersion: kyverno.io/v1
kind: ClusterPolicy
metadata: {name: legacy}
spec: {validationFailureAction: Audit, rules: [{name: a, validate: {}}, {name: m, mutate: {}}]}`).Object},
		&unstructured.Unstructured{Object: fromYAML(t, `
apiVersion: kyverno.io/v1
kind: ClusterPolicy
metadata: {name: modern}
spec: {rules: [{name: a, validate: {failureAction: Audit}}, {name: b, validate: {}}]}`).Object},
		&unstructured.Unstructured{Object: fromYAML(t, `
apiVersion: policies.kyverno.io/v1
kind: ValidatingPolicy
metadata: {name: cel}
spec: {validationActions: [Audit, Warn]}`).Object},
	}
	kinds := map[schema.GroupVersionResource]string{cpol.GVR(): "ClusterPolicyList", vpol.GVR(): "ValidatingPolicyList"}
	c := &Client{Dyn: dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, objs...)}
	ctx := context.Background()
	for _, tc := range []struct {
		r    Resource
		name string
	}{{cpol, "legacy"}, {cpol, "modern"}, {vpol, "cel"}} {
		obj, _ := c.Get(ctx, tc.r, "", tc.name)
		pt, patch, err := ModePatch(obj.Object, "Enforce")
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if err := c.Patch(ctx, tc.r, "", tc.name, pt, patch); err != nil {
			t.Fatalf("%s: patch %s: %v", tc.name, patch, err)
		}
		obj, _ = c.Get(ctx, tc.r, "", tc.name)
		if got := PolicyMode(obj.Object); got != "Enforce" {
			t.Errorf("%s after patch: %s (%v)", tc.name, got, obj.Object["spec"])
		}
	}
	cel, _ := c.Get(ctx, vpol, "", "cel")
	if acts, _, _ := unstructured.NestedStringSlice(cel.Object, "spec", "validationActions"); strings.Join(acts, ",") != "Deny,Warn" {
		t.Errorf("CEL actions = %v (Warn must stay)", acts)
	}
	if _, _, err := ModePatch(fromYAML(t, `spec: {rules: [{name: m, mutate: {}}]}`).Object, "Enforce"); err == nil {
		t.Error("a mutate-only policy accepted")
	}
	ro := &Client{Dyn: c.Dyn, ReadOnly: true}
	if err := ro.Patch(ctx, cpol, "", "legacy", "", nil); err != ErrReadOnly {
		t.Errorf("patch in read-only mode: %v", err)
	}
}

func TestKyvernoDenial(t *testing.T) {
	err := `admission webhook "validate.kyverno.svc-fail" denied the request: 

resource Deployment/default/web was blocked due to the following policies 

require-labels:
  autogen-check-for-labels: 'validation error: label ''app.kubernetes.io/name'' is
    required. rule autogen-check-for-labels failed at path /spec/template/metadata/labels/'
disallow-latest-tag:
  autogen-validate-image-tag: 'validation error: Using a mutable image tag e.g. ''latest'' is not allowed.'
`
	lines, ok := KyvernoDenial(err)
	if !ok {
		t.Fatal("not recognized")
	}
	got := strings.Join(lines, "\n")
	for _, want := range []string{
		"Kyverno blocked the change: Deployment/default/web was blocked",
		"• require-labels/autogen-check-for-labels: label 'app.kubernetes.io/name' is",
		"• disallow-latest-tag/autogen-validate-image-tag: Using a mutable image tag e.g. 'latest' is not allowed.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if _, ok := KyvernoDenial(`admission webhook "gatekeeper" denied the request: no`); ok {
		t.Error("another webhook recognized as Kyverno")
	}
}

func TestPolicyExceptionYAML(t *testing.T) {
	y := PolicyExceptionYAML("kyverno.io/v2", "web", PolicyResult{Policy: "require-labels", Rule: "autogen-check", Kind: "Deployment", Namespace: "web", Name: "API_server"})
	var obj map[string]any
	if err := yaml.Unmarshal([]byte(y), &obj); err != nil {
		t.Fatalf("%v\n%s", err, y)
	}
	u := unstructured.Unstructured{Object: obj}
	if u.GetName() != "require-labels-api-server" || u.GetNamespace() != "web" || u.GetKind() != "PolicyException" {
		t.Errorf("meta = %s/%s %s", u.GetNamespace(), u.GetName(), u.GetKind())
	}
	for _, want := range []string{"policyName: require-labels", "- autogen-check", "- Deployment", "- API_server", "- web"} {
		if !strings.Contains(y, want) {
			t.Errorf("lacks %q:\n%s", want, y)
		}
	}
}
