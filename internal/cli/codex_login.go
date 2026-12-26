package cli

import (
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
	io.Writer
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
	terminal := term.NewTerminal(loginTerminal{output, input, ctx}, "")
	if !keyOnly {
		_, _ = fmt.Fprint(output, "Codex login\r\n  1) Sign in with your account (default)\r\n  2) Use an OpenAI API key\r\n")
		choice, err := terminal.ReadPassword("Choose 1 or 2, then press Return: ")
		if err != nil {
			return "", err
		}
		switch strings.TrimSpace(choice) {
		case "", "1":
			return "", nil
		case "2":
		default:
			return "", domain.Fail(domain.Invalid, "select 1 for account sign-in or 2 for an OpenAI API key")
		}
	}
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
