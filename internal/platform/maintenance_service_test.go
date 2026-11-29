package platform

import (
	"encoding/xml"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderMaintenanceServiceIsolatesFromWorkerAndIdentityUnits(t *testing.T) {
	for _, osName := range []string{"linux", "darwin"} {
		t.Run(osName, func(t *testing.T) {
			home := "/home/alice"
			def := filepath.Join(home, ".config", "systemd", "user", "fdn-maintenance-macagent.service")
			if osName == "darwin" {
				home = "/Users/alice"
				def = filepath.Join(home, "Library", "LaunchAgents", "org.foundation.maintenance.macagent.plist")
			}
			prefix := filepath.Join(home, ".foundation")
			updater := filepath.Join(home, ".foundation-updater", "macagent")
			o := MaintenanceServiceOptions{
				OS:            osName,
				Name:          "macagent",
				User:          "alice",
				UID:           501,
				GID:           20,
				Home:          home,
				Prefix:        prefix,
				ServiceBinary: filepath.Join(prefix, "bin", "agent-service"),
				PolicyFile:    filepath.Join(updater, "policy.json"),
				StateDir:      filepath.Join(updater, "state"),
				Definition:    def,
			}
			rendered, err := RenderMaintenanceService(o)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(rendered.Path, "fdn-worker-") || strings.Contains(rendered.Path, "fdn-identity-") {
				t.Fatalf("maintenance unit name collided with stopped worker/identity cgroup pattern: %s", rendered.Path)
			}
			if !strings.Contains(rendered.Content, "request-worker") || !strings.Contains(rendered.Content, "policy.json") {
				t.Fatalf("maintenance unit omitted request-worker policy command: %s", rendered.Content)
			}
			if osName == "darwin" {
				decoder := xml.NewDecoder(strings.NewReader(rendered.Content))
				for {
					_, tokErr := decoder.Token()
					if tokErr == io.EOF {
						break
					}
					if tokErr != nil {
						t.Fatal("invalid plist XML:", tokErr)
					}
				}
			}

			overlap := o
			overlap.StateDir = filepath.Join(prefix, "updater-state")
			if _, err := RenderMaintenanceService(overlap); err == nil {
				t.Fatal("expected overlapping maintenance state inside prefix to be rejected")
			}
		})
	}
}
