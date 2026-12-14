package plugins

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeExe(t *testing.T, path, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func manifestYAML(name, version, idx, desc string) string {
	s := "apiVersion: krew.googlecontainertools.github.com/v1alpha2\nkind: Plugin\nmetadata: {name: " + name + "}\n" +
		"spec: {version: " + version + ", shortDescription: " + desc + ", homepage: https://example.com/" + name + "}\n"
	if idx != "" {
		s += "status: {source: {name: " + idx + "}}\n"
	}
	return s
}

// fixture: krew with stern (old), ns (current) and netshoot from a custom
// index; a hand-installed kubectl-foo-bar and a shadowed copy; a file that
// is not executable.
func fixture(t *testing.T) Env {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell script plugins")
	}
	root := t.TempDir()
	krew := filepath.Join(root, "krew")
	local := filepath.Join(root, "local")
	other := filepath.Join(root, "other")
	for _, n := range []string{"kubectl-stern", "kubectl-ns", "kubectl-netshoot", "kubectl-browse_pvc"} {
		writeExe(t, filepath.Join(krew, "bin", n), "echo "+n)
	}
	writeExe(t, filepath.Join(krew, "bin", "kubectl-krew"), `echo "krew $@"; [ "$1" = fail ] && exit 3; exit 0`)
	writeFile(t, filepath.Join(krew, "receipts", "stern.yaml"), manifestYAML("stern", "v1.32.0", "default", "logs"))
	writeFile(t, filepath.Join(krew, "receipts", "ns.yaml"), manifestYAML("ns", "v0.9.5", "default", "namespaces"))
	writeFile(t, filepath.Join(krew, "receipts", "browse-pvc.yaml"), manifestYAML("browse-pvc", "v1.3.0", "default", "pvc"))
	writeFile(t, filepath.Join(krew, "receipts", "netshoot.yaml"), manifestYAML("netshoot", "v0.1.0", "netshoot", "debug"))
	writeFile(t, filepath.Join(krew, "receipts", "krew.yaml"), manifestYAML("krew", "v0.4.5", "default", "package manager"))
	writeFile(t, filepath.Join(krew, "index", "default", "plugins", "stern.yaml"), manifestYAML("stern", "v1.33.0", "", "logs"))
	writeFile(t, filepath.Join(krew, "index", "default", "plugins", "ns.yaml"), manifestYAML("ns", "v0.9.5", "", "namespaces"))
	writeFile(t, filepath.Join(krew, "index", "default", "plugins", "tree.yaml"), manifestYAML("tree", "v0.4.3", "", "ownership tree"))
	writeFile(t, filepath.Join(krew, "index", "netshoot", "plugins", "netshoot.yaml"), manifestYAML("netshoot", "v0.2.0", "", "debug"))
	writeExe(t, filepath.Join(local, "kubectl-foo-bar"), "echo foo")
	writeExe(t, filepath.Join(other, "kubectl-foo-bar"), "echo shadowed")
	writeFile(t, filepath.Join(local, "kubectl-notexec"), "x")
	path := strings.Join([]string{filepath.Join(krew, "bin"), local, other, filepath.Join(root, "missing")}, string(os.PathListSeparator))
	return Env{Path: path, KrewRoot: krew}
}

func byName(ps []Plugin) map[string]Plugin {
	out := map[string]Plugin{}
	for _, p := range ps {
		out[p.Name] = p
	}
	return out
}

func TestScan(t *testing.T) {
	e := fixture(t)
	ps, err := Scan(e, false)
	if err != nil {
		t.Fatal(err)
	}
	got := byName(ps)
	if len(ps) != 7 {
		t.Errorf("plugins = %v", ps)
	}
	stern := got["stern"]
	if !stern.Krew || stern.Version != "v1.32.0" || stern.Latest != "v1.33.0" || !stern.Upgradable() || stern.Status() != "upgrade to v1.33.0" {
		t.Errorf("stern = %+v (%s)", stern, stern.Status())
	}
	if ns := got["ns"]; ns.Status() != "ok" || ns.Upgradable() {
		t.Errorf("ns = %+v", ns)
	}
	if bp := got["browse-pvc"]; bp.Command != "kubectl browse-pvc" || !bp.Krew || bp.Path == "" {
		t.Errorf("browse-pvc (bin kubectl-browse_pvc) = %+v", bp)
	}
	ns := got["netshoot"]
	if ns.Index != "netshoot" || ns.KrewName() != "netshoot/netshoot" || ns.Latest != "v0.2.0" {
		t.Errorf("netshoot = %+v", ns)
	}
	foo := got["foo bar"]
	if foo.Krew || foo.Command != "kubectl foo bar" || len(foo.Shadowed) != 1 || !strings.Contains(foo.Status(), "shadows 1 other") {
		t.Errorf("foo bar = %+v (%s)", foo, foo.Status())
	}
	if ne := got["notexec"]; ne.Executable || ne.Status() != "not executable" {
		t.Errorf("notexec = %+v", ne)
	}
	if _, ok := got["tree"]; ok {
		t.Error("an index plugin listed as installed")
	}

	all, _ := Scan(e, true)
	tree := byName(all)["tree"]
	if tree.Installed || tree.Status() != "available" || tree.Latest != "v0.4.3" || all[len(all)-1].Name != "tree" {
		t.Errorf("tree = %+v (available plugins come last)", tree)
	}
	info := Info(stern)
	for _, want := range []string{"managed by: krew (index default)", "installed version: v1.32.0", "latest version: v1.33.0", "homepage: https://example.com/stern"} {
		if !strings.Contains(info, want) {
			t.Errorf("info lacks %q:\n%s", want, info)
		}
	}
}

func TestKrewCommand(t *testing.T) {
	e := fixture(t)
	var out bytes.Buffer
	if err := Krew(context.Background(), e, &out, "install", "tree"); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "krew install tree" {
		t.Errorf("output = %q", out.String())
	}
	if err := Krew(context.Background(), e, &out, "fail"); err == nil {
		t.Error("a failing krew command succeeded")
	}
	if err := Krew(context.Background(), Env{KrewRoot: t.TempDir()}, &out, "list"); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("without krew: %v", err)
	}
}

func TestNewer(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want bool
	}{
		{"v1.2.10", "v1.2.9", true}, {"v1.2.9", "v1.2.10", false}, {"v1.33.0", "v1.32.0", true},
		{"v1.0.0", "v1.0.0", false}, {"v2", "v1.9.9", true}, {"v1.0.0-rc1", "v1.0.0", false},
	} {
		if got := newer(c.a, c.b); got != c.want {
			t.Errorf("newer(%s, %s) = %v", c.a, c.b, got)
		}
	}
}

func TestIndexUpdated(t *testing.T) {
	root := t.TempDir()
	e := Env{KrewRoot: root}
	if !e.IndexUpdated().IsZero() {
		t.Error("no index, but a time")
	}
	old := time.Now().Add(-72 * time.Hour)
	recent := time.Now().Add(-time.Hour)
	for name, ts := range map[string]time.Time{"default": recent, "custom": old} {
		p := filepath.Join(root, "index", name, ".git", "FETCH_HEAD")
		writeFile(t, p, "x")
		os.Chtimes(p, ts, ts)
	}
	if got := e.IndexUpdated(); !got.Equal(old) {
		t.Errorf("IndexUpdated = %v, want the oldest (%v)", got, old)
	}
}
