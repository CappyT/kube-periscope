package kube

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Managing the kubeconfig: list the contexts with where they come from and
// what is wrong with them, and change the files (rename, delete, default
// namespace, current context, import, export, clean up). Every change is
// written to the file the entry comes from (with KUBECONFIG=a:b:c), after a
// backup, and fails if the file changed since it was read.

// ContextInfo describes a context of the kubeconfig.
type ContextInfo struct {
	Name      string
	Cluster   string
	User      string
	Namespace string
	Server    string
	File      string // where the context is defined
	Current   bool   // the kubeconfig's current-context
	Auth      string // token, client certificate, exec <command>, ...
	Expires   time.Time
	Problems  []string
	Bastion   *Bastion // behind kubectl-bastion
}

// Status is a short state for lists: "ok" or the first problem.
func (c ContextInfo) Status() string {
	if len(c.Problems) > 0 {
		return c.Problems[0]
	}
	if !c.Expires.IsZero() && time.Until(c.Expires) < 30*24*time.Hour {
		return "cert expires in " + shortDuration(time.Until(c.Expires))
	}
	return "ok"
}

func shortDuration(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dm", max(int(d.Minutes()), 0))
}

// Files are the kubeconfig files in loading order; the first one gets new
// entries and the current context.
func (k *Kubeconfig) Files() []string { return k.rules.GetLoadingPrecedence() }

// DefaultFile is the file that gets new entries (the first that exists).
func (k *Kubeconfig) DefaultFile() string { return k.rules.GetDefaultFilename() }

