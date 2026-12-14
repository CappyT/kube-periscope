// Package plugins finds the kubectl plugins, as kubectl plugin list does
// (kubectl-* executables on the PATH), and the plugins krew installed or
// can install (its receipts and indexes), and runs krew to install,
// upgrade and remove them.
package plugins

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

// Plugin is a kubectl plugin: on the PATH, from krew, or both.
type Plugin struct {
	Name        string // krew name, or the command name for other plugins
	Command     string // "kubectl foo bar"
	Path        string // executable found on the PATH ("" when not installed)
	Shadowed    []string
	Executable  bool
	Krew        bool   // installed by krew
	Index       string // krew index ("default", or a custom one)
	Version     string // installed version (krew)
	Latest      string // version in the index (krew)
	Description string
	Homepage    string
	Caveats     string
	Installed   bool
}

// Status is a short state for lists: "ok", or what to know, joined.
func (p Plugin) Status() string {
	if !p.Installed {
		return "available"
	}
	var parts []string
	switch {
	case p.Path == "" && p.Krew:
		parts = append(parts, "not on PATH")
	case !p.Executable:
		parts = append(parts, "not executable")
	}
	if p.Upgradable() {
		parts = append(parts, "upgrade to "+p.Latest)
	}
	if len(p.Shadowed) > 0 {
		parts = append(parts, "shadows "+strconv.Itoa(len(p.Shadowed))+" other")
	}
	if len(parts) == 0 {
		return "ok"
	}
	return strings.Join(parts, " · ")
}

// Upgradable reports whether krew has a newer version.
func (p Plugin) Upgradable() bool {
	return p.Krew && p.Installed && p.Latest != "" && newer(p.Latest, p.Version)
}

// KrewName is the name krew commands take: "index/name" for custom
// indexes.
func (p Plugin) KrewName() string {
	if p.Index != "" && p.Index != "default" {
		return p.Index + "/" + p.Name
	}
	return p.Name
}

// Env says where to look.
type Env struct {
	Path     string // the PATH
	KrewRoot string // $KREW_ROOT or ~/.krew
}

// DefaultEnv reads the environment of the process.
func DefaultEnv() Env {
	root := os.Getenv("KREW_ROOT")
	if root == "" {
		if home, err := os.UserHomeDir(); err == nil {
			root = filepath.Join(home, ".krew")
		}
	}
	return Env{Path: os.Getenv("PATH"), KrewRoot: root}
}

// KrewBin is the krew executable, or "" when krew is not installed.
func (e Env) KrewBin() string {
	for _, dir := range append([]string{filepath.Join(e.KrewRoot, "bin")}, filepath.SplitList(e.Path)...) {
		for _, n := range exeNames("kubectl-krew") {
			p := filepath.Join(dir, n)
			if st, err := os.Stat(p); err == nil && !st.IsDir() && isExecutable(p, st) {
				return p
			}
		}
	}
	return ""
}

func exeNames(base string) []string {
	if runtime.GOOS == "windows" {
		return []string{base + ".exe", base}
	}
	return []string{base}
}

func isExecutable(path string, st fs.FileInfo) bool {
	if runtime.GOOS == "windows" {
		ext := strings.ToLower(filepath.Ext(path))
		return ext == ".exe" || ext == ".bat" || ext == ".cmd" || ext == ".ps1"
	}
	return st.Mode().Perm()&0o111 != 0
}

// commandName turns an executable name into the kubectl command it adds:
// kubectl-foo-bar → "foo bar", kubectl-foo_bar → "foo-bar".
func commandName(file string) string {
	n := strings.TrimPrefix(file, "kubectl-")
	if runtime.GOOS == "windows" {
		n = strings.TrimSuffix(n, filepath.Ext(n))
	}
	parts := strings.Split(n, "-")
	for i, p := range parts {
		parts[i] = strings.ReplaceAll(p, "_", "-")
	}
	return strings.Join(parts, " ")
}

