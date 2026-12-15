package ui

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// contextsRes is a pseudo-resource so that the kubeconfig contexts can use
// the list view (sorting, filter, mouse, actions menu).
var contextsRes = kube.Resource{Group: "kscope", Version: "v1", Name: "contexts", Kind: "Context"}

func isContexts(r kube.Resource) bool {
	return r.Group == contextsRes.Group && r.Name == contextsRes.Name
}

type contextsTickMsg struct{ tab int }

// contextsTab manages the kubeconfig: the contexts with their cluster,
// user, namespace, file and problems; switch, make current, set the
// namespace, rename, delete, import (a file, or over SSH), export, clean up. It works without a
// connection to a cluster.
type contextsTab struct {
	*listTab
	infos   map[string]kube.ContextInfo
	files   []string
	bastion bool // kubectl-bastion is installed
}

func (m *Model) openContexts() tea.Cmd {
	for i, t := range m.tabs {
		if ct, ok := t.(*contextsTab); ok {
			m.active, m.focus = i, focusMain
			ct.reload(m)
			return nil
		}
	}
	l := newListTabNoWatch(m, contextsRes)
	ct := &contextsTab{listTab: l}
	l.extra = []button{
		{label: "import…", act: func(m *Model) tea.Cmd { return ct.askImport(m) }},
		{label: "import (ssh)…", act: func(m *Model) tea.Cmd { return ct.askImportSSH(m) }},
		{label: "clean up…", act: func(m *Model) tea.Cmd { return ct.askCleanup(m) }},
	}
	m.applySavedSort("contexts", l)
	m.addTab(ct)
	ct.reload(m)
	return ct.tick()
}

func (t *contextsTab) tick() tea.Cmd {
	id := t.tabID
	return tea.Tick(5*time.Second, func(time.Time) tea.Msg { return contextsTickMsg{tab: id} })
}

// reload reads the kubeconfig again (it is local: done at once).
func (t *contextsTab) reload(m *Model) {
	infos, err := m.kc.ContextInfos()
	t.files = m.kc.Files()
	t.infos = map[string]kube.ContextInfo{}
	connected := ""
	if m.client != nil {
		connected = m.client.Context
	}
	tb := &kube.Table{Columns: []kube.Column{{Name: "Current"}, {Name: "Name"}, {Name: "Cluster"}, {Name: "Server"},
		{Name: "User"}, {Name: "Auth", Priority: 1}, {Name: "Namespace"}, {Name: "Status"}, {Name: "File", Priority: 1}}}
	t.bastion = kube.BastionInstalled() != ""
	anyBastion := false
	for _, ci := range infos {
		anyBastion = anyBastion || ci.Bastion != nil
	}
	withTunnel := t.bastion || anyBastion
	if withTunnel {
		// after Status: File and Auth are wide-only
		tb.Columns = append(tb.Columns[:8], append([]kube.Column{{Name: "Tunnel"}}, tb.Columns[8:]...)...)
	}
	m.bastions = map[string]kube.Bastion{}
	for _, ci := range infos {
		t.infos[ci.Name] = ci
		cur := ""
		switch {
		case ci.Name == connected && ci.Current:
			cur = "● ✓"
		case ci.Name == connected:
			cur = "●"
		case ci.Current:
			cur = "✓"
		}
		cells := []string{cur, ci.Name, ci.Cluster, ci.Server, ci.User, ci.Auth, ci.Namespace, ci.Status(), t.shortFile(ci.File)}
		if withTunnel {
			tunnel := ""
			if ci.Bastion != nil {
				m.bastions[ci.Name] = *ci.Bastion
				tunnel = "⇄ closed"
				if ci.Bastion.TunnelOpen() {
					tunnel = "⇄ open"
				}
				tunnel += " · " + ci.Bastion.Via()
			}
			cells = append(cells[:8], append([]string{tunnel}, cells[8:]...)...)
		}
		tb.Rows = append(tb.Rows, kube.Row{Name: ci.Name, Cells: cells})
	}
	t.apply(kube.Update{Table: tb, Err: err})
}