// ContextInfos lists the contexts, sorted by name.
func (k *Kubeconfig) ContextInfos() ([]ContextInfo, error) {
	cfg, err := k.rules.Load()
	if err != nil {
		return nil, err
	}
	var out []ContextInfo
	for name, c := range cfg.Contexts {
		ci := ContextInfo{Name: name, Cluster: c.Cluster, User: c.AuthInfo, Namespace: c.Namespace,
			File: c.LocationOfOrigin, Current: name == cfg.CurrentContext}
		if cl, ok := cfg.Clusters[c.Cluster]; ok {
			ci.Server = cl.Server
		} else {
			ci.Problems = append(ci.Problems, "missing cluster "+c.Cluster)
		}
		if u, ok := cfg.AuthInfos[c.AuthInfo]; ok {
			ci.Auth, ci.Expires = describeAuth(u)
			if b, ok := bastionOf(u); ok {
				ci.Bastion = &b
				ci.Auth = "bastion via " + b.Via() + " (" + b.Original + ")"
			}
			if !ci.Expires.IsZero() && time.Now().After(ci.Expires) {
				ci.Problems = append(ci.Problems, "certificate expired")
			}
			if u.Exec != nil {
				if _, err := exec.LookPath(execPath(u)); err != nil {
					ci.Problems = append(ci.Problems, "plugin not found: "+filepath.Base(u.Exec.Command))
				}
			}
		} else if c.AuthInfo != "" {
			ci.Problems = append(ci.Problems, "missing user "+c.AuthInfo)
		}
		out = append(out, ci)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func execPath(u *clientcmdapi.AuthInfo) string {
	cmd := u.Exec.Command
	if strings.ContainsAny(cmd, `/`+string(filepath.Separator)) && !filepath.IsAbs(cmd) && u.LocationOfOrigin != "" {
		cmd = filepath.Join(filepath.Dir(u.LocationOfOrigin), cmd)
	}
	return cmd
}

// describeAuth names how a user authenticates and when its client
// certificate expires.
func describeAuth(u *clientcmdapi.AuthInfo) (string, time.Time) {
	var expires time.Time
	cert := u.ClientCertificateData
	if len(cert) == 0 && u.ClientCertificate != "" {
		path := u.ClientCertificate
		if !filepath.IsAbs(path) && u.LocationOfOrigin != "" {
			path = filepath.Join(filepath.Dir(u.LocationOfOrigin), path)
		}
		cert, _ = os.ReadFile(path)
	}
	if len(cert) > 0 {
		if block, _ := pem.Decode(cert); block != nil {
			if c, err := x509.ParseCertificate(block.Bytes); err == nil {
				expires = c.NotAfter
			}
		}
	}
	switch {
	case u.Exec != nil:
		return "exec " + PluginCommand(u.Exec), expires
	case u.AuthProvider != nil:
		return "auth-provider " + u.AuthProvider.Name, expires
	case len(cert) > 0 || u.ClientCertificate != "":
		return "client certificate", expires
	case u.Token != "" || u.TokenFile != "":
		return "token", expires
	case u.Username != "":
		return "basic", expires
	}
	return "none", expires
}

// ---- writing ----------------------------------------------------------------------------

// ErrKubeconfigChanged is returned when a kubeconfig file changed between
// reading and writing it (kubectl or a login plugin wrote it meanwhile).
var ErrKubeconfigChanged = errors.New("the kubeconfig file changed meanwhile: reload and try again")

// backupsKept is how many backups of each file are kept.
const backupsKept = 10

// edit applies fn to one file and writes it back, after a backup. A file
// that does not exist yet is created.
func editFile(path string, fn func(cfg *clientcmdapi.Config) error) error {
	orig, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	cfg, err := clientcmd.Load(orig)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if err := fn(cfg); err != nil {
		return err
	}
	out, err := clientcmd.Write(*cfg)
	if err != nil {
		return err
	}
	if bytes.Equal(out, orig) {
		return nil
	}
	// The file must not have changed since we read it.
	now, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !bytes.Equal(now, orig) {
		return ErrKubeconfigChanged
	}
	mode := fs.FileMode(0o600)
	if st, err := os.Stat(path); err == nil {
		mode = st.Mode().Perm()
		if err := backup(path, orig, mode); err != nil {
			return fmt.Errorf("backup: %w", err)
		}
	} else if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".kscope-tmp"
	if err := os.WriteFile(tmp, out, mode); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// backup writes path.kscope-<time>.bak and removes older backups beyond
// backupsKept.
func backup(path string, data []byte, mode fs.FileMode) error {
	name := fmt.Sprintf("%s.kscope-%s.bak", path, time.Now().Format("20060102-150405.000"))
	if err := os.WriteFile(name, data, mode&0o600|0o600); err != nil {
		return err
	}
	old, _ := filepath.Glob(path + ".kscope-*.bak")
	sort.Strings(old)
	for len(old) > backupsKept {
		os.Remove(old[0])
		old = old[1:]
	}
	return nil
}

// BackupFile backs up a kubeconfig file before it is changed by hand.
func BackupFile(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	return backup(path, data, st.Mode().Perm())
}

// Backups lists the backups of the kubeconfig files, newest last.
func (k *Kubeconfig) Backups() []string {
	var out []string
	for _, f := range k.Files() {
		b, _ := filepath.Glob(f + ".kscope-*.bak")
		sort.Strings(b)
		out = append(out, b...)
	}
	return out
}

// merged loads the kubeconfig as client-go sees it.
func (k *Kubeconfig) merged() (*clientcmdapi.Config, error) { return k.rules.Load() }

func (k *Kubeconfig) contextFile(cfg *clientcmdapi.Config, name string) (*clientcmdapi.Context, string, error) {
	c, ok := cfg.Contexts[name]
	if !ok {
		return nil, "", fmt.Errorf("context %q not found", name)
	}
	file := c.LocationOfOrigin
	if file == "" {
		file = k.DefaultFile()
	}
	return c, file, nil
}

// filesWithCurrent are the files whose current-context is name.
func (k *Kubeconfig) filesWithCurrent(name string) []string {
	var out []string
	for _, f := range k.Files() {
		if c, err := clientcmd.LoadFromFile(f); err == nil && c.CurrentContext == name {
			out = append(out, f)
		}
	}
	return out
}

// SetCurrentContext makes name the current context (in the first file, as
// kubectl config use-context does).
func (k *Kubeconfig) SetCurrentContext(name string) error {
	cfg, err := k.merged()
	if err != nil {
		return err
	}
	if _, ok := cfg.Contexts[name]; !ok {
		return fmt.Errorf("context %q not found", name)
	}
	// Later files must not keep another current context that would win.
	for _, f := range k.Files() {
		if f == k.DefaultFile() {
			continue
		}
		if c, err := clientcmd.LoadFromFile(f); err == nil && c.CurrentContext != "" && c.CurrentContext != name {
			if err := editFile(f, func(c *clientcmdapi.Config) error { c.CurrentContext = ""; return nil }); err != nil {
				return err
			}
		}
	}
	return editFile(k.DefaultFile(), func(c *clientcmdapi.Config) error {
		c.CurrentContext = name
		return nil
	})
}

// SetContextNamespace sets the default namespace of a context ("" clears it).
func (k *Kubeconfig) SetContextNamespace(name, ns string) error {
	cfg, err := k.merged()
	if err != nil {
		return err
	}
	_, file, err := k.contextFile(cfg, name)
	if err != nil {
		return err
	}
	return editFile(file, func(c *clientcmdapi.Config) error {
		ctx, ok := c.Contexts[name]
		if !ok {
			return ErrKubeconfigChanged
		}
		ctx.Namespace = ns
		return nil
	})
}

// RenameContext renames a context (and the current-context that names it).
func (k *Kubeconfig) RenameContext(old, name string) error {
	name = strings.TrimSpace(name)
	if name == "" || name == old {
		return fmt.Errorf("invalid name %q", name)
	}
	cfg, err := k.merged()
	if err != nil {
		return err
	}
	if _, taken := cfg.Contexts[name]; taken {
		return fmt.Errorf("context %q already exists", name)
	}
	_, file, err := k.contextFile(cfg, old)
	if err != nil {
		return err
	}
	if err := editFile(file, func(c *clientcmdapi.Config) error {
		ctx, ok := c.Contexts[old]
		if !ok {
			return ErrKubeconfigChanged
		}
		delete(c.Contexts, old)
		c.Contexts[name] = ctx
		if c.CurrentContext == old {
			c.CurrentContext = name
		}
		return nil
	}); err != nil {
		return err
	}
	for _, f := range k.filesWithCurrent(old) {
		if err := editFile(f, func(c *clientcmdapi.Config) error { c.CurrentContext = name; return nil }); err != nil {
			return err
		}
	}
	return nil
}

// DeleteContext removes a context, and its cluster and user when no other
// context uses them. It returns what was removed.
func (k *Kubeconfig) DeleteContext(name string) ([]string, error) {
	cfg, err := k.merged()
	if err != nil {
		return nil, err
	}
	ctx, file, err := k.contextFile(cfg, name)
	if err != nil {
		return nil, err
	}
	removed := []string{"context " + name}
	if err := editFile(file, func(c *clientcmdapi.Config) error {
		delete(c.Contexts, name)
		if c.CurrentContext == name {
			c.CurrentContext = ""
		}
		return nil
	}); err != nil {
		return nil, err
	}
	for _, f := range k.filesWithCurrent(name) {
		if err := editFile(f, func(c *clientcmdapi.Config) error { c.CurrentContext = ""; return nil }); err != nil {
			return removed, err
		}
	}
	delete(cfg.Contexts, name)
	used := func(cluster, user string) bool {
		for _, c := range cfg.Contexts {
			if cluster != "" && c.Cluster == cluster || user != "" && c.AuthInfo == user {
				return true
			}
		}
		return false
	}
	if cl, ok := cfg.Clusters[ctx.Cluster]; ok && !used(ctx.Cluster, "") {
		if err := editFile(origin(cl.LocationOfOrigin, k), func(c *clientcmdapi.Config) error {
			delete(c.Clusters, ctx.Cluster)
			return nil
		}); err != nil {
			return removed, err
		}
		removed = append(removed, "cluster "+ctx.Cluster)
	}
	if u, ok := cfg.AuthInfos[ctx.AuthInfo]; ok && !used("", ctx.AuthInfo) {
		if err := editFile(origin(u.LocationOfOrigin, k), func(c *clientcmdapi.Config) error {
			delete(c.AuthInfos, ctx.AuthInfo)
			return nil
		}); err != nil {
			return removed, err
		}
		removed = append(removed, "user "+ctx.AuthInfo)
	}
	return removed, nil
}

func origin(loc string, k *Kubeconfig) string {
	if loc == "" {
		return k.DefaultFile()
	}
	return loc
}

// Orphans lists the clusters and users no context uses.
func (k *Kubeconfig) Orphans() ([]string, error) {
	cfg, err := k.merged()
	if err != nil {
		return nil, err
	}
	clusters, users := orphans(cfg)
	var out []string
	for _, c := range clusters {
		out = append(out, "cluster "+c)
	}
	for _, u := range users {
		out = append(out, "user "+u)
	}
	return out, nil
}

func orphans(cfg *clientcmdapi.Config) (clusters, users []string) {
	usedC, usedU := map[string]bool{}, map[string]bool{}
	for _, c := range cfg.Contexts {
		usedC[c.Cluster], usedU[c.AuthInfo] = true, true
	}
	for n := range cfg.Clusters {
		if !usedC[n] {
			clusters = append(clusters, n)
		}
	}
	for n := range cfg.AuthInfos {
		if !usedU[n] {
			users = append(users, n)
		}
	}
	sort.Strings(clusters)
	sort.Strings(users)
	return clusters, users
}

// RemoveOrphans deletes the clusters and users no context uses, from the
// files they come from. It returns what was removed.
func (k *Kubeconfig) RemoveOrphans() ([]string, error) {
	cfg, err := k.merged()
	if err != nil {
		return nil, err
	}
	clusters, users := orphans(cfg)
	byFile := map[string]*struct{ clusters, users []string }{}
	get := func(f string) *struct{ clusters, users []string } {
		if byFile[f] == nil {
			byFile[f] = &struct{ clusters, users []string }{}
		}
		return byFile[f]
	}
	for _, c := range clusters {
		e := get(origin(cfg.Clusters[c].LocationOfOrigin, k))
		e.clusters = append(e.clusters, c)
	}
	for _, u := range users {
		e := get(origin(cfg.AuthInfos[u].LocationOfOrigin, k))
		e.users = append(e.users, u)
	}
	var removed []string
	for f, e := range byFile {
		if err := editFile(f, func(c *clientcmdapi.Config) error {
			for _, n := range e.clusters {
				delete(c.Clusters, n)
			}
			for _, n := range e.users {
				delete(c.AuthInfos, n)
			}
			return nil
		}); err != nil {
			return removed, err
		}
		for _, n := range e.clusters {
			removed = append(removed, "cluster "+n)
		}
		for _, n := range e.users {
			removed = append(removed, "user "+n)
		}
	}
	sort.Strings(removed)
	return removed, nil
}

// ImportResult says what an import added, and what had to be renamed.
type ImportResult struct {
	Contexts []string
	Renamed  []string          // "old → new"
	Names    map[string]string // context in the source → its name here
}

// Import adds the contexts of another kubeconfig file (with their clusters
// and users, made self-contained) to the default file. Names already taken
// get a suffix; identical clusters and users are reused.
func (k *Kubeconfig) Import(path string) (ImportResult, error) {
	src, err := clientcmd.LoadFromFile(path)
	if err != nil {
		return ImportResult{}, err
	}
	return k.ImportConfig(src, path)
}

// ImportConfig is Import for a kubeconfig already loaded from somewhere
// (named by from in errors).
func (k *Kubeconfig) ImportConfig(src *clientcmdapi.Config, from string) (ImportResult, error) {
	var res ImportResult
	if err := clientcmdapi.FlattenConfig(src); err != nil {
		return res, err
	}
	if len(src.Contexts) == 0 {
		return res, fmt.Errorf("%s has no contexts", from)
	}
	cfg, err := k.merged()
	if err != nil {
		return res, err
	}
	free := func(taken func(string) bool, name string) string {
		if !taken(name) {
			return name
		}
		for i := 2; ; i++ {
			if n := fmt.Sprintf("%s-%d", name, i); !taken(n) {
				return n
			}
		}
	}
	clusterNames, userNames := map[string]string{}, map[string]string{}
	addedC, addedU := map[string]*clientcmdapi.Cluster{}, map[string]*clientcmdapi.AuthInfo{}
	for name, cl := range src.Clusters {
		if cur, ok := cfg.Clusters[name]; ok && sameCluster(cur, cl) {
			clusterNames[name] = name
			continue
		}
		n := free(func(s string) bool { _, a := cfg.Clusters[s]; _, b := addedC[s]; return a || b }, name)
		if n != name {
			res.Renamed = append(res.Renamed, "cluster "+name+" → "+n)
		}
		clusterNames[name] = n
		addedC[n] = cl
	}
	for name, u := range src.AuthInfos {
		if cur, ok := cfg.AuthInfos[name]; ok && sameUser(cur, u) {
			userNames[name] = name
			continue
		}
		n := free(func(s string) bool { _, a := cfg.AuthInfos[s]; _, b := addedU[s]; return a || b }, name)
		if n != name {
			res.Renamed = append(res.Renamed, "user "+name+" → "+n)
		}
		userNames[name] = n
		addedU[n] = u
	}
	addedX := map[string]*clientcmdapi.Context{}
	res.Names = map[string]string{}
	names := make([]string, 0, len(src.Contexts))
	for n := range src.Contexts {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		c := src.Contexts[name].DeepCopy()
		if c.Cluster != "" {
			c.Cluster = clusterNames[c.Cluster]
		}
		if c.AuthInfo != "" {
			c.AuthInfo = userNames[c.AuthInfo]
		}
		n := free(func(s string) bool { _, a := cfg.Contexts[s]; _, b := addedX[s]; return a || b }, name)
		if n != name {
			res.Renamed = append(res.Renamed, "context "+name+" → "+n)
		}
		addedX[n] = c
		res.Contexts = append(res.Contexts, n)
		res.Names[name] = n
	}
	sort.Strings(res.Renamed)
	err = editFile(k.DefaultFile(), func(c *clientcmdapi.Config) error {
		for n, cl := range addedC {
			cl = cl.DeepCopy()
			cl.LocationOfOrigin = ""
			c.Clusters[n] = cl
		}
		for n, u := range addedU {
			u = u.DeepCopy()
			u.LocationOfOrigin = ""
			c.AuthInfos[n] = u
		}
		for n, x := range addedX {
			x.LocationOfOrigin = ""
			c.Contexts[n] = x
		}
		return nil
	})
	return res, err
}

func sameCluster(a, b *clientcmdapi.Cluster) bool {
	return a.Server == b.Server && bytes.Equal(a.CertificateAuthorityData, b.CertificateAuthorityData) &&
		a.CertificateAuthority == b.CertificateAuthority && a.InsecureSkipTLSVerify == b.InsecureSkipTLSVerify &&
		a.TLSServerName == b.TLSServerName && a.ProxyURL == b.ProxyURL
}

func sameUser(a, b *clientcmdapi.AuthInfo) bool {
	ac, bc := a.DeepCopy(), b.DeepCopy()
	ac.LocationOfOrigin, bc.LocationOfOrigin = "", ""
	ab, err1 := clientcmd.Write(clientcmdapi.Config{AuthInfos: map[string]*clientcmdapi.AuthInfo{"u": ac}})
	bb, err2 := clientcmd.Write(clientcmdapi.Config{AuthInfos: map[string]*clientcmdapi.AuthInfo{"u": bc}})
	return err1 == nil && err2 == nil && bytes.Equal(ab, bb)
}

// minified is a self-contained kubeconfig with just one context.
func (k *Kubeconfig) minified(name string) (*clientcmdapi.Config, error) {
	cfg, err := k.merged()
	if err != nil {
		return nil, err
	}
	cfg = cfg.DeepCopy()
	cfg.CurrentContext = name
	if err := clientcmdapi.MinifyConfig(cfg); err != nil {
		return nil, err
	}
	if err := clientcmdapi.FlattenConfig(cfg); err != nil {
		return nil, err
	}
	cfg.Preferences = clientcmdapi.Preferences{}
	cfg.Extensions = nil
	return cfg, nil
}

// ExportContext writes a self-contained kubeconfig with just one context to
// path (which must not exist).
func (k *Kubeconfig) ExportContext(name, path string) error {
	cfg, err := k.minified(name)
	if err != nil {
		return err
	}
	out, err := clientcmd.Write(*cfg)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.Write(out); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ContextYAML is the context with its cluster and user as YAML, with the
// credentials (tokens, keys, certificates) redacted.
func (k *Kubeconfig) ContextYAML(name string) (string, error) {
	cfg, err := k.merged()
	if err != nil {
		return "", err
	}
	cfg = cfg.DeepCopy()
	cfg.CurrentContext = name
	if err := clientcmdapi.MinifyConfig(cfg); err != nil {
		return "", err
	}
	clientcmdapi.ShortenConfig(cfg)
	for _, u := range cfg.AuthInfos {
		if u.Password != "" {
			u.Password = "REDACTED"
		}
		if u.AuthProvider != nil {
			for key := range u.AuthProvider.Config {
				if strings.Contains(strings.ToLower(key), "token") || strings.Contains(strings.ToLower(key), "secret") {
					u.AuthProvider.Config[key] = "REDACTED"
				}
			}
		}
	}
	cfg.Preferences = clientcmdapi.Preferences{}
	out, err := clientcmd.Write(*cfg)
	if err != nil {
		return "", err
	}
	var origin string
	for _, c := range cfg.Contexts {
		origin = c.LocationOfOrigin
	}
	return "# from " + origin + " (credentials redacted)\n" + string(out), nil
}

// DuplicateResult names what DuplicateContext created.
type DuplicateResult struct {
	Context, Cluster, User string
}

// DuplicateContext copies a context under a new name, with copies of its
// cluster and user (named after it), so that the copy can be changed
// without touching the original: another namespace, server, credentials,
// bastion. The copy goes to the file of the original; file paths in it are
// made absolute.
func (k *Kubeconfig) DuplicateContext(src, name string) (DuplicateResult, error) {
	var res DuplicateResult
	name = strings.TrimSpace(name)
	if name == "" {
		return res, fmt.Errorf("invalid name %q", name)
	}
	cfg, err := k.merged()
	if err != nil {
		return res, err
	}
	if _, taken := cfg.Contexts[name]; taken {
		return res, fmt.Errorf("context %q already exists", name)
	}
	ctx, file, err := k.contextFile(cfg, src)
	if err != nil {
		return res, err
	}
	free := func(taken func(string) bool) string {
		if !taken(name) {
			return name
		}
		for i := 2; ; i++ {
			if n := fmt.Sprintf("%s-%d", name, i); !taken(n) {
				return n
			}
		}
	}
	tmp := clientcmdapi.NewConfig()
	newCtx := ctx.DeepCopy()
	if cl, ok := cfg.Clusters[ctx.Cluster]; ok {
		res.Cluster = free(func(s string) bool { _, t := cfg.Clusters[s]; return t })
		tmp.Clusters[res.Cluster] = cl.DeepCopy()
		newCtx.Cluster = res.Cluster
	}
	if u, ok := cfg.AuthInfos[ctx.AuthInfo]; ok {
		res.User = free(func(s string) bool { _, t := cfg.AuthInfos[s]; return t })
		tmp.AuthInfos[res.User] = u.DeepCopy()
		newCtx.AuthInfo = res.User
	}
	if err := clientcmd.ResolveLocalPaths(tmp); err != nil {
		return res, err
	}
	res.Context = name
	err = editFile(file, func(c *clientcmdapi.Config) error {
		for n, cl := range tmp.Clusters {
			cl.LocationOfOrigin = ""
			c.Clusters[n] = cl
		}
		for n, u := range tmp.AuthInfos {
			u.LocationOfOrigin = ""
			c.AuthInfos[n] = u
		}
		newCtx.LocationOfOrigin = ""
		c.Contexts[name] = newCtx
		return nil
	})
	return res, err
}

// ContextFile is the kubeconfig file that defines a context.
func (k *Kubeconfig) ContextFile(name string) (string, error) {
	cfg, err := k.merged()
	if err != nil {
		return "", err
	}
	_, file, err := k.contextFile(cfg, name)
	return file, err
}
