package kube

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func certPEM(t *testing.T, notAfter time.Time) string {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "u"},
		NotBefore: notAfter.Add(-365 * 24 * time.Hour), NotAfter: notAfter}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// twoFiles writes a.yaml (current: prod) and b.yaml, as KUBECONFIG=a:b.
func twoFiles(t *testing.T) (*Kubeconfig, string, string) {
	t.Helper()
	dir := t.TempDir()
	a := filepath.Join(dir, "a.yaml")
	b := filepath.Join(dir, "b.yaml")
	os.WriteFile(a, []byte(`apiVersion: v1
kind: Config
current-context: prod
clusters:
- name: prod
  cluster: {server: https://prod:6443}
- name: unused
  cluster: {server: https://old:6443}
users:
- name: admin
  user: {client-certificate-data: `+certPEM(t, time.Now().Add(-time.Hour))+`, client-key-data: eA==}
- name: ghost
  user: {token: x}
contexts:
- name: prod
  context: {cluster: prod, user: admin, namespace: web}
- name: broken
  context: {cluster: nowhere, user: admin}
`), 0o600)
	os.WriteFile(b, []byte(`apiVersion: v1
kind: Config
clusters:
- name: dev
  cluster: {server: https://dev:6443}
users:
- name: dev
  user:
    exec: {apiVersion: client.authentication.k8s.io/v1, command: kscope-no-such-plugin}
- name: soon
  user: {client-certificate-data: `+certPEM(t, time.Now().Add(5*24*time.Hour))+`}
contexts:
- name: dev
  context: {cluster: dev, user: dev}
- name: soon
  context: {cluster: dev, user: soon}
`), 0o600)
	k := &Kubeconfig{rules: &clientcmd.ClientConfigLoadingRules{Precedence: []string{a, b}}}
	return k, a, b
}

func infos(t *testing.T, k *Kubeconfig) map[string]ContextInfo {
	t.Helper()
	l, err := k.ContextInfos()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]ContextInfo{}
	for _, c := range l {
		out[c.Name] = c
	}
	return out
}

func TestContextInfos(t *testing.T) {
	k, a, b := twoFiles(t)
	cs := infos(t, k)
	if len(cs) != 4 {
		t.Fatalf("contexts = %v", cs)
	}
	prod := cs["prod"]
	if !prod.Current || prod.Server != "https://prod:6443" || prod.Namespace != "web" || prod.File != a ||
		prod.Auth != "client certificate" || prod.Status() != "certificate expired" {
		t.Errorf("prod = %+v (status %s)", prod, prod.Status())
	}
	if got := cs["broken"].Status(); got != "missing cluster nowhere" {
		t.Errorf("broken: %s", got)
	}
	if dev := cs["dev"]; dev.File != b || !strings.HasPrefix(dev.Auth, "exec kscope-no-such-plugin") || !strings.Contains(dev.Status(), "plugin not found") {
		t.Errorf("dev = %+v", dev)
	}
	if got := cs["soon"].Status(); !strings.HasPrefix(got, "cert expires in 4d") && !strings.HasPrefix(got, "cert expires in 5d") {
		t.Errorf("soon: %s", got)
	}
}

func TestRenameAndNamespace(t *testing.T) {
	k, a, b := twoFiles(t)
	if err := k.RenameContext("prod", "dev"); err == nil {
		t.Error("renaming onto an existing name should fail")
	}
	if err := k.RenameContext("prod", "production"); err != nil {
		t.Fatal(err)
	}
	if err := k.RenameContext("dev", "development"); err != nil {
		t.Fatal(err)
	}
	cs := infos(t, k)
	if p, ok := cs["production"]; !ok || !p.Current || p.File != a {
		t.Errorf("production = %+v", p)
	}
	if d, ok := cs["development"]; !ok || d.File != b {
		t.Errorf("development = %+v (written to the wrong file?)", d)
	}
	if err := k.SetContextNamespace("development", "team"); err != nil {
		t.Fatal(err)
	}
	if cs := infos(t, k); cs["development"].Namespace != "team" {
		t.Errorf("namespace = %q", cs["development"].Namespace)
	}
	if len(k.Backups()) < 3 {
		t.Errorf("backups = %v", k.Backups())
	}
	// file modes are kept (Windows has no Unix permissions)
	if st, _ := os.Stat(b); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", st.Mode())
	}
}

