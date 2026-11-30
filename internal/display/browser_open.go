package display

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
)

type BrowserOpenResult struct {
	ScreenID string `json:"screen_id"`
	Display  string `json:"display,omitempty"`
	URL      string `json:"url"`
	PID      int    `json:"pid"`
	Visible  bool   `json:"visible"`
}

func validateBrowserURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if err := domain.CheckText(trimmed, "browser URL", 4096, true); err != nil {
		return "", err
	}
	if strings.ContainsAny(trimmed, " \t\r\n") {
		return "", domain.Fail(domain.Invalid, "browser URL must not contain whitespace or control characters")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", domain.Fail(domain.Invalid, "screen open-url requires an explicit http:// or https:// URL")
	}
	return parsed.String(), nil
}

func selectScreenForBrowser(ctx context.Context, c config.Worker, requestedID string) (available, error) {
	found, err := inventory(ctx, c)
	if len(found) == 0 {
		if err != nil {
			return available{}, err
		}
		return available{}, domain.Fail(domain.Prerequisite, "no ready configured screen is available; inspect agent-cli screen list")
	}
	if requestedID != "" {
		if !config.ValidScreenID(requestedID) {
			return available{}, domain.Fail(domain.Invalid, "invalid screen ID")
		}
		for _, item := range found {
			if item.public.ID == requestedID {
				return item, nil
			}
		}
		return available{}, domain.Fail(domain.NotFound, "requested screen is not currently ready")
	}
	for _, item := range found {
		if item.public.Primary {
			return item, nil
		}
	}
	return found[0], nil
}

func resolveBrowserExecutable(profile config.Screen) (string, bool, error) {
	for _, app := range profile.Applications {
		if app.ID == "browser" && app.Executable != "" {
			path, err := executable(app.Executable)
			if err == nil {
				base := strings.ToLower(filepath.Base(path))
				return path, strings.Contains(base, "firefox"), nil
			}
		}
	}
	for _, candidate := range []string{"chromium", "chromium-browser", "google-chrome", "firefox"} {
		path, err := executable(candidate)
		if err == nil {
			return path, candidate == "firefox", nil
		}
	}
	return "", false, domain.Fail(domain.Prerequisite, "no graphical web browser (chromium, google-chrome, or firefox) is installed on this computer")
}

