package kube

import (
	"bytes"
	"encoding/base64"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

const k3sKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: default
  cluster: {server: "https://127.0.0.1:6443", certificate-authority-data: Q0E=}
users:
- name: default
  user: {token: k3s-token}
contexts:
- name: default
  context: {cluster: default, user: default}
current-context: default
`

func TestNewRemoteFetch(t *testing.T) {
	for spec, want := range map[string][2]string{
		"node1":                               {"node1", ""},
		" root@10.0.0.5 ":                     {"root@10.0.0.5", ""},
		"ops@node1:/etc/rancher/k3s/k3s.yaml": {"ops@node1", "/etc/rancher/k3s/k3s.yaml"},
		"node1:~/my config":                   {"node1", "~/my config"},
	} {
		f, err := NewRemoteFetch(spec)
		if err != nil || f.Target != want[0] || f.Path != want[1] {
			t.Errorf("%q = %+v, %v", spec, f, err)
		}
	}
	for _, spec := range []string{"", ":/etc/x", "-oProxyCommand=x", "a b", "root@", "x';id;'"} {
		if f, err := NewRemoteFetch(spec); err == nil {
			t.Errorf("%q accepted: %+v", spec, f)
		}
	}
}

func TestUntilMarkerAndParse(t *testing.T) {
	body := base64.StdEncoding.EncodeToString([]byte(k3sKubeconfig))
	// as a tty gives it: sudo's prompt first, CRLF, wrapped base64
	out := "[sudo] password for ops: \r\n" + remoteBegin + " /etc/rancher/k3s/k3s.yaml\r\n" +
		body[:40] + "\r\n" + body[40:] + "\r\n\r\n" + remoteEnd + "\r\n"
	for _, chunk := range []int{1, 7, len(out)} {
		var shown bytes.Buffer
		u := &untilMarker{w: &shown}
		for i := 0; i < len(out); i += chunk {
			u.Write([]byte(out[i:min(i+chunk, len(out))]))
		}
		if shown.String() != "[sudo] password for ops: \r\n" {
			t.Errorf("chunks of %d: shown %q", chunk, shown.String())
		}
		file, data, err := parseRemote(u.buf)
		if err != nil || file != "/etc/rancher/k3s/k3s.yaml" || string(data) != k3sKubeconfig {
			t.Errorf("chunks of %d: %q %q %v", chunk, file, data, err)
		}
	}
	if _, _, err := parseRemote([]byte(remoteBegin + " /f\n" + body[:20])); err == nil {
		t.Error("a truncated answer was accepted")
	}
	if _, _, err := parseRemote([]byte("Welcome\n")); err == nil {
		t.Error("an answer without a kubeconfig was accepted")
	}
}

func remote(t *testing.T, target, yaml string) *RemoteKubeconfig {
	t.Helper()
	cfg, err := clientcmd.Load([]byte(yaml))
	if err != nil {
		t.Fatal(err)
	}
	return &RemoteKubeconfig{Target: target, Host: "10.0.0.5", File: "/etc/rancher/k3s/k3s.yaml", Config: cfg}
}

func TestPrepareRemote(t *testing.T) {
	// the API server answers at the host's address, with a certificate for 127.0.0.1 only
	r := remote(t, "ops@node1", k3sKubeconfig)
	err := r.prepare(func(server string, cl *clientcmdapi.Cluster, fallback string) (bool, string) {
		if server != "https://10.0.0.5:6443" || fallback != "127.0.0.1" {
			t.Errorf("probe(%q, %q)", server, fallback)
		}
		return true, "127.0.0.1"
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := r.Config.Contexts["node1"]
	if ctx == nil || ctx.Cluster != "node1" || ctx.AuthInfo != "node1" || len(r.Config.Contexts) != 1 {
		t.Fatalf("contexts = %+v", r.Config.Contexts)
	}
	if cl := r.Config.Clusters["node1"]; cl == nil || cl.Server != "https://10.0.0.5:6443" || cl.TLSServerName != "127.0.0.1" {
		t.Errorf("cluster = %+v", cl)
	}
	if r.Config.AuthInfos["node1"] == nil || r.Config.AuthInfos["node1"].Token != "k3s-token" {
		t.Errorf("users = %+v", r.Config.AuthInfos)
	}
	if len(r.Local) != 0 || len(r.Notes) != 1 || !strings.Contains(r.Notes[0], "https://127.0.0.1:6443 → https://10.0.0.5:6443") {
		t.Errorf("local = %v, notes = %v", r.Local, r.Notes)
	}

	// it does not: the server stays, and the context is to be reached through the host
	r = remote(t, "node1", k3sKubeconfig)
	if err := r.prepare(func(string, *clientcmdapi.Cluster, string) (bool, string) { return false, "" }); err != nil {
		t.Fatal(err)
	}
	if cl := r.Config.Clusters["node1"]; cl == nil || cl.Server != "https://127.0.0.1:6443" || cl.TLSServerName != "" {
		t.Errorf("cluster = %+v", cl)
	}
	if r.Local["node1"] != "https://127.0.0.1:6443" || len(r.Notes) != 0 {
		t.Errorf("local = %v, notes = %v", r.Local, r.Notes)
	}

	// a workstation's kubeconfig: several contexts keep their names, other servers are not touched
	r = remote(t, "node1", `apiVersion: v1
kind: Config
clusters:
- name: prod
  cluster: {server: "https://api.prod:6443"}
- name: kind
  cluster: {server: "https://localhost:40123"}
users:
- name: me
  user: {token: t}
contexts:
- name: prod
  context: {cluster: prod, user: me}
- name: kind
  context: {cluster: kind, user: me}
`)
	probed := 0
	if err := r.prepare(func(string, *clientcmdapi.Cluster, string) (bool, string) { probed++; return false, "" }); err != nil {
		t.Fatal(err)
	}
	if probed != 1 || len(r.Config.Contexts) != 2 || r.Config.Clusters["prod"].Server != "https://api.prod:6443" || len(r.Local) != 1 || r.Local["kind"] == "" {
		t.Errorf("probed %d, local = %v, config = %+v", probed, r.Local, r.Config)
	}

	// files of the other machine can't come along
	r = remote(t, "node1", strings.Replace(k3sKubeconfig, "{token: k3s-token}", "{client-certificate: /var/lib/pki/admin.crt, client-key: /var/lib/pki/admin.key}", 1))
	err = r.prepare(func(string, *clientcmdapi.Cluster, string) (bool, string) { return true, "" })
	if err == nil || !strings.Contains(err.Error(), "/var/lib/pki/admin.key") {
		t.Errorf("err = %v", err)
	}
}

func TestProbeAPIServer(t *testing.T) {
	// its certificate names 127.0.0.1 and example.com, not localhost
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	u, _ := url.Parse(srv.URL)
	cl := &clientcmdapi.Cluster{CertificateAuthorityData: ca}

	if ok, name := probeAPIServer(srv.URL, cl, "example.com"); !ok || name != "" {
		t.Errorf("by address: %v %q", ok, name)
	}
	byName := "https://localhost:" + u.Port()
	if ok, name := probeAPIServer(byName, cl, "example.com"); !ok || name != "example.com" {
		t.Errorf("by another name: %v %q", ok, name)
	}
	if ok, _ := probeAPIServer(byName, cl, "nope.invalid"); ok {
		t.Error("usable with a certificate that fits nothing")
	}
	if ok, _ := probeAPIServer(srv.URL, &clientcmdapi.Cluster{CertificateAuthorityData: []byte(certPEMOther)}, ""); ok {
		t.Error("usable with another CA")
	}
	if ok, _ := probeAPIServer(byName, &clientcmdapi.Cluster{InsecureSkipTLSVerify: true}, ""); !ok {
		t.Error("insecure-skip-tls-verify not honored")
	}
	srv.Close()
	if ok, _ := probeAPIServer(srv.URL, cl, ""); ok {
		t.Error("usable when nothing listens")
	}
}

// certPEMOther is not a CA of the test server (and not even a certificate).
const certPEMOther = "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n"

// fakeSSH puts on the PATH an ssh that runs the remote script here, with
// home as $HOME, a sudo that asks for a password and a kubectl that fails.
func fakeSSH(t *testing.T, home string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell scripts")
	}
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "ssh"), []byte(`#!/bin/sh
if [ "$1" = -G ]; then echo "user x"; echo "hostname 10.0.0.5"; exit 0; fi
for a; do last=$a; done
echo "$@" >> "`+filepath.Join(bin, "log")+`"
echo "banner of the host" >&2
HOME="`+home+`" exec /bin/sh -c "$last"
`), 0o755)
	// sudo takes a password: never with -n, and with a tty when $SUDO_OK
	// names the file root can read
	os.WriteFile(filepath.Join(bin, "sudo"), []byte(`#!/bin/sh
if [ "$1" = -n ] || [ -z "$SUDO_OK" ]; then echo 'sudo: a password is required' >&2; exit 1; fi
printf '[sudo] password: '
chmod 600 "$SUDO_OK"
exec "$@"
`), 0o755)
	os.WriteFile(filepath.Join(bin, "kubectl"), []byte("#!/bin/sh\nexit 1\n"), 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestRemoteFetch(t *testing.T) {
	home := t.TempDir()
	fakeSSH(t, home)
	os.MkdirAll(filepath.Join(home, ".kube"), 0o700)
	os.WriteFile(filepath.Join(home, ".kube", "config"), []byte(k3sKubeconfig), 0o600)
	odd := filepath.Join(home, "it's here.yaml")
	os.WriteFile(odd, []byte(strings.ReplaceAll(k3sKubeconfig, "k3s-token", "odd-token")), 0o600)

	run := func(spec string) (*RemoteFetch, string, error) {
		f, err := NewRemoteFetch(spec)
		if err != nil {
			t.Fatal(err)
		}
		f.probe = func(string, *clientcmdapi.Cluster, string) (bool, string) { return true, "" }
		var out bytes.Buffer
		f.SetStdout(&out)
		f.SetStderr(io.Discard) // as os.Stderr while the TUI runs
		err = f.Run()
		return f, out.String(), err
	}

	// no path: the usual ones, ~/.kube/config first
	f, out, err := run("ops@node1")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	r := f.Result
	if r.File != filepath.Join(home, ".kube", "config") || r.Host != "10.0.0.5" || r.Config.Contexts["node1"] == nil ||
		r.Config.Clusters["node1"].Server != "https://10.0.0.5:6443" || r.Config.AuthInfos["node1"].Token != "k3s-token" {
		t.Errorf("result = %+v\n%+v", r, r.Config)
	}
	if !strings.Contains(out, "checking whether the API server answers at https://10.0.0.5:6443") {
		t.Errorf("output = %q", out)
	}

	if !strings.Contains(out, "banner of the host") {
		t.Errorf("what ssh says on stderr is not shown: %q", out)
	}

	// a path, relative to the home and with a quote in it
	f, out, err = run("node1:~/it's here.yaml")
	if err != nil || f.Result.Config.AuthInfos["node1"].Token != "odd-token" {
		t.Fatalf("%v\n%s", err, out)
	}

	// a path that is not there: sudo would need a password, asked on a tty, and fails here
	f, out, err = run("node1:/nonexistent/k3s.yaml")
	if err == nil || f.Result != nil || !strings.Contains(out, "sudo asks for a password") {
		t.Errorf("err = %v, output = %q", err, out)
	}
	log, _ := os.ReadFile(filepath.Join(filepath.Dir(firstOnPath(t, "ssh")), "log"))
	if !strings.Contains(string(log), "-tt -- node1 sh -c") {
		t.Errorf("no second run with a tty: %s", log)
	}

	// root's file: read with sudo on a tty, its prompt shown and the kubeconfig not
	roots := filepath.Join(home, "root's.yaml")
	os.WriteFile(roots, []byte(strings.ReplaceAll(k3sKubeconfig, "k3s-token", "root-token")), 0o000)
	t.Setenv("SUDO_OK", roots)
	f, out, err = run("node1:~/root's.yaml")
	if err != nil || f.Result.File != roots || f.Result.Config.AuthInfos["node1"].Token != "root-token" {
		t.Fatalf("%v\n%s", err, out)
	}
	if !strings.Contains(out, "[sudo] password: ") || strings.Contains(out, remoteBegin) {
		t.Errorf("output = %q", out)
	}
	t.Setenv("SUDO_OK", "")

	// nothing to find
	os.RemoveAll(filepath.Join(home, ".kube"))
	_, out, err = run("node1")
	if err == nil || !strings.Contains(err.Error(), "no kubeconfig found") {
		t.Errorf("err = %v, output = %q", err, out)
	}

	// not a kubeconfig
	os.WriteFile(odd, []byte("hello: [world\n"), 0o600)
	if _, _, err = run("node1:~/it's here.yaml"); err == nil || !strings.Contains(err.Error(), "is not a kubeconfig") {
		t.Errorf("err = %v", err)
	}
}

func firstOnPath(t *testing.T, name string) string {
	t.Helper()
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	t.Fatalf("%s is not on the PATH", name)
	return ""
}

func TestImportRemote(t *testing.T) {
	k, a, _ := twoFiles(t)
	r := remote(t, "prod", k3sKubeconfig) // a context called prod exists already
	if err := r.prepare(func(string, *clientcmdapi.Cluster, string) (bool, string) { return false, "" }); err != nil {
		t.Fatal(err)
	}
	res, err := k.ImportConfig(r.Config, "prod:/etc/rancher/k3s/k3s.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.Contexts, ",") != "prod-2" || res.Names["prod"] != "prod-2" {
		t.Errorf("imported = %+v", res)
	}
	cfg, _ := clientcmd.LoadFromFile(a)
	ctx := cfg.Contexts["prod-2"]
	if ctx == nil || cfg.Clusters[ctx.Cluster].Server != "https://127.0.0.1:6443" || cfg.AuthInfos[ctx.AuthInfo].Token != "k3s-token" {
		t.Errorf("prod-2 = %+v", ctx)
	}
}
