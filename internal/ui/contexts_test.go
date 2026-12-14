package ui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/client-go/tools/clientcmd"
)

const testKubeconfig = `apiVersion: v1
kind: Config
current-context: prod
clusters:
- name: prod
  cluster: {server: https://prod:6443}
- name: stale
  cluster: {server: https://stale:6443}
users:
- name: admin
  user: {token: secret-token}
contexts:
- name: prod
  context: {cluster: prod, user: admin, namespace: web}
- name: broken
  context: {cluster: gone, user: admin}
`

// offlineModel is a model on a kubeconfig file, never connected.
func offlineModel(t *testing.T) (*Model, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config")
	os.WriteFile(path, []byte(testKubeconfig), 0o600)
	m := New(Options{Kubeconfig: path, Mouse: true})
	m.connecting = false
	m.Update(tea.WindowSizeMsg{Width: 140, Height: 30})
	return m, path
}

func answer(t *testing.T, m *Model, value string) {
	t.Helper()
	p, ok := m.overlay.(*prompt)
	if !ok {
		t.Fatalf("overlay = %T, want a prompt", m.overlay)
	}
	p.input.SetValue(value)
	press(m, "enter")
}

func selectContext(t *testing.T, ct *contextsTab, name string) {
	t.Helper()
	for i := range ct.rows {
		ct.cursor = i
		if r := ct.selected(); r != nil && r.Name == name {
			ct.remember()
			return
		}
	}
	t.Fatalf("context %s not listed", name)
}

