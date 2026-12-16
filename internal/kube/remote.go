package kube

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// Importing the kubeconfig of another machine over SSH, with the system's
// ssh (so ~/.ssh/config, the agent, jump hosts and known_hosts all apply).
// The file is read as the user, with sudo when it is root's (k3s, kubeadm),
// asking for the sudo password on a terminal if it takes one. Such files
// usually point to https://127.0.0.1:6443: the server is rewritten to the
// host when the API answers there with a certificate that fits, and is left
// alone otherwise, for the caller to offer an SSH bastion instead.

// remotePaths are tried in order when no path is given.
var remotePaths = []string{
	"~/.kube/config",
	"/etc/rancher/k3s/k3s.yaml",
	"/etc/rancher/rke2/rke2.yaml",
	"/etc/kubernetes/admin.conf",
	"/var/snap/microk8s/current/credentials/client.config",
}

const (
	remoteBegin = "KSCOPE-BEGIN"
	remoteEnd   = "KSCOPE-END"

	remoteNeedsPassword = 77 // the file is root's and sudo asks for a password
	remoteNotFound      = 78
	remoteNoBase64      = 79
)

// RemoteKubeconfig is a kubeconfig fetched from another machine, ready to
// be imported.
type RemoteKubeconfig struct {
	Target string // the SSH destination, as given
	Host   string // its host name or address
	File   string // the file read there
	Config *clientcmdapi.Config
	Notes  []string // what was changed on the way
	// Local maps the contexts whose API server can only be used from the
	// host itself (it listens on its loopback, and the host's address does
	// not answer or its certificate does not fit) to that server.
	Local map[string]string
}

// serverProbe tells whether an API server can be used at an address: usable
// and, when its certificate only fits another name, that name (for
// tls-server-name).
type serverProbe func(server string, cl *clientcmdapi.Cluster, fallback string) (usable bool, tlsName string)

// RemoteFetch fetches a kubeconfig over SSH. It is a tea.ExecCommand: it
// gets the terminal, so that ssh and sudo can ask what they need.
type RemoteFetch struct {
	Target string // [user@]host or a ~/.ssh/config alias
	Path   string // "" tries remotePaths
	Result *RemoteKubeconfig

	stdin  io.Reader
	stdout io.Writer // the terminal, also for what ssh says on stderr
	probe  serverProbe
}

// NewRemoteFetch parses "[user@]host[:path]".
func NewRemoteFetch(spec string) (*RemoteFetch, error) {
	spec = strings.TrimSpace(spec)
	target, path, _ := strings.Cut(spec, ":")
	target, path = strings.TrimSpace(target), strings.TrimSpace(path)
	if target == "" || strings.HasPrefix(target, "-") || strings.ContainsAny(target, " \t'\"\\") || strings.HasSuffix(target, "@") {
		return nil, fmt.Errorf("invalid SSH destination %q: want [user@]host[:path]", spec)
	}
	return &RemoteFetch{Target: target, Path: path, probe: probeAPIServer}, nil
}

// Where is what is read: "host:path" or "host".
func (c *RemoteFetch) Where() string {
	if c.Path == "" {
		return c.Target
	}
	return c.Target + ":" + c.Path
}

// SetStdin, SetStdout, SetStderr and Run implement tea.ExecCommand.
func (c *RemoteFetch) SetStdin(r io.Reader)  { c.stdin = r }
func (c *RemoteFetch) SetStdout(w io.Writer) { c.stdout = w }
func (c *RemoteFetch) SetStderr(io.Writer)   {} // os.Stderr is discarded while the TUI runs

func (c *RemoteFetch) Run() error {
	if c.stdout == nil {
		c.stdout = io.Discard
	}
	c.say("$ ssh %s  # reading %s", c.Target, c.what())
	res, err := c.fetch()
	if err != nil {
		fmt.Fprintf(c.stdout, "\r\n%v — press enter to go back", err)
		if c.stdin != nil {
			fmt.Fscanln(c.stdin)
		}
		return err
	}
	c.Result = res
	return nil
}

func (c *RemoteFetch) say(format string, args ...any) {
	fmt.Fprintf(c.stdout, "\r\n"+format+"\r\n", args...)
}

func (c *RemoteFetch) what() string {
	if c.Path != "" {
		return c.Path
	}
	return "its kubeconfig (" + strings.Join(remotePaths, ", ") + ")"
}

