package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/provider"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// Do not leave a reader consuming future keystrokes after a timeout or detach.
type loginTerminal struct {
	input *os.File
	ctx   context.Context
}

func (t loginTerminal) Read(p []byte) (int, error) {
	fds := []unix.PollFd{{Fd: int32(t.input.Fd()), Events: unix.POLLIN}}
	for t.ctx.Err() == nil {
		n, err := unix.Poll(fds, 150)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n > 0 {
			return t.input.Read(p)
		}
	}
	return 0, t.ctx.Err()
}

// The terminal stays in raw mode. Render only fixed menu labels, never
// the input line: a user can accidentally paste a credential here.
func chooseCodexLogin(in *bufio.Reader, out io.Writer) (useKey bool, err error) {
	const prompt = "Choose 1 or 2, then press Return: "
	if _, err := io.WriteString(out, "Codex login\r\n  1) Sign in with ChatGPT (default)\r\n  2) Use an OpenAI API key\r\n"+prompt); err != nil {
		return false, err
	}
	var choice byte
	for {
		b, err := in.ReadByte()
		if err != nil {
			return false, err
		}
		var feedback string
		switch b {
		case 3, 4: // Ctrl+C, Ctrl+D
			return false, io.EOF
		case '\r', '\n':
			if b == '\r' && in.Buffered() > 0 {
				if next, _ := in.Peek(1); next[0] == '\n' {
					_, _ = in.Discard(1)
				}
			}
			if _, err := io.WriteString(out, "\r\n"); err != nil {
				return false, err
			}
			switch choice {
			case 0, '1':
				return false, nil
			case '2':
				return true, nil
			default:
				return false, domain.Fail(domain.Invalid, "select 1 for account sign-in or 2 for an OpenAI API key")
			}
		case '\b', 127, 21: // Backspace, Delete, Ctrl+U
			choice = 0
			feedback = "\r\x1b[2K" + prompt
		default:
			switch {
			case choice == '?':
				continue
			case choice == 0 && b == '1':
				choice, feedback = '1', "1 (ChatGPT)"
			case choice == 0 && b == '2':
				choice, feedback = '2', "2 (OpenAI API key)"
			default:
				choice, feedback = '?', "\r\x1b[2K"+prompt+"Invalid choice. Press Delete to clear."
			}
		}
		if _, err := io.WriteString(out, feedback); err != nil {
			return false, err
		}
	}
}

// An empty successful result means account sign-in. Disable echo before
// printing either prompt, including if the user pastes a key at the menu.
func promptCodexKey(ctx context.Context, input, output *os.File, keyOnly bool) (key string, err error) {
	fd := int(input.Fd())
	state, err := term.MakeRaw(fd)
	if err != nil {
		return "", domain.Fail(domain.Prerequisite, "cannot hide input on this terminal")
	}
	defer func() {
		if errors.Is(err, io.EOF) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			err = domain.Fail(domain.Cancelled, "Codex login cancelled before credential submission")
		}
		err = errors.Join(err, term.Restore(fd, state))
	}()
	reader := bufio.NewReader(loginTerminal{input, ctx})
	if !keyOnly {
		useKey, err := chooseCodexLogin(reader, output)
		if err != nil {
			return "", err
		}
		if !useKey {
			return "", nil
		}
	}
	// Retain any bytes read alongside Return without displaying them.
	terminal := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{reader, output}, "")
	_, _ = fmt.Fprint(output, "This replaces the saved Codex login for this profile.\r\nOpenAI bills API usage separately.\r\n")
	key, err = terminal.ReadPassword("OpenAI API key (input hidden, Ctrl+C to cancel): ")
	if err != nil {
		return "", err
	}
	if len(key) == 0 || len(key) > 2048 || strings.IndexFunc(key, func(r rune) bool { return r < '!' || r > '~' }) >= 0 {
		return "", domain.Fail(domain.Invalid, "enter one non-empty OpenAI API key without spaces or control characters")
	}
	return key, nil
}

// Only the native Codex credential store persists this credential. Never
// attach the terminal to the child or capture potentially sensitive output.
func loginWithCodexKey(ctx context.Context, r *resources, manager *provider.Manager, path, key string, output io.Writer) (any, error) {
	loginCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	err := manager.Runner.Run(loginCtx, process.Spec{Path: path, Args: []string{"login", "--with-api-key"},
		Dir: r.config.StateDir, Env: process.Environment(), Stdin: strings.NewReader(key + "\n"),
		Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		return nil, domain.Fail(domain.Prerequisite, "Codex API key login did not complete cleanly. Check provider status before trying again")
	}
	_, _ = fmt.Fprintln(output, "Codex saved the API key. Access and billing have not been tested.")
	publishCatalogBestEffort(ctx, r)
	return map[string]bool{"login_command_finished": true, "authentication_validated": false}, nil
}
