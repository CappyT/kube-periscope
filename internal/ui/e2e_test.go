package ui

import (
	"context"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	k8stesting "k8s.io/client-go/testing"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// End-to-end tests of actions: keys go through the model, the commands it
// returns run against fake clients, and their messages come back, as the
// Bubble Tea runtime would do.

// runCmd executes cmd and feeds what it returns back into the model,
// recursively (batches included). Commands that wait for timers are
// skipped (status expiry, redraw ticks).
// cmdWait is how long runCmd waits for a command before taking it for a
// timer.
var cmdWait = 200 * time.Millisecond

func runCmd(m *Model, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	done := make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(cmdWait):
		return // a timer (tea.Tick): not needed here
	}
	switch msg := msg.(type) {
	case nil:
	case tea.BatchMsg:
		for _, c := range msg {
			runCmd(m, c)
		}
	default:
		_, next := m.Update(msg)
		runCmd(m, next)
	}
}

func press(m *Model, keys ...string) {
	for _, k := range keys {
		var msg tea.KeyMsg
		switch k {
		case "enter":
			msg = tea.KeyMsg{Type: tea.KeyEnter}
		case "ctrl+d":
			msg = tea.KeyMsg{Type: tea.KeyCtrlD}
		case "down":
			msg = tea.KeyMsg{Type: tea.KeyDown}
		default:
			msg = tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(k)}
		}
		_, cmd := m.Update(msg)
		runCmd(m, cmd)
	}
}

// fakeCluster connects m to fake clients holding objs.
func fakeCluster(t *testing.T, m *Model, objs ...runtime.Object) (*fake.Clientset, *dynfake.FakeDynamicClient) {
	t.Helper()
	cs := fake.NewClientset(objs...)
	kinds := map[schema.GroupVersionResource]string{}
	for _, r := range []kube.Resource{podsRes, secretsRes, cronjobsRes, deploysRes, nodesResource} {
		kinds[r.GVR()] = r.Kind + "List"
	}
	dyn := dynfake.NewSimpleDynamicClientWithCustomListKinds(scheme.Scheme, kinds, objs...)
	m.client = &kube.Client{Context: "fake", Core: cs, Dyn: dyn, Perms: &kube.Permissions{}}
	// every permission granted
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(a k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, nil
	})
	return cs, dyn
}

// showList opens a list of r with rows (the watch is not started).
func showList(m *Model, r kube.Resource, rows ...kube.Row) *listTab {
	l := &listTab{tabID: m.newID(), res: r, filter: newListFilter(), lastRow: -1, ns: "default"}
	m.addTab(l)
	l.apply(kube.Update{Table: &kube.Table{Columns: []kube.Column{{Name: "Name"}}, Rows: rows}})
	return l
}

func TestE2EDeletePod(t *testing.T) {
	m := testModel(t)
	p := &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-1"}}
	_, dyn := fakeCluster(t, m, p)
	showList(m, podsRes, kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}})
	press(m, "ctrl+d")
	c, ok := m.overlay.(*confirm)
	if !ok || !strings.Contains(c.msg, "Delete pod/web-1") {
		t.Fatalf("overlay = %T", m.overlay)
	}
	press(m, "y")
	if _, err := dyn.Resource(podsRes.GVR()).Namespace("default").Get(context.Background(), "web-1", metav1.GetOptions{}); err == nil {
		t.Error("pod not deleted")
	}
	if !strings.Contains(m.status, "deleted") {
		t.Errorf("status = %q", m.status)
	}
}

func TestE2EReadOnlyBlocksDelete(t *testing.T) {
	m := testModel(t)
	p := &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-1"}}
	_, dyn := fakeCluster(t, m, p)
	m.client.ReadOnly = true
	showList(m, podsRes, kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}})
	press(m, "ctrl+d")
	if m.overlay != nil || !strings.Contains(m.status, "read-only") {
		t.Errorf("overlay %T, status %q", m.overlay, m.status)
	}
	if _, err := dyn.Resource(podsRes.GVR()).Namespace("default").Get(context.Background(), "web-1", metav1.GetOptions{}); err != nil {
		t.Error("pod deleted in read-only mode")
	}
}