func (c *RemoteFetch) paths() []string {
	if c.Path != "" {
		return []string{c.Path}
	}
	return remotePaths
}

func (c *RemoteFetch) fetch() (*RemoteKubeconfig, error) {
	bin, err := exec.LookPath("ssh")
	if err != nil {
		return nil, errors.New("ssh is not installed")
	}
	out, errText, err := c.ssh(bin, false, remoteScript(c.paths(), c.Path != ""))
	if exitCode(err) == remoteNeedsPassword {
		c.say("%s is readable by root only, and sudo asks for a password there:", c.what())
		out, errText, err = c.ssh(bin, true, remoteSudoScript(c.paths()))
	}
	switch code := exitCode(err); {
	case code == remoteNotFound && c.Path != "":
		return nil, fmt.Errorf("%s: %s is not there, or can't be read", c.Target, c.Path)
	case code == remoteNotFound:
		return nil, fmt.Errorf("%s: no kubeconfig found (%s): give its path as host:path", c.Target, strings.Join(remotePaths, ", "))
	case code == remoteNoBase64:
		return nil, fmt.Errorf("%s: base64 is not installed there", c.Target)
	case err != nil:
		if errText = lastLine(errText); errText != "" {
			return nil, fmt.Errorf("ssh %s: %s", c.Target, errText)
		}
		return nil, fmt.Errorf("ssh %s: %v", c.Target, err)
	}
	file, data, err := parseRemote(out)
	if err != nil {
		return nil, fmt.Errorf("ssh %s: %v", c.Target, err)
	}
	cfg, err := clientcmd.Load(data)
	if err != nil {
		return nil, fmt.Errorf("%s:%s is not a kubeconfig: %v", c.Target, file, err)
	}
	if len(cfg.Contexts) == 0 {
		return nil, fmt.Errorf("%s:%s has no contexts", c.Target, file)
	}
	res := &RemoteKubeconfig{Target: c.Target, Host: c.hostname(bin), File: file, Config: cfg}
	probe := func(server string, cl *clientcmdapi.Cluster, fallback string) (bool, string) {
		c.say("checking whether the API server answers at %s…", server)
		return c.probe(server, cl, fallback)
	}
	if err := res.prepare(probe); err != nil {
		return nil, err
	}
	return res, nil
}

// ssh runs a script on the target with sh, whatever the login shell. With a
// tty (for sudo's password) what comes before the kubeconfig is shown.
func (c *RemoteFetch) ssh(bin string, tty bool, script string) (out []byte, errText string, err error) {
	args := []string{"-o", "ConnectTimeout=15"}
	if tty {
		args = append(args, "-tt")
	} else {
		args = append(args, "-T")
	}
	cmd := exec.Command(bin, append(args, "--", c.Target, "sh -c "+shellQuote(script))...)
	shown := &lockedWriter{w: c.stdout} // ssh's stdout and stderr are copied at the same time
	var stderr bytes.Buffer
	cmd.Stderr = io.MultiWriter(shown, &stderr) // banners, "try again", host key warnings
	capture := &untilMarker{}
	if tty {
		cmd.Stdin = c.stdin
		capture.w = shown
	} else if runtime.GOOS == "windows" {
		// There ssh may ask for a password only when its stdin is the
		// console; elsewhere it opens /dev/tty by itself.
		cmd.Stdin = c.stdin
	}
	cmd.Stdout = capture
	err = cmd.Run()
	return capture.buf, stderr.String(), err
}

// hostname is the address ssh connects to: an alias of ~/.ssh/config is not
// one the API server can be reached at.
func (c *RemoteFetch) hostname(bin string) string {
	host := c.Target[strings.LastIndex(c.Target, "@")+1:]
	out, err := exec.Command(bin, "-G", "--", c.Target).Output()
	if err != nil {
		return host
	}
	for _, line := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), " "); ok && k == "hostname" && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return host
}

func exitCode(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 0
}

// ---- the remote side ---------------------------------------------------------------

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// remoteFiles is the paths as sh words; ~ is the home of the SSH user, also
// under sudo.
func remoteFiles(paths []string) string {
	words := make([]string, len(paths))
	for i, p := range paths {
		switch {
		case p == "~":
			words[i] = `"$KSCOPE_HOME"`
		case strings.HasPrefix(p, "~/"):
			words[i] = `"$KSCOPE_HOME"/` + shellQuote(p[2:])
		default:
			words[i] = shellQuote(p)
		}
	}
	return strings.Join(words, " ")
}