func TestSetCurrentContext(t *testing.T) {
	k, a, b := twoFiles(t)
	// b also names a current context: it must not win over the new one
	raw, _ := os.ReadFile(b)
	os.WriteFile(b, append([]byte("current-context: dev\n"), raw...), 0o600)
	if err := k.SetCurrentContext("soon"); err != nil {
		t.Fatal(err)
	}
	if cs := infos(t, k); !cs["soon"].Current || cs["prod"].Current {
		t.Errorf("current: %+v", cs)
	}
	ca, _ := clientcmd.LoadFromFile(a)
	if ca.CurrentContext != "soon" {
		t.Errorf("a.current-context = %q", ca.CurrentContext)
	}
	if err := k.SetCurrentContext("nope"); err == nil {
		t.Error("unknown context accepted")
	}
}

func TestDeleteContextAndOrphans(t *testing.T) {
	k, a, _ := twoFiles(t)
	orph, _ := k.Orphans()
	if strings.Join(orph, ",") != "cluster unused,user ghost" {
		t.Errorf("orphans = %v", orph)
	}
	// prod: its cluster goes, its user stays (broken uses it)
	removed, err := k.DeleteContext("prod")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(removed, ",") != "context prod,cluster prod" {
		t.Errorf("removed = %v", removed)
	}
	ca, _ := clientcmd.LoadFromFile(a)
	if ca.CurrentContext != "" || ca.Clusters["prod"] != nil || ca.AuthInfos["admin"] == nil {
		t.Errorf("a after delete: current %q clusters %v users %v", ca.CurrentContext, ca.Clusters, ca.AuthInfos)
	}
	removed, err = k.RemoveOrphans()
	if err != nil || strings.Join(removed, ",") != "cluster unused,user ghost" {
		t.Errorf("remove orphans: %v %v", removed, err)
	}
	if orph, _ := k.Orphans(); len(orph) != 0 {
		t.Errorf("orphans left: %v", orph)
	}
}

func TestImportAndExport(t *testing.T) {
	k, a, _ := twoFiles(t)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "ca.crt"), []byte("CA DATA"), 0o600)
	src := filepath.Join(dir, "new.yaml")
	os.WriteFile(src, []byte(`apiVersion: v1
kind: Config
clusters:
- name: prod
  cluster: {server: https://other-prod:6443, certificate-authority: ca.crt}
- name: dev
  cluster: {server: https://dev:6443}
users:
- name: admin
  user: {token: new}
contexts:
- name: prod
  context: {cluster: prod, user: admin}
- name: staging
  context: {cluster: dev, user: admin}
`), 0o600)
	res, err := k.Import(src)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Contexts, ",") != "prod-2,staging" {
		t.Errorf("imported = %v", res.Contexts)
	}
	want := "cluster prod → prod-2,context prod → prod-2,user admin → admin-2"
	if strings.Join(res.Renamed, ",") != want {
		t.Errorf("renamed = %v", res.Renamed)
	}
	ca, _ := clientcmd.LoadFromFile(a)
	p2 := ca.Contexts["prod-2"]
	if p2 == nil || p2.Cluster != "prod-2" || p2.AuthInfo != "admin-2" {
		t.Fatalf("prod-2 = %+v", p2)
	}
	if string(ca.Clusters["prod-2"].CertificateAuthorityData) != "CA DATA" || ca.Clusters["prod-2"].CertificateAuthority != "" {
		t.Error("the imported CA was not embedded")
	}
	if st := ca.Contexts["staging"]; st == nil || st.Cluster != "dev" {
		t.Errorf("staging should reuse the identical dev cluster: %+v", st)
	}

	out := filepath.Join(dir, "prod.kubeconfig")
	if err := k.ExportContext("prod", out); err != nil {
		t.Fatal(err)
	}
	ex, err := clientcmd.LoadFromFile(out)
	if err != nil || ex.CurrentContext != "prod" || len(ex.Contexts) != 1 || len(ex.Clusters) != 1 || len(ex.AuthInfos) != 1 {
		t.Errorf("export = %+v %v", ex, err)
	}
	if err := k.ExportContext("prod", out); err == nil {
		t.Error("export overwrote a file")
	}
}

