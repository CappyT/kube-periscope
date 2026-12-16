package editor

import (
	"strings"
	"testing"
)

func micro(text string) *Editor {
	e := New(text)
	e.SetKeymap(MicroKeys)
	return e
}

func TestMicroTypingAndUndo(t *testing.T) {
	e := micro("name: web\nport: 80")
	if e.Mode() != Insert {
		t.Fatalf("mode %v, want insert", e.Mode())
	}
	keys(e, "<end>-api<space>x")
	if got := string(e.Line(0)); got != "name: web-api x" {
		t.Fatalf("typing → %q", got)
	}
	keys(e, "<backspace>")
	// typing in a row is one undo step; the backspace is another
	keys(e, "<ctrl+z>")
	if got := string(e.Line(0)); got != "name: web-api x" {
		t.Errorf("undo of backspace → %q", got)
	}
	keys(e, "<ctrl+z>")
	if got := string(e.Line(0)); got != "name: web" {
		t.Errorf("undo of typing → %q", got)
	}
	keys(e, "<ctrl+y>")
	if got := string(e.Line(0)); got != "name: web-api x" {
		t.Errorf("redo → %q", got)
	}
	// a movement ends the typing run
	keys(e, "a<left>b")
	keys(e, "<ctrl+z>")
	if got := string(e.Line(0)); got != "name: web-api xa" {
		t.Errorf("undo after a movement → %q", got)
	}
}

func TestMicroSelection(t *testing.T) {
	e := micro("alpha beta gamma\nsecond")
	keys(e, "<ctrl+right><ctrl+shift+right>")
	from, to, lines, ok := e.Selection()
	if !ok || lines || from != (Pos{0, 5}) || to != (Pos{0, 9}) {
		t.Fatalf("selection %v-%v lines=%v ok=%v", from, to, lines, ok)
	}
	// typing replaces the selection
	keys(e, "X")
	if got := string(e.Line(0)); got != "alphaX gamma" {
		t.Fatalf("replace → %q", got)
	}
	if _, _, _, ok := e.Selection(); ok {
		t.Error("selection kept after typing")
	}
	// a selection to the start of the next line ends on the newline
	keys(e, "<home><home><shift+down>")
	from, to, _, ok = e.Selection()
	if !ok || from != (Pos{0, 0}) || to != (Pos{0, 12}) {
		t.Errorf("line selection %v-%v", from, to)
	}
	// left without shift goes to the start of the selection
	keys(e, "<left>")
	if _, _, _, ok := e.Selection(); ok || e.Cursor() != (Pos{0, 0}) {
		t.Errorf("left → %v, selection %v", e.Cursor(), ok)
	}
	keys(e, "<ctrl+a><delete>")
	if got := e.Text(); got != "\n" {
		t.Errorf("select all, delete → %q", got)
	}
}

func TestMicroClipboard(t *testing.T) {
	e := micro("one\ntwo\nthree")
	// without a selection, copy and cut take the whole line
	if res := keys(e, "<ctrl+c>"); res.Clipboard != "one\n" {
		t.Errorf("copy line → %q", res.Clipboard)
	}
	res := keys(e, "<down><ctrl+x>")
	if res.Clipboard != "two\n" || e.Text() != "one\nthree\n" {
		t.Errorf("cut line → %q, text %q", res.Clipboard, e.Text())
	}
	keys(e, "<ctrl+v>")
	if got := e.Text(); got != "one\ntwo\nthree\n" {
		t.Errorf("paste line → %q", got)
	}
	// a selection is copied as is, and pasting replaces a selection
	keys(e, "<ctrl+home><shift+right><shift+right><ctrl+c><down><home><shift+end><ctrl+v>")
	if got := e.Text(); got != "one\non\nthree\n" {
		t.Errorf("paste over a selection → %q", got)
	}
	// ctrl+k in a row cuts a block of lines
	res = keys(e, "<ctrl+home><ctrl+k><ctrl+k>")
	if res.Clipboard != "one\non\n" || e.Text() != "three\n" {
		t.Errorf("ctrl+k twice → %q, text %q", res.Clipboard, e.Text())
	}
}