func TestContextsViewOffline(t *testing.T) {
	m, path := offlineModel(t)
	// not connected: the sidebar offers the contexts, enter opens them
	m.focus = focusSidebar
	press(m, "enter")
	ct, ok := m.activeTab().(*contextsTab)
	if !ok {
		t.Fatalf("active tab = %T", m.activeTab())
	}
	lines := screen(m)
	for _, want := range []string{"prod", "https://prod:6443", "web", "✓", "missing cluster gone"} {
		if !contains(lines, want) {
			t.Errorf("screen lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	if contains(lines, "secret-token") {
		t.Error("token shown")
	}

	// default namespace
	selectContext(t, ct, "prod")
	press(m, "s")
	answer(t, m, "api")
	if ct.infos["prod"].Namespace != "api" {
		t.Errorf("namespace = %q (status %q)", ct.infos["prod"].Namespace, m.status)
	}

	// rename keeps the session state in step
	m.state.Contexts["prod"] = &contextState{Namespace: "api"}
	press(m, "R")
	answer(t, m, "production")
	if _, ok := ct.infos["production"]; !ok {
		t.Fatalf("rename failed: %q", m.status)
	}
	if _, ok := m.state.Contexts["production"]; !ok {
		t.Error("saved state not renamed")
	}
	cfg, _ := clientcmd.LoadFromFile(path)
	if cfg.CurrentContext != "production" {
		t.Errorf("current-context = %q", cfg.CurrentContext)
	}

	// make broken current, then delete it
	selectContext(t, ct, "broken")
	press(m, "u")
	if cfg, _ := clientcmd.LoadFromFile(path); cfg.CurrentContext != "broken" {
		t.Errorf("current-context = %q", cfg.CurrentContext)
	}
	press(m, "ctrl+d")
	if _, ok := m.overlay.(*confirm); !ok {
		t.Fatalf("ctrl+d: overlay = %T", m.overlay)
	}
	press(m, "y")
	if _, ok := ct.infos["broken"]; ok {
		t.Errorf("not deleted: %q", m.status)
	}

	// clean up: the stale cluster goes
	press(m, "C")
	c, ok := m.overlay.(*confirm)
	if !ok || !strings.Contains(c.msg, "cluster stale") {
		t.Fatalf("clean up: overlay = %T", m.overlay)
	}
	press(m, "y")
	cfg, _ = clientcmd.LoadFromFile(path)
	if cfg.Clusters["stale"] != nil || !strings.Contains(m.status, "removed cluster stale") {
		t.Errorf("clean up: clusters %v, status %q", cfg.Clusters, m.status)
	}

	// import another file
	src := filepath.Join(t.TempDir(), "new.yaml")
	os.WriteFile(src, []byte(`apiVersion: v1
kind: Config
clusters: [{name: dev, cluster: {server: "https://dev:6443"}}]
users: [{name: admin, user: {token: other}}]
contexts: [{name: dev, context: {cluster: dev, user: admin}}]
`), 0o600)
	press(m, "i")
	answer(t, m, src)
	if _, ok := ct.infos["dev"]; !ok || !strings.Contains(m.status, "user admin → admin-2") {
		t.Errorf("import: status %q", m.status)
	}

	// view: credentials redacted
	selectContext(t, ct, "dev")
	press(m, "y")
	if tt, ok := m.activeTab().(*textTab); !ok || !strings.Contains(strings.Join(tt.text, "\n"), "REDACTED") {
		t.Errorf("view tab = %T", m.activeTab())
	}

	// backups were kept
	if b, _ := filepath.Glob(path + ".kscope-*.bak"); len(b) == 0 {
		t.Error("no backup")
	}
}

func TestContextPickerOffersManagement(t *testing.T) {
	m, _ := offlineModel(t)
	press(m, "c")
	p, ok := m.overlay.(*picker)
	if !ok || p.items[0] != manageContexts {
		t.Fatalf("picker = %+v", m.overlay)
	}
	p.cursor = 0
	press(m, "enter")
	if _, ok := m.activeTab().(*contextsTab); !ok {
		t.Errorf("active tab = %T", m.activeTab())
	}
	// the : palette works without a connection
	m.overlay = nil
	press(m, ":")
	if p, ok := m.overlay.(*picker); !ok || len(p.items) != 3 {
		t.Errorf("palette offline = %+v", m.overlay)
	}
}

func TestDuplicateAndEditContext(t *testing.T) {
	m, path := offlineModel(t)
	runCmd(m, m.openContexts())
	ct := m.activeTab().(*contextsTab)
	selectContext(t, ct, "prod")
	press(m, "D")
	p, ok := m.overlay.(*prompt)
	if !ok || p.input.Value() != "prod-copy" {
		t.Fatalf("D: overlay = %+v", m.overlay)
	}
	answer(t, m, "prod-staging")
	if r := ct.selected(); r == nil || r.Name != "prod-staging" {
		t.Errorf("selection after duplicating = %+v (status %q)", r, m.status)
	}
	cfg, _ := clientcmd.LoadFromFile(path)
	c := cfg.Contexts["prod-staging"]
	if c == nil || c.Cluster != "prod-staging" || c.AuthInfo != "prod-staging" || c.Namespace != "web" ||
		cfg.AuthInfos["prod-staging"].Token != "secret-token" {
		t.Fatalf("copy = %+v", c)
	}
	// change the copy only
	press(m, "s")
	answer(t, m, "staging")
	if ct.infos["prod-staging"].Namespace != "staging" || ct.infos["prod"].Namespace != "web" {
		t.Errorf("namespaces: copy %q, original %q", ct.infos["prod-staging"].Namespace, ct.infos["prod"].Namespace)
	}

	// E hands the file to the editor, after a backup
	before, _ := filepath.Glob(path + ".kscope-*.bak")
	t.Setenv("EDITOR", "true")
	t.Setenv("KUBE_EDITOR", "")
	t.Setenv("VISUAL", "")
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("E")}); cmd == nil {
		t.Fatal("E returned no command")
	}
	if after, _ := filepath.Glob(path + ".kscope-*.bak"); len(after) <= len(before) {
		t.Error("no backup before editing")
	}
	// back from the editor with a broken file: the error says so
	os.WriteFile(path, []byte("not: [valid"), 0o600)
	m.Update(kubeconfigEditedMsg{})
	if !strings.Contains(m.status, "does not load") {
		t.Errorf("status = %q", m.status)
	}
}
