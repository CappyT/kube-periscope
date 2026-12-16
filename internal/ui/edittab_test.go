package ui

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"

	"github.com/dedo1911/kube-periscope/internal/editor"
	"github.com/dedo1911/kube-periscope/internal/kube"
)

func fakeDeploymentSchema() *kube.Schema {
	str := &kube.Schema{Type: "string"}
	container := &kube.Schema{Type: "object", Required: []string{"name"}, Properties: map[string]*kube.Schema{
		"name": str, "image": str,
		"imagePullPolicy": {Type: "string", Enum: []string{"Always", "IfNotPresent", "Never"}},
	}}
	podSpec := &kube.Schema{Type: "object", Properties: map[string]*kube.Schema{
		"containers": {Type: "array", Items: container},
	}}
	return &kube.Schema{Type: "object", Required: []string{"spec"}, Properties: map[string]*kube.Schema{
		"apiVersion": str, "kind": str,
		"metadata": {Type: "object", Properties: map[string]*kube.Schema{
			"name": str, "labels": {Type: "object", Additional: str},
		}},
		"spec": {Type: "object", Required: []string{"template"}, Properties: map[string]*kube.Schema{
			"replicas":             {Type: "integer"},
			"revisionHistoryLimit": {Type: "integer"},
			"paused":               {Type: "boolean"},
			"template": {Type: "object", Properties: map[string]*kube.Schema{
				"spec": podSpec,
			}},
		}},
	}}
}

func newTestEditTab(text string) *editTab {
	t := &editTab{res: kube.Resource{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true},
		ed: editor.New(text), schema: fakeDeploymentSchema()}
	t.original = t.ed.Text()
	return t
}

func labels(items []editor.Item) string {
	var out []string
	for _, it := range items {
		out = append(out, it.Label)
	}
	return strings.Join(out, ",")
}

func TestEditorSchemaCompletion(t *testing.T) {
	et := newTestEditTab("spec:\n  replicas: 1\n  r")
	et.ed.SetCursor(editor.Pos{Row: 2, Col: 3})
	et.ed.Key("A")
	et.complete(nil, false)
	if got := labels(et.ed.Items); got != "revisionHistoryLimit" {
		t.Errorf("keys for 'r' (replicas already set): %q", got)
	}

	et = newTestEditTab("spec:\n  template:\n    spec:\n      containers:\n      - name: web\n        imagePullPolicy: ")
	et.ed.SetCursor(editor.Pos{Row: 5, Col: 25})
	et.ed.Key("A")
	et.complete(nil, false)
	if got := labels(et.ed.Items); got != "Always,IfNotPresent,Never" {
		t.Errorf("enum values: %q", got)
	}

	et = newTestEditTab("spec:\n  template:\n    spec:\n      containers:\n      - name: web\n        ")
	et.ed.SetCursor(editor.Pos{Row: 5, Col: 8})
	et.ed.Key("A")
	et.complete(nil, true)
	if got := labels(et.ed.Items); got != "image,imagePullPolicy" {
		t.Errorf("container fields: %q", got)
	}
	if got := et.fieldInfo(); got != "spec.template.spec.containers[] <Object>" {
		t.Errorf("field info %q", got)
	}
}

func TestEditorUnknownKeysAndTemplate(t *testing.T) {
	et := newTestEditTab("metadata:\n  name: x\n  labels:\n    anything: ok\nspec:\n  replicaz: 1\n  replicas: 2\n")
	u := et.unknownKeys(0, 10)
	if !u[5] || u[6] || u[3] {
		t.Errorf("unknown keys: %v", u)
	}
	tmpl := templateFor(kube.Resource{Group: "example.com", Version: "v1", Kind: "Widget", Name: "widgets", Namespaced: true}, "ns1", fakeDeploymentSchema())
	for _, want := range []string{"apiVersion: example.com/v1", "kind: Widget", "  namespace: ns1", "spec:\n  template: {}"} {
		if !strings.Contains(tmpl, want) {
			t.Errorf("template lacks %q:\n%s", want, tmpl)
		}
	}
	if !strings.Contains(templateFor(kube.Resource{Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true}, "web", nil), "namespace: web") {
		t.Error("curated template without namespace")
	}
}