func TestMicroLines(t *testing.T) {
	e := micro("a: 1\nb: 2\nc: 3")
	keys(e, "<ctrl+d>")
	if got := e.Text(); got != "a: 1\na: 1\nb: 2\nc: 3\n" || e.Cursor().Row != 1 {
		t.Fatalf("duplicate → %q, cursor %v", got, e.Cursor())
	}
	keys(e, "<ctrl+z><alt+down>")
	if got := e.Text(); got != "b: 2\na: 1\nc: 3\n" || e.Cursor().Row != 1 {
		t.Fatalf("move down → %q, cursor %v", got, e.Cursor())
	}
	// a selection that ends at the start of a line leaves that line out
	keys(e, "<shift+up><alt+down>")
	if got := e.Text(); got != "a: 1\nb: 2\nc: 3\n" {
		t.Fatalf("move the line above the selection's end → %q", got)
	}
	keys(e, "<ctrl+z><down><end><shift+up><alt+down>")
	if got := e.Text(); got != "c: 3\nb: 2\na: 1\n" {
		t.Fatalf("move two lines down → %q", got)
	}
	keys(e, "<ctrl+a><tab>")
	if got := e.Text(); got != "  c: 3\n  b: 2\n  a: 1\n" {
		t.Errorf("indent → %q", got)
	}
	keys(e, "<shift+tab>")
	if got := e.Text(); got != "c: 3\nb: 2\na: 1\n" {
		t.Errorf("outdent → %q", got)
	}
	// home goes to the first non-blank, then to the start of the line
	e = micro("    key: value")
	keys(e, "<end><home>")
	if e.Cursor().Col != 4 {
		t.Errorf("home → %v", e.Cursor())
	}
	keys(e, "<home>")
	if e.Cursor().Col != 0 {
		t.Errorf("home twice → %v", e.Cursor())
	}
	// enter keeps the indentation
	keys(e, "<end><enter>x")
	if got := string(e.Line(1)); got != "    x" {
		t.Errorf("enter → %q", got)
	}
}

func TestMicroCommands(t *testing.T) {
	e := micro("x: 1\ny: 2\nz: 3")
	if res := keys(e, "<ctrl+s>"); res.Command != "w" {
		t.Errorf("ctrl+s → %q", res.Command)
	}
	if res := keys(e, "<ctrl+q>"); res.Command != "q" {
		t.Errorf("ctrl+q → %q", res.Command)
	}
	if res := keys(e, "<ctrl+q>"); res.Command != "q!" {
		t.Errorf("ctrl+q twice → %q", res.Command)
	}
	if res := keys(e, "<ctrl+e>check<enter>"); res.Command != "check" || e.Mode() != Insert {
		t.Errorf("ctrl+e check → %q, mode %v", res.Command, e.Mode())
	}
	keys(e, "<ctrl+l>3<enter>")
	if e.Cursor().Row != 2 || e.Mode() != Insert {
		t.Errorf("ctrl+l 3 → %v, mode %v", e.Cursor(), e.Mode())
	}
	keys(e, "<ctrl+home><ctrl+f>: 2<enter>")
	if e.Cursor() != (Pos{1, 1}) || e.Mode() != Insert {
		t.Errorf("find → %v, mode %v", e.Cursor(), e.Mode())
	}
	keys(e, "<ctrl+f>:<enter><ctrl+n>")
	if e.Cursor() != (Pos{0, 1}) {
		t.Errorf("find next wraps → %v", e.Cursor())
	}
	if res := keys(e, "<f1>"); !res.Doc {
		t.Error("f1 does not ask for the documentation")
	}
	// back to vim keys
	e.SetKeymap(VimKeys)
	keys(e, "dd")
	if e.Mode() != Normal || e.Text() != "y: 2\nz: 3\n" {
		t.Errorf("vim again: mode %v, text %q", e.Mode(), e.Text())
	}
}

func TestMicroReadOnly(t *testing.T) {
	e := micro("kind: Pod")
	e.ReadOnly = true
	keys(e, "x<backspace><ctrl+x><ctrl+k><ctrl+d>")
	if got := e.Text(); got != "kind: Pod\n" || e.Message == "" {
		t.Errorf("read-only text changed: %q (message %q)", got, e.Message)
	}
	if res := keys(e, "<shift+end><ctrl+c>"); res.Clipboard != "kind: Pod" {
		t.Errorf("copy in a read-only text → %q", res.Clipboard)
	}
}

func TestMicroWheelEndsSelection(t *testing.T) {
	e := micro(strings.Repeat("x\n", 50))
	e.Scroll(10, 80)
	keys(e, "<shift+down>")
	e.ScrollBy(20) // the cursor is dragged into the view
	if _, _, _, ok := e.Selection(); ok {
		t.Error("the wheel changed the selection")
	}
}

func TestMicroMoveLinesKeepsTheSelectionValid(t *testing.T) {
	// the selection ends at the start of the last line
	e := micro("a\nb\nc")
	keys(e, "<down><down><shift+up><alt+down>")
	if got := e.Text(); got != "a\nc\nb\n" {
		t.Fatalf("move b down → %q", got)
	}
	if res := keys(e, "<ctrl+c>"); res.Clipboard != "b" {
		t.Errorf("selection after the move → %q, want the moved line", res.Clipboard)
	}
	e = micro("a\nb\nc")
	keys(e, "<down><shift+down><alt+down>")
	if _, _, _, ok := e.Selection(); e.Text() != "a\nc\nb\n" || !ok {
		t.Errorf("move b down: text %q, selection %v", e.Text(), ok)
	}
}

