package ui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/dedo1911/kube-periscope/internal/kube"
)

type diffOp struct {
	kind byte // ' ', '-', '+'
	text string
}

// lineDiff computes the line operations turning a into b (longest common
// subsequence). Very large inputs fall back to "remove all, add all".
func lineDiff(a, b []string) []diffOp {
	// Trim the common head and tail: most edits are small.
	head := 0
	for head < len(a) && head < len(b) && a[head] == b[head] {
		head++
	}
	tail := 0
	for tail < len(a)-head && tail < len(b)-head && a[len(a)-1-tail] == b[len(b)-1-tail] {
		tail++
	}
	var ops []diffOp
	for _, l := range a[:head] {
		ops = append(ops, diffOp{' ', l})
	}
	ma, mb := a[head:len(a)-tail], b[head:len(b)-tail]
	n, m := len(ma), len(mb)
	if n*m > 16_000_000 {
		for _, l := range ma {
			ops = append(ops, diffOp{'-', l})
		}
		for _, l := range mb {
			ops = append(ops, diffOp{'+', l})
		}
	} else {
		// lcs[i][j] = length of the LCS of ma[i:] and mb[j:]
		lcs := make([]int32, (n+1)*(m+1))
		at := func(i, j int) int32 { return lcs[i*(m+1)+j] }
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				if ma[i] == mb[j] {
					lcs[i*(m+1)+j] = at(i+1, j+1) + 1
				} else {
					lcs[i*(m+1)+j] = max(at(i+1, j), at(i, j+1))
				}
			}
		}
		i, j := 0, 0
		for i < n && j < m {
			switch {
			case ma[i] == mb[j]:
				ops = append(ops, diffOp{' ', ma[i]})
				i++
				j++
			case at(i+1, j) >= at(i, j+1):
				ops = append(ops, diffOp{'-', ma[i]})
				i++
			default:
				ops = append(ops, diffOp{'+', mb[j]})
				j++
			}
		}
		for ; i < n; i++ {
			ops = append(ops, diffOp{'-', ma[i]})
		}
		for ; j < m; j++ {
			ops = append(ops, diffOp{'+', mb[j]})
		}
	}
	for _, l := range a[len(a)-tail:] {
		ops = append(ops, diffOp{' ', l})
	}
	return ops
}

// unifiedDiff renders the differences between a and b as unified diff
// hunks with ctx lines of context; nil when they are equal.
func unifiedDiff(a, b string, ctx int) []string {
	al := splitText(a)
	bl := splitText(b)
	ops := lineDiff(al, bl)
	changed := false
	for _, o := range ops {
		if o.kind != ' ' {
			changed = true
			break
		}
	}
	if !changed {
		return nil
	}
	var out []string
	// line numbers (1-based) before each op
	ai, bi := make([]int, len(ops)+1), make([]int, len(ops)+1)
	ai[0], bi[0] = 1, 1
	for k, o := range ops {
		ai[k+1], bi[k+1] = ai[k], bi[k]
		if o.kind != '+' {
			ai[k+1]++
		}
		if o.kind != '-' {
			bi[k+1]++
		}
	}
	k := 0
	for k < len(ops) {
		if ops[k].kind == ' ' {
			k++
			continue
		}
		start := max(k-ctx, 0)
		end := k
		// extend while changes are closer than 2*ctx lines
		for end < len(ops) {
			if ops[end].kind != ' ' {
				end++
				continue
			}
			run := end
			for run < len(ops) && ops[run].kind == ' ' {
				run++
			}
			if run == len(ops) || run-end > 2*ctx {
				end = min(end+ctx, len(ops))
				break
			}
			end = run
		}
		na, nb := 0, 0
		for _, o := range ops[start:end] {
			if o.kind != '+' {
				na++
			}
			if o.kind != '-' {
				nb++
			}
		}
		out = append(out, fmt.Sprintf("@@ -%d,%d +%d,%d @@", ai[start], na, bi[start], nb))
		for _, o := range ops[start:end] {
			out = append(out, string(o.kind)+o.text)
		}
		k = end
	}
	return out
}

