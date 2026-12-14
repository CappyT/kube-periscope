package kube

import (
	"context"
	"encoding/base64"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func bastionKubeconfig(t *testing.T, port int) (*Kubeconfig, string) {
	t.Helper()
	orig := base64.StdEncoding.EncodeToString([]byte("apiVersion: v1\nkind: Config\nusers:\n- name: original\n  user:\n    exec: {apiVersion: client.authentication.k8s.io/v1, command: kubectl, args: [oidc-login, get-token]}\n"))
	path := filepath.Join(t.TempDir(), "config")
	os.WriteFile(path, []byte(`apiVersion: v1
kind: Config
clusters:
- name: prod
  cluster: {server: "https://10.0.0.10:6443", proxy-url: "socks5://127.0.0.1:`+strconv.Itoa(port)+`"}
- name: dev
  cluster: {server: "https://dev:6443"}
users:
- name: prod-admin
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1
      command: kubectl-bastion
      args: [credential, --jump, "gw.example.com,ops@10.0.0.5:2222", --port, "`+strconv.Itoa(port)+`", --refresh, 5m]
      env: [{name: KUBECTL_BASTION_ORIGINAL, value: `+orig+`}]
- name: dev
  user: {token: x}
contexts:
- name: prod
  context: {cluster: prod, user: prod-admin}
- name: dev
  context: {cluster: dev, user: dev}
`), 0o600)
	return LoadKubeconfig(path), path
}

func TestBastionDetection(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	k, _ := bastionKubeconfig(t, port)
	bs := k.BastionContexts()
	b, ok := bs["prod"]
	if !ok || len(bs) != 1 {
		t.Fatalf("bastion contexts = %v", bs)
	}
	if b.Via() != "gw.example.com → ops@10.0.0.5:2222" || b.Port != port || b.Original != "exec kubectl oidc-login" {
		t.Errorf("bastion = %+v", b)
	}
	if !b.TunnelOpen() {
		t.Error("tunnel reported closed while the port listens")
	}
	ln.Close()
	if b.TunnelOpen() {
		t.Error("tunnel reported open after the listener closed")
	}
	infos, _ := k.ContextInfos()
	for _, ci := range infos {
		if ci.Name == "prod" && (ci.Bastion == nil || ci.Auth != "bastion via gw.example.com → ops@10.0.0.5:2222 (exec kubectl oidc-login)") {
			t.Errorf("prod = %+v", ci)
		}
		if ci.Name == "dev" && ci.Bastion != nil {
			t.Error("dev is not behind a bastion")
		}
	}
	if _, ok := bastionOf(nil); ok {
		t.Error("nil user")
	}
}

func TestRunBastion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script plugin")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	os.WriteFile(filepath.Join(dir, "kubectl-bastion"), []byte("#!/bin/sh\necho \"$@\" >> "+log+"\n[ \"$4\" = boom ] && { echo 'error: no such context'; exit 1; }\necho done\n"), 0o755)
	t.Setenv("PATH", dir)
	if BastionInstalled() == "" {
		t.Fatal("not found on the PATH")
	}
	k, path := bastionKubeconfig(t, 1)
	out, err := k.RunBastion(context.Background(), "add", "dev", "--jump", "ops@bastion")
	if err != nil || out != "done" {
		t.Fatalf("add: %q %v", out, err)
	}
	if _, err := k.RunBastion(context.Background(), "remove", "boom"); err == nil || !strings.Contains(err.Error(), "no such context") {
		t.Errorf("failing command: %v", err)
	}
	calls, _ := os.ReadFile(log)
	if !strings.HasPrefix(string(calls), "--kubeconfig "+path+" add dev --jump ops@bastion") {
		t.Errorf("calls = %q", calls)
	}
	c, err := k.BastionConnect("prod")
	if err != nil || c.cmd.Args[len(c.cmd.Args)-1] != "prod" || c.cmd.Args[len(c.cmd.Args)-2] != "connect" {
		t.Errorf("connect = %v %v", c, err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := k.RunBastion(context.Background(), "stop", "prod"); err == nil {
		t.Error("ran without kubectl-bastion installed")
	}
}
