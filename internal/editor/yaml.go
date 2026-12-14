package editor

import (
	"strings"
	"unicode"
)

// YAML helpers that work on text being typed (possibly invalid): the path
// of the mapping around a position, the keys already there, and tokens for
// syntax highlighting.

// LineInfo is the structure of one YAML line.
type LineInfo struct {
	Indent int    // leading spaces
	Dashes int    // "- " list markers before the content
	KeyCol int    // column of the content (after indentation and dashes)
	Key    string // the mapping key on this line, if any
	HasKey bool
	KeyEnd int    // column after the key's ":"
	Value  string // the value after the key (or the content), without comment
	Blank  bool   // empty or comment only
}

// ParseLine reads the structure of a line.
func ParseLine(l []rune) LineInfo {
	li := LineInfo{Indent: leadingSpaces(l)}
	rest := l[li.Indent:]
	col := li.Indent
	for len(rest) > 0 && rest[0] == '-' && (len(rest) == 1 || rest[1] == ' ') {
		li.Dashes++
		n := min(2, len(rest))
		rest = rest[n:]
		col += n
		for len(rest) > 0 && rest[0] == ' ' {
			rest = rest[1:]
			col++
		}
	}
	li.KeyCol = col
	if len(rest) == 0 || rest[0] == '#' {
		li.Blank = li.Dashes == 0
		return li
	}
	if s := string(rest); s == "---" || s == "..." || strings.HasPrefix(s, "--- ") {
		li.Blank = true
		return li
	}
	// find the key's ":" (followed by a blank or the end), outside quotes
	var quote rune
	for i, r := range rest {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			if i == 0 {
				quote = r
			}
		case r == '#' && i > 0 && rest[i-1] == ' ':
			li.Value = strings.TrimSpace(string(rest[:i]))
			return li
		case r == ':' && (i+1 == len(rest) || rest[i+1] == ' '):
			key := strings.TrimSpace(string(rest[:i]))
			if len(key) >= 2 && (key[0] == '"' || key[0] == '\'') && key[len(key)-1] == key[0] {
				key = key[1 : len(key)-1]
			}
			li.Key, li.HasKey, li.KeyEnd = key, true, col+i+1
			li.Value = trimComment(strings.TrimSpace(string(rest[i+1:])))
			return li
		case r == '{' || r == '[':
			if i == 0 {
				li.Value = trimComment(string(rest))
				return li
			}
		}
	}
	li.Value = trimComment(strings.TrimSpace(string(rest)))
	return li
}

// trimComment removes a trailing " # comment" that is outside quotes.
func trimComment(s string) string {
	if strings.HasPrefix(s, "#") {
		return ""
	}
	var quote rune
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case (r == '"' || r == '\'') && (i == 0 || rs[i-1] == ' '):
			quote = r
		case r == '#' && i > 0 && rs[i-1] == ' ':
			return strings.TrimSpace(string(rs[:i]))
		}
	}
	return s
}

// Context is where a position is in the YAML structure.
type Context struct {
	Path     []string // path of the mapping that contains the position ("[]" = list item)
	InScalar bool     // inside a block scalar (| or >)
	Col      int      // column of the keys of that mapping
}

// ContextAt computes the mapping around column col of row (col is where a
// key would start: the content column of the line, or the cursor on a
// blank line).
func ContextAt(lines [][]rune, row, col int) Context {
	var rev []string
	cur := col
	allowEq := false
	if row < len(lines) {
		li := ParseLine(lines[row])
		if li.Dashes > 0 && col >= li.KeyCol {
			for i := li.Dashes - 1; i >= 0; i-- {
				rev = append(rev, "[]")
			}
			cur = li.Indent
			allowEq = true
		}
	}
	ctx := Context{Col: col}
	for r := row - 1; r >= 0; r-- {
		l := lines[r]
		if s := strings.TrimSpace(string(l)); s == "---" || strings.HasPrefix(s, "--- ") {
			break
		}
		li := ParseLine(l)
		if li.Blank {
			continue
		}
		if li.HasKey && (li.KeyCol < cur || li.KeyCol == cur && allowEq) {
			rev = append(rev, li.Key)
			if strings.HasPrefix(li.Value, "|") || strings.HasPrefix(li.Value, ">") {
				if len(rev) == 1 {
					ctx.InScalar = true
				}
			}
			cur, allowEq = li.KeyCol, false
		}
		for d := li.Dashes - 1; d >= 0; d-- {
			dc := li.Indent + 2*d
			if dc < cur {
				rev = append(rev, "[]")
				cur, allowEq = dc, true
			}
		}
		if cur == 0 && !allowEq {
			break
		}
	}
	for i, j := 0, len(rev)-1; i < j; i, j = i+1, j-1 {
		rev[i], rev[j] = rev[j], rev[i]
	}
	ctx.Path = rev
	return ctx
}