func splitText(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// diffStats counts the added and removed lines of a unified diff.
func diffStats(d []string) (add, del int) {
	for _, l := range d {
		switch {
		case strings.HasPrefix(l, "@@"):
		case strings.HasPrefix(l, "+"):
			add++
		case strings.HasPrefix(l, "-"):
			del++
		}
	}
	return add, del
}

// comparableYAML renders an object for a diff: without what changes on
// every write (resourceVersion, generation, managed fields).
func comparableYAML(u *unstructured.Unstructured) string {
	if u == nil {
		return ""
	}
	c := u.DeepCopy()
	for _, f := range []string{"resourceVersion", "generation", "managedFields"} {
		unstructured.RemoveNestedField(c.Object, "metadata", f)
	}
	s, err := kube.CleanYAML(c, false)
	if err != nil {
		return ""
	}
	return s
}

// ---- overlay ---------------------------------------------------------------------------

// diffView shows a diff over the screen; with onYes it asks to apply it.
type diffView struct {
	placed
	title  string
	lines  []string
	offset int
	bodyH  int
	onYes  func(m *Model) tea.Cmd
	spans  [][2]int
	btnY   int
}

func newDiffView(title string, lines []string, onYes func(m *Model) tea.Cmd) *diffView {
	return &diffView{title: title, lines: lines, onYes: onYes}
}

func colorDiff(l string) string {
	switch {
	case strings.HasPrefix(l, "@@"):
		return styleDiffHunk.Render(l)
	case strings.HasPrefix(l, "+"):
		return styleDiffAdd.Render(l)
	case strings.HasPrefix(l, "-"):
		return styleDiffDel.Render(l)
	}
	return l
}

func (d *diffView) render(m *Model) ([]string, int, int) {
	w := max(min(m.w-4, 120), 30)
	maxBody := max(m.h-8, 3)
	d.bodyH = min(len(d.lines), maxBody)
	d.offset = min(max(d.offset, 0), max(len(d.lines)-d.bodyH, 0))
	var content []string
	add, del := diffStats(d.lines)
	summary := styleDiffAdd.Render(fmt.Sprintf("+%d", add)) + " " + styleDiffDel.Render(fmt.Sprintf("-%d", del))
	if len(d.lines) > d.bodyH {
		summary += styleDim.Render(fmt.Sprintf("  lines %d–%d of %d · ↑↓ pgup pgdn scroll", d.offset+1, d.offset+d.bodyH, len(d.lines)))
	}
	content = append(content, " "+summary)
	for i := d.offset; i < d.offset+d.bodyH && i < len(d.lines); i++ {
		content = append(content, " "+colorDiff(ansi.Truncate(d.lines[i], w-4, "…")))
	}
	content = append(content, "")
	var bs []button
	if d.onYes != nil {
		bs = []button{{label: "Apply (y)", on: true}, {label: "Cancel (n)"}}
	} else {
		bs = []button{{label: "Close (esc)", on: true}}
	}
	line, spans := renderButtons(bs, 1)
	d.spans = spans
	d.btnY = len(content) + 1
	content = append(content, " "+line)
	h := len(content) + 2
	x, y := center(m, w, h)
	d.placed = placed{x, y, w, h}
	return box(content, w, h, d.title, true), x, y
}

func (d *diffView) key(m *Model, k tea.KeyMsg) (bool, tea.Cmd) {
	switch k.String() {
	case "y", "Y":
		if d.onYes != nil {
			return true, d.onYes(m)
		}
	case "enter":
		if d.onYes != nil {
			return true, d.onYes(m)
		}
		return true, nil
	case "n", "N", "esc", "q", "ctrl+c":
		return true, nil
	case "up", "k":
		d.offset--
	case "down", "j":
		d.offset++
	case "pgup", "ctrl+u", "ctrl+b":
		d.offset -= max(d.bodyH-1, 1)
	case "pgdown", "ctrl+d", "ctrl+f", " ":
		d.offset += max(d.bodyH-1, 1)
	case "home", "g":
		d.offset = 0
	case "end", "G":
		d.offset = len(d.lines)
	}
	return false, nil
}

func (d *diffView) mouse(m *Model, e tea.MouseMsg, x, y int) (bool, tea.Cmd) {
	switch e.Button {
	case tea.MouseButtonWheelUp:
		d.offset -= 3
		return false, nil
	case tea.MouseButtonWheelDown:
		d.offset += 3
		return false, nil
	}
	if e.Action != tea.MouseActionPress || e.Button != tea.MouseButtonLeft || y != d.btnY {
		return false, nil
	}
	switch hit(d.spans, x) {
	case 0:
		if d.onYes != nil {
			return true, d.onYes(m)
		}
		return true, nil
	case 1:
		return true, nil
	}
	return false, nil
}
