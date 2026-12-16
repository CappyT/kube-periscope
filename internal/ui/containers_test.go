package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

func TestContainerSquares(t *testing.T) {
	old := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.ANSI256)
	defer lipgloss.SetColorProfile(old)

	m := testModel(t)
	l := openPods(t, m)
	tb := podsTable()
	tb.Rows[0].Containers = []kube.ContainerState{kube.ContainerRunning, kube.ContainerTerminated}
	tb.Rows[1].Containers = []kube.ContainerState{kube.ContainerFailed, kube.ContainerStarting}
	// Rows[2] has no container data: the text stays.
	m.Update(listUpdateMsg{tab: l.id(), u: kube.Update{Table: tb}})

	for _, line := range screen(m) {
		if strings.Contains(line, "web-") && (!strings.Contains(line, "■ ■") || strings.Contains(line, "/1")) {
			t.Errorf("no squares: %q", line)
		}
		if strings.Contains(line, "db-0") && !strings.Contains(line, "1/1") {
			t.Errorf("no fallback: %q", line)
		}
	}
	for _, xoff := range []int{0, 8} {
		l.maxX, l.xoff = 8, xoff
		for i, line := range l.lines(m, 40, 10, true) {
			if w := ansi.StringWidth(line); i > 0 && w != 40 {
				t.Errorf("xoff %d, line %d: %d cells: %q", xoff, i, w, line)
			}
		}
	}

	fg := func(c lipgloss.Color) string { return lipgloss.NewStyle().Foreground(c).Render("■") }
	plain := containerSquares(tb.Rows[0].Containers, 4, lipgloss.NewStyle())
	if want := fg(colOK) + " " + fg(colDim) + " "; plain != want {
		t.Errorf("got %q, want %q", plain, want)
	}
	if got, want := containerSquares(tb.Rows[1].Containers, 3, lipgloss.NewStyle()), fg(colErr)+" "+fg(colWarn); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := ansi.Strip(containerSquares(make([]kube.ContainerState, 9), 6, lipgloss.NewStyle())); got != "■ ■ … " {
		t.Errorf("truncated: %q", got)
	}

	// sorting still follows the ready count
	l.setSort("Ready")
	if r := l.table.Rows[l.rows[0]]; r.Name != "web-2" {
		t.Errorf("first by ready: %s", r.Name)
	}
}