func TestContextYAMLRedacts(t *testing.T) {
	k, _, _ := twoFiles(t)
	y, err := k.ContextYAML("prod")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(y, "https://prod:6443") || !strings.Contains(y, "DATA+OMITTED") || strings.Contains(y, "LS0t") {
		t.Errorf("yaml:\n%s", y)
	}
}

func TestEditDetectsConcurrentChanges(t *testing.T) {
	_, a, _ := twoFiles(t)
	err := editFile(a, func(c *clientcmdapi.Config) error {
		os.WriteFile(a, []byte("apiVersion: v1\nkind: Config\n"), 0o600) // someone else writes
		c.CurrentContext = "x"
		return nil
	})
	if !errors.Is(err, ErrKubeconfigChanged) {
		t.Errorf("err = %v", err)
	}
}

func TestDuplicateContext(t *testing.T) {
	k, a, b := twoFiles(t)
	dir := filepath.Dir(b)
	// dev's user points to a certificate file relative to b.yaml
	raw, _ := os.ReadFile(b)
	os.WriteFile(filepath.Join(dir, "dev.crt"), []byte("x"), 0o600)
	os.WriteFile(b, []byte(strings.Replace(string(raw), "- name: dev\n  user:\n", "- name: dev\n  user:\n    client-certificate: dev.crt\n", 1)), 0o600)

	if _, err := k.DuplicateContext("dev", "prod"); err == nil {
		t.Error("duplicating onto an existing name should fail")
	}
	res, err := k.DuplicateContext("dev", "dev-edited")
	if err != nil {
		t.Fatal(err)
	}
	if res != (DuplicateResult{Context: "dev-edited", Cluster: "dev-edited", User: "dev-edited"}) {
		t.Errorf("result = %+v", res)
	}
	cb, _ := clientcmd.LoadFromFile(b)
	c := cb.Contexts["dev-edited"]
	if c == nil || c.Cluster != "dev-edited" || c.AuthInfo != "dev-edited" {
		t.Fatalf("copy = %+v", c)
	}
	if cb.Clusters["dev-edited"].Server != "https://dev:6443" {
		t.Errorf("cluster copy = %+v", cb.Clusters["dev-edited"])
	}
	if got := cb.AuthInfos["dev-edited"].ClientCertificate; got != filepath.Join(dir, "dev.crt") {
		t.Errorf("certificate path = %q, want it absolute", got)
	}
	// the copy is independent: changing it leaves the original alone
	if err := k.SetContextNamespace("dev-edited", "other"); err != nil {
		t.Fatal(err)
	}
	cs := infos(t, k)
	if cs["dev"].Namespace != "" || cs["dev-edited"].Namespace != "other" || cs["dev-edited"].File != b {
		t.Errorf("dev %+v, copy %+v", cs["dev"], cs["dev-edited"])
	}
	// names taken by clusters or users get a suffix
	res, err = k.DuplicateContext("prod", "dev-edited-x")
	if err != nil {
		t.Fatal(err)
	}
	if res.Context != "dev-edited-x" {
		t.Errorf("result = %+v", res)
	}
	k.DuplicateContext("prod", "x")
	ca, _ := clientcmd.LoadFromFile(a)
	if ca.Contexts["x"] == nil {
		t.Error("copy of prod not in a.yaml")
	}
	if f, _ := k.ContextFile("x"); f != a {
		t.Errorf("ContextFile = %s", f)
	}
}
