//go:build e2e

package e2e_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/thtpark/fdn/internal/config"
)

func TestNativeProviderLoginShowsSupportedDeviceFlowOnHumanTTY(t *testing.T) {
	for _, item := range []struct{ name, flag string }{{"codex", "--device-auth"}, {"copilot", "--device-code"}} {
		t.Run(item.name, func(t *testing.T) {
			l := newLab(t, item.name)
			path := filepath.Join(filepath.Dir(l.worker.configFile), "device-login-fixture")
			script := "#!/bin/sh\ncase \"$*\" in *--help*) printf '%s\\n' 'Options: " + item.flag + "'; exit 0;; esac\ncase \"$*\" in *'login " + item.flag + "'*) ;; *) exit 92;; esac\nprintf 'PUBLIC_LOGIN_SCREEN https://example.invalid/device\\n'\n"
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			c := l.worker.config
			c.ProviderPaths = map[string]string{item.name: path}
			if err := config.Write(l.worker.configFile, c); err != nil {
				t.Fatal(err)
			}
			command := exec.Command(filepath.Join(binaries, "agent-cli"), "--config", l.worker.configFile, "provider", "login", "--provider", item.name)
			command.Env = isolatedEnvironment([]string{"--config", l.worker.configFile})
			terminal, err := pty.Start(command)
			if err != nil {
				t.Fatal(err)
			}
			defer terminal.Close()
			var captured bytes.Buffer
			readDone := make(chan struct{})
			go func() { io.Copy(&captured, terminal); close(readDone) }()
			done := make(chan error, 1)
			go func() { done <- command.Wait() }()
			select {
			case err := <-done:
				select {
				case <-readDone:
				case <-time.After(time.Second):
					terminal.Close()
					<-readDone
				}
				if err != nil || !strings.Contains(captured.String(), "PUBLIC_LOGIN_SCREEN https://example.invalid/device") {
					t.Fatal("human-visible device sign-in was suppressed or wrong flags were used", captured.String(), err)
				}
			case <-time.After(8 * time.Second):
				command.Process.Kill()
				<-done
				terminal.Close()
				<-readDone
				t.Fatal("synthetic device sign-in did not finish")
			}
		})
	}
}

// Exercise the real CLI and a private pseudo-terminal, with a synthetic
// provider that deliberately repeats what it received on both streams.
func TestCodexProtectedAPIKeyLogin(t *testing.T) {
	const fixtureKey = "synthetic-test-credential-9381"
	for _, tc := range []struct {
		name                string
		keyOnly             bool
		choice, input, want string
		success             bool
	}{
		{"account", false, "\r", "", "DEVICE_LOGIN", true},
		{"account-digit", false, "1\r", "", "DEVICE_LOGIN", true},
		{"menu", false, "2\r", fixtureKey + "\r", "Codex saved the API key", true},
		{"correct", false, "1\x7f2\r", fixtureKey + "\r", "Codex saved the API key", true},
		{"menu-cancel", false, "2\x03", "", "cancelled before credential submission", false},
		{"invalid-choice", false, "12\r", "", "select 1", false},
		{"pasted", false, "2\r\n" + fixtureKey + "\r", "", "Codex saved the API key", true},
		{"direct", true, "", fixtureKey + "\r", "Codex saved the API key", true},
		{"failure", true, "", fixtureKey + "\r", "did not complete cleanly", false},
		{"unsupported", true, "", "", "does not advertise", false},
		{"empty", true, "", "\r", "non-empty", false},
		{"invalid", true, "", "invalid key\r", "non-empty", false},
		{"cancel", true, "", "\x03", "cancelled before credential submission", false},
		{"misplaced", false, fixtureKey + "\r", "", "select 1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(root, "worker.json")
			c := config.DefaultWorker(filepath.Join(root, "state"))
			path := filepath.Join(root, "codex")
			c.ProviderPaths = map[string]string{"codex": path}
			if err := config.Write(file, c); err != nil {
				t.Fatal(err)
			}
			script := `#!/bin/sh
set -eu
case "$*" in
"login --help") echo '  --device-auth'
 if [ "$USER" != unsupported ]; then echo '  --with-api-key'; fi
 exit 0;;
"login --device-auth") echo DEVICE_LOGIN; exit 0;;
"login --with-api-key") ;;
*) exit 17;;
esac
[ "$#" = 2 ] && [ ! -t 0 ] || exit 18
[ -z "${OPENAI_API_KEY+x}${CODEX_API_KEY+x}" ] || exit 19
[ "$CODEX_HOME" = "$HOME/selected-profile" ] || exit 20
IFS= read -r key
printf '%s' "$key"
printf '%s' "$key" >&2
[ "$key" = "` + fixtureKey + `" ] || exit 21
[ "$USER" != failure ] || exit 22
printf saved > "$HOME/receipt"
`
			if err := os.WriteFile(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			args := []string{"--config", file, "provider", "login", "--provider", "codex"}
			if tc.keyOnly {
				args = append(args, "--openai-api-key")
			}
			cmd := exec.CommandContext(ctx, filepath.Join(binaries, "agent-cli"), args...)
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "USER=" + tc.name, "CODEX_HOME=" + filepath.Join(root, "selected-profile"), "OPENAI_API_KEY=forbidden", "CODEX_API_KEY=forbidden"}
			tty, err := pty.Start(cmd)
			if err != nil {
				t.Fatal(err)
			}
			defer tty.Close()
			var transcript lockedBuffer
			readDone := make(chan struct{})
			go func() { _, _ = io.Copy(&transcript, tty); close(readDone) }()
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			send := func(prompt, line string) {
				t.Helper()
				for !strings.Contains(transcript.String(), prompt) {
					select {
					case <-readDone:
						t.Fatal("terminal closed before expected prompt", prompt)
					case <-ctx.Done():
						t.Fatal("timeout waiting for prompt", prompt)
					case <-time.After(10 * time.Millisecond):
					}
				}
				if _, err := io.WriteString(tty, line); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.name {
			case "account-digit", "menu", "correct", "menu-cancel":
				// The selected method must be visible before the human hits Return.
				send("Choose 1 or 2", tc.choice[:1])
				label := "1 (ChatGPT)"
				if tc.choice[0] == '2' {
					label = "2 (OpenAI API key)"
				}
				if tc.name == "correct" {
					send(label, "\x7f2")
					label = "2 (OpenAI API key)"
				}
				send(label, tc.choice[len(tc.choice)-1:])
			default:
				if tc.choice != "" {
					send("Choose 1 or 2", tc.choice)
				}
			}
			if tc.input != "" {
				send("OpenAI API key (input hidden", tc.input)
			}
			err = <-done
			select {
			case <-readDone:
			case <-time.After(time.Second):
				tty.Close()
				<-readDone
			}
			out := transcript.String()
			if strings.Contains(out, fixtureKey) || strings.Contains(out, "invalid key") || strings.Contains(out, "forbidden") {
				t.Fatal("credential echoed to protected UI or command output")
			}
			if ctx.Err() != nil || (err == nil) != tc.success || !strings.Contains(out, tc.want) || strings.Contains(out, "authentication_validated\":true") {
				t.Fatalf("unexpected login result %v %s", err, out)
			}
			_, savedErr := os.Stat(filepath.Join(root, "receipt"))
			if (savedErr == nil) != (tc.success && tc.want == "Codex saved the API key") {
				t.Fatal("unexpected native key save")
			}
		})
	}
}