// OpenBrowserURL launches or navigates a graphical browser window on the
// worker's configured display in a detached OS session so it remains visible on
// VNC after the current coding invocation finishes.
func OpenBrowserURL(ctx context.Context, c config.Worker, screenID, rawURL string) (BrowserOpenResult, error) {
	cleanURL, err := validateBrowserURL(rawURL)
	if err != nil {
		return BrowserOpenResult{}, err
	}
	if !filepath.IsAbs(c.StateDir) {
		return BrowserOpenResult{}, domain.Fail(domain.Invalid, "screen open-url requires the worker's absolute state_dir")
	}
	item, err := selectScreenForBrowser(ctx, c, screenID)
	if err != nil {
		return BrowserOpenResult{}, err
	}
	env, home, err := environment(item.profile)
	if err != nil {
		return BrowserOpenResult{}, err
	}

	if strings.HasPrefix(item.profile.Display, "macos:") {
		openPath, pathErr := executable("/usr/bin/open")
		if pathErr != nil {
			return BrowserOpenResult{}, pathErr
		}
		devNull, openErr := os.OpenFile(os.DevNull, os.O_RDWR, 0)
		if openErr != nil {
			return BrowserOpenResult{}, openErr
		}
		defer devNull.Close()
		cmd := exec.Command(openPath, cleanURL)
		cmd.Dir = home
		cmd.Env = env
		cmd.Stdin, cmd.Stdout, cmd.Stderr = devNull, devNull, devNull
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return BrowserOpenResult{}, domain.Fail(domain.Prerequisite, "macOS open helper failed to launch browser URL")
		}
		pid := cmd.Process.Pid
		_ = cmd.Process.Release()
		return BrowserOpenResult{
			ScreenID: item.public.ID,
			Display:  item.profile.Display,
			URL:      cleanURL,
			PID:      pid,
			Visible:  true,
		}, nil
	}

	browserPath, isFirefox, err := resolveBrowserExecutable(item.profile)
	if err != nil {
		return BrowserOpenResult{}, err
	}
	stateRoot := filepath.Join(filepath.Clean(c.StateDir), "screen-browser", item.public.ID)
	profileDir := filepath.Join(stateRoot, "profile")
	if err := secure.Dir(profileDir); err != nil {
		return BrowserOpenResult{}, err
	}
	pidFile := filepath.Join(stateRoot, "browser.pid")
	if rawPID, readErr := os.ReadFile(pidFile); readErr == nil {
		if oldPID, parseErr := strconv.Atoi(strings.TrimSpace(string(rawPID))); parseErr == nil && oldPID > 1 {
			_ = syscall.Kill(-oldPID, syscall.SIGTERM)
			deadline := time.Now().Add(800 * time.Millisecond)
			for time.Now().Before(deadline) {
				if errorsIsESRCH(syscall.Kill(-oldPID, 0)) {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			_ = syscall.Kill(-oldPID, syscall.SIGKILL)
		}
	}
	// Remove stale Chromium singleton locks left by terminated sessions.
	for _, lockName := range []string{"SingletonLock", "SingletonCookie", "SingletonSocket"} {
		_ = os.Remove(filepath.Join(profileDir, lockName))
	}

	width, height := max(800, item.rect.Width), max(600, item.rect.Height)
	var args []string
	if isFirefox {
		args = []string{"--profile", profileDir, "--new-instance", "--width", strconv.Itoa(width), "--height", strconv.Itoa(height), cleanURL}
	} else {
		args = []string{
			"--user-data-dir=" + profileDir,
			"--no-first-run",
			"--no-default-browser-check",
			"--disable-dev-shm-usage",
			fmt.Sprintf("--window-position=%d,%d", item.rect.X, item.rect.Y),
			fmt.Sprintf("--window-size=%d,%d", width, height),
			"--new-window",
			cleanURL,
		}
	}

	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return BrowserOpenResult{}, err
	}
	defer devNull.Close()

	cmd := exec.Command(browserPath, args...)
	cmd.Dir = home
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = devNull, devNull, devNull
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return BrowserOpenResult{}, domain.Fail(domain.Prerequisite, "graphical browser failed to start on configured screen")
	}
	pid := cmd.Process.Pid
	_ = secure.Write(pidFile, []byte(strconv.Itoa(pid)+"\n"))

	visible := waitAndPlaceBrowserWindow(ctx, item, pid, width, height)
	_ = cmd.Process.Release()
	return BrowserOpenResult{
		ScreenID: item.public.ID,
		Display:  item.profile.Display,
		URL:      cleanURL,
		PID:      pid,
		Visible:  visible,
	}, nil
}

func errorsIsESRCH(err error) bool {
	return err == syscall.ESRCH
}

func waitAndPlaceBrowserWindow(ctx context.Context, item available, pid, width, height int) bool {
	if _, err := executable("xdotool"); err != nil {
		time.Sleep(500 * time.Millisecond)
		return syscall.Kill(pid, 0) == nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && waitCtx.Err() == nil {
		if syscall.Kill(pid, 0) != nil {
			return false
		}
		out, err := runTool(waitCtx, item.profile, "xdotool", "search", "--onlyvisible", "--pid", strconv.Itoa(pid))
		if err != nil || len(strings.Fields(string(out))) == 0 {
			out, err = runTool(waitCtx, item.profile, "xdotool", "search", "--onlyvisible", "--class", "chromium|chrome|firefox|Navigator")
		}
		ids := strings.Fields(string(out))
		if err == nil && len(ids) > 0 {
			winID := ids[len(ids)-1]
			_, _ = runTool(waitCtx, item.profile, "xdotool",
				"windowmove", "--sync", "--", winID, strconv.Itoa(item.rect.X), strconv.Itoa(item.rect.Y),
				"windowsize", "--sync", winID, strconv.Itoa(width), strconv.Itoa(height),
				"windowactivate", winID)
			return true
		}
		time.Sleep(150 * time.Millisecond)
	}
	return syscall.Kill(pid, 0) == nil
}
