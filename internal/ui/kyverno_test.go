package ui

import (
	"context"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

var (
	cpolRes = kube.Resource{Group: "kyverno.io", Version: "v1", Name: "clusterpolicies", Kind: "ClusterPolicy", Verbs: []string{"get", "list", "update", "patch"}}
	polrRes = kube.Resource{Group: "wgpolicyk8s.io", Version: "v1alpha2", Name: "policyreports", Kind: "PolicyReport", Namespaced: true, Verbs: []string{"get", "list"}}
	pexRes  = kube.Resource{Group: "kyverno.io", Version: "v2", Name: "policyexceptions", Kind: "PolicyException", Namespaced: true, Verbs: []string{"get", "list", "create"}}
	depRes  = kube.Resource{Group: "apps", Version: "v1", Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: []string{"get", "list", "patch"}}
)

func unstr(t *testing.T, s string) *unstructured.Unstructured {
	t.Helper()
	var obj map[string]any
	if err := yaml.Unmarshal([]byte(s), &obj); err != nil {
		t.Fatal(err)
	}
	return &unstructured.Unstructured{Object: obj}
}

// kyvernoCluster connects m to fake clients with Kyverno installed: two
// policies, a report with a failure, an exception, a controller.
func kyvernoCluster(t *testing.T, m *Model) *dynfake.FakeDynamicClient {
	t.Helper()
	m.catalog.All = append(m.catalog.All, cpolRes, polrRes, pexRes, depRes)
	objs := []runtime.Object{
		unstr(t, `
apiVersion: kyverno.io/v1
kind: ClusterPolicy
metadata: {name: require-labels}
spec: {rules: [{name: check-labels, validate: {failureAction: Audit}}]}
status: {conditions: [{type: Ready, status: "True"}]}`),
		unstr(t, `
apiVersion: kyverno.io/v1
kind: ClusterPolicy
metadata: {name: broken-policy}
spec: {validationFailureAction: Enforce, rules: [{name: x, validate: {}}]}
status: {conditions: [{type: Ready, status: "False", message: "invalid pattern"}]}`),
		unstr(t, `
apiVersion: wgpolicyk8s.io/v1alpha2
kind: PolicyReport
metadata: {name: d-uid, namespace: default}
scope: {apiVersion: apps/v1, kind: Deployment, name: api, namespace: default, uid: d-uid}
results:
- {policy: require-labels, rule: autogen-check-labels, result: fail, message: label app is required}
- {policy: broken-policy, rule: x, result: pass}`),
		unstr(t, `
apiVersion: kyverno.io/v2
kind: PolicyException
metadata: {name: allow-legacy, namespace: default}
spec: {exceptions: [{policyName: require-labels, ruleNames: [check-labels]}]}`),
	}
	kinds := map[schema.GroupVersionResource]string{}
	for _, r := range []kube.Resource{cpolRes, polrRes, pexRes, depRes, podsRes} {
		kinds[r.GVR()] = r.Kind + "List"
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), kinds, objs...)
	one := int32(1)
	cs := fake.NewClientset(&appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "kyverno", Name: "kyverno-admission-controller", Labels: map[string]string{"app.kubernetes.io/part-of": "kyverno"}},
		Spec:       appsv1.DeploymentSpec{Replicas: &one},
		Status:     appsv1.DeploymentStatus{ReadyReplicas: 1},
	})
	m.client = &kube.Client{Context: "fake", Core: cs, Dyn: dyn, Perms: &kube.Permissions{}}
	return dyn
}

func dashText(t *testing.T, m *Model) (*dashTab, string) {
	t.Helper()
	d, ok := m.activeTab().(*dashTab)
	if !ok {
		t.Fatalf("active tab = %T", m.activeTab())
	}
	var b strings.Builder
	for _, l := range d.flat {
		b.WriteString(l.text + "\n")
	}
	return d, b.String()
}