func TestEditTabMicroKeys(t *testing.T) {
	m := testModel(t)
	openPods(t, m)
	et := newTestEditTab("spec:\n  replicas: 1\n")
	et.tabID = m.newID()
	et.ed.SetKeymap(editor.MicroKeys)
	m.addTab(et)
	tabs := len(m.tabs)

	// ctrl+right moves by words instead of going to the next tab
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlRight})
	if m.activeTab() != et || et.ed.Cursor() != (editor.Pos{Row: 0, Col: 4}) {
		t.Fatalf("ctrl+right: active tab %T, cursor %v", m.activeTab(), et.ed.Cursor())
	}
	if v := ansi.Strip(m.View()); !strings.Contains(v, "EDIT") || !strings.Contains(v, "ctrl+s") || strings.Contains(v, "INSERT") {
		t.Errorf("micro keys not shown:\n%s", v)
	}

	// ctrl+v pastes the system clipboard
	read := readClipboard
	defer func() { readClipboard = read }()
	readClipboard = func() (string, error) { return "-x", nil }
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlV})
	if got := string(et.ed.Line(0)); got != "spec-x:" {
		t.Fatalf("ctrl+v → %q", got)
	}

	// ctrl+q keeps a changed text, ctrl+q again drops it
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlQ})
	if len(m.tabs) != tabs || !strings.Contains(et.ed.Message, "ctrl+q again") {
		t.Fatalf("ctrl+q closed a changed text (message %q)", et.ed.Message)
	}
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlQ})
	if len(m.tabs) != tabs-1 {
		t.Fatal("ctrl+q twice did not close the tab")
	}
}

func TestEditTabSetKeys(t *testing.T) {
	m := testModel(t)
	et := newTestEditTab("a: 1\n")
	et.exCommand(m, "set keys=micro")
	if et.ed.Keymap() != editor.MicroKeys || et.ed.Mode() != editor.Insert || m.newEditor().Keymap() != editor.MicroKeys {
		t.Fatalf("set keys=micro: tab %v, next editors %v", et.ed.Keymap(), m.newEditor().Keymap())
	}
	et.exCommand(m, "set keys=emacs")
	if et.ed.Keymap() != editor.MicroKeys || !strings.Contains(et.ed.Message, "vim or micro") {
		t.Errorf("set keys=emacs: %v, message %q", et.ed.Keymap(), et.ed.Message)
	}
	et.exCommand(m, "set keys=vim")
	if et.ed.Keymap() != editor.VimKeys || et.ed.Mode() != editor.Normal {
		t.Errorf("set keys=vim: %v, mode %v", et.ed.Keymap(), et.ed.Mode())
	}
}

func TestEditTabMicroClipboardRoundTrip(t *testing.T) {
	tools, out, read := clipboardTools, clipboardOut, readClipboard
	defer func() { clipboardTools, clipboardOut, readClipboard = tools, out, read }()
	t.Setenv("SSH_TTY", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("SSH_CLIENT", "")
	t.Setenv("TMUX", "")
	var osc bytes.Buffer // the copy goes through the terminal (OSC 52)
	clipboardTools = func() [][]string { return nil }
	clipboardOut = &osc
	sys := "OLD\n" // the system clipboard
	readClipboard = func() (string, error) { return sys, nil }

	m := testModel(t)
	et := newTestEditTab("a: 1\n\nb: 2\n")
	et.tabID = m.newID()
	et.ed.SetKeymap(editor.MicroKeys)
	m.addTab(et)

	// a cut blank line reaches the system clipboard, so ctrl+v gets it back
	et.ed.SetCursor(editor.Pos{Row: 1})
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlX})
	if et.ed.Text() != "a: 1\nb: 2\n" {
		t.Fatalf("ctrl+x on the blank line → %q", et.ed.Text())
	}
	if want := base64.StdEncoding.EncodeToString([]byte("\n")); !strings.Contains(osc.String(), ";"+want+"\a") {
		t.Fatalf("the blank line did not reach the clipboard: %q", osc.String())
	}
	sys = "\n"
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlV})
	if got := et.ed.Text(); got != "a: 1\n\nb: 2\n" {
		t.Errorf("ctrl+v after cutting a blank line → %q", got)
	}

	// ctrl+q, ctrl+v (a new change), ctrl+q: still a warning
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlQ})
	tabs := len(m.tabs)
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlV})
	m.Update(tea.KeyMsg{Type: tea.KeyCtrlQ})
	if len(m.tabs) != tabs {
		t.Error("ctrl+q, ctrl+v, ctrl+q closed the tab without a warning")
	}
}
