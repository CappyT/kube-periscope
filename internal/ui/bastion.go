package ui

import (
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

// bastionActions are the kubectl-bastion actions on a context of the
// contexts view, when kubectl-bastion is installed.
func bastionActions(m *Model, row kube.Row) []action {
	if kube.BastionInstalled() == "" {
		return nil
	}
	b, behind := m.bastions[row.Name]
	label := "Put behind an SSH bastion…"
	if behind {
		label = "Change the SSH bastion…"
	}
	as := []action{{id: "bastion-add", keys: []string{"b"}, label: label, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
		return m.askBastion(row.Name, b, behind)
	}}}
	if !behind {
		return as
	}
	as = append(as,
		action{id: "bastion-connect", keys: []string{"T"}, label: "Open the tunnel (with the terminal)", hint: true, run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.bastionConnect(row.Name)
		}},
		action{id: "bastion-stop", keys: []string{"t"}, label: "Close the tunnel", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			return m.bastionRun(row.Name, "tunnel of "+row.Name+" closed", "stop", row.Name)
		}},
		action{id: "bastion-remove", keys: []string{"B"}, label: "Remove the SSH bastion…", run: func(m *Model, r kube.Resource, row kube.Row) tea.Cmd {
			m.overlay = newConfirm("Take context "+row.Name+" out from behind "+b.Via()+"?\nIts original credentials ("+b.Original+") are put back and its tunnel is closed.",
				"Remove", func(m *Model) tea.Cmd {
					return m.bastionRun(row.Name, row.Name+" no longer goes through a bastion", "remove", row.Name)
				})
			return nil
		}},
	)
	return as
}

// askBastion asks for the SSH hops of a context, then runs kubectl bastion
// add (again, to change them).
func (m *Model) askBastion(name string, b kube.Bastion, behind bool) tea.Cmd {
	def := ""
	if behind {
		def = strings.Join(b.Jump, ",")
	}
	title := "SSH hops to reach the API server of " + name + ", in order ([user@]host[:port] or ~/.ssh/config aliases, comma separated):"
	m.overlay = newPrompt(title, def, func(m *Model, v string) tea.Cmd {
		v = strings.TrimSpace(v)
		if v == "" {
			return m.setStatus("no SSH hop given", true)
		}
		return m.bastionRun(name, name+" now goes through "+strings.ReplaceAll(v, ",", " → ")+" (T opens the tunnel)", "add", name, "--jump", v)
	})
	return nil
}

type bastionDoneMsg struct {
	context string
	ok      string
	err     error
}

// bastionRun runs a non-interactive kubectl-bastion command, then reloads
// the contexts (and reconnects when the connected context changed).
func (m *Model) bastionRun(context, ok string, args ...string) tea.Cmd {
	kc := m.kc
	status := m.setStatus("kubectl bastion "+args[0]+"…", false)
	return tea.Batch(status, func() tea.Msg {
		ctx, cancel := contextTimeout(time.Minute)
		defer cancel()
		_, err := kc.RunBastion(ctx, args...)
		if args[0] == "stop" {
			context = "" // the kubeconfig did not change
		}
		return bastionDoneMsg{context: context, ok: ok, err: err}
	})
}

func (m *Model) onBastionDone(msg bastionDoneMsg) tea.Cmd {
	if ct := m.contextsTab(); ct != nil {
		ct.reload(m)
	} else {
		m.bastions = m.kc.BastionContexts()
	}
	if msg.err != nil {
		return m.setStatus(msg.err.Error(), true)
	}
	status := m.setStatus(msg.ok, false)
	if msg.context != "" && m.client != nil && m.client.Context == msg.context {
		// its cluster and user changed: connect again with them
		return tea.Batch(status, m.reconnect())
	}
	return status
}

// bastionConnect opens the tunnel with the terminal (ssh may ask for a
// passphrase or a host key), then comes back.
func (m *Model) bastionConnect(name string) tea.Cmd {
	cmd, err := m.kc.BastionConnect(name)
	if err != nil {
		return m.errStatus(err)
	}
	return m.handOver(tea.Exec(cmd, func(err error) tea.Msg {
		ok := "tunnel of " + name + " open"
		return bastionDoneMsg{ok: ok, err: err}
	}))
}