// shortFile names a kubeconfig file briefly: its base name, unless several
// files have the same one.
func (t *contextsTab) shortFile(f string) string {
	if f == "" {
		return ""
	}
	base := filepath.Base(f)
	n := 0
	for _, o := range t.files {
		if filepath.Base(o) == base {
			n++
		}
	}
	if n > 1 {
		return f
	}
	return base
}

func (t *contextsTab) title() string { return "Contexts" }

func (t *contextsTab) boxTitle(m *Model) string {
	s := "Contexts · kubeconfig"
	if len(t.files) > 1 {
		s += fmt.Sprintf(" (%d files)", len(t.files))
	}
	if t.table != nil {
		s += fmt.Sprintf(" · %d", len(t.rows))
	}
	return s
}

func (t *contextsTab) close() {}

func (t *contextsTab) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	if !t.filtering {
		switch k.String() {
		case "r", "ctrl+r":
			t.reload(m)
			return true, m.setStatus("kubeconfig reloaded", false)
		case "i":
			return true, t.askImport(m)
		case "I":
			return true, t.askImportSSH(m)
		case "C":
			return true, t.askCleanup(m)
		case "N":
			return true, t.askImport(m)
		}
	}
	return t.listTab.key(m, k)
}

func (t *contextsTab) hints(m *Model) []string {
	if t.filtering {
		return t.listTab.hints(m)
	}
	h := []string{keyHint("⏎", "switch"), keyHint("u", "make current"), keyHint("s", "namespace"), keyHint("R", "rename"),
		keyHint("D", "duplicate"), keyHint("E", "edit file"), keyHint("ctrl+d", "delete"), keyHint("i/I", "import file/ssh"), keyHint("X", "export"), keyHint("C", "clean up"),
		keyHint("y", "view")}
	if t.bastion {
		h = append(h, keyHint("b", "bastion"))
		if r := t.selected(); r != nil {
			if _, ok := m.bastions[r.Name]; ok {
				h = append(h, keyHint("T/t", "tunnel open/close"), keyHint("B", "remove bastion"))
			}
		}
	}
	return append(h, keyHint("a", "actions"))
}

// contextStyle colors a row by its status.
func contextStyle(status string) (lipgloss.Style, bool) {
	switch {
	case status == "ok" || status == "":
		return lipgloss.Style{}, false
	case strings.HasPrefix(status, "cert expires"):
		return styleWarn, true
	}
	return styleErr, true
}

// ---- actions ----------------------------------------------------------------------

func contextActions(m *Model, row kube.Row) []action {
	as := []action{
		{id: "switch-context", keys: []string{"enter"}, label: "Switch to it", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.switchContext(row.Name)
		}},
		{id: "use-context", keys: []string{"u"}, label: "Make current (kubeconfig)", hint: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.kubeconfigEdit("current context: "+row.Name, func() error { return m.kc.SetCurrentContext(row.Name) })
		}},
		{id: "context-namespace", keys: []string{"s"}, label: "Default namespace…", run: (*Model).askContextNamespace},
		{id: "rename-context", keys: []string{"R"}, label: "Rename…", run: (*Model).askRenameContext},
		{id: "duplicate-context", keys: []string{"D"}, label: "Duplicate (with its own cluster and user)…", run: (*Model).askDuplicateContext},
		{id: "edit-kubeconfig", keys: []string{"E"}, label: "Edit its kubeconfig file in $EDITOR", run: (*Model).editKubeconfigFile},
		{id: "yaml", keys: []string{"y", "d"}, label: "View (credentials redacted)", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			kc, name := m.kc, row.Name
			return m.openCustomText("context "+name, "KUBECONFIG", func(context.Context) (string, error) { return kc.ContextYAML(name) })
		}},
		{id: "export-context", keys: []string{"X"}, label: "Export to a file…", run: (*Model).askExportContext},
	}
	as = append(as, bastionActions(m, row)...)
	as = append(as, []action{
		{id: "copy", keys: []string{"ctrl+y"}, label: "Copy name", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.copyText(row.Name, "name "+row.Name)
		}},
		{id: "delete-context", keys: []string{"ctrl+d", "delete"}, label: "Delete…", run: (*Model).askDeleteContext},
	}...)
	return as
}