// Siblings returns the keys of the mapping that has its keys at column
// col and contains row (the key on row itself excluded).
func Siblings(lines [][]rune, row, col int) []string {
	var out []string
	for r := row; r >= 0; r-- {
		li := ParseLine(lines[r])
		if li.Blank {
			continue
		}
		if li.KeyCol < col {
			break
		}
		if li.Dashes > 0 && li.KeyCol == col { // our list item starts here
			if r != row && li.HasKey {
				out = append(out, li.Key)
			}
			break
		}
		if r != row && li.HasKey && li.KeyCol == col && li.Dashes == 0 {
			out = append(out, li.Key)
		}
	}
	for r := row + 1; r < len(lines); r++ {
		li := ParseLine(lines[r])
		if li.Blank {
			continue
		}
		if li.Indent < col {
			break
		}
		if li.HasKey && li.KeyCol == col && li.Dashes == 0 {
			out = append(out, li.Key)
		}
	}
	return out
}

// PathString formats a path like kubectl explain: spec.containers[].image.
func PathString(path []string) string {
	var b strings.Builder
	for i, p := range path {
		if p == "[]" {
			b.WriteString("[]")
			continue
		}
		if i > 0 {
			b.WriteByte('.')
		}
		b.WriteString(p)
	}
	return b.String()
}

// ---- highlighting ------------------------------------------------------------

// TokenKind classifies YAML text for highlighting.
type TokenKind int

const (
	TokPlain TokenKind = iota
	TokKey
	TokString
	TokNumber
	TokBool // true/false/null
	TokComment
	TokPunct
	TokAnchor // &anchor, *alias, !tag
	TokDoc    // --- and ...
)

// Token is a span [Start, End) of a line.
type Token struct {
	Start, End int
	Kind       TokenKind
}

// Highlight tokenizes one line.
func Highlight(l []rune) []Token {
	var toks []Token
	add := func(a, b int, k TokenKind) {
		if b > a {
			toks = append(toks, Token{a, b, k})
		}
	}
	i := leadingSpaces(l)
	n := len(l)
	if i < n && l[i] == '#' {
		add(i, n, TokComment)
		return toks
	}
	if s := strings.TrimSpace(string(l)); s == "---" || s == "..." {
		add(i, n, TokDoc)
		return toks
	}
	for i < n && l[i] == '-' && (i+1 == n || l[i+1] == ' ') {
		add(i, i+1, TokPunct)
		i++
		for i < n && l[i] == ' ' {
			i++
		}
	}
	li := ParseLine(l)
	if li.HasKey {
		add(li.KeyCol, li.KeyEnd-1, TokKey)
		add(li.KeyEnd-1, li.KeyEnd, TokPunct)
		i = li.KeyEnd
	}
	for i < n && l[i] == ' ' {
		i++
	}
	if i >= n {
		return toks
	}
	// value
	switch l[i] {
	case '#':
		add(i, n, TokComment)
		return toks
	case '"', '\'':
		q := l[i]
		j := i + 1
		for j < n && !(l[j] == q && (q == '\'' || l[j-1] != '\\')) {
			j++
		}
		j = min(j+1, n)
		add(i, j, TokString)
		i = j
	case '&', '*', '!':
		j := i
		for j < n && l[j] != ' ' {
			j++
		}
		add(i, j, TokAnchor)
		i = j
	case '|', '>':
		add(i, n, TokPunct)
		return toks
	case '{', '[':
		add(i, n, TokPlain)
		return toks
	default:
		j := n
		if k := strings.Index(string(l[i:]), " #"); k >= 0 {
			j = i + len([]rune(string(l[i:])[:k]))
		}
		word := strings.TrimSpace(string(l[i:j]))
		add(i, i+len([]rune(word)), scalarKind(word))
		i = j
	}
	for i < n && l[i] == ' ' {
		i++
	}
	if i < n && l[i] == '#' {
		add(i, n, TokComment)
	}
	return toks
}

func scalarKind(s string) TokenKind {
	switch strings.ToLower(s) {
	case "true", "false", "yes", "no", "on", "off", "null", "~":
		return TokBool
	}
	if isNumber(s) {
		return TokNumber
	}
	return TokString
}

func isNumber(s string) bool {
	if s == "" {
		return false
	}
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0o") {
		return len(s) > 2
	}
	dot, digits := false, 0
	for i, r := range s {
		switch {
		case unicode.IsDigit(r):
			digits++
		case (r == '-' || r == '+') && i == 0:
		case r == '.' && !dot:
			dot = true
		case (r == 'e' || r == 'E') && digits > 0:
		default:
			return false
		}
	}
	return digits > 0
}
