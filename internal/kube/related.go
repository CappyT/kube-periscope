package kube

import (
	"context"
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ByGroupKind finds the resource serving a kind of an API group.
func (c *Catalog) ByGroupKind(group, kind string) (Resource, bool) {
	for _, r := range c.All {
		if r.Group == group && r.Kind == kind {
			return r, true
		}
	}
	return Resource{}, false
}

// Related is one line of the relations view of an object.
type Related struct {
	Depth     int
	Header    string   // a section title ("owned by", "owns", ...) instead of an object
	Res       Resource // zero for a kind the catalog does not serve
	Kind      string
	Namespace string
	Name      string
	Status    string
	Missing   bool // referenced but not found
}

// Label is how a line names its object.
func (r Related) Label() string {
	s := r.Kind + " " + r.Name
	if r.Namespace != "" {
		s = r.Kind + " " + r.Namespace + "/" + r.Name
	}
	return s
}

// relCtx caches the lists made while computing one view.
type relCtx struct {
	c     *Client
	cat   *Catalog
	ns    string
	lists map[string][]unstructured.Unstructured
	seen  map[string]bool
	out   []Related
}

func (x *relCtx) list(ctx context.Context, r Resource) []unstructured.Unstructured {
	if l, ok := x.lists[r.ID()]; ok {
		return l
	}
	l, err := x.c.List(ctx, r, x.ns)
	if err != nil {
		l = nil
	}
	x.lists[r.ID()] = l
	return l
}

func (x *relCtx) res(group, kind string) (Resource, bool) {
	if x.cat == nil {
		return Resource{}, false
	}
	return x.cat.ByGroupKind(group, kind)
}

func (x *relCtx) find(id string) (Resource, bool) {
	if x.cat == nil {
		return Resource{}, false
	}
	return x.cat.Find(id)
}

func (x *relCtx) header(depth int, title string) {
	x.out = append(x.out, Related{Depth: depth, Header: title})
}

func (x *relCtx) add(depth int, r Resource, obj *unstructured.Unstructured) {
	x.out = append(x.out, Related{Depth: depth, Res: r, Kind: r.Kind, Namespace: obj.GetNamespace(), Name: obj.GetName(), Status: objStatus(obj)})
}

func (x *relCtx) missing(depth int, r Resource, kind, ns, name string) {
	x.out = append(x.out, Related{Depth: depth, Res: r, Kind: kind, Namespace: ns, Name: name, Missing: true, Status: "not found"})
}

// RelatedTo computes the relations view of an object: who owns it, what it
// owns (down to pods), what selects it or what it selects, what it uses
// (config maps, secrets, claims, service account, node) and who uses it.
func (c *Client) RelatedTo(ctx context.Context, cat *Catalog, r Resource, ns, name string) ([]Related, error) {
	root, err := c.Get(ctx, r, ns, name)
	if err != nil {
		return nil, err
	}
	x := &relCtx{c: c, cat: cat, ns: ns, lists: map[string][]unstructured.Unstructured{}, seen: map[string]bool{}}
	x.seen[string(root.GetUID())] = true
	x.add(0, r, root)

	// Owners, up to the top.
	if refs := root.GetOwnerReferences(); len(refs) > 0 {
		x.header(1, "owned by")
		x.owners(ctx, root, 2)
	}

	// Children (owner references), two levels down.
	if r.Namespaced && !r.Is("", "pods") && !r.Is("", "configmaps") && !r.Is("", "secrets") {
		mark := len(x.out)
		x.header(1, "owns")
		if n := x.children(ctx, r, root, 2, 3); n == 0 {
			x.out = x.out[:mark]
		}
	}

	switch {
	case r.Is("", "pods"):
		var p corev1.Pod
		if runtime.DefaultUnstructuredConverter.FromUnstructured(root.Object, &p) == nil {
			if p.Spec.NodeName != "" {
				x.header(1, "runs on")
				x.named(ctx, "nodes", "Node", "", p.Spec.NodeName, 2)
			}
			x.uses(ctx, p.Namespace, p.Spec)
			x.selectedBy(ctx, p.Labels)
		}
	case podTemplated(r):
		if tmpl, ok := podTemplate(root); ok {
			x.uses(ctx, ns, tmpl.Spec)
			x.selectedBy(ctx, tmpl.Labels)
		}
		x.scaledBy(ctx, r, name)
	case r.Is("", "services"):
		sel, _, _ := unstructured.NestedStringMap(root.Object, "spec", "selector")
		if len(sel) > 0 {
			x.podsMatching(ctx, "selects", labels.SelectorFromSet(sel))
		}
		x.ingressesTo(ctx, name)
	case r.Is("networking.k8s.io", "ingresses"):
		x.ingressRefs(ctx, root)
	case r.Is("", "persistentvolumeclaims"):
		vol, _, _ := unstructured.NestedString(root.Object, "spec", "volumeName")
		if vol != "" {
			x.header(1, "bound to")
			x.named(ctx, "persistentvolumes", "PersistentVolume", "", vol, 2)
		}
		x.storageClass(ctx, root)
		x.podsUsing(ctx, func(s corev1.PodSpec) bool {
			for _, v := range s.Volumes {
				if v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == name {
					return true
				}
			}
			return false
		})
	case r.Is("", "persistentvolumes"):
		cns, _, _ := unstructured.NestedString(root.Object, "spec", "claimRef", "namespace")
		cn, _, _ := unstructured.NestedString(root.Object, "spec", "claimRef", "name")
		if cn != "" {
			x.header(1, "bound to")
			x.named(ctx, "persistentvolumeclaims", "PersistentVolumeClaim", cns, cn, 2)
		}
		x.storageClass(ctx, root)
	case r.Is("", "configmaps"), r.Is("", "secrets"):
		kind := r.Kind
		x.podsUsing(ctx, func(s corev1.PodSpec) bool { return specUses(s, kind, name) })
	case r.Is("", "serviceaccounts"):
		x.podsUsing(ctx, func(s corev1.PodSpec) bool {
			return s.ServiceAccountName == name || name == "default" && s.ServiceAccountName == ""
		})
	case r.Is("", "nodes"):
		l, err := c.Core.CoreV1().Pods("").List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + name})
		if err == nil {
			pr, _ := x.find("pods")
			sort.Slice(l.Items, func(i, j int) bool {
				return l.Items[i].Namespace+"/"+l.Items[i].Name < l.Items[j].Namespace+"/"+l.Items[j].Name
			})
			first := true
			for _, p := range l.Items {
				if p.Spec.NodeName != name {
					continue
				}
				if first {
					x.header(1, "runs")
					first = false
				}
				x.out = append(x.out, Related{Depth: 2, Res: pr, Kind: "Pod", Namespace: p.Namespace, Name: p.Name, Status: podStatus(&p)})
			}
		}
	case r.Is("autoscaling", "horizontalpodautoscalers"):
		kind, _, _ := unstructured.NestedString(root.Object, "spec", "scaleTargetRef", "kind")
		tn, _, _ := unstructured.NestedString(root.Object, "spec", "scaleTargetRef", "name")
		av, _, _ := unstructured.NestedString(root.Object, "spec", "scaleTargetRef", "apiVersion")
		if tr, ok := x.res(groupOf(av), kind); ok && tn != "" {
			x.header(1, "scales")
			x.named(ctx, tr.ID(), kind, ns, tn, 2)
		}
	}
	return x.out, nil
}