func TestMicroEmptySelectionEnds(t *testing.T) {
	e := micro("key: v")
	keys(e, "<shift+right><shift+left><tab>x")
	if got := e.Text(); got != "  xkey: v\n" {
		t.Errorf("tab after an empty selection, x → %q", got)
	}
	e = micro("a\nb")
	keys(e, "<down><right><shift+left><shift+right><ctrl+x>")
	if res := keys(e, "<ctrl+c>"); e.Text() != "a\n" || res.Clipboard != "a\n" {
		t.Errorf("cut the line after an empty selection: text %q, copy %q", e.Text(), res.Clipboard)
	}
	e = micro("abc\nd")
	keys(e, "<right><shift+right><shift+left><ctrl+d>")
	if _, _, _, ok := e.Selection(); ok || e.Text() != "abc\nabc\nd\n" {
		t.Errorf("ctrl+d after an empty selection: text %q, selection %v", e.Text(), ok)
	}
}

func TestMicroWantedColumn(t *testing.T) {
	e := micro("\nxxxxxxxxxx")
	keys(e, "hello<down>")
	if e.Cursor() != (Pos{1, 5}) {
		t.Errorf("type, down → %v", e.Cursor())
	}
	e = micro("abcdefgh\nab\nabcdefgh")
	keys(e, "<end><backspace><down><down>")
	if e.Cursor() != (Pos{2, 7}) {
		t.Errorf("backspace, down, down → %v (the column kept across a short line)", e.Cursor())
	}
}

func TestMicroRunsBreak(t *testing.T) {
	// a paste between two ctrl+q is a new change: the second one warns again
	e := micro("a")
	keys(e, "x<ctrl+q>")
	e.Paste("y")
	if res := keys(e, "<ctrl+q>"); res.Command != "q" {
		t.Errorf("ctrl+q, paste, ctrl+q → %q", res.Command)
	}
	// a click between two ctrl+k starts a new clipboard entry
	e = micro("one\ntwo\nthree")
	keys(e, "<ctrl+k>")
	e.SetCursor(Pos{1, 0})
	if res := keys(e, "<ctrl+k>"); res.Clipboard != "three\n" {
		t.Errorf("ctrl+k, click, ctrl+k → %q", res.Clipboard)
	}
}

func TestMicroNoEmptyUndoSteps(t *testing.T) {
	e := micro("a\nb")
	keys(e, "x<ctrl+home><backspace><alt+backspace><shift+tab><ctrl+end><delete><ctrl+z>")
	if got := e.Text(); got != "a\nb\n" {
		t.Errorf("ctrl+z after keys that change nothing → %q, want the typing undone", got)
	}
}

func TestMicroReadOnlyUndo(t *testing.T) {
	e := micro("old")
	e.SetText("reloaded") // a reload keeps the undo history
	e.ReadOnly = true
	keys(e, "<ctrl+z>")
	if got := e.Text(); got != "reloaded\n" {
		t.Errorf("ctrl+z in a read-only text → %q", got)
	}
}

func TestMicroGoto(t *testing.T) {
	e := micro("a\nb\nc")
	if res := keys(e, "<ctrl+l><enter>"); res.Command != "" {
		t.Errorf("ctrl+l, enter → command %q", res.Command)
	}
	if res := keys(e, "<ctrl+e>gotox<enter>"); res.Command != "gotox" {
		t.Errorf("gotox → command %q", res.Command)
	}
	// vim keys: :goto is not a vim line jump
	v := New("a\nb\nc")
	if res := keys(v, ":goto 3<enter>"); res.Command != "goto 3" || v.Cursor().Row != 0 {
		t.Errorf("vim :goto 3 → command %q, cursor %v", res.Command, v.Cursor())
	}
}

// Random key sequences must not panic nor leave the selection out of the text.
func TestMicroRandomKeys(t *testing.T) {
	ks := []string{"a", "space", "enter", "backspace", "delete", "alt+backspace", "tab", "shift+tab",
		"left", "right", "up", "down", "shift+left", "shift+right", "shift+up", "shift+down",
		"ctrl+shift+left", "ctrl+shift+right", "shift+home", "shift+end", "ctrl+shift+home", "ctrl+shift+end",
		"home", "end", "ctrl+a", "ctrl+c", "ctrl+x", "ctrl+v", "ctrl+k", "ctrl+d", "ctrl+z", "ctrl+y",
		"esc", "alt+up", "alt+down", "pgup", "pgdown"}
	seed := uint64(1)
	for it := 0; it < 5000; it++ {
		e := micro("a: 1\n\n  b: 2\nc")
		e.Height = 3
		var seq []string
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%v after %v", r, seq)
				}
			}()
			for j := 0; j < 12; j++ {
				seed = seed*6364136223846793005 + 1442695040888963407
				k := ks[(seed>>33)%uint64(len(ks))]
				seq = append(seq, k)
				e.Key(k)
				if from, to, _, ok := e.Selection(); ok {
					e.slice(from, to)
				}
				if e.selecting && e.anchor.Row >= len(e.lines) {
					t.Fatalf("anchor %v out of the text after %v", e.anchor, seq)
				}
			}
		}()
	}
}
