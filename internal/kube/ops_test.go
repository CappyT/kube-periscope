package kube

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authv1 "k8s.io/api/authorization/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
)

func typedClient(readOnly bool, objs ...runtime.Object) (*Client, *fake.Clientset) {
	cs := fake.NewClientset(objs...)
	return &Client{Core: cs, ReadOnly: readOnly, Perms: &Permissions{}}, cs
}

func ctrlRef(kind, name string, uid types.UID) []metav1.OwnerReference {
	t := true
	return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: name, UID: uid, Controller: &t}}
}

func pod(ns, name, node string, owner []metav1.OwnerReference, mut ...func(*corev1.Pod)) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, UID: types.UID("uid-" + name), OwnerReferences: owner},
		Spec:       corev1.PodSpec{NodeName: node, Containers: []corev1.Container{{Name: "app", Image: "app:1"}}},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
	}
	for _, f := range mut {
		f(p)
	}
	return p
}

// evictions makes the fake clientset delete a pod on eviction; refuse lists
// pods whose first eviction gets a 429, as a PodDisruptionBudget does.
func evictions(cs *fake.Clientset, refuse map[string]bool) *[]string {
	var mu sync.Mutex
	var evicted []string
	cs.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		ev := a.(k8stesting.CreateAction).GetObject().(interface{ GetName() string })
		name := ev.GetName()
		mu.Lock()
		defer mu.Unlock()
		if refuse[name] {
			delete(refuse, name)
			return true, nil, apierrors.NewTooManyRequests("Cannot evict pod as it would violate the pod's disruption budget.", 0)
		}
		evicted = append(evicted, name)
		err := cs.Tracker().Delete(schema.GroupVersionResource{Version: "v1", Resource: "pods"}, a.GetNamespace(), name)
		return true, nil, err
	})
	return &evicted
}

func drainFixture() []runtime.Object {
	rs := ctrlRef("ReplicaSet", "web-abc", "rs-uid")
	ds := ctrlRef("DaemonSet", "agent", "ds-uid")
	return []runtime.Object{
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}},
		pod("default", "web-1", "n1", rs),
		pod("default", "web-2", "n1", rs),
		pod("kube-system", "agent-x", "n1", ds),
		pod("kube-system", "static", "n1", nil, func(p *corev1.Pod) {
			p.Annotations = map[string]string{corev1.MirrorPodAnnotationKey: "x"}
		}),
		pod("default", "elsewhere", "n2", rs),
	}
}