// Scan lists the plugins: the kubectl-* executables on the PATH (the first
// one of each name wins, the others are shadowed, as for kubectl), merged
// with krew's receipts and indexes. With available, the plugins of the
// indexes that are not installed are listed too.
func Scan(e Env, available bool) ([]Plugin, error) {
	byCmd := map[string]*Plugin{}
	var order []string
	seenDir := map[string]bool{}
	for _, dir := range filepath.SplitList(e.Path) {
		if dir == "" || seenDir[dir] {
			continue
		}
		seenDir[dir] = true
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, ent := range entries {
			if !strings.HasPrefix(ent.Name(), "kubectl-") || ent.IsDir() {
				continue
			}
			path := filepath.Join(dir, ent.Name())
			st, err := os.Stat(path) // follows krew's symlinks
			if err != nil || st.IsDir() {
				continue
			}
			cmd := commandName(ent.Name())
			if p, ok := byCmd[cmd]; ok {
				p.Shadowed = append(p.Shadowed, path)
				continue
			}
			byCmd[cmd] = &Plugin{Name: cmd, Command: "kubectl " + cmd, Path: path, Executable: isExecutable(path, st), Installed: true}
			order = append(order, cmd)
		}
	}

	receipts, err := readManifests(filepath.Join(e.KrewRoot, "receipts"))
	if err != nil {
		return nil, err
	}
	indexes := map[string]map[string]manifest{}
	if dirs, err := os.ReadDir(filepath.Join(e.KrewRoot, "index")); err == nil {
		for _, d := range dirs {
			if d.IsDir() {
				m, _ := readManifests(filepath.Join(e.KrewRoot, "index", d.Name(), "plugins"))
				indexes[d.Name()] = m
			}
		}
	}
	krewBin := filepath.Join(e.KrewRoot, "bin")
	for name, r := range receipts {
		cmd := strings.ReplaceAll(name, "_", "-") // the command krew's binary adds
		p, ok := byCmd[cmd]
		if !ok {
			p = &Plugin{Name: name, Command: "kubectl " + cmd, Installed: true}
			byCmd[cmd] = p
			order = append(order, cmd)
		}
		p.Name, p.Krew, p.Installed = name, true, true
		p.Index = r.Status.Source.Name
		if p.Index == "" {
			p.Index = "default"
		}
		p.Version = r.Spec.Version
		p.Description, p.Homepage, p.Caveats = r.Spec.ShortDescription, r.Spec.Homepage, r.Spec.Caveats
		if m, ok := indexes[p.Index][name]; ok {
			p.Latest = m.Spec.Version
		}
		// A krew binary that another one on the PATH shadows: say so.
		if p.Path != "" && !strings.HasPrefix(p.Path, krewBin+string(filepath.Separator)) {
			for _, s := range p.Shadowed {
				if strings.HasPrefix(s, krewBin+string(filepath.Separator)) {
					p.Description = "(the krew copy is shadowed by " + p.Path + ") " + p.Description
				}
			}
		}
	}
	if available {
		for idx, plugins := range indexes {
			for name, m := range plugins {
				if _, ok := receipts[name]; ok {
					continue
				}
				cmd := strings.ReplaceAll(name, "_", "-")
				key := cmd
				if _, taken := byCmd[key]; taken {
					key = idx + "/" + cmd // same name in two indexes, or a PATH plugin
				}
				byCmd[key] = &Plugin{Name: name, Command: "kubectl " + cmd, Index: idx, Latest: m.Spec.Version,
					Description: m.Spec.ShortDescription, Homepage: m.Spec.Homepage, Caveats: m.Spec.Caveats, Krew: true}
				order = append(order, key)
			}
		}
	}
	out := make([]Plugin, 0, len(order))
	for _, k := range order {
		out = append(out, *byCmd[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Installed != out[j].Installed {
			return out[i].Installed
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

type manifest struct {
	Metadata struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Version          string `json:"version"`
		ShortDescription string `json:"shortDescription"`
		Description      string `json:"description"`
		Homepage         string `json:"homepage"`
		Caveats          string `json:"caveats"`
	} `json:"spec"`
	Status struct {
		Source struct {
			Name string `json:"name"`
		} `json:"source"`
	} `json:"status"`
}

// readManifests reads the krew manifests (or receipts) of a directory, by
// plugin name. A missing directory is empty.
func readManifests(dir string) (map[string]manifest, error) {
	out := map[string]manifest{}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, ent := range entries {
		if ent.IsDir() || filepath.Ext(ent.Name()) != ".yaml" {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, ent.Name()))
		if err != nil {
			continue
		}
		var m manifest
		if yaml.Unmarshal(raw, &m) != nil {
			continue
		}
		name := m.Metadata.Name
		if name == "" {
			name = strings.TrimSuffix(ent.Name(), ".yaml")
		}
		out[name] = m
	}
	return out, nil
}

// newer reports whether version a is newer than b ("v1.2.10" > "v1.2.9").
func newer(a, b string) bool {
	pa, pb := versionParts(a), versionParts(b)
	for i := 0; i < max(len(pa), len(pb)); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			return x > y
		}
	}
	return false
}

func versionParts(v string) []int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	v, _, _ = strings.Cut(v, "-") // pre-release and build suffixes are ignored
	v, _, _ = strings.Cut(v, "+")
	var out []int
	for _, p := range strings.Split(v, ".") {
		n, _ := strconv.Atoi(p)
		out = append(out, n)
	}
	return out
}

