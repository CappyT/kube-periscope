package kube

import (
	"context"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
)

func relCatalog() *Catalog {
	r := func(group, name, kind string, namespaced bool) Resource {
		v := "v1"
		return Resource{Group: group, Version: v, Name: name, Kind: kind, Namespaced: namespaced, Verbs: []string{"get", "list"}}
	}
	return &Catalog{All: []Resource{
		r("", "pods", "Pod", true), r("", "services", "Service", true), r("", "configmaps", "ConfigMap", true),
		r("", "secrets", "Secret", true), r("", "serviceaccounts", "ServiceAccount", true),
		r("", "persistentvolumeclaims", "PersistentVolumeClaim", true), r("", "nodes", "Node", false),
		r("apps", "deployments", "Deployment", true), r("apps", "replicasets", "ReplicaSet", true),
		r("apps", "statefulsets", "StatefulSet", true), r("apps", "controllerrevisions", "ControllerRevision", true),
		r("batch", "jobs", "Job", true), r("networking.k8s.io", "ingresses", "Ingress", true),
		r("autoscaling", "horizontalpodautoscalers", "HorizontalPodAutoscaler", true),
	}}
}

func relClient(objs ...runtime.Object) *Client {
	cat := relCatalog()
	kinds := map[schema.GroupVersionResource]string{}
	for _, r := range cat.All {
		kinds[r.GVR()] = r.Kind + "List"
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme.Scheme, kinds, objs...)
	return &Client{Core: fake.NewClientset(objs...), Dyn: dyn, Perms: &Permissions{}}
}

func TestRelatedTo(t *testing.T) {
	labels := map[string]string{"app": "web"}
	dep := &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web", UID: "dep-uid"},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					ServiceAccountName: "web-sa",
					Containers: []corev1.Container{{Name: "web", Image: "web:1",
						EnvFrom: []corev1.EnvFromSource{{ConfigMapRef: &corev1.ConfigMapEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "web-config"}}}},
						Env: []corev1.EnvVar{{Name: "PW", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "web-secret"}, Key: "pw"}}}},
					}},
				},
			},
		},
	}
	rs := &appsv1.ReplicaSet{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "ReplicaSet"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-abc", UID: "rs-uid", OwnerReferences: ctrlRef("Deployment", "web", "dep-uid")},
	}
	p := pod("default", "web-abc-1", "n1", ctrlRef("ReplicaSet", "web-abc", "rs-uid"), func(p *corev1.Pod) {
		p.TypeMeta = metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}
		p.Labels = labels
		p.Spec = *dep.Spec.Template.Spec.DeepCopy()
		p.Spec.NodeName = "n1"
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "app", Ready: true}}
	})
	svc := &corev1.Service{
		TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec:       corev1.ServiceSpec{Selector: labels, Type: corev1.ServiceTypeClusterIP},
	}
	cm := &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-config"}}
	pathType := networkingv1.PathTypePrefix
	ing := &networkingv1.Ingress{
		TypeMeta:   metav1.TypeMeta{APIVersion: "networking.k8s.io/v1", Kind: "Ingress"},
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web"},
		Spec: networkingv1.IngressSpec{Rules: []networkingv1.IngressRule{{Host: "web.example", IngressRuleValue: networkingv1.IngressRuleValue{
			HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{{Path: "/", PathType: &pathType,
				Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "web"}}}}}}}}},
	}
	c := relClient(dep, rs, p, svc, cm, ing)
	cat := relCatalog()
	ctx := context.Background()

	lines := func(items []Related) string {
		var b strings.Builder
		for _, it := range items {
			b.WriteString(strings.Repeat("  ", it.Depth))
			if it.Header != "" {
				b.WriteString("[" + it.Header + "]\n")
				continue
			}
			b.WriteString(it.Kind + " " + it.Name)
			if it.Missing {
				b.WriteString(" (missing)")
			}
			b.WriteString("\n")
		}
		return b.String()
	}

	depRes, _ := cat.Find("deployments.apps")
	items, err := c.RelatedTo(ctx, cat, depRes, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	got := lines(items)
	for _, want := range []string{
		"Deployment web\n", "  [owns]\n", "    ReplicaSet web-abc\n", "      Pod web-abc-1\n",
		"  [uses]\n", "ServiceAccount web-sa (missing)", "ConfigMap web-config\n", "Secret web-secret (missing)",
		"  [selected by]\n", "    Service web\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("deployment relations lack %q:\n%s", want, got)
		}
	}

	podRes, _ := cat.Find("pods")
	items, err = c.RelatedTo(ctx, cat, podRes, "default", "web-abc-1")
	if err != nil {
		t.Fatal(err)
	}
	got = lines(items)
	for _, want := range []string{"[owned by]", "ReplicaSet web-abc\n", "      Deployment web\n", "[runs on]", "Node n1 (missing)", "Service web"} {
		if !strings.Contains(got, want) {
			t.Errorf("pod relations lack %q:\n%s", want, got)
		}
	}

	svcRes, _ := cat.Find("services")
	items, _ = c.RelatedTo(ctx, cat, svcRes, "default", "web")
	got = lines(items)
	for _, want := range []string{"[selects]", "Pod web-abc-1", "[routed from]", "Ingress web"} {
		if !strings.Contains(got, want) {
			t.Errorf("service relations lack %q:\n%s", want, got)
		}
	}

	cmRes, _ := cat.Find("configmaps")
	items, _ = c.RelatedTo(ctx, cat, cmRes, "default", "web-config")
	if got = lines(items); !strings.Contains(got, "[used by]") || !strings.Contains(got, "Pod web-abc-1") {
		t.Errorf("config map relations:\n%s", got)
	}
}
