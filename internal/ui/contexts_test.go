package ui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/dedo1911/kube-periscope/internal/kube"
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

// fetched is what an SSH import brings back: a k3s kubeconfig, already
// named after its host.
func fetched(t *testing.T, target, server string, local bool) *kube.RemoteFetch {
	t.Helper()
	host := target[strings.LastIndex(target, "@")+1:]
	cfg, err := clientcmd.Load([]byte(`apiVersion: v1
kind: Config
clusters:
- name: ` + host + `
  cluster: {server: "` + server + `"}
users:
- name: ` + host + `
  user: {token: k3s-token}
contexts:
- name: ` + host + `
  context: {cluster: ` + host + `, user: ` + host + `}
`))
	if err != nil {
		t.Fatal(err)
	}
	rk := &kube.RemoteKubeconfig{Target: target, Host: "10.0.0.5", File: "/etc/rancher/k3s/k3s.yaml", Config: cfg, Local: map[string]string{}}
	if local {
		rk.Local[host] = server
	} else {
		rk.Notes = []string{"server https://127.0.0.1:6443 → " + server}
	}
	return &kube.RemoteFetch{Target: target, Result: rk}
}

func TestImportOverSSH(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script plugin")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	os.WriteFile(filepath.Join(bin, "kubectl-bastion"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755)
	t.Setenv("PATH", bin)

	m, path := offlineModel(t)
	runCmd(m, m.openContexts())
	ct := m.activeTab().(*contextsTab)

	// I asks for the host; a bad one is refused before ssh runs
	m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("I")})
	p, ok := m.overlay.(*prompt)
	if !ok || !strings.Contains(p.title, "over SSH") {
		t.Fatalf("I: overlay = %+v", m.overlay)
	}
	p.input.SetValue("-oProxyCommand=evil")
	m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if !m.statusErr || !strings.Contains(m.status, "invalid SSH destination") {
		t.Errorf("status = %q", m.status)
	}

	// the API server answers at the host's address: imported, nothing to ask
	m.Update(remoteKubeconfigMsg{fetch: fetched(t, "ops@node1", "https://10.0.0.5:6443", false)})
	if m.overlay != nil || m.statusErr {
		t.Fatalf("overlay = %+v, status = %q", m.overlay, m.status)
	}
	for _, want := range []string{"imported node1 from ops@node1:/etc/rancher/k3s/k3s.yaml", "https://127.0.0.1:6443 → https://10.0.0.5:6443"} {
		if !strings.Contains(m.status, want) {
			t.Errorf("status %q lacks %q", m.status, want)
		}
	}
	if r := ct.selected(); r == nil || r.Name != "node1" {
		t.Errorf("selection = %+v", r)
	}
	cfg, _ := clientcmd.LoadFromFile(path)
	if c := cfg.Contexts["node1"]; c == nil || cfg.Clusters[c.Cluster].Server != "https://10.0.0.5:6443" || cfg.AuthInfos[c.AuthInfo].Token != "k3s-token" {
		t.Fatalf("node1 = %+v", c)
	}

	// it does not: the bastion through the same host is offered
	m.Update(remoteKubeconfigMsg{fetch: fetched(t, "ops@node2", "https://127.0.0.1:6443", true)})
	c, ok := m.overlay.(*confirm)
	if !ok || !strings.Contains(c.msg, "behind an SSH bastion through ops@node2") {
		t.Fatalf("overlay = %+v", m.overlay)
	}
	// the first run of a new script can be slow (macOS checks it)
	old := cmdWait
	cmdWait = 3 * time.Second
	press(m, "y")
	cmdWait = old
	calls, _ := os.ReadFile(log)
	if want := "--kubeconfig " + path + " add node2 --jump ops@node2\n"; string(calls) != want {
		t.Errorf("calls:\n%s\nwant:\n%s", calls, want)
	}

	// without kubectl-bastion it is only said; a name already taken gets a suffix
	t.Setenv("PATH", t.TempDir())
	m.overlay = nil
	m.Update(remoteKubeconfigMsg{fetch: fetched(t, "node2", "https://127.0.0.1:6443", true)})
	if m.overlay != nil || !strings.Contains(m.status, "node2-2: the API server listens on 10.0.0.5 itself") || !strings.Contains(m.status, "kubectl-bastion") {
		t.Errorf("overlay = %+v, status = %q", m.overlay, m.status)
	}

	// a failed fetch changes nothing
	m.Update(remoteKubeconfigMsg{fetch: &kube.RemoteFetch{Target: "node3"}, err: os.ErrDeadlineExceeded})
	if !m.statusErr || !strings.HasPrefix(m.status, "import: ") {
		t.Errorf("status = %q", m.status)
	}
}
