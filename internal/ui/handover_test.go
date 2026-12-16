package ui

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// nopExec stands for a program that gets the terminal (an exec credential
// plugin, $EDITOR, ssh).
type nopExec struct{}

func (nopExec) Run() error          { return nil }
func (nopExec) SetStdin(io.Reader)  {}
func (nopExec) SetStdout(io.Writer) {}
func (nopExec) SetStderr(io.Writer) {}

type nopExecDone struct{}

// handOverModel runs cmd at start and quits when the program it hands the
// terminal to has returned and the mouse is on again.
type handOverModel struct {
	cmd             tea.Cmd
	done, mouseBack bool
}

func (h *handOverModel) Init() tea.Cmd { return h.cmd }

func (h *handOverModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg {
	case tea.Msg(nopExecDone{}):
		h.done = true
	case tea.EnableMouseCellMotion():
		h.mouseBack = true
	}
	if h.done && h.mouseBack {
		return h, tea.Quit
	}
	return h, nil
}

func (h *handOverModel) View() string { return "" }

// The mouse must work again after a program had the terminal: Bubble Tea
// turns it off for that program and does not turn it back on by itself.
func TestHandOverTurnsTheMouseBackOn(t *testing.T) {
	m := &Model{opts: Options{Mouse: true}}
	cmd := m.handOver(tea.Exec(nopExec{}, func(error) tea.Msg { return nopExecDone{} }))

	in, inW := io.Pipe()
	defer inW.Close()
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p := tea.NewProgram(&handOverModel{cmd: cmd},
		tea.WithInput(in), tea.WithOutput(&out), tea.WithContext(ctx),
		tea.WithMouseCellMotion(), tea.WithoutSignalHandler())
	if _, err := p.Run(); err != nil {
		t.Fatalf("the mouse was not turned back on after the program returned: %v", err)
	}

	s := out.String()
	off := strings.Index(s, "\x1b[?1002l")
	if off < 0 {
		t.Fatalf("the mouse was never turned off for the program: %q", s)
	}
	if !strings.Contains(s[off:], "\x1b[?1002h") || !strings.Contains(s[off:], "\x1b[?1006h") {
		t.Fatalf("no mouse tracking after the program returned: %q", s[off:])
	}
}