func TestPlanDrain(t *testing.T) {
	objs := append(drainFixture(),
		pod("default", "lonely", "n1", nil),
		pod("default", "cache", "n1", ctrlRef("ReplicaSet", "c", "c-uid"), func(p *corev1.Pod) {
			p.Spec.Volumes = []corev1.Volume{{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
		}),
	)
	c, _ := typedClient(false, objs...)
	plan, err := c.PlanDrain(context.Background(), "n1", DrainOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(plan.Evict, ","); got != "default/web-1,default/web-2" {
		t.Errorf("evict = %s", got)
	}
	if len(plan.Ignored) != 2 {
		t.Errorf("ignored = %v, want the DaemonSet and the static pod", plan.Ignored)
	}
	if len(plan.Problems) != 2 {
		t.Errorf("problems = %v, want the unmanaged and the emptyDir pods", plan.Problems)
	}
	plan, _ = c.PlanDrain(context.Background(), "n1", DrainOptions{Force: true, DeleteEmptyDirData: true})
	if len(plan.Problems) != 0 || len(plan.Evict) != 4 {
		t.Errorf("forced plan = %+v", plan)
	}
}

func TestDrainEvictsRespectingBudgets(t *testing.T) {
	c, cs := typedClient(false, drainFixture()...)
	evicted := evictions(cs, map[string]bool{"web-2": true})
	var out bytes.Buffer
	var mu sync.Mutex
	w := writerFunc(func(p []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return out.Write(p) })
	err := c.Drain(context.Background(), "n1", DrainOptions{RetryDelay: 10 * time.Millisecond, Timeout: 5 * time.Second}, w)
	if err != nil {
		t.Fatalf("drain: %v\n%s", err, out.String())
	}
	n, _ := cs.CoreV1().Nodes().Get(context.Background(), "n1", metav1.GetOptions{})
	if !n.Spec.Unschedulable {
		t.Error("node not cordoned")
	}
	if len(*evicted) != 2 {
		t.Errorf("evicted = %v", *evicted)
	}
	for _, name := range []string{"agent-x", "elsewhere"} {
		ns := "default"
		if name == "agent-x" {
			ns = "kube-system"
		}
		if _, err := cs.CoreV1().Pods(ns).Get(context.Background(), name, metav1.GetOptions{}); err != nil {
			t.Errorf("%s should stay: %v", name, err)
		}
	}
	log := out.String()
	for _, want := range []string{"cordoned", "disruption budget", "✓ default/web-1 evicted", "✓ default/web-2 evicted", "drained"} {
		if !strings.Contains(log, want) {
			t.Errorf("output lacks %q:\n%s", want, log)
		}
	}
}

func TestDrainStopsOnProblems(t *testing.T) {
	c, cs := typedClient(false, append(drainFixture(), pod("default", "lonely", "n1", nil))...)
	evicted := evictions(cs, nil)
	err := c.Drain(context.Background(), "n1", DrainOptions{}, &bytes.Buffer{})
	if err == nil || len(*evicted) != 0 {
		t.Errorf("drain with an unmanaged pod: err=%v evicted=%v", err, *evicted)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestCronJobs(t *testing.T) {
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "backup", UID: "cj-uid"},
		Spec: batchv1.CronJobSpec{Schedule: "@daily", JobTemplate: batchv1.JobTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "backup"}},
			Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				RestartPolicy: corev1.RestartPolicyNever, Containers: []corev1.Container{{Name: "b", Image: "backup:1"}}}}},
		}},
	}
	c, cs := typedClient(false, cj)
	ctx := context.Background()
	name, err := c.TriggerCronJob(ctx, "default", "backup")
	if err != nil {
		t.Fatal(err)
	}
	job, err := cs.BatchV1().Jobs("default").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(name, "backup-manual-") || job.Labels["app"] != "backup" ||
		job.Spec.Template.Spec.Containers[0].Image != "backup:1" || job.Annotations["cronjob.kubernetes.io/instantiate"] != "manual" {
		t.Errorf("job = %+v", job)
	}
	if len(job.OwnerReferences) != 1 || job.OwnerReferences[0].UID != "cj-uid" {
		t.Errorf("owner = %+v", job.OwnerReferences)
	}
	if err := c.SetCronJobSuspend(ctx, "default", "backup", true); err != nil {
		t.Fatal(err)
	}
	got, _ := cs.BatchV1().CronJobs("default").Get(ctx, "backup", metav1.GetOptions{})
	if got.Spec.Suspend == nil || !*got.Spec.Suspend {
		t.Error("not suspended")
	}

	ro, _ := typedClient(true, cj)
	if _, err := ro.TriggerCronJob(ctx, "default", "backup"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("trigger in read-only mode: %v", err)
	}
	if err := ro.SetCronJobSuspend(ctx, "default", "backup", true); !errors.Is(err, ErrReadOnly) {
		t.Errorf("suspend in read-only mode: %v", err)
	}
}

func deploymentHistory() []runtime.Object {
	sel := &metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}
	tmpl := func(image, hash string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "web", appsv1.DefaultDeploymentUniqueLabelKey: hash}},
			Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "web", Image: image}}},
		}
	}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web", UID: "dep-uid", Annotations: map[string]string{revisionAnnotation: "2"}},
		Spec:       appsv1.DeploymentSpec{Selector: sel, Template: tmpl("web:2", "")},
	}
	delete(dep.Spec.Template.Labels, appsv1.DefaultDeploymentUniqueLabelKey)
	rs := func(name, rev, image string) *appsv1.ReplicaSet {
		return &appsv1.ReplicaSet{
			ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: name, Labels: map[string]string{"app": "web"},
				Annotations: map[string]string{revisionAnnotation: rev}, OwnerReferences: ctrlRef("Deployment", "web", "dep-uid")},
			Spec: appsv1.ReplicaSetSpec{Selector: sel, Template: tmpl(image, name)},
		}
	}
	foreign := rs("other", "7", "other:1")
	foreign.OwnerReferences = nil
	return []runtime.Object{dep, rs("web-1", "1", "web:1"), rs("web-2", "2", "web:2"), foreign}
}