func groupOf(apiVersion string) string {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return ""
	}
	return gv.Group
}

func podTemplated(r Resource) bool {
	switch r.ID() {
	case "deployments.apps", "statefulsets.apps", "daemonsets.apps", "replicasets.apps", "jobs.batch", "cronjobs.batch", "replicationcontrollers":
		return true
	}
	return false
}

func podTemplate(obj *unstructured.Unstructured) (corev1.PodTemplateSpec, bool) {
	path := []string{"spec", "template"}
	if obj.GetKind() == "CronJob" {
		path = []string{"spec", "jobTemplate", "spec", "template"}
	}
	raw, ok, _ := unstructured.NestedMap(obj.Object, path...)
	var t corev1.PodTemplateSpec
	if !ok || runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &t) != nil {
		return t, false
	}
	return t, true
}

// owners adds the owner chain of obj.
func (x *relCtx) owners(ctx context.Context, obj *unstructured.Unstructured, depth int) {
	if depth > 6 {
		return
	}
	for _, o := range obj.GetOwnerReferences() {
		r, ok := x.res(groupOf(o.APIVersion), o.Kind)
		if !ok {
			x.out = append(x.out, Related{Depth: depth, Kind: o.Kind, Namespace: obj.GetNamespace(), Name: o.Name})
			continue
		}
		ns := obj.GetNamespace()
		if !r.Namespaced {
			ns = ""
		}
		owner, err := x.c.Get(ctx, r, ns, o.Name)
		if err != nil {
			x.missing(depth, r, o.Kind, ns, o.Name)
			continue
		}
		x.seen[string(owner.GetUID())] = true
		x.add(depth, r, owner)
		x.owners(ctx, owner, depth+1)
	}
}

