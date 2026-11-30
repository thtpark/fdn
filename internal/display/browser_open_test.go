package display

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/thtpark/fdn/internal/config"
)

func TestOpenBrowserURLDetachesWindowOnConfiguredDisplayAndNormalizesMacRFB889(t *testing.T) {
	f := screenFixtureFor(t)
	ctx := context.Background()

	// Invalid schemes or whitespace must fail closed.
	for _, bad := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "https://example.com with spaces"} {
		if _, err := OpenBrowserURL(ctx, f.config, "right", bad); err == nil {
			t.Fatalf("expected invalid URL %q to be rejected", bad)
		}
	}

	writeHelper(t, filepath.Join(f.bin, "xdotool"), `case "$1" in
search) printf '404\n';;
windowmove) exit 0;;
*) exit 0;;
esac
`)

	res, err := OpenBrowserURL(ctx, f.config, "right", "https://upwork.com")
	if err != nil {
		t.Fatalf("OpenBrowserURL failed: %v", err)
	}
	t.Cleanup(func() {
		if res.PID > 1 {
			_ = syscall.Kill(-res.PID, syscall.SIGKILL)
		}
	})
	if res.ScreenID != "right" || res.URL != "https://upwork.com" || res.PID <= 1 || !res.Visible {
		t.Fatalf("unexpected BrowserOpenResult: %+v", res)
	}
	if syscall.Kill(res.PID, 0) != nil {
		t.Fatalf("expected detached browser process %d to remain alive", res.PID)
	}
	envData, err := os.ReadFile(filepath.Join(f.home, "app.env"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(envData), "DISPLAY=:41.0") {
		t.Fatalf("expected DISPLAY=:41.0 in browser environment, got:\n%s", string(envData))
	}
	argsData, err := os.ReadFile(filepath.Join(f.home, "app.args"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(argsData), "https://upwork.com") || !strings.Contains(string(argsData), "--window-size=1280,720") {
		t.Fatalf("expected URL and screen window size in browser args, got:\n%s", string(argsData))
	}

	// Verify Apple screensharingd RFB 003.889 banner is normalized to RFB 003.008 on Open.
	macVNC := rfb(t, "RFB 003.889\n")
	f.config.Screens[0].VNCAddress = macVNC.address
	endpoint, err := Open(ctx, f.config, validSession("left"))
	if err != nil {
		t.Fatalf("Open with RFB 003.889 failed: %v", err)
	}
	defer endpoint.Close()
	banner := make([]byte, 12)
	if _, err := io.ReadFull(endpoint, banner); err != nil {
		t.Fatal(err)
	}
	if string(banner) != "RFB 003.008\n" {
		t.Fatalf("expected RFB 003.889 to normalize to RFB 003.008, got %q", string(banner))
	}

	// Verify DiagnoseStatus produces actionable non-secret explanations when unconfigured.
	unconfigured := config.DefaultWorker(f.config.StateDir)
	diag := DiagnoseStatus(ctx, unconfigured, 0)
	if !strings.Contains(diag, "No screen") || !strings.Contains(diag, "agent.json") {
		t.Fatalf("expected actionable unconfigured diagnostic, got %q", diag)
	}
}