func TestRevisionsAndRollback(t *testing.T) {
	c, cs := typedClient(false, deploymentHistory()...)
	ctx := context.Background()
	revs, err := c.Revisions(ctx, deployRes, "default", "web")
	if err != nil {
		t.Fatal(err)
	}
	if len(revs) != 2 || revs[0].Number != 2 || !revs[0].Current || revs[1].Current || revs[1].Images[0] != "web:1" {
		t.Fatalf("revisions = %+v", revs)
	}
	if err := c.Rollback(ctx, deployRes, "default", "web", 2); err == nil {
		t.Error("rolling back to the current revision should fail")
	}
	if err := c.Rollback(ctx, deployRes, "default", "web", 9); err == nil {
		t.Error("rolling back to a missing revision should fail")
	}
	if err := c.Rollback(ctx, deployRes, "default", "web", 1); err != nil {
		t.Fatal(err)
	}
	d, _ := cs.AppsV1().Deployments("default").Get(ctx, "web", metav1.GetOptions{})
	if img := d.Spec.Template.Spec.Containers[0].Image; img != "web:1" {
		t.Errorf("image after rollback = %s", img)
	}
	if _, ok := d.Spec.Template.Labels[appsv1.DefaultDeploymentUniqueLabelKey]; ok {
		t.Error("the pod-template-hash label must not be copied")
	}
	ro, _ := typedClient(true, deploymentHistory()...)
	if err := ro.Rollback(ctx, deployRes, "default", "web", 1); !errors.Is(err, ErrReadOnly) {
		t.Errorf("rollback in read-only mode: %v", err)
	}
}

func TestRevisionImages(t *testing.T) {
	raw := []byte(`{"spec":{"template":{"spec":{"containers":[{"name":"db","image":"pg:16"}]}}}}`)
	if got := revisionImages(raw); len(got) != 1 || got[0] != "pg:16" {
		t.Errorf("images = %v", got)
	}
}

func TestSecretData(t *testing.T) {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "creds"},
		Type:       corev1.SecretTypeOpaque,
		Data: map[string][]byte{
			"password": []byte("hunter2"),
			"blob":     {0xff, 0xfe, 0x00},
			"config":   []byte("a: 1\nb: 2\n"),
		},
	}
	c, _ := typedClient(true, s)
	vs, typ, err := c.SecretData(context.Background(), "default", "creds")
	if err != nil {
		t.Fatal(err)
	}
	if typ != "Opaque" || len(vs) != 3 {
		t.Fatalf("type %s, values %+v", typ, vs)
	}
	if vs[0].Key != "blob" || !vs[0].Binary || vs[0].Size != 3 {
		t.Errorf("blob = %+v", vs[0])
	}
	if vs[2].Key != "password" || vs[2].Value != "hunter2" {
		t.Errorf("password = %+v", vs[2])
	}
}

func TestDebugContainer(t *testing.T) {
	c, cs := typedClient(false, pod("default", "web-1", "n1", nil))
	ctx := context.Background()
	name, err := c.AddDebugContainer(ctx, "default", "web-1", "app", "busybox:1.37")
	if err != nil {
		t.Fatal(err)
	}
	p, _ := cs.CoreV1().Pods("default").Get(ctx, "web-1", metav1.GetOptions{})
	if len(p.Spec.EphemeralContainers) != 1 {
		t.Fatalf("ephemeral containers = %+v", p.Spec.EphemeralContainers)
	}
	ec := p.Spec.EphemeralContainers[0]
	if ec.Name != name || ec.Image != "busybox:1.37" || ec.TargetContainerName != "app" || !ec.TTY {
		t.Errorf("ephemeral container = %+v", ec)
	}

	// running → ready; image pull error → fails at once
	p.Status.EphemeralContainerStatuses = []corev1.ContainerStatus{{Name: name, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
	cs.CoreV1().Pods("default").UpdateStatus(ctx, p, metav1.UpdateOptions{})
	if err := c.WaitContainerRunning(ctx, "default", "web-1", name, time.Second); err != nil {
		t.Errorf("wait: %v", err)
	}
	p.Status.EphemeralContainerStatuses[0].State = corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "not found"}}
	cs.CoreV1().Pods("default").UpdateStatus(ctx, p, metav1.UpdateOptions{})
	if err := c.WaitContainerRunning(ctx, "default", "web-1", name, 5*time.Second); err == nil || !strings.Contains(err.Error(), "ImagePullBackOff") {
		t.Errorf("wait on a pull error: %v", err)
	}

	ro, _ := typedClient(true, pod("default", "web-1", "n1", nil))
	if _, err := ro.AddDebugContainer(ctx, "default", "web-1", "app", "busybox"); !errors.Is(err, ErrReadOnly) {
		t.Errorf("debug in read-only mode: %v", err)
	}
}

