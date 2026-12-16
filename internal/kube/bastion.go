package kube

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// kubectl-bastion (github.com/dedo1911/kubectl-bastion) puts a context
// behind an SSH jump host: the cluster gets a proxy-url to a local SOCKS5
// port (an ssh -D tunnel), the user an exec plugin, "kubectl-bastion
// credential --jump ... --port N", that opens the tunnel and hands out the
// original credentials (kept base64 in KUBECTL_BASTION_ORIGINAL).

// BastionEnvOriginal is where kubectl-bastion keeps the original user.
const BastionEnvOriginal = "KUBECTL_BASTION_ORIGINAL"

// Bastion describes a context behind kubectl-bastion.
type Bastion struct {
	Jump     []string // SSH hops, in order
	Port     int      // local SOCKS5 port of the tunnel
	Original string   // how the original user authenticates ("token", "exec kubectl oidc-login", ...)
}

// Via is "ops@bastion" or "gw → ops@10.0.0.5".
func (b Bastion) Via() string { return strings.Join(b.Jump, " → ") }

// TunnelOpen reports whether the tunnel's SOCKS5 port accepts connections.
func (b Bastion) TunnelOpen() bool {
	if b.Port <= 0 {
		return false
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(b.Port)), 300*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// bastionOf reads the kubectl-bastion setup of a user, if it has one.
func bastionOf(u *clientcmdapi.AuthInfo) (Bastion, bool) {
	if u == nil || u.Exec == nil || len(u.Exec.Args) == 0 || u.Exec.Args[0] != "credential" {
		return Bastion{}, false
	}
	base := strings.TrimSuffix(filepath.Base(u.Exec.Command), ".exe")
	if base != "kubectl-bastion" {
		return Bastion{}, false
	}
	var b Bastion
	args := u.Exec.Args[1:]
	for i := 0; i < len(args); i++ {
		name, value, hasValue := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		if !hasValue && i+1 < len(args) {
			value = args[i+1]
		}
		switch name {
		case "jump", "J":
			for _, h := range strings.Split(value, ",") {
				if h = strings.TrimSpace(h); h != "" {
					b.Jump = append(b.Jump, h)
				}
			}
		case "port":
			b.Port, _ = strconv.Atoi(value)
		default:
			continue
		}
		if !hasValue {
			i++
		}
	}
	b.Original = "unknown"
	for _, e := range u.Exec.Env {
		if e.Name != BastionEnvOriginal {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(e.Value)
		if err != nil {
			break
		}
		cfg, err := clientcmd.Load(raw)
		if err != nil {
			break
		}
		for _, orig := range cfg.AuthInfos {
			b.Original, _ = describeAuth(orig)
		}
	}
	return b, true
}

// BastionInstalled is the kubectl-bastion executable, or "" when it is not
// on the PATH.
func BastionInstalled() string {
	p, err := exec.LookPath("kubectl-bastion")
	if err != nil {
		return ""
	}
	return p
}

// bastionArgs adds --kubeconfig when Periscope was given an explicit file.
func (k *Kubeconfig) bastionArgs(args ...string) []string {
	if k.rules.ExplicitPath != "" {
		return append([]string{"--kubeconfig", k.rules.ExplicitPath}, args...)
	}
	return args
}

// BastionCommand builds a kubectl-bastion command on this kubeconfig
// (KUBECONFIG reaches it through the environment).
func (k *Kubeconfig) BastionCommand(args ...string) (*exec.Cmd, error) {
	bin := BastionInstalled()
	if bin == "" {
		return nil, fmt.Errorf("kubectl-bastion is not installed (github.com/dedo1911/kubectl-bastion)")
	}
	cmd := exec.Command(bin, k.bastionArgs(args...)...)
	cmd.Env = os.Environ()
	if len(k.rules.Precedence) > 0 && k.rules.ExplicitPath == "" {
		cmd.Env = append(cmd.Env, "KUBECONFIG="+strings.Join(k.rules.Precedence, string(os.PathListSeparator)))
	}
	return cmd, nil
}

// RunBastion runs a non-interactive kubectl-bastion command (add, remove,
// stop), returning its output.
func (k *Kubeconfig) RunBastion(ctx context.Context, args ...string) (string, error) {
	cmd, err := k.BastionCommand(args...)
	if err != nil {
		return "", err
	}
	c := exec.CommandContext(ctx, cmd.Path, cmd.Args[1:]...)
	c.Env = cmd.Env
	c.Stdin = nil
	out, err := c.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		if text == "" {
			text = err.Error()
		}
		return text, fmt.Errorf("kubectl bastion %s: %s", args[0], lastLine(text))
	}
	return text, nil
}

// BastionContexts lists the contexts behind kubectl-bastion.
func (k *Kubeconfig) BastionContexts() map[string]Bastion {
	out := map[string]Bastion{}
	cfg, err := k.rules.Load()
	if err != nil {
		return out
	}
	for name, c := range cfg.Contexts {
		if b, ok := bastionOf(cfg.AuthInfos[c.AuthInfo]); ok {
			out[name] = b
		}
	}
	return out
}

// InteractiveCmd wraps an exec.Cmd for tea.Exec: it gets the terminal.
type InteractiveCmd struct{ cmd *exec.Cmd }

// BastionConnect opens a context's tunnel with the terminal, so that ssh
// can ask for a passphrase or a host key.
func (k *Kubeconfig) BastionConnect(context string) (*InteractiveCmd, error) {
	cmd, err := k.BastionCommand("connect", context)
	if err != nil {
		return nil, err
	}
	return &InteractiveCmd{cmd: cmd}, nil
}

// SetStdin, SetStdout, SetStderr and Run implement tea.ExecCommand.
func (c *InteractiveCmd) SetStdin(r io.Reader)  { c.cmd.Stdin = r }
func (c *InteractiveCmd) SetStdout(w io.Writer) { c.cmd.Stdout, c.cmd.Stderr = w, w } // messages go to the terminal
func (c *InteractiveCmd) SetStderr(io.Writer)   {}                                    // os.Stderr is discarded while the TUI runs
func (c *InteractiveCmd) Run() error {
	fmt.Fprintf(c.cmd.Stdout, "\r\n$ kubectl bastion %s\r\n", strings.Join(c.cmd.Args[1:], " "))
	err := c.cmd.Run()
	if err != nil {
		fmt.Fprintf(c.cmd.Stdout, "\r\n%v — press enter to go back", err)
		fmt.Fscanln(c.cmd.Stdin)
	}
	return err
}