func TestE2ECronJobRunAndSuspend(t *testing.T) {
	m := testModel(t)
	cj := &batchv1.CronJob{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "backup"},
		Spec: batchv1.CronJobSpec{JobTemplate: batchv1.JobTemplateSpec{Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "b", Image: "b:1"}}}}}}},
	}
	cs, _ := fakeCluster(t, m, cj)
	showList(m, cronjobsRes, kube.Row{Name: "backup", Namespace: "default", Cells: []string{"backup"}})
	press(m, "t")
	if _, ok := m.overlay.(*confirm); !ok {
		t.Fatalf("t: overlay = %T", m.overlay)
	}
	press(m, "y")
	jobs, _ := cs.BatchV1().Jobs("default").List(context.Background(), metav1.ListOptions{})
	if len(jobs.Items) != 1 || !strings.Contains(m.status, "created") {
		t.Errorf("jobs = %d, status %q", len(jobs.Items), m.status)
	}
	press(m, "S")
	got, _ := cs.BatchV1().CronJobs("default").Get(context.Background(), "backup", metav1.GetOptions{})
	if got.Spec.Suspend == nil || !*got.Spec.Suspend {
		t.Errorf("not suspended (status %q)", m.status)
	}
}

func TestE2EDrain(t *testing.T) {
	m := testModel(t)
	t1 := true
	owner := []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web", UID: "rs", Controller: &t1}}
	objs := []runtime.Object{
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "n1"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-1", UID: "p1", OwnerReferences: owner}, Spec: corev1.PodSpec{NodeName: "n1"}},
	}
	cs, _ := fakeCluster(t, m, objs...)
	cs.PrependReactor("create", "pods", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.GetSubresource() != "eviction" {
			return false, nil, nil
		}
		return true, nil, cs.Tracker().Delete(schema.GroupVersionResource{Version: "v1", Resource: "pods"}, "default", "web-1")
	})
	showList(m, nodesResource, kube.Row{Name: "n1", Cells: []string{"n1"}})
	press(m, "D")
	c, ok := m.overlay.(*confirm)
	if !ok || !strings.Contains(c.msg, "1 pod is evicted") {
		t.Fatalf("D: overlay = %T", m.overlay)
	}
	press(m, "y")
	ot, ok := m.activeTab().(*outputTab)
	if !ok {
		t.Fatalf("active tab = %T", m.activeTab())
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		ot.mu.Lock()
		done, err := ot.done, ot.err
		ot.mu.Unlock()
		if done {
			if err != nil {
				t.Fatalf("drain failed: %v", err)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("drain did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !contains(screen(m), "node n1 drained") {
		t.Errorf("output:\n%s", strings.Join(screen(m), "\n"))
	}
	n, _ := cs.CoreV1().Nodes().Get(context.Background(), "n1", metav1.GetOptions{})
	if !n.Spec.Unschedulable {
		t.Error("node not cordoned")
	}
}

func TestE2ESecretDecode(t *testing.T) {
	m := testModel(t)
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "creds"}, Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{"password": []byte("hunter2")}}
	fakeCluster(t, m, s)
	showList(m, secretsRes, kube.Row{Name: "creds", Namespace: "default", Cells: []string{"creds"}})
	press(m, "D")
	if _, ok := m.activeTab().(*secretTab); !ok {
		t.Fatalf("active tab = %T", m.activeTab())
	}
	lines := screen(m)
	if !contains(lines, "password: •••••••") || contains(lines, "hunter2") {
		t.Errorf("hidden view:\n%s", strings.Join(lines, "\n"))
	}
	press(m, "s")
	if !contains(screen(m), "password: hunter2") {
		t.Error("value not revealed")
	}
}

func TestE2EForbiddenByRBAC(t *testing.T) {
	m := testModel(t)
	p := &corev1.Pod{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"}, ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "web-1"}}
	fakeCluster(t, m, p)
	// deny delete, as the API server would answer
	m.client.Perms.Set(kube.AccessFor("delete", podsRes, "", "default"), false)
	showList(m, podsRes, kube.Row{Name: "web-1", Namespace: "default", Cells: []string{"web-1"}})
	press(m, "a")
	mn, ok := m.overlay.(*menu)
	if !ok {
		t.Fatalf("overlay = %T", m.overlay)
	}
	found := false
	for _, it := range mn.items {
		if it.label == "Delete" {
			found = true
			if it.disabled(m) == "" {
				t.Error("Delete enabled although forbidden")
			}
		}
	}
	if !found {
		t.Error("Delete not in the menu")
	}
	if !contains(screen(m), "Delete") {
		t.Error("menu not drawn")
	}
}