func TestKyvernoDashboard(t *testing.T) {
	m := testModel(t)
	kyvernoCluster(t, m)
	if !m.installed(extension{key: "ext-kyverno", group: "kyverno.io"}) {
		t.Fatal("Kyverno not detected")
	}
	_, cmd := m.Update(nil)
	runCmd(m, cmd)
	runCmd(m, m.openExtension("ext-kyverno"))
	d, text := dashText(t, m)
	for _, want := range []string{
		"policies", "1 not ready", "1 fail", "1 pass",
		"kyverno/kyverno-admission-controller", "1/1 ready",
		"Policies not ready", "broken-policy", "invalid pattern",
		"Policies with violations", "require-labels",
		"Deployment default/api", "require-labels/autogen-check-labels", "label app is required",
		"Audit", "Enforce", "Policy exceptions · 1", "allow-legacy",
	} {
		if !strings.Contains(stripANSI(text), want) {
			t.Errorf("dashboard lacks %q:\n%s", want, stripANSI(text))
		}
	}
	// enter on the failing result: its menu offers an exception
	for i, l := range d.flat {
		if strings.Contains(stripANSI(l.text), "Deployment default/api") {
			d.cursor = i
		}
	}
	press(m, "enter")
	mn, ok := m.overlay.(*menu)
	if !ok {
		t.Fatalf("overlay = %T", m.overlay)
	}
	var labels []string
	for _, it := range mn.items {
		labels = append(labels, it.label)
	}
	if got := strings.Join(labels, "|"); !strings.Contains(got, "Create a PolicyException") || !strings.Contains(got, "Its policy results") {
		t.Errorf("menu = %s", got)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")}) // the schema load is not run: no OpenAPI in the fake
	et, ok := m.activeTab().(*editTab)
	if !ok || !et.create || et.res.Kind != "PolicyException" || !strings.Contains(et.ed.Text(), "policyName: require-labels") ||
		!strings.Contains(et.ed.Text(), "apiVersion: kyverno.io/v2") {
		t.Fatalf("exception editor = %+v", m.activeTab())
	}
}

func TestKyvernoResultsOfObject(t *testing.T) {
	m := testModel(t)
	kyvernoCluster(t, m)
	keys := actionKeys(m, depRes)
	if keys["K"] != "policy-reports" {
		t.Fatalf("K on a deployment = %q", keys["K"])
	}
	runCmd(m, m.openPolicyResults(depRes, kube.Row{Name: "api", Namespace: "default", UID: "d-uid"}))
	_, text := dashText(t, m)
	text = stripANSI(text)
	if !strings.Contains(text, "1 pass  1 fail") || !strings.Contains(text, "require-labels/autogen-check-labels") {
		t.Errorf("results:\n%s", text)
	}
	runCmd(m, m.openPolicyResults(depRes, kube.Row{Name: "other", Namespace: "default", UID: "o-uid"}))
	if _, text := dashText(t, m); !strings.Contains(stripANSI(text), "No policy results") {
		t.Errorf("results of an object without any:\n%s", text)
	}
}

func TestKyvernoSwitchToEnforce(t *testing.T) {
	m := testModel(t)
	dyn := kyvernoCluster(t, m)
	if actionKeys(m, cpolRes)["F"] != "policy-mode" {
		t.Fatal("no F on a policy")
	}
	showList(m, cpolRes, kube.Row{Name: "require-labels", Cells: []string{"require-labels"}})
	press(m, "F")
	c, ok := m.overlay.(*confirm)
	if !ok || !strings.Contains(c.msg, "from Audit to Enforce") {
		t.Fatalf("overlay = %T %+v", m.overlay, m.overlay)
	}
	press(m, "y")
	obj, _ := dyn.Resource(cpolRes.GVR()).Get(context.Background(), "require-labels", metav1.GetOptions{})
	if got := kube.PolicyMode(obj.Object); got != "Enforce" {
		t.Errorf("mode = %s (status %q)", got, m.status)
	}
}

func TestEditorShowsKyvernoDenial(t *testing.T) {
	m := testModel(t)
	m.client = &kube.Client{Perms: &kube.Permissions{}}
	m.openCreate(depRes, "default", "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web}\n")
	et := m.activeTab().(*editTab)
	m.Update(editSavedMsg{tab: et.tabID, err: &errString{`admission webhook "validate.kyverno.svc-fail" denied the request: 

resource Deployment/default/web was blocked due to the following policies 

require-labels:
  check-for-labels: 'validation error: label app is required'
`}})
	if got := strings.Join(et.diag, "\n"); !strings.Contains(got, "• require-labels/check-for-labels: label app is required") {
		t.Errorf("diag:\n%s", got)
	}
}

type errString struct{ s string }

func (e *errString) Error() string { return e.s }

func stripANSI(s string) string { return ansi.Strip(s) }