// childKinds are the kinds searched for objects owned by another.
var childKinds = []string{"pods", "replicasets.apps", "jobs.batch", "persistentvolumeclaims", "services",
	"secrets", "configmaps", "deployments.apps", "statefulsets.apps", "controllerrevisions.apps"}

// children adds the objects owned by obj, recursively; it returns how many
// were added.
func (x *relCtx) children(ctx context.Context, r Resource, obj *unstructured.Unstructured, depth, maxDepth int) int {
	if depth > maxDepth {
		return 0
	}
	uid := obj.GetUID()
	kinds := append([]string(nil), childKinds...)
	if x.cat != nil && r.Group != "" && !strings.HasSuffix(r.Group, ".k8s.io") && r.Group != "apps" && r.Group != "batch" {
		// Objects of the same API group (a CRD's own children).
		n := 0
		for _, cr := range x.cat.All {
			if cr.Group == r.Group && cr.Namespaced && n < 12 {
				kinds = append(kinds, cr.ID())
				n++
			}
		}
	}
	added := 0
	for _, id := range kinds {
		cr, ok := x.find(id)
		if !ok {
			continue
		}
		var owned []*unstructured.Unstructured
		items := x.list(ctx, cr)
		for i := range items {
			it := &items[i]
			for _, o := range it.GetOwnerReferences() {
				if o.UID == uid && !x.seen[string(it.GetUID())] {
					owned = append(owned, it)
					break
				}
			}
		}
		sort.Slice(owned, func(i, j int) bool { return owned[i].GetName() < owned[j].GetName() })
		for _, it := range owned {
			x.seen[string(it.GetUID())] = true
			if cr.Is("apps", "controllerrevisions") {
				continue // the rollout history has its own view
			}
			x.add(depth, cr, it)
			added++
			if cr.Is("", "pods") {
				continue
			}
			added += x.children(ctx, cr, it, depth+1, maxDepth)
		}
	}
	return added
}

// named adds one object referenced by name.
func (x *relCtx) named(ctx context.Context, id, kind, ns, name string, depth int) {
	r, ok := x.find(id)
	if !ok {
		x.out = append(x.out, Related{Depth: depth, Kind: kind, Namespace: ns, Name: name})
		return
	}
	if !r.Namespaced {
		ns = ""
	}
	obj, err := x.c.Get(ctx, r, ns, name)
	if err != nil {
		x.missing(depth, r, kind, ns, name)
		return
	}
	x.add(depth, r, obj)
}

// uses adds what a pod spec refers to.
func (x *relCtx) uses(ctx context.Context, ns string, s corev1.PodSpec) {
	type ref struct{ id, kind, name string }
	var refs []ref
	seen := map[string]bool{}
	add := func(id, kind, name string) {
		if name != "" && !seen[kind+"/"+name] {
			seen[kind+"/"+name] = true
			refs = append(refs, ref{id, kind, name})
		}
	}
	sa := s.ServiceAccountName
	if sa == "" {
		sa = "default"
	}
	add("serviceaccounts", "ServiceAccount", sa)
	for _, v := range s.Volumes {
		switch {
		case v.ConfigMap != nil:
			add("configmaps", "ConfigMap", v.ConfigMap.Name)
		case v.Secret != nil:
			add("secrets", "Secret", v.Secret.SecretName)
		case v.PersistentVolumeClaim != nil:
			add("persistentvolumeclaims", "PersistentVolumeClaim", v.PersistentVolumeClaim.ClaimName)
		case v.Projected != nil:
			for _, src := range v.Projected.Sources {
				if src.ConfigMap != nil {
					add("configmaps", "ConfigMap", src.ConfigMap.Name)
				}
				if src.Secret != nil {
					add("secrets", "Secret", src.Secret.Name)
				}
			}
		}
	}
	for _, ps := range s.ImagePullSecrets {
		add("secrets", "Secret", ps.Name)
	}
	for _, ct := range append(append([]corev1.Container(nil), s.InitContainers...), s.Containers...) {
		for _, ef := range ct.EnvFrom {
			if ef.ConfigMapRef != nil {
				add("configmaps", "ConfigMap", ef.ConfigMapRef.Name)
			}
			if ef.SecretRef != nil {
				add("secrets", "Secret", ef.SecretRef.Name)
			}
		}
		for _, e := range ct.Env {
			if e.ValueFrom == nil {
				continue
			}
			if e.ValueFrom.ConfigMapKeyRef != nil {
				add("configmaps", "ConfigMap", e.ValueFrom.ConfigMapKeyRef.Name)
			}
			if e.ValueFrom.SecretKeyRef != nil {
				add("secrets", "Secret", e.ValueFrom.SecretKeyRef.Name)
			}
		}
	}
	if len(refs) == 0 {
		return
	}
	x.header(1, "uses")
	for _, r := range refs {
		x.named(ctx, r.id, r.kind, ns, r.name, 2)
	}
}