func (m *Model) contextsTab() *contextsTab {
	for _, t := range m.tabs {
		if ct, ok := t.(*contextsTab); ok {
			return ct
		}
	}
	return nil
}

// kubeconfigEdit runs a change of the kubeconfig, then refreshes the view.
func (m *Model) kubeconfigEdit(done string, fn func() error) tea.Cmd {
	err := fn()
	if ct := m.contextsTab(); ct != nil {
		ct.reload(m)
	}
	if err != nil {
		return m.setStatus("kubeconfig: "+err.Error(), true)
	}
	return m.setStatus(done+" (backup kept next to the file)", false)
}

func (m *Model) askContextNamespace(r kube.Resource, row kube.Row) tea.Cmd {
	cur := ""
	if ct := m.contextsTab(); ct != nil {
		cur = ct.infos[row.Name].Namespace
	}
	m.overlay = newPrompt("Default namespace of context "+row.Name+" (empty: none):", cur, func(m *Model, v string) tea.Cmd {
		v = strings.TrimSpace(v)
		return m.kubeconfigEdit("namespace of "+row.Name+": "+orDefault(v, "none"), func() error {
			return m.kc.SetContextNamespace(row.Name, v)
		})
	})
	return nil
}

func (m *Model) askRenameContext(r kube.Resource, row kube.Row) tea.Cmd {
	old := row.Name
	m.overlay = newPrompt("Rename context "+old+" to:", old, func(m *Model, v string) tea.Cmd {
		v = strings.TrimSpace(v)
		if v == old {
			return nil
		}
		cmd := m.kubeconfigEdit("context "+old+" renamed to "+v, func() error { return m.kc.RenameContext(old, v) })
		m.contextRenamed(old, v)
		return cmd
	})
	return nil
}

// contextRenamed keeps the session in step when the connected context (or
// a remembered one) is renamed.
func (m *Model) contextRenamed(old, name string) {
	if names, _, err := m.kc.Contexts(); err != nil || !containsString(names, name) {
		return // the rename failed
	}
	if m.client != nil && m.client.Context == old {
		m.client.Context = name
	}
	if m.opts.Context == old {
		m.opts.Context = name
	}
	if m.state != nil {
		if cs, ok := m.state.Contexts[old]; ok {
			m.state.Contexts[name] = cs
			delete(m.state.Contexts, old)
		}
		if m.state.Context == old {
			m.state.Context = name
		}
	}
	if ct := m.contextsTab(); ct != nil {
		ct.reload(m)
	}
}