// remoteRead prints the first readable file between markers, base64 (a tty
// would change it, and a login script may print things before it). kubectl,
// when it is there, embeds the certificates the file refers to by path.
func remoteRead(paths []string) string {
	return `command -v base64 >/dev/null 2>&1 || exit ` + fmt.Sprint(remoteNoBase64) + `
out() {
  echo "` + remoteBegin + ` $1"
  { $2 kubectl --kubeconfig "$1" config view --raw --flatten 2>/dev/null || $2 cat "$1"; } | base64
  echo
  echo ` + remoteEnd + `
}
for f in ` + remoteFiles(paths) + `; do
  if [ -f "$f" ] && [ -r "$f" ]; then out "$f"; exit 0; fi
done
`
}

// remoteScript reads the file as the user, or with sudo if it takes no
// password; it exits with remoteNeedsPassword when sudo would ask for one.
func remoteScript(paths []string, explicit bool) string {
	files := remoteFiles(paths)
	need := `for f in ` + files + `; do [ -e "$f" ] && exit ` + fmt.Sprint(remoteNeedsPassword) + `; done`
	if explicit {
		// it may be in a directory only root can look into
		need = `exit ` + fmt.Sprint(remoteNeedsPassword)
	}
	return `KSCOPE_HOME="$HOME"
` + remoteRead(paths) + `if command -v sudo >/dev/null 2>&1; then
  for f in ` + files + `; do
    if sudo -n test -f "$f" 2>/dev/null; then out "$f" "sudo -n"; exit 0; fi
  done
  if ! sudo -n true 2>/dev/null; then
    ` + need + `
  fi
fi
exit ` + fmt.Sprint(remoteNotFound) + `
`
}