// specUses reports whether a pod spec refers to the config map or secret.
func specUses(s corev1.PodSpec, kind, name string) bool {
	for _, v := range s.Volumes {
		if kind == "ConfigMap" && v.ConfigMap != nil && v.ConfigMap.Name == name ||
			kind == "Secret" && v.Secret != nil && v.Secret.SecretName == name {
			return true
		}
		if v.Projected != nil {
			for _, src := range v.Projected.Sources {
				if kind == "ConfigMap" && src.ConfigMap != nil && src.ConfigMap.Name == name ||
					kind == "Secret" && src.Secret != nil && src.Secret.Name == name {
					return true
				}
			}
		}
	}
	if kind == "Secret" {
		for _, ps := range s.ImagePullSecrets {
			if ps.Name == name {
				return true
			}
		}
	}
	for _, ct := range append(append([]corev1.Container(nil), s.InitContainers...), s.Containers...) {
		for _, ef := range ct.EnvFrom {
			if kind == "ConfigMap" && ef.ConfigMapRef != nil && ef.ConfigMapRef.Name == name ||
				kind == "Secret" && ef.SecretRef != nil && ef.SecretRef.Name == name {
				return true
			}
		}
		for _, e := range ct.Env {
			if e.ValueFrom == nil {
				continue
			}
			if kind == "ConfigMap" && e.ValueFrom.ConfigMapKeyRef != nil && e.ValueFrom.ConfigMapKeyRef.Name == name ||
				kind == "Secret" && e.ValueFrom.SecretKeyRef != nil && e.ValueFrom.SecretKeyRef.Name == name {
				return true
			}
		}
	}
	return false
}

// podsUsing adds the pods of the namespace whose spec matches.
func (x *relCtx) podsUsing(ctx context.Context, match func(corev1.PodSpec) bool) {
	l, err := x.c.Core.CoreV1().Pods(x.ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return
	}
	pr, _ := x.find("pods")
	first := true
	for _, p := range l.Items {
		if !match(p.Spec) {
			continue
		}
		if first {
			x.header(1, "used by")
			first = false
		}
		x.out = append(x.out, Related{Depth: 2, Res: pr, Kind: "Pod", Namespace: p.Namespace, Name: p.Name, Status: podStatus(&p)})
	}
}

// podsMatching adds the pods of the namespace matching a selector.
func (x *relCtx) podsMatching(ctx context.Context, title string, sel labels.Selector) {
	l, err := x.c.Core.CoreV1().Pods(x.ns).List(ctx, metav1.ListOptions{LabelSelector: sel.String()})
	if err != nil || len(l.Items) == 0 {
		return
	}
	pr, _ := x.find("pods")
	x.header(1, title)
	sort.Slice(l.Items, func(i, j int) bool { return l.Items[i].Name < l.Items[j].Name })
	for _, p := range l.Items {
		x.out = append(x.out, Related{Depth: 2, Res: pr, Kind: "Pod", Namespace: p.Namespace, Name: p.Name, Status: podStatus(&p)})
	}
}

// selectedBy adds the services whose selector matches the pod labels.
func (x *relCtx) selectedBy(ctx context.Context, lbls map[string]string) {
	if len(lbls) == 0 {
		return
	}
	l, err := x.c.Core.CoreV1().Services(x.ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return
	}
	sr, _ := x.find("services")
	first := true
	for _, s := range l.Items {
		if len(s.Spec.Selector) == 0 || !labels.SelectorFromSet(s.Spec.Selector).Matches(labels.Set(lbls)) {
			continue
		}
		if first {
			x.header(1, "selected by")
			first = false
		}
		x.out = append(x.out, Related{Depth: 2, Res: sr, Kind: "Service", Namespace: s.Namespace, Name: s.Name, Status: string(s.Spec.Type)})
	}
}

// scaledBy adds the HorizontalPodAutoscalers targeting a workload.
func (x *relCtx) scaledBy(ctx context.Context, r Resource, name string) {
	hr, ok := x.find("horizontalpodautoscalers.autoscaling")
	if !ok {
		return
	}
	first := true
	for _, h := range x.list(ctx, hr) {
		kind, _, _ := unstructured.NestedString(h.Object, "spec", "scaleTargetRef", "kind")
		tn, _, _ := unstructured.NestedString(h.Object, "spec", "scaleTargetRef", "name")
		if kind != r.Kind || tn != name {
			continue
		}
		if first {
			x.header(1, "scaled by")
			first = false
		}
		x.add(2, hr, &h)
	}
}

