package platform

import (
	"bytes"
	"encoding/xml"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

// MaintenanceServiceOptions describes an independent user-scoped request-worker
// unit supervised outside the paired identity and runner services it stops.
type MaintenanceServiceOptions struct {
	OS            string `json:"os"`
	Name          string `json:"name"`
	User          string `json:"user"`
	UID           int    `json:"uid"`
	GID           int    `json:"gid"`
	Home          string `json:"home"`
	Prefix        string `json:"prefix"`
	ServiceBinary string `json:"service_binary"`
	PolicyFile    string `json:"policy_file"`
	StateDir      string `json:"state_dir"`
	Definition    string `json:"definition"`
}

func RenderMaintenanceService(o MaintenanceServiceOptions) (Definition, error) {
	if (o.OS != "linux" && o.OS != "darwin") || !username.MatchString(o.Name) || o.User == "" ||
		len(o.User) > 256 || strings.ContainsAny(o.User, "\x00\r\n") || o.UID <= 0 || o.UID > 1<<31-1 || o.GID < 0 || o.GID > 1<<31-1 {
		return Definition{}, domain.Fail(domain.Invalid, "maintenance receiver requires one existing non-root user on Linux or macOS")
	}
	for _, path := range []string{o.Home, o.Prefix, o.ServiceBinary, o.PolicyFile, o.StateDir, o.Definition} {
		if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" || len(path) > 4096 || strings.ContainsAny(path, "\x00\r\n\t") {
			return Definition{}, domain.Fail(domain.Invalid, "maintenance receiver needs clean absolute single-line paths")
		}
	}
	for _, path := range []string{o.Prefix, o.ServiceBinary, o.PolicyFile, o.StateDir, o.Definition} {
		if path == o.Home || !identityPathWithin(o.Home, path) {
			return Definition{}, domain.Fail(domain.Denied, "user maintenance receiver paths must remain inside the installing user's HOME")
		}
	}
	if identityPathWithin(o.Prefix, o.StateDir) || identityPathWithin(o.StateDir, o.Prefix) ||
		o.PolicyFile == o.StateDir || identityPathWithin(o.StateDir, o.PolicyFile) {
		return Definition{}, domain.Fail(domain.Invalid, "maintenance receiver state must remain outside application backup paths and policy file")
	}
	if filepath.Base(o.ServiceBinary) != "agent-service" || o.ServiceBinary != filepath.Join(o.Prefix, "bin", "agent-service") {
		return Definition{}, domain.Fail(domain.Invalid, "maintenance receiver must execute the managed prefix agent-service binary")
	}
	expectedDef := filepath.Join(o.Home, ".config", "systemd", "user", "fdn-maintenance-"+o.Name+".service")
	if o.OS == "darwin" {
		expectedDef = filepath.Join(o.Home, "Library", "LaunchAgents", "org.foundation.maintenance."+o.Name+".plist")
	}
	if o.Definition != expectedDef {
		return Definition{}, domain.Fail(domain.Invalid, "maintenance receiver must use this user's independent native service definition path")
	}

	if o.OS == "linux" {
		quote := func(value string) string { return strconv.Quote(strings.ReplaceAll(value, "%", "%%")) }
		pathEnv := filepath.Dir(o.ServiceBinary) + ":/usr/local/bin:/usr/bin:/bin"
		content := "[Unit]\nDescription=Foundation maintenance receiver " + o.Name + "\n\n[Service]\nType=simple\n" +
			"ExecStart=" + quote(o.ServiceBinary) + " request-worker --policy " + quote(o.PolicyFile) + "\n" +
			"WorkingDirectory=" + strings.ReplaceAll(o.StateDir, "%", "%%") + "\nEnvironment=" + quote("HOME="+o.Home) + "\n" +
			"Environment=" + quote("PATH="+pathEnv) + "\nNoNewPrivileges=true\nUMask=0077\nRestart=always\nRestartSec=5\nTimeoutStopSec=30\nKillMode=control-group\n\n[Install]\nWantedBy=default.target\n"
		return Definition{
			Path:     o.Definition,
			Content:  content,
			Commands: [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", "--now", filepath.Base(o.Definition)}},
		}, nil
	}

	escape := func(value string) string {
		var buffer bytes.Buffer
		_ = xml.EscapeText(&buffer, []byte(value))
		return buffer.String()
	}
	label := "org.foundation.maintenance." + o.Name
	pathEnv := filepath.Dir(o.ServiceBinary) + ":/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
	content := "<?xml version=\"1.0\" encoding=\"UTF-8\"?>\n<!DOCTYPE plist PUBLIC \"-//Apple//DTD PLIST 1.0//EN\" \"http://www.apple.com/DTDs/PropertyList-1.0.dtd\">\n<plist version=\"1.0\"><dict>\n" +
		"<key>Label</key><string>" + escape(label) + "</string>\n" +
		"<key>ProgramArguments</key><array><string>" + escape(o.ServiceBinary) + "</string><string>request-worker</string><string>--policy</string><string>" + escape(o.PolicyFile) + "</string></array>\n" +
		"<key>WorkingDirectory</key><string>" + escape(o.StateDir) + "</string>\n<key>EnvironmentVariables</key><dict><key>HOME</key><string>" + escape(o.Home) +
		"</string><key>PATH</key><string>" + escape(pathEnv) + "</string></dict>\n<key>RunAtLoad</key><true/><key>KeepAlive</key><true/><key>Umask</key><integer>63</integer>\n</dict></plist>\n"
	return Definition{
		Path:     o.Definition,
		Content:  content,
		Commands: [][]string{{"launchctl", "bootstrap", "gui/" + strconv.Itoa(o.UID), o.Definition}},
	}, nil
}
