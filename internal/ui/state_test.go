package ui

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestSessionStateRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kscope", "state.json")
	m := testModel(t)
	m.opts.StatePath = path
	m.ns = "web"
	m.openList(podsRes, false)
	pods := m.activeTab().(*listTab)
	pods.setSort("Restarts")
	pods.setSort("Restarts") // second click: descending
	m.openList(certRes, false)
	m.activeTab().(*listTab).wide = true
	m.addTab(&dashTab{tabID: m.newID(), dashKey: "overview"})
	m.addTab(&textTab{tabID: m.newID()}) // describe/YAML: not restored
	m.selectTab(1)
	m.client = &kube.Client{Context: "ctx1"}
	m.saveState()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"context": "ctx1"`) || !strings.Contains(string(raw), `"list:pods"`) {
		t.Fatalf("state file:\n%s", raw)
	}

	m2 := testModel(t)
	m2.opts.StatePath = path
	m2.state = loadState(path)
	if ns, ok := m2.savedNamespace("ctx1"); !ok || ns != "web" {
		t.Errorf("namespace %q %v", ns, ok)
	}
	ok, _ := m2.restoreTabs("ctx1")
	if !ok || len(m2.tabs) != 3 {
		t.Fatalf("restored %d tabs", len(m2.tabs))
	}
	l := m2.tabs[0].(*listTab)
	if l.res.ID() != "pods" || l.sortCol != "Restarts" || !l.desc {
		t.Errorf("pods tab %s sort %s desc %v", l.res.ID(), l.sortCol, l.desc)
	}
	if c := m2.tabs[1].(*listTab); c.res.ID() != certRes.ID() || !c.wide {
		t.Errorf("cert tab %s wide %v", c.res.ID(), c.wide)
	}
	if d, ok := m2.tabs[2].(*dashTab); !ok || d.dashKey != "overview" {
		t.Errorf("third tab %T", m2.tabs[2])
	}
	if m2.active != 1 {
		t.Errorf("active %d", m2.active)
	}
	// a new pods list anywhere gets the saved sort
	if n := newListTab(m2, podsRes); n.sortCol != "Restarts" || !n.desc {
		t.Errorf("new list sort %s %v", n.sortCol, n.desc)
	}
	if ok, _ := m2.restoreTabs("other"); ok {
		t.Error("unknown context restored tabs")
	}
}

func TestBrokenStateFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	os.WriteFile(path, []byte("{not json"), 0o600)
	s := loadState(path)
	if s.Contexts == nil || s.Sorts == nil || s.Context != "" {
		t.Errorf("%+v", s)
	}
}

func TestStatePath(t *testing.T) {
	t.Setenv("KSCOPE_STATE", "")
	xdg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	if p := StatePath(); p != filepath.Join(xdg, "kscope", "state.json") {
		t.Errorf("xdg %s", p)
	}
	t.Setenv("XDG_CONFIG_HOME", "")
	home, _ := os.UserHomeDir()
	if p := StatePath(); runtime.GOOS != "windows" && p != filepath.Join(home, ".config", "kscope", "state.json") {
		t.Errorf("default %s", p)
	}
	t.Setenv("KSCOPE_STATE", filepath.Join(xdg, "s.json"))
	if StatePath() != filepath.Join(xdg, "s.json") {
		t.Error("KSCOPE_STATE")
	}
}