func containsString(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (m *Model) askDuplicateContext(r kube.Resource, row kube.Row) tea.Cmd {
	src := row.Name
	m.overlay = newPrompt("Duplicate context "+src+" as (its cluster and user are copied too, so the copy can be changed on its own):", src+"-copy", func(m *Model, v string) tea.Cmd {
		v = strings.TrimSpace(v)
		var res kube.DuplicateResult
		cmd := m.kubeconfigEdit("", func() error {
			var err error
			res, err = m.kc.DuplicateContext(src, v)
			return err
		})
		if m.statusErr {
			return cmd
		}
		if ct := m.contextsTab(); ct != nil {
			ct.selKey = res.Context
			ct.refresh()
		}
		return m.setStatus("created "+res.Context+" (cluster "+orDefault(res.Cluster, "-")+", user "+orDefault(res.User, "-")+
			"): s namespace, b bastion, E edit the file", false)
	})
	return nil
}

type kubeconfigEditedMsg struct{ err error }

// editKubeconfigFile opens the file that defines the context in the
// user's editor, after a backup; the view reloads when the editor exits.
func (m *Model) editKubeconfigFile(r kube.Resource, row kube.Row) tea.Cmd {
	file, err := m.kc.ContextFile(row.Name)
	if err != nil {
		return m.errStatus(err)
	}
	if err := kube.BackupFile(file); err != nil {
		return m.setStatus("backup: "+err.Error(), true)
	}
	argv := append(editorCommand(), file)
	cmd := exec.Command(argv[0], argv[1:]...)
	return m.handOver(tea.ExecProcess(cmd, func(err error) tea.Msg { return kubeconfigEditedMsg{err: err} }))
}

func (m *Model) onKubeconfigEdited(msg kubeconfigEditedMsg) tea.Cmd {
	if ct := m.contextsTab(); ct != nil {
		ct.reload(m)
	}
	m.bastions = m.kc.BastionContexts()
	if msg.err != nil {
		return m.setStatus("editor: "+msg.err.Error(), true)
	}
	if _, err := m.kc.ContextInfos(); err != nil {
		return m.setStatus("the kubeconfig does not load: "+err.Error()+" (a backup is next to the file)", true)
	}
	return m.setStatus("kubeconfig reloaded (a backup of the file is kept next to it)", false)
}

func (m *Model) askDeleteContext(r kube.Resource, row kube.Row) tea.Cmd {
	name := row.Name
	msg := "Delete context " + name + " from the kubeconfig?\nIts cluster and user are removed too when no other context uses them. A backup of the file is kept."
	if m.client != nil && m.client.Context == name {
		msg += "\nPeriscope stays connected to it until you switch."
	}
	m.overlay = newConfirm(msg, "Delete", func(m *Model) tea.Cmd {
		var removed []string
		cmd := m.kubeconfigEdit("", func() error {
			var err error
			removed, err = m.kc.DeleteContext(name)
			return err
		})
		if len(removed) > 0 && !m.statusErr {
			return m.setStatus("removed "+joinComma(removed)+" (backup kept next to the file)", false)
		}
		return cmd
	})
	return nil
}

func (m *Model) askExportContext(r kube.Resource, row kube.Row) tea.Cmd {
	def := row.Name + ".kubeconfig"
	m.overlay = newPrompt("Export context "+row.Name+" (self-contained, with its credentials) to:", def, func(m *Model, v string) tea.Cmd {
		v = strings.TrimSpace(v)
		if v == "" {
			return m.setStatus("no file name given", true)
		}
		if err := m.kc.ExportContext(row.Name, expandHome(v)); err != nil {
			return m.setStatus("export: "+err.Error(), true)
		}
		if b, ok := m.bastions[row.Name]; ok {
			return m.setStatus("context "+row.Name+" exported to "+v+": it goes through "+b.Via()+", so kubectl-bastion is needed where it is used", false)
		}
		return m.setStatus("context "+row.Name+" exported to "+v+" (it holds credentials: keep it safe)", false)
	})
	return nil
}

func (t *contextsTab) askImport(m *Model) tea.Cmd {
	target := m.kc.DefaultFile()
	m.overlay = newPrompt("Import the contexts of a kubeconfig file into "+target+":", "", func(m *Model, v string) tea.Cmd {
		v = strings.TrimSpace(v)
		if v == "" {
			return m.setStatus("no file given", true)
		}
		var res kube.ImportResult
		cmd := m.kubeconfigEdit("", func() error {
			var err error
			res, err = m.kc.Import(expandHome(v))
			return err
		})
		if m.statusErr {
			return cmd
		}
		msg := "imported " + joinComma(res.Contexts)
		if len(res.Renamed) > 0 {
			msg += " · renamed: " + strings.Join(res.Renamed, ", ")
		}
		return m.setStatus(msg, false)
	})
	return nil
}

type remoteKubeconfigMsg struct {
	fetch *kube.RemoteFetch
	err   error
}

// askImportSSH imports the kubeconfig of another machine, read over SSH
// with the terminal (ssh may ask for a passphrase, sudo for a password).
func (t *contextsTab) askImportSSH(m *Model) tea.Cmd {
	title := "Import the kubeconfig of another machine over SSH into " + m.kc.DefaultFile() +
		" (its credentials are copied here).\n[user@]host[:path], or a ~/.ssh/config alias; without a path: ~/.kube/config, then the k3s, rke2, kubeadm and microk8s ones:"
	m.overlay = newPrompt(title, "", func(m *Model, v string) tea.Cmd {
		if strings.TrimSpace(v) == "" {
			return m.setStatus("no host given", true)
		}
		f, err := kube.NewRemoteFetch(v)
		if err != nil {
			return m.errStatus(err)
		}
		return m.handOver(tea.Exec(f, func(err error) tea.Msg { return remoteKubeconfigMsg{fetch: f, err: err} }))
	})
	return nil
}

// onRemoteKubeconfig imports what askImportSSH fetched. A context whose API
// server can only be used from the host itself is offered an SSH bastion
// through it.
func (m *Model) onRemoteKubeconfig(msg remoteKubeconfigMsg) tea.Cmd {
	rk := msg.fetch.Result
	if msg.err != nil || rk == nil {
		if msg.err == nil {
			msg.err = fmt.Errorf("nothing came back")
		}
		return m.setStatus("import: "+msg.err.Error(), true)
	}
	from := rk.Target + ":" + rk.File
	var res kube.ImportResult
	cmd := m.kubeconfigEdit("", func() error {
		var err error
		res, err = m.kc.ImportConfig(rk.Config, from)
		return err
	})
	if m.statusErr {
		return cmd
	}
	if ct := m.contextsTab(); ct != nil && len(res.Contexts) > 0 {
		ct.selKey = res.Contexts[0]
		ct.refresh()
	}
	msgText := "imported " + joinComma(res.Contexts) + " from " + from
	for _, n := range rk.Notes {
		msgText += " · " + n
	}
	if len(res.Renamed) > 0 {
		msgText += " · renamed: " + strings.Join(res.Renamed, ", ")
	}
	var local []string // contexts to reach through the host
	server := ""
	for src, s := range rk.Local {
		local, server = append(local, res.Names[src]), s
	}
	if len(local) == 0 {
		return m.setStatus(msgText, false)
	}
	sort.Strings(local)
	why := "the API server listens on " + rk.Host + " itself (" + server + ") and can't be used at its address from here"
	if kube.BastionInstalled() == "" {
		return m.setStatus(msgText+" · "+joinComma(local)+": "+why+": it needs a tunnel (kubectl-bastion does it)", false)
	}
	if len(local) > 1 {
		return m.setStatus(msgText+" · "+joinComma(local)+": "+why+": b puts each behind a bastion ("+rk.Target+")", false)
	}
	name := local[0]
	m.overlay = newConfirm("Context "+name+" imported from "+from+".\nIts API server listens on "+rk.Host+" itself ("+server+"), and at the address of "+rk.Host+
		" it does not answer, or its certificate does not fit.\nPut "+name+" behind an SSH bastion through "+rk.Target+", with kubectl-bastion?",
		"Use the bastion", func(m *Model) tea.Cmd {
			return m.bastionRun(name, name+" now goes through "+rk.Target+" (T opens the tunnel)", "add", name, "--jump", rk.Target)
		})
	return m.setStatus(msgText, false)
}

func (t *contextsTab) askCleanup(m *Model) tea.Cmd {
	orph, err := m.kc.Orphans()
	if err != nil {
		return m.setStatus("kubeconfig: "+err.Error(), true)
	}
	if len(orph) == 0 {
		return m.setStatus("nothing to clean up: every cluster and user is used by a context", false)
	}
	var broken []string
	for _, ci := range t.infos {
		for _, p := range ci.Problems {
			if strings.HasPrefix(p, "missing ") {
				broken = append(broken, ci.Name+" ("+p+")")
			}
		}
	}
	msg := "Remove the clusters and users no context uses?\n  • " + strings.Join(orph, "\n  • ")
	if len(broken) > 0 {
		msg += "\n\nContexts pointing to missing entries (delete them yourself if unneeded):\n  • " + strings.Join(broken, "\n  • ")
	}
	m.overlay = newConfirm(msg, "Remove", func(m *Model) tea.Cmd {
		var removed []string
		cmd := m.kubeconfigEdit("", func() error {
			var err error
			removed, err = m.kc.RemoveOrphans()
			return err
		})
		if m.statusErr {
			return cmd
		}
		return m.setStatus("removed "+joinComma(removed)+" (backup kept next to the file)", false)
	})
	return nil
}