// remoteSudoScript reads the file as root: one sudo, so one password.
func remoteSudoScript(paths []string) string {
	return `exec sudo env KSCOPE_HOME="$HOME" sh -c ` + shellQuote(remoteRead(paths)+"exit "+fmt.Sprint(remoteNotFound)+"\n")
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// untilMarker keeps everything written to it, and shows what comes before
// the kubeconfig (sudo's prompt) on w.
type untilMarker struct {
	w       io.Writer
	buf     []byte
	flushed int
	seen    bool
}

func (u *untilMarker) Write(p []byte) (int, error) {
	u.buf = append(u.buf, p...)
	if u.seen || u.w == nil {
		return len(p), nil
	}
	rest := u.buf[u.flushed:]
	end := len(rest)
	if i := bytes.Index(rest, []byte(remoteBegin)); i >= 0 {
		end, u.seen = i, true
	} else {
		// the marker may be cut in two
		for n := min(len(remoteBegin)-1, len(rest)); n > 0; n-- {
			if bytes.HasSuffix(rest, []byte(remoteBegin[:n])) {
				end = len(rest) - n
				break
			}
		}
	}
	u.w.Write(rest[:end])
	u.flushed += end
	return len(p), nil
}

// parseRemote takes the file name and its content out of remoteRead's output.
func parseRemote(out []byte) (file string, data []byte, err error) {
	i := bytes.Index(out, []byte(remoteBegin+" "))
	if i < 0 {
		return "", nil, errors.New("no kubeconfig came back")
	}
	rest := out[i+len(remoteBegin)+1:]
	nl := bytes.IndexByte(rest, '\n')
	if nl < 0 {
		return "", nil, errors.New("the kubeconfig came back cut short")
	}
	file = strings.TrimSpace(string(rest[:nl]))
	body := rest[nl+1:]
	j := bytes.Index(body, []byte(remoteEnd))
	if j < 0 {
		return "", nil, errors.New("the kubeconfig came back cut short")
	}
	b64 := strings.Join(strings.Fields(string(body[:j])), "")
	data, err = base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return "", nil, fmt.Errorf("the kubeconfig came back damaged: %v", err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return "", nil, fmt.Errorf("%s is empty", file)
	}
	return file, data, nil
}

// ---- making it usable from here ----------------------------------------------------

// prepare makes the fetched kubeconfig usable from this machine: it must
// not refer to files of the other one; servers on the host's loopback move
// to the host's address when the API server can be used there; and a lone
// context, which those files call "default", is named after the host.
func (r *RemoteKubeconfig) prepare(probe serverProbe) error {
	cfg := r.Config
	var files []string
	for name, cl := range cfg.Clusters {
		if cl.CertificateAuthority != "" {
			files = append(files, "cluster "+name+": "+cl.CertificateAuthority)
		}
	}
	for name, u := range cfg.AuthInfos {
		for _, f := range []string{u.ClientCertificate, u.ClientKey, u.TokenFile} {
			if f != "" {
				files = append(files, "user "+name+": "+f)
			}
		}
	}
	if len(files) > 0 {
		sort.Strings(files)
		return fmt.Errorf("%s:%s refers to files of %s (%s): embed them there first (kubectl config view --raw --flatten)",
			r.Target, r.File, r.Host, strings.Join(files, ", "))
	}

	local := map[string]string{} // cluster → its server, usable from the host only
	for _, name := range sortedKeys(cfg.Clusters) {
		cl := cfg.Clusters[name]
		u, err := url.Parse(cl.Server)
		if err != nil || !isLoopback(u.Hostname()) || isLoopback(r.Host) {
			continue
		}
		was, orig := cl.Server, u.Hostname()
		if p := u.Port(); p != "" {
			u.Host = net.JoinHostPort(r.Host, p)
		} else {
			u.Host = r.Host
			if strings.Contains(r.Host, ":") {
				u.Host = "[" + r.Host + "]"
			}
		}
		usable, tlsName := probe(u.String(), cl, orig)
		if !usable {
			local[name] = was
			continue
		}
		cl.Server = u.String()
		note := "server " + was + " → " + cl.Server
		if tlsName != "" {
			cl.TLSServerName = tlsName
			note += " (tls-server-name " + tlsName + ": the certificate does not name " + r.Host + ")"
		}
		r.Notes = append(r.Notes, note)
	}

	if len(cfg.Contexts) == 1 {
		alias := r.Target[strings.LastIndex(r.Target, "@")+1:]
		for old, ctx := range cfg.Contexts {
			if cl, ok := cfg.Clusters[ctx.Cluster]; ok && ctx.Cluster != alias {
				if _, taken := cfg.Clusters[alias]; !taken {
					delete(cfg.Clusters, ctx.Cluster)
					cfg.Clusters[alias] = cl
					if s, ok := local[ctx.Cluster]; ok {
						delete(local, ctx.Cluster)
						local[alias] = s
					}
					ctx.Cluster = alias
				}
			}
			if u, ok := cfg.AuthInfos[ctx.AuthInfo]; ok && ctx.AuthInfo != alias {
				if _, taken := cfg.AuthInfos[alias]; !taken {
					delete(cfg.AuthInfos, ctx.AuthInfo)
					cfg.AuthInfos[alias] = u
					ctx.AuthInfo = alias
				}
			}
			if old != alias {
				delete(cfg.Contexts, old)
				cfg.Contexts[alias] = ctx
			}
		}
		cfg.CurrentContext = ""
	}

	r.Local = map[string]string{}
	for name, ctx := range cfg.Contexts {
		if s, ok := local[ctx.Cluster]; ok {
			r.Local[name] = s
		}
	}
	return nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

// probeAPIServer connects to the server with the cluster's CA. It is usable
// when the certificate fits the address, or fits fallback (the name the
// kubeconfig used on the host itself), which then becomes tls-server-name.
func probeAPIServer(server string, cl *clientcmdapi.Cluster, fallback string) (bool, string) {
	u, err := url.Parse(server)
	if err != nil {
		return false, ""
	}
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "443")
	}
	conf := &tls.Config{InsecureSkipVerify: cl.InsecureSkipTLSVerify}
	if len(cl.CertificateAuthorityData) > 0 {
		conf.RootCAs = x509.NewCertPool()
		conf.RootCAs.AppendCertsFromPEM(cl.CertificateAuthorityData)
	}
	try := func(name string) error {
		c := conf.Clone()
		c.ServerName = name
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 4 * time.Second}, "tcp", addr, c)
		if err != nil {
			return err
		}
		return conn.Close()
	}
	if cl.TLSServerName != "" {
		return try(cl.TLSServerName) == nil, ""
	}
	err = try(u.Hostname())
	if err == nil {
		return true, ""
	}
	var mismatch x509.HostnameError
	if errors.As(err, &mismatch) && fallback != "" && try(fallback) == nil {
		return true, fallback
	}
	return false, ""
}
