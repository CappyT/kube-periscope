package ui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/plugins"
)

func TestPluginsView(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script plugins")
	}
	root := t.TempDir()
	krew := filepath.Join(root, "krew")
	exe := func(p, body string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755)
	}
	file := func(p, body string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), 0o644)
	}
	exe(filepath.Join(krew, "bin", "kubectl-stern"), "")
	exe(filepath.Join(krew, "bin", "kubectl-krew"), `echo "krew did $@"`)
	file(filepath.Join(krew, "receipts", "stern.yaml"), "metadata: {name: stern}\nspec: {version: v1.32.0, shortDescription: logs}\nstatus: {source: {name: default}}\n")
	file(filepath.Join(krew, "receipts", "krew.yaml"), "metadata: {name: krew}\nspec: {version: v0.4.5}\n")
	file(filepath.Join(krew, "index", "default", "plugins", "stern.yaml"), "metadata: {name: stern}\nspec: {version: v1.33.0}\n")
	file(filepath.Join(krew, "index", "default", "plugins", "tree.yaml"), "metadata: {name: tree}\nspec: {version: v0.4.3, shortDescription: ownership tree}\n")
	exe(filepath.Join(root, "bin", "kubectl-hello"), "")
	old := pluginsEnv
	defer func() { pluginsEnv = old }()
	pluginsEnv = func() plugins.Env {
		return plugins.Env{Path: filepath.Join(krew, "bin") + string(os.PathListSeparator) + filepath.Join(root, "bin"), KrewRoot: krew}
	}

	m, _ := offlineModel(t) // works without a cluster
	done := make(chan struct{}, 4)
	m.SetSender(func(msg tea.Msg) {
		m.Update(msg)
		done <- struct{}{}
	})
	m.focus = focusSidebar
	m.sidebar.cursor = 1 // Contexts, Plugins
	press(m, "enter")
	pt, ok := m.activeTab().(*pluginsTab)
	if !ok {
		t.Fatalf("active tab = %T", m.activeTab())
	}
	lines := screen(m)
	for _, want := range []string{"stern", "krew", "upgrade to v1.33.0", "hello", "PATH (bin)", "1 upgrades"} {
		if !contains(lines, want) {
			t.Errorf("screen lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	if contains(lines, "tree") {
		t.Error("index plugin shown before i")
	}
	press(m, "i")
	if !contains(screen(m), "ownership tree") {
		t.Error("i does not show the available plugins")
	}

	// install tree: krew runs in an output tab, then the list reloads
	for i := range pt.rows {
		pt.cursor = i
		if r := pt.selected(); r != nil && r.Name == "tree" {
			break
		}
	}
	pt.remember()
	press(m, "I")
	ot, ok := m.activeTab().(*outputTab)
	if !ok {
		t.Fatalf("I: active tab = %T", m.activeTab())
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("krew did not finish")
	}
	if lines, _ := ot.snapshot(); !strings.Contains(strings.Join(lines, "\n"), "krew did install tree") {
		t.Errorf("output = %q", lines)
	}

	// uninstall of a plugin krew does not manage
	m.selectTab(0)
	for _, tb := range m.tabs {
		if p, ok := tb.(*pluginsTab); ok {
			pt = p
		}
	}
	for i := range pt.rows {
		pt.cursor = i
		if r := pt.selected(); r != nil && r.Name == "path:hello" {
			break
		}
	}
	pt.remember()
	m.active = 0
	for i, tb := range m.tabs {
		if tb == pt {
			m.active = i
		}
	}
	press(m, "ctrl+d")
	if !strings.Contains(m.status, "not managed by krew") {
		t.Errorf("status = %q", m.status)
	}
}

func TestPluginsIndexRefresh(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script plugins")
	}
	root := t.TempDir()
	krew := filepath.Join(root, "krew")
	write := func(p, body string, mode os.FileMode) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte(body), mode)
	}
	log := filepath.Join(root, "calls")
	idx := filepath.Join(krew, "index", "default", "plugins", "krew.yaml")
	// a fake krew: "update" brings a newer krew into the index
	write(filepath.Join(krew, "bin", "kubectl-krew"), "#!/bin/sh\necho \"$@\" >> "+log+
		"\nprintf 'metadata: {name: krew}\\nspec: {version: v0.5.0}\\n' > "+idx+"\ntouch "+filepath.Join(krew, "index", "default", ".git", "FETCH_HEAD")+"\n", 0o755)
	write(filepath.Join(krew, "receipts", "krew.yaml"), "metadata: {name: krew}\nspec: {version: v0.4.5}\n", 0o644)
	write(idx, "metadata: {name: krew}\nspec: {version: v0.4.5}\n", 0o644)
	fetch := filepath.Join(krew, "index", "default", ".git", "FETCH_HEAD")
	write(fetch, "", 0o644)
	stale := time.Now().Add(-48 * time.Hour)
	os.Chtimes(fetch, stale, stale)
	old := pluginsEnv
	defer func() { pluginsEnv = old }()
	pluginsEnv = func() plugins.Env { return plugins.Env{Path: filepath.Join(krew, "bin"), KrewRoot: krew} }

	m, _ := offlineModel(t)
	cmdWait = 3 * time.Second // krew runs a script; status timers (4s) are still skipped
	defer func() { cmdWait = 200 * time.Millisecond }()
	runCmd(m, m.openPlugins())
	calls, _ := os.ReadFile(log)
	if strings.TrimSpace(string(calls)) != "update" {
		t.Fatalf("krew calls = %q, want one update", calls)
	}
	pt := m.activeTab().(*pluginsTab)
	if pt.upgrades != 1 || !contains(screen(m), "upgrade to v0.5.0") || !strings.Contains(m.status, "1 upgrade") {
		t.Errorf("after the update: upgrades %d, status %q\n%s", pt.upgrades, m.status, strings.Join(screen(m), "\n"))
	}
	if !strings.Contains(pt.boxTitle(m), "index updated") {
		t.Errorf("title = %s", pt.boxTitle(m))
	}
	// a recent index is not updated again
	runCmd(m, m.openPlugins())
	if calls, _ := os.ReadFile(log); strings.Count(string(calls), "update") != 1 {
		t.Errorf("krew calls = %q", calls)
	}
}
