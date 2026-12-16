package ui

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/aymanbagabas/go-osc52/v2"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// clipboardOut is where the OSC 52 sequence is written (the terminal).
var clipboardOut io.Writer = os.Stdout

// clipboardTools are tried, in order, when Periscope runs on the user's own
// machine (not over SSH). Over SSH, or when none works, the text goes
// through the terminal with OSC 52, which most terminals support (iTerm2,
// kitty, WezTerm, Alacritty, Windows Terminal, foot, tmux with
// set-clipboard on, ...).
var clipboardTools = func() [][]string {
	switch runtime.GOOS {
	case "darwin":
		return [][]string{{"pbcopy"}}
	case "windows":
		return [][]string{{"clip.exe"}}
	}
	var tools [][]string
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		tools = append(tools, []string{"wl-copy"})
	}
	if os.Getenv("DISPLAY") != "" {
		tools = append(tools, []string{"xclip", "-selection", "clipboard"}, []string{"xsel", "--clipboard", "--input"})
	}
	return tools
}

func overSSH() bool {
	return os.Getenv("SSH_TTY") != "" || os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_CLIENT") != ""
}

// copyToClipboard puts s on the system clipboard. It returns how.
func copyToClipboard(s string) (string, error) {
	if !overSSH() {
		for _, argv := range clipboardTools() {
			if _, err := exec.LookPath(argv[0]); err != nil {
				continue
			}
			cmd := exec.Command(argv[0], argv[1:]...)
			cmd.Stdin = strings.NewReader(s)
			if err := cmd.Run(); err == nil {
				return argv[0], nil
			}
		}
	}
	if len(s) > 1<<20 {
		return "", errors.New("too large for the terminal clipboard (over 1 MiB)")
	}
	seq := osc52.New(s)
	switch {
	case os.Getenv("TMUX") != "":
		seq = seq.Tmux()
	case strings.HasPrefix(os.Getenv("TERM"), "screen") && os.Getenv("STY") != "":
		seq = seq.Screen()
	}
	if _, err := seq.WriteTo(clipboardOut); err != nil {
		return "", err
	}
	return "terminal (OSC 52)", nil
}

// clipboardReaders are tried, in order, to read the system clipboard when
// Periscope runs on the user's own machine.
var clipboardReaders = func() [][]string {
	if runtime.GOOS == "darwin" {
		return [][]string{{"pbpaste"}}
	}
	var tools [][]string
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		tools = append(tools, []string{"wl-paste", "--no-newline", "--type", "text"})
	}
	if os.Getenv("DISPLAY") != "" {
		tools = append(tools, []string{"xclip", "-selection", "clipboard", "-o"}, []string{"xsel", "--clipboard", "--output"})
	}
	return tools
}

// readClipboard returns the text on the system clipboard. Over SSH, and
// where no tool reads it, the terminal's own paste still works.
var readClipboard = func() (string, error) {
	if overSSH() {
		return "", errors.New("the clipboard cannot be read over SSH")
	}
	for _, argv := range clipboardReaders() {
		if _, err := exec.LookPath(argv[0]); err != nil {
			continue
		}
		// the key waits for it: a clipboard owner that does not answer must not hang the UI
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
		cancel()
		if err == nil {
			return strings.ReplaceAll(string(out), "\r\n", "\n"), nil
		}
	}
	return "", errors.New("no tool reads the clipboard")
}

// copyText copies s (ANSI styles removed) and reports it in the status bar.
func (m *Model) copyText(s, what string) tea.Cmd {
	s = ansi.Strip(s)
	if strings.TrimSpace(s) == "" {
		return m.setStatus("nothing to copy", true)
	}
	if _, err := copyToClipboard(s); err != nil {
		return m.setStatus("copy: "+err.Error(), true)
	}
	if n := strings.Count(strings.TrimRight(s, "\n"), "\n") + 1; n > 1 && what == "" {
		what = plural(n, "line", "lines")
	}
	return m.setStatus("copied "+what, false)
}

// copyLines copies the lines matching query (all of them when query is
// empty), as shown in a text or log view.
func (m *Model) copyLines(lines []string, query string) tea.Cmd {
	var out []string
	q := strings.ToLower(query)
	for _, l := range lines {
		l = ansi.Strip(l)
		if q == "" || strings.Contains(strings.ToLower(l), q) {
			out = append(out, l)
		}
	}
	what := plural(len(out), "line", "lines")
	if q != "" {
		what += " matching " + query
	}
	return m.copyText(strings.Join(out, "\n")+"\n", what)
}
