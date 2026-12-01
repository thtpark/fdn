package display

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/config"
)

// DiagnoseStatus returns a concise, non-secret explanation and concrete setup
// steps whenever screen sharing is unavailable or partially unavailable.
func DiagnoseStatus(ctx context.Context, c config.Worker, publishedCount int) string {
	if publishedCount > 0 && len(c.Screens) == publishedCount {
		return ""
	}
	diagCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	if len(c.Screens) == 0 {
		if runtime.GOOS == "darwin" {
			return diagnoseUnconfiguredMac(diagCtx)
		}
		return "No screen profile is configured in agent.json. As the user owning this computer, start a local X11/virtual display and loopback VNC server (for example Xtigervnc :1 -localhost yes -rfbport 5901) and add a verified screens entry to agent.json."
	}

	if err := c.ValidateScreens(); err != nil {
		return "Screen configuration in agent.json is invalid (" + sanitizeScreenDiagnostic(err.Error()) + "). Update the screens entry in agent.json with a valid id, scope, dimensions, local display, and loopback vnc_address."
	}

	var issues []string
	for _, profile := range c.Screens {
		if !profile.VNCVerified || profile.VNCAddress == "" {
			issues = append(issues, fmt.Sprintf("Screen %q has vnc_verified=false or an empty vnc_address in agent.json; verify the loopback VNC backend and set vnc_verified: true.", profile.ID))
			continue
		}
		listening, err := backendListening(diagCtx, profile)
		if err != nil || !listening {
			if runtime.GOOS == "darwin" {
				issues = append(issues, fmt.Sprintf("Screen %q: no VNC server is listening on %s. Enable macOS System Settings → General → Sharing → Screen Sharing → Computer Settings → 'VNC viewers may control screen with password'.", profile.ID, profile.VNCAddress))
			} else {
				issues = append(issues, fmt.Sprintf("Screen %q: no VNC server is listening on %s. Start the user-owned loopback VNC server (such as Xtigervnc) for display %s.", profile.ID, profile.VNCAddress, profile.Display))
			}
			continue
		}
		rect, _, probeErr := probe(diagCtx, profile)
		if probeErr != nil || rect.Width == 0 || rect.Height == 0 {
			if runtime.GOOS == "darwin" {
				if !macConsoleSessionOwned(diagCtx, profile) {
					issues = append(issues, fmt.Sprintf("Screen %q (%s): this Mac has no active logged-in GUI console session for the agent's user account (logged out at loginwindow or switched to another macOS user).", profile.ID, profile.Display))
				} else {
					actualDesc := "no matching online NSScreen"
					if data, runErr := runTool(diagCtx, profile, "/usr/bin/osascript", "-l", "JavaScript", "-e", macInventoryScript); runErr == nil {
						var monitors []macMonitor
						if json.Unmarshal(data, &monitors) == nil && len(monitors) > 0 {
							var labels []string
							for _, m := range monitors {
								labels = append(labels, fmt.Sprintf("macos:%s (%dx%d)", m.ID, m.PixelWidth, m.PixelHeight))
							}
							actualDesc = "detected " + strings.Join(labels, ", ")
						}
					}
					issues = append(issues, fmt.Sprintf("Screen %q (%s): configured %dx%d in agent.json does not match %s.", profile.ID, profile.Display, profile.Width, profile.Height, actualDesc))
				}
			} else {
				issues = append(issues, fmt.Sprintf("Screen %q (%s): X11 display was unreachable or dimensions differed from configured %dx%d; check DISPLAY/xauthority and xrandr.", profile.ID, profile.Display, profile.Width, profile.Height))
			}
		}
	}
	if len(issues) == 0 {
		return ""
	}
	return strings.Join(issues, " ")
}

func diagnoseUnconfiguredMac(ctx context.Context) string {
	probeProfile := config.Screen{Display: "macos:1", VNCAddress: "127.0.0.1:5900"}
	if !macConsoleSessionOwned(ctx, probeProfile) {
		return "No screen profile is configured in agent.json, and this user account does not currently own the logged-in macOS GUI console. Log into the Mac desktop as this user, enable Screen Sharing (port 5900 with VNC password), and add a screens entry to agent.json."
	}
	vncListening, _ := backendListening(ctx, probeProfile)
	var monitors []macMonitor
	if data, runErr := runTool(ctx, probeProfile, "/usr/bin/osascript", "-l", "JavaScript", "-e", macInventoryScript); runErr == nil {
		_ = json.Unmarshal(data, &monitors)
	}
	displayHint := `"display":"macos:1","width":1440,"height":900`
	detectedDesc := "no active NSScreen reported"
	if len(monitors) > 0 {
		m := monitors[0]
		for _, candidate := range monitors {
			if candidate.Primary {
				m = candidate
				break
			}
		}
		displayHint = fmt.Sprintf(`"display":"macos:%s","width":%d,"height":%d`, m.ID, m.PixelWidth, m.PixelHeight)
		detectedDesc = fmt.Sprintf("detected online display macos:%s (%dx%d)", m.ID, m.PixelWidth, m.PixelHeight)
	}
	vncDesc := "macOS Screen Sharing is NOT listening on 127.0.0.1:5900 (enable System Settings → General → Sharing → Screen Sharing → Computer Settings → 'VNC viewers may control screen with password')"
	if vncListening {
		vncDesc = "macOS Screen Sharing is listening on 127.0.0.1:5900 (ensure VNC password access is enabled in Screen Sharing → Computer Settings)"
	}
	return fmt.Sprintf("No screen is configured in agent.json (%s; %s). Add a screens entry to agent.json — e.g. {\"id\":\"mac-main\",\"name\":\"Mac display\",\"scope\":\"screen\",%s,\"primary\":true,\"vnc_address\":\"127.0.0.1:5900\",\"vnc_verified\":true} — and restart agent-service.", detectedDesc, vncDesc, displayHint)
}

func sanitizeScreenDiagnostic(msg string) string {
	if idx := strings.IndexAny(msg, "/\\"); idx >= 0 {
		return "invalid screen field or private file path"
	}
	if len(msg) > 240 {
		return msg[:240]
	}
	return msg
}