// ingressesTo adds the ingresses routing to a service.
func (x *relCtx) ingressesTo(ctx context.Context, service string) {
	ir, ok := x.find("ingresses.networking.k8s.io")
	if !ok {
		return
	}
	first := true
	for _, ing := range x.list(ctx, ir) {
		found := false
		for _, s := range ingressServices(&ing) {
			if s == service {
				found = true
			}
		}
		if !found {
			continue
		}
		if first {
			x.header(1, "routed from")
			first = false
		}
		x.add(2, ir, &ing)
	}
}

func ingressServices(ing *unstructured.Unstructured) []string {
	var out []string
	if n, ok, _ := unstructured.NestedString(ing.Object, "spec", "defaultBackend", "service", "name"); ok {
		out = append(out, n)
	}
	rules, _, _ := unstructured.NestedSlice(ing.Object, "spec", "rules")
	for _, r := range rules {
		rm, _ := r.(map[string]any)
		paths, _, _ := unstructured.NestedSlice(rm, "http", "paths")
		for _, p := range paths {
			pm, _ := p.(map[string]any)
			if n, ok, _ := unstructured.NestedString(pm, "backend", "service", "name"); ok {
				out = append(out, n)
			}
		}
	}
	return out
}

// ingressRefs adds the services and TLS secrets of an ingress.
func (x *relCtx) ingressRefs(ctx context.Context, ing *unstructured.Unstructured) {
	seen := map[string]bool{}
	var svcs []string
	for _, s := range ingressServices(ing) {
		if !seen[s] {
			seen[s] = true
			svcs = append(svcs, s)
		}
	}
	if len(svcs) > 0 {
		x.header(1, "routes to")
		for _, s := range svcs {
			x.named(ctx, "services", "Service", x.ns, s, 2)
		}
	}
	tls, _, _ := unstructured.NestedSlice(ing.Object, "spec", "tls")
	var secrets []string
	for _, t := range tls {
		tm, _ := t.(map[string]any)
		if n, _ := tm["secretName"].(string); n != "" && !seen["secret/"+n] {
			seen["secret/"+n] = true
			secrets = append(secrets, n)
		}
	}
	if len(secrets) > 0 {
		x.header(1, "uses")
		for _, s := range secrets {
			x.named(ctx, "secrets", "Secret", x.ns, s, 2)
		}
	}
}

func (x *relCtx) storageClass(ctx context.Context, obj *unstructured.Unstructured) {
	sc, _, _ := unstructured.NestedString(obj.Object, "spec", "storageClassName")
	if sc == "" {
		return
	}
	x.header(1, "storage class")
	x.named(ctx, "storageclasses.storage.k8s.io", "StorageClass", "", sc, 2)
}

// objStatus is a short status of an object for the relations view.
func objStatus(obj *unstructured.Unstructured) string {
	if obj.GetKind() == "Pod" {
		var p corev1.Pod
		if runtime.DefaultUnstructuredConverter.FromUnstructured(obj.Object, &p) == nil {
			return podStatus(&p)
		}
	}
	if spec, ok, _ := unstructured.NestedInt64(obj.Object, "spec", "replicas"); ok {
		ready, _, _ := unstructured.NestedInt64(obj.Object, "status", "readyReplicas")
		return fmt.Sprintf("%d/%d ready", ready, spec)
	}
	if ph, ok, _ := unstructured.NestedString(obj.Object, "status", "phase"); ok {
		return ph
	}
	if s, _, _, ok := Condition(obj.Object, "Ready"); ok {
		if s == "True" {
			return "Ready"
		}
		return "NotReady"
	}
	if s, _, _, ok := Condition(obj.Object, "Complete"); ok && s == "True" {
		return "Complete"
	}
	return ""
}

// podStatus is the pod's phase, or the reason a container is waiting or
// terminated (CrashLoopBackOff, ...), with the ready count.
func podStatus(p *corev1.Pod) string {
	status := string(p.Status.Phase)
	if p.DeletionTimestamp != nil {
		status = "Terminating"
	}
	ready := 0
	for _, s := range p.Status.ContainerStatuses {
		if s.Ready {
			ready++
		}
		if s.State.Waiting != nil && s.State.Waiting.Reason != "" {
			status = s.State.Waiting.Reason
		} else if s.State.Terminated != nil && s.State.Terminated.Reason != "" && p.Status.Phase == corev1.PodRunning {
			status = s.State.Terminated.Reason
		}
	}
	return fmt.Sprintf("%s %d/%d", status, ready, len(p.Spec.Containers))
}
