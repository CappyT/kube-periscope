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

	// The selected row has one background, squares included, and the
	// squares keep their state colors.
	l.xoff, l.offset = 0, 0
	for j, ri := range l.rows {
		if len(l.table.Rows[ri].Containers) > 0 {
			l.cursor = j
			break
		}
	}
	for _, focused := range []bool{true, false} {
		bg := theme.Surface
		if focused {
			bg = colAccent
		}
		bgSeq := termenv.ANSI256.Color(string(bg)).Sequence(true)
		line := l.lines(m, 40, 10, focused)[listRowsY+l.cursor]
		if !strings.Contains(line, "■") || !strings.Contains(line, termenv.ANSI256.Color(string(colOK)).Sequence(false)) {
			t.Errorf("focused %v: no colored squares: %q", focused, line)
		}
		for _, seg := range strings.Split(line, "\x1b[0m") {
			if seg != "" && (!strings.HasPrefix(seg, "\x1b[") || !strings.Contains(seg, bgSeq)) {
				t.Errorf("focused %v: segment without the selection background: %q in %q", focused, seg, line)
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
