package editor

import (
	"strings"
	"testing"
)

func toLines(s string) [][]rune {
	var out [][]rune
	for _, l := range strings.Split(s, "\n") {
		out = append(out, []rune(l))
	}
	return out
}

func TestContextAt(t *testing.T) {
	doc := toLines(`apiVersion: apps/v1
kind: Deployment
spec:
  template:
    spec:
      containers:
      - name: web
        image: nginx
        ports:
        - containerPort: 80
          
      - name: side
  
`)
	cases := []struct {
		row, col int
		want     string
	}{
		{0, 0, ""},
		{3, 2, "spec"},
		{6, 8, "spec.template.spec.containers[]"},
		{7, 8, "spec.template.spec.containers[]"},
		{9, 10, "spec.template.spec.containers[].ports[]"},
		{10, 10, "spec.template.spec.containers[].ports[]"},
		{11, 8, "spec.template.spec.containers[]"},
		{12, 2, "spec"},
		{5, 6, "spec.template.spec"},
	}
	for _, c := range cases {
		got := PathString(ContextAt(doc, c.row, c.col).Path)
		if got != c.want {
			t.Errorf("row %d col %d: %q, want %q", c.row, c.col, got, c.want)
		}
	}
	if s := strings.Join(Siblings(doc, 7, 8), ","); s != "name,ports" {
		t.Errorf("siblings of image: %s", s)
	}
	if s := strings.Join(Siblings(doc, 1, 0), ","); s != "apiVersion,spec" {
		t.Errorf("top-level siblings: %s", s)
	}
	block := toLines("data:\n  script: |\n    echo hi\n    ")
	if !ContextAt(block, 3, 4).InScalar {
		t.Error("inside a block scalar")
	}
}

func TestParseLineAndHighlight(t *testing.T) {
	li := ParseLine([]rune(`  - name: "web" # comment`))
	if li.Indent != 2 || li.Dashes != 1 || li.KeyCol != 4 || li.Key != "name" || li.Value != `"web"` {
		t.Errorf("%+v", li)
	}
	toks := Highlight([]rune(`  replicas: 3 # n`))
	kinds := []TokenKind{}
	for _, tk := range toks {
		kinds = append(kinds, tk.Kind)
	}
	want := []TokenKind{TokKey, TokPunct, TokNumber, TokComment}
	if len(kinds) != len(want) {
		t.Fatalf("tokens %v", toks)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Errorf("token %d: %v want %v", i, kinds[i], want[i])
		}
	}
	if tk := Highlight([]rune("enabled: true")); tk[len(tk)-1].Kind != TokBool {
		t.Errorf("bool %v", tk)
	}
	if tk := Highlight([]rune("url: http://x:80/y")); tk[0].Kind != TokKey || tk[len(tk)-1].Kind != TokString {
		t.Errorf("url %v", tk)
	}
}
