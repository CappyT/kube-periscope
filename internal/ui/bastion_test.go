package ui

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestBastionInContexts(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script plugin")
	}
	bin := t.TempDir()
	log := filepath.Join(bin, "log")
	os.WriteFile(filepath.Join(bin, "kubectl-bastion"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n"), 0o755)
	t.Setenv("PATH", bin)

	m, path := offlineModel(t)
	// put prod behind a bastion by hand, as kubectl-bastion add would
	orig := base64.StdEncoding.EncodeToString([]byte("apiVersion: v1\nkind: Config\nusers:\n- name: o\n  user: {token: secret}\n"))
	raw, _ := os.ReadFile(path)
	cfg := strings.Replace(string(raw), "- name: admin\n  user: {token: secret-token}",
		"- name: admin\n  user:\n    exec:\n      apiVersion: client.authentication.k8s.io/v1\n      command: kubectl-bastion\n      args: [credential, --jump, ops@bastion, --port, \"1\"]\n      env: [{name: KUBECTL_BASTION_ORIGINAL, value: "+orig+"}]", 1)
	os.WriteFile(path, []byte(cfg), 0o600)

	m.Update(tea.WindowSizeMsg{Width: 220, Height: 30})
	runCmd(m, m.openContexts())
	ct := m.activeTab().(*contextsTab)
	lines := screen(m)
	for _, want := range []string{"TUNNEL", "⇄ closed · ops@bastion"} {
		if !contains(lines, want) {
			t.Errorf("screen lacks %q:\n%s", want, strings.Join(lines, "\n"))
		}
	}
	if b, ok := m.bastions["prod"]; !ok || b.Original != "token" {
		t.Errorf("bastions = %+v", m.bastions)
	}
	// the top bar marks a bastion context
	m.opts.Context = "prod"
	if !strings.Contains(screen(m)[0], "context: prod ⇄") {
		t.Errorf("top bar = %q", screen(m)[0])
	}

	selectContext(t, ct, "prod")
	keys := map[string]string{}
	for _, a := range actionsFor(m, contextsRes, kube.Row{Name: "prod"}) {
		keys[a.keys[0]] = a.id
	}
	if keys["T"] != "bastion-connect" || keys["t"] != "bastion-stop" || keys["B"] != "bastion-remove" || keys["b"] != "bastion-add" {
		t.Errorf("actions = %v", keys)
	}
	// T gives the terminal to kubectl bastion connect
	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("T")}); cmd == nil {
		t.Error("T returned no command")
	}
	// b changes the hops: the prompt is filled with the current ones
	press(m, "b")
	if p, ok := m.overlay.(*prompt); !ok || p.input.Value() != "ops@bastion" {
		t.Fatalf("b: overlay = %+v", m.overlay)
	}
	answer(t, m, "gw,ops@10.0.0.5")
	press(m, "B")
	press(m, "y")
	calls, _ := os.ReadFile(log)
	want := "--kubeconfig " + path + " add prod --jump gw,ops@10.0.0.5\n--kubeconfig " + path + " remove prod\n"
	if string(calls) != want {
		t.Errorf("calls:\n%s\nwant:\n%s", calls, want)
	}

	// without kubectl-bastion: no bastion actions, no tunnel column
	t.Setenv("PATH", t.TempDir())
	ct.reload(m)
	if len(actionsFor(m, contextsRes, kube.Row{Name: "broken"})) == 0 {
		t.Fatal("no actions")
	}
	for _, a := range actionsFor(m, contextsRes, kube.Row{Name: "broken"}) {
		if strings.HasPrefix(a.id, "bastion") {
			t.Errorf("bastion action %s without kubectl-bastion", a.id)
		}
	}
}