// Info describes a plugin in detail, for a text view.
func Info(p Plugin) string {
	var b strings.Builder
	fmt.Fprintf(&b, "name: %s\ncommand: %s\n", p.Name, p.Command)
	if p.Krew {
		fmt.Fprintf(&b, "managed by: krew (index %s)\n", orDash(p.Index))
	} else {
		b.WriteString("managed by: not krew (installed by hand or another package manager)\n")
	}
	if p.Installed {
		fmt.Fprintf(&b, "installed version: %s\n", orDash(p.Version))
	}
	if p.Latest != "" {
		fmt.Fprintf(&b, "latest version: %s\n", p.Latest)
	}
	fmt.Fprintf(&b, "status: %s\n", p.Status())
	if p.Path != "" {
		fmt.Fprintf(&b, "path: %s\n", p.Path)
		if target, err := filepath.EvalSymlinks(p.Path); err == nil && target != p.Path {
			fmt.Fprintf(&b, "links to: %s\n", target)
		}
	}
	for _, s := range p.Shadowed {
		fmt.Fprintf(&b, "shadowed (ignored by kubectl): %s\n", s)
	}
	if p.Homepage != "" {
		fmt.Fprintf(&b, "homepage: %s\n", p.Homepage)
	}
	if p.Description != "" {
		fmt.Fprintf(&b, "description: %s\n", p.Description)
	}
	if p.Caveats != "" {
		b.WriteString("caveats: |\n")
		for _, l := range strings.Split(strings.TrimRight(p.Caveats, "\n"), "\n") {
			b.WriteString("  " + l + "\n")
		}
	}
	return b.String()
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// Krew runs a krew command (install, uninstall, upgrade, update, ...),
// writing its output to out. Krew asks nothing on stdin.
func Krew(ctx context.Context, e Env, out io.Writer, args ...string) error {
	bin := e.KrewBin()
	if bin == "" {
		return errors.New("krew is not installed (see https://krew.sigs.k8s.io)")
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Stdout, cmd.Stderr = out, out
	cmd.Env = append(os.Environ(), "KREW_ROOT="+e.KrewRoot)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("kubectl krew %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// IndexUpdated is when krew last fetched its indexes (the oldest of them);
// zero when there is no index.
func (e Env) IndexUpdated() time.Time {
	dirs, err := os.ReadDir(filepath.Join(e.KrewRoot, "index"))
	if err != nil {
		return time.Time{}
	}
	var oldest time.Time
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		var t time.Time
		for _, f := range []string{"FETCH_HEAD", "HEAD"} {
			if st, err := os.Stat(filepath.Join(e.KrewRoot, "index", d.Name(), ".git", f)); err == nil {
				t = st.ModTime()
				break
			}
		}
		if !t.IsZero() && (oldest.IsZero() || t.Before(oldest)) {
			oldest = t
		}
	}
	return oldest
}