func TestNodeShellPod(t *testing.T) {
	c, cs := typedClient(false)
	ctx := context.Background()
	name, err := c.CreateNodeShellPod(ctx, "default", "n1", "busybox:1.37")
	if err != nil {
		t.Fatal(err)
	}
	p, err := cs.CoreV1().Pods("default").Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := p.Spec
	if s.NodeName != "n1" || !s.HostPID || !s.HostNetwork || s.Containers[0].SecurityContext == nil ||
		!*s.Containers[0].SecurityContext.Privileged || len(s.Tolerations) != 1 {
		t.Errorf("spec = %+v", s)
	}
	if err := c.DeletePodNow(ctx, "default", name); err != nil {
		t.Fatal(err)
	}
	if err := c.DeletePodNow(ctx, "default", name); err != nil {
		t.Errorf("deleting a pod already gone: %v", err)
	}
}

func TestEventSelector(t *testing.T) {
	pods := Resource{Version: "v1", Name: "pods", Kind: "Pod", Namespaced: true}
	nodes := Resource{Version: "v1", Name: "nodes", Kind: "Node"}
	if got := EventSelector(pods, "default", "web-1", "u1"); got != "involvedObject.name=web-1,involvedObject.kind=Pod,involvedObject.namespace=default,involvedObject.uid=u1" {
		t.Errorf("pod selector = %s", got)
	}
	if got := EventSelector(nodes, "", "n1", ""); got != "involvedObject.name=n1,involvedObject.kind=Node" {
		t.Errorf("node selector = %s", got)
	}
}

func TestPermissions(t *testing.T) {
	c, cs := typedClient(false)
	var asked int
	var mu sync.Mutex
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		asked++
		mu.Unlock()
		r := a.(k8stesting.CreateAction).GetObject().(*authv1.SelfSubjectAccessReview)
		ra := r.Spec.ResourceAttributes
		r.Status.Allowed = ra.Verb != "delete" && ra.Subresource != "exec"
		return true, r, nil
	})
	del := AccessFor("delete", deployRes, "", "default")
	exec := AccessFor("create", Resource{Version: "v1", Name: "pods", Namespaced: true}, "exec", "default")
	get := AccessFor("get", deployRes, "", "default")
	if _, known := c.Perms.Get(del); known {
		t.Fatal("nothing asked yet")
	}
	missing := c.Perms.Missing([]Access{del, exec, get, del})
	if len(missing) != 3 {
		t.Fatalf("missing = %v", missing)
	}
	if again := c.Perms.Missing([]Access{del}); len(again) != 0 {
		t.Error("an access being checked is asked again")
	}
	c.Check(context.Background(), missing)
	for a, want := range map[Access]bool{del: false, exec: false, get: true} {
		if allowed, known := c.Perms.Get(a); !known || allowed != want {
			t.Errorf("%+v: allowed=%v known=%v, want %v", a, allowed, known, want)
		}
	}
	if asked != 3 {
		t.Errorf("asked %d times", asked)
	}
	nodes := Resource{Version: "v1", Name: "nodes"}
	if a := AccessFor("patch", nodes, "", "default"); a.Namespace != "" {
		t.Error("cluster-scoped access with a namespace")
	}
}
