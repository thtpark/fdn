package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/device"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/platform"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/remote"
	"github.com/thtpark/fdn/internal/secure"
	"github.com/thtpark/fdn/internal/upgrade"
)

type additionTarget struct {
	Host          string `json:"host"`
	User          string `json:"user"`
	Name          string `json:"name"`
	Port          int    `json:"port"`
	IdentityFile  string `json:"identity_file,omitempty"`
	ViaFoundation bool   `json:"via_foundation,omitempty"`
}

type agentAddition struct {
	OperationID string                 `json:"operation_id"`
	FounderID   string                 `json:"founder_id"`
	InstanceID  string                 `json:"instance_id"`
	Target      additionTarget         `json:"target"`
	Stage       string                 `json:"stage"`
	Pending     string                 `json:"uncertain_native_stage,omitempty"`
	Directory   string                 `json:"evidence_directory"`
	Home        string                 `json:"target_home,omitempty"`
	UID         int                    `json:"target_uid,omitempty"`
	GID         int                    `json:"target_gid,omitempty"`
	Release     domain.UpgradeRelease  `json:"release"`
	Public      *domain.PublicIdentity `json:"public_request,omitempty"`
	Identity    *domain.AgentIdentity  `json:"identity,omitempty"`
	Installed   bool                   `json:"installed"`
	Enrolled    bool                   `json:"enrolled"`
	Connected   bool                   `json:"connected"`
	Mode        string                 `json:"mode,omitempty"`
	Version     string                 `json:"observed_version,omitempty"`
	Commit      string                 `json:"observed_commit,omitempty"`
}

func (a *app) agentAddition(ctx context.Context, r *resources, args []string) (any, error) {
	if args[0] == "add-status" || args[0] == "add-relay" {
		if err := requireArgs(args, 2); err != nil {
			return nil, err
		}
		saved, err := retainedAgentAddition(ctx, r, args[1])
		if err != nil {
			return nil, err
		}
		if args[0] == "add-status" {
			return saved, nil
		}
		if a.json || !saved.Target.ViaFoundation || saved.Stage == "connected" {
			return nil, domain.Fail(domain.Prerequisite, "raw SSH relay requires an unfinished via-Foundation addition, without --json")
		}
		if err := additionFounder(ctx, r); err != nil {
			return nil, err
		}
		input, ok := a.in.(io.ReadCloser)
		if !ok {
			return nil, domain.Fail(domain.Prerequisite, "raw SSH relay requires closable process stdin")
		}
		conn, err := api.DialAgentAdditionRelay(ctx, r.client, saved.OperationID, saved.Target.Host, saved.Target.Port)
		if err != nil {
			return nil, err
		}
		return nil, remote.Bridge(ctx, conn, additionProxyIO{ReadCloser: input, output: a.out})
	}
	target, err := parseAdditionTarget(args[1:])
	if err != nil {
		return nil, err
	}
	if err := additionFounder(ctx, r); err != nil {
		return nil, err
	}
	input, _, diagnostic, err := a.humanTerminal()
	if err != nil {
		return nil, err
	}
	return a.addAgentWith(ctx, r, target, upgrade.NewCatalog(), process.Native{}, input, diagnostic)
}

func parseAdditionTarget(args []string) (additionTarget, error) {
	var target additionTarget
	flags := flag.NewFlagSet("agent add", flag.ContinueOnError)
	flags.StringVar(&target.Host, "host", "", "new worker's literal IP address")
	flags.StringVar(&target.User, "user", "", "existing non-root installing SSH user")
	flags.StringVar(&target.Name, "name", "", "new Foundation agent name")
	flags.IntVar(&target.Port, "port", 22, "SSH port")
	flags.StringVar(&target.IdentityFile, "identity-file", "", "optional local SSH private-key file; never transferred")
	flags.BoolVar(&target.ViaFoundation, "via-foundation", false, "relay worker SSH through Foundation instead of connecting directly")
	if err := parse(flags, args); err != nil {
		return target, err
	}
	address, err := netip.ParseAddr(target.Host)
	if err != nil || address.IsUnspecified() || address.IsMulticast() || address.Zone() != "" ||
		target.Port < 1 || target.Port > 65535 ||
		!regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9._-]{0,63}$`).MatchString(target.User) || target.User == "root" {
		return target, domain.Fail(domain.Invalid, "provide a literal IP, port 1-65535 and an existing non-root SSH username")
	}
	if _, err := domain.AgentUsername(target.Name); err != nil {
		return target, err
	}
	if target.IdentityFile != "" {
		if !filepath.IsAbs(target.IdentityFile) {
			return target, domain.Fail(domain.Invalid, "SSH identity-file must be absolute")
		}
		if _, err := secure.Read(target.IdentityFile, 1<<20); err != nil {
			return target, err
		}
	}
	return target, nil
}

func additionFounder(ctx context.Context, r *resources) error {
	me, err := api.Call[domain.Agent](ctx, r.client, "GET", "/v1/me", nil)
	if err != nil {
		return err
	}
	if !me.Active || me.Banned || !me.Founder || me.ID != r.client.Credential.AgentID {
		return domain.Fail(domain.Denied, "only active Founder may add a new agent")
	}
	return nil
}

func additionQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func additionSSH(target additionTarget, known string, first bool) []string {
	return additionSSHControl(target, known, "", false, first)
}

func additionSSHControl(target additionTarget, known, controlSocket string, master, first bool) []string {
	check := "yes"
	if first {
		check = "ask"
	}
	controlMaster, controlPath := "no", "none"
	if controlSocket != "" {
		controlPath = controlSocket
		if master {
			controlMaster = "yes"
		}
	}
	args := []string{"-F", "/dev/null", "-T", "-p", strconv.Itoa(target.Port), "-l", target.User,
		"-o", "StrictHostKeyChecking=" + check, "-o", "UserKnownHostsFile=" + known,
		"-o", "GlobalKnownHostsFile=/dev/null", "-o", "UpdateHostKeys=no",
		"-o", "ForwardAgent=no", "-o", "ClearAllForwardings=yes", "-o", "PermitLocalCommand=no",
		"-o", "ControlMaster=" + controlMaster, "-o", "ControlPath=" + controlPath, "-o", "ConnectTimeout=15",
		"-o", "ServerAliveInterval=15", "-o", "ServerAliveCountMax=2"}
	if target.IdentityFile != "" {
		args = append(args, "-o", "IdentitiesOnly=yes", "-i", target.IdentityFile)
	}
	if controlSocket != "" && !master {
		args = append(args, "-o", "BatchMode=yes")
	}
	return append(args, target.Host)
}

func newAdditionControlSocket() (string, string, error) {
	if dir, err := os.MkdirTemp("", "fdn-add-"); err == nil {
		socket := filepath.Join(dir, "s")
		if len(socket)+20 < 104 {
			return dir, socket, nil
		}
		_ = os.RemoveAll(dir)
	}
	dir, err := os.MkdirTemp("/tmp", "fdn-add-")
	if err != nil {
		return "", "", err
	}
	return dir, filepath.Join(dir, "s"), nil
}

func additionNote(diagnostic *os.File, format string, args ...any) {
	if diagnostic == nil {
		return
	}
	_, _ = fmt.Fprintf(diagnostic, format+"\n", args...)
}

func (a *app) addAgentWith(ctx context.Context, r *resources, target additionTarget, catalog upgrade.Catalog, runner process.Runner, input, diagnostic *os.File) (_ any, err error) {
	if err := additionFounder(ctx, r); err != nil {
		return nil, err
	}
	lock, err := secure.Acquire(filepath.Join(r.config.StateDir, "agent-add.lock"))
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, lock.Close()) }()
	key := "agent-add:" + a.operation
	var saved agentAddition
	found, err := r.state.Get(ctx, key, &saved)
	if err != nil {
		return nil, err
	}
	if found && (saved.Target != target || saved.FounderID != r.client.Credential.AgentID) {
		return nil, domain.Fail(domain.Conflict, "addition operation belongs to another exact target or Founder")
	}
	if saved.Pending != "" {
		return nil, domain.Fail(domain.Prerequisite, "native addition outcome is uncertain; inspect agent add-status and retained target evidence with an authorized operator, never blindly rerun installation or key preparation")
	}
	if saved.Stage == "connected" {
		return saved, nil
	}
	if !found {
		directory, err := os.MkdirTemp(r.config.StateDir, "agent-add-")
		if err != nil {
			return nil, err
		}
		saved = agentAddition{OperationID: a.operation, FounderID: r.client.Credential.AgentID,
			Target: target, Stage: "created", Directory: directory}
		if err := r.state.Put(ctx, key, saved); err != nil {
			return nil, err
		}
	}
	proxy := ""
	if target.ViaFoundation {
		if !r.client.IsMessageClient() {
			return nil, domain.Fail(domain.Prerequisite, "via-Foundation addition requires the authenticated native identity transport")
		}
		executable, err := os.Executable()
		if err != nil {
			return nil, err
		}
		configuration, err := filepath.Abs(a.configFile)
		if err != nil {
			return nil, err
		}
		proxy = additionProxyCommand(executable, configuration, a.operation, a.timeout)
	}
	knownHosts := filepath.Join(saved.Directory, "known_hosts")
	_, useMaster := runner.(process.Native)
	var controlDir, controlSocket string
	var closeMaster func() error
	defer func() {
		if closeMaster != nil {
			_ = closeMaster()
		}
		if controlDir != "" {
			_ = os.RemoveAll(controlDir)
		}
	}()
	ensureMaster := func(first bool) error {
		if !useMaster || controlSocket != "" {
			return nil
		}
		dir, socket, err := newAdditionControlSocket()
		if err != nil {
			return err
		}
		controlDir = dir
		firstConnect := first
		if info, statErr := os.Stat(knownHosts); statErr == nil && info.Size() > 0 {
			firstConnect = false
		}
		additionNote(diagnostic, "==> [1/6] Connecting to %s@%s:%d (verify SSH host key and sign in once)...",
			target.User, target.Host, target.Port)
		args := additionSSHControl(target, knownHosts, socket, true, firstConnect)
		authSock := os.Getenv("SSH_AUTH_SOCK")
		if target.IdentityFile == "" && authSock == "" {
			args = append([]string{
				"-o", "IdentitiesOnly=yes", "-o", "IdentityAgent=none",
				"-o", "PubkeyAuthentication=no",
				"-o", "PreferredAuthentications=keyboard-interactive,password",
			}, args...)
		}
		if proxy != "" {
			args = append([]string{"-o", "ProxyCommand=" + proxy, "-o", "ProxyUseFdpass=no"}, args...)
		}
		args = append(args, "/bin/sh -c "+additionQuote("echo fdn-ready && cat >/dev/null"))
		env := process.Environment()
		if authSock != "" {
			env = append(env, "SSH_AUTH_SOCK="+authSock)
		}
		closer, err := process.StartSession(ctx, process.Spec{
			Path: "ssh", Args: args, Stderr: diagnostic, Terminal: input, Env: env,
		}, "fdn-ready\n")
		if err != nil {
			_ = os.RemoveAll(controlDir)
			controlDir = ""
			return domain.Fail(domain.Unavailable, "SSH authentication or host-key verification failed before target changes; check the message above and retry")
		}
		controlSocket, closeMaster = socket, closer
		return nil
	}
	call := func(script string, body io.Reader, first bool) ([]byte, error) {
		if err := additionFounder(ctx, r); err != nil {
			return nil, err
		}
		if err := ensureMaster(first); err != nil {
			return nil, err
		}
		output := process.NewBuffer(domain.MaxBody)
		var args []string
		callTerminal := input
		if controlSocket != "" {
			args = additionSSHControl(target, knownHosts, controlSocket, false, false)
			callTerminal = nil
		} else {
			args = additionSSH(target, knownHosts, first)
		}
		if proxy != "" {
			args = append([]string{"-o", "ProxyCommand=" + proxy, "-o", "ProxyUseFdpass=no"}, args...)
		}
		args = append(args, "/bin/sh -c "+additionQuote(script))
		env := process.Environment()
		if socket := os.Getenv("SSH_AUTH_SOCK"); socket != "" {
			env = append(env, "SSH_AUTH_SOCK="+socket)
		}
		if err := runner.Run(ctx, process.Spec{Path: "ssh", Args: args, Stdin: body,
			Stdout: output, Stderr: diagnostic, Terminal: callTerminal, Env: env}); err != nil {
			return nil, domain.Fail(domain.Unavailable, "SSH addition step failed; inspect the protected terminal and retained operation before continuing")
		}
		return output.Bytes()
	}
	save := func() error { return r.state.Put(ctx, key, saved) }
	// A dispatched native mutation is never automatically repeated after a lost response.
	native := func(stage, script string, body io.Reader) ([]byte, error) {
		saved.Pending = stage
		if err := save(); err != nil {
			return nil, err
		}
		return call(script, body, false)
	}
	if saved.Stage == "created" {
		if err := ensureMaster(true); err != nil {
			return nil, err
		}
		additionNote(diagnostic, "==> [2/6] Inspecting target OS, account, and user service manager...")
		facts, err := call(`set -eu
if [ "$(id -u)" -eq 0 ]; then
  echo "Error: target SSH user must not be root." >&2
  exit 6
fi
if [ ! -d "$HOME" ] || [ -L "$HOME" ]; then
  echo "Error: target HOME ($HOME) must be an existing non-symlink directory." >&2
  exit 6
fi
if [ -e "$HOME/.foundation" ] || [ -L "$HOME/.foundation" ]; then
  echo "Error: $HOME/.foundation already exists on target; clean up any aborted unenrolled directory or inspect the existing installation first." >&2
  exit 6
fi
case "$(uname -s)" in
Linux)
  if ! systemctl --user show-environment >/dev/null 2>&1; then
    echo "Error: Linux user $(id -un) has no active systemd --user manager (enable loginctl enable-linger)." >&2
    exit 6
  fi
  ;;
Darwin)
  if ! launchctl print "gui/$(id -u)" >/dev/null 2>&1; then
    echo "Error: macOS user $(id -un) has no active GUI login domain; sign into the Mac desktop as $(id -un) first." >&2
    exit 6
  fi
  ;;
*)
  echo "Error: unsupported target OS $(uname -s)." >&2
  exit 6
  ;;
esac
printf '%s\n' "$(uname -s)" "$(uname -m)" "$(id -u)" "$(id -g)" "$(id -un)" "$HOME"
`, nil, true)
		if err != nil {
			return nil, err
		}
		if err := saved.setFacts(facts); err != nil {
			return nil, err
		}
		additionNote(diagnostic, "    Verified %s user %s (uid %d, home %s).",
			saved.Release.Platform, target.User, saved.UID, saved.Home)
		authority, err := api.Call[domain.UpgradeContext](ctx, r.client, "GET", "/v1/upgrades/context", nil)
		if err != nil {
			return nil, err
		}
		additionNote(diagnostic, "==> [3/6] Checking published Foundation v%s release (%s)...",
			authority.Version, saved.Release.Platform)
		release, err := catalog.Published(ctx, authority.Version, saved.Release.Platform)
		if err != nil {
			if domain.AsFault(err).Code == domain.Prerequisite {
				return nil, domain.Fail(domain.Prerequisite, fmt.Sprintf(
					"no published GitHub release v%s (%s) exists for running Foundation server %s; publish v%s via a release PR or enroll manually with agent-identity prepare and agent-cli agent register",
					authority.Version, saved.Release.Platform, authority.Version, authority.Version))
			}
			return nil, err
		}
		if release.Commit != authority.Commit {
			return nil, domain.Fail(domain.Denied, "published package source does not match the running Foundation server")
		}
		saved.Release, saved.InstanceID, saved.Stage = release, authority.InstanceID, "inspected"
		if err := save(); err != nil {
			return nil, err
		}
	}
	root := filepath.Join(saved.Home, ".foundation")
	authority, err := api.Call[domain.UpgradeContext](ctx, r.client, "GET", "/v1/upgrades/context", nil)
	if err != nil {
		return nil, err
	}
	if authority.InstanceID != saved.InstanceID || authority.Version != saved.Release.Version || authority.Commit != saved.Release.Commit {
		return nil, domain.Fail(domain.Conflict, "Foundation source or instance changed; retained addition cannot install a different release")
	}
	binary := func(name string) string { return additionQuote(filepath.Join(root, "bin", name)) }
	identityConfig := filepath.Join(root, "config", "identity.json")
	workerConfig := filepath.Join(root, "config", "agent.json")
	identity := binary("agent-identity") + " --config " + additionQuote(identityConfig)
	cli := binary("agent-cli") + " --config " + additionQuote(workerConfig)
	marker := "test \"$(cat " + additionQuote(filepath.Join(root, "addition-operation")) + ")\" = " + additionQuote(a.operation) + "\n"
	if saved.Stage == "inspected" {
		additionNote(diagnostic, "==> [4/6] Downloading, verifying, and installing Foundation v%s into %s...",
			saved.Release.Version, root)
		archive, err := additionArchive(ctx, catalog, saved)
		if err != nil {
			return nil, err
		}
		defer archive.Close()
		script, err := saved.archiveInstallScript(a.operation)
		if err != nil {
			return nil, err
		}
		if _, err := native("installed", script, archive); err != nil {
			return nil, err
		}
		saved.Installed, saved.Pending, saved.Stage = true, "", "installed"
		if err := save(); err != nil {
			return nil, err
		}
	}
	if saved.Stage == "installed" {
		additionNote(diagnostic, "==> [5/6] Preparing fresh device keys and registering %s on Foundation...",
			target.Name)
		data, err := call(binary("agent-cli")+" --version", nil, false)
		if err != nil {
			return nil, err
		}
		var version struct {
			Version string `json:"version"`
			Commit  string `json:"commit"`
			API     int    `json:"api_version"`
			Schema  int    `json:"schema_version"`
		}
		if err := additionData(data, &version); err != nil {
			return nil, err
		}
		if version.Version != saved.Release.Version || version.Commit != saved.Release.Commit ||
			version.API != domain.APIVersion || version.Schema != domain.SchemaVersion {
			return nil, domain.Fail(domain.Denied, "installed target CLI source/version does not match the verified published server release")
		}
		saved.Version, saved.Commit = version.Version, version.Commit
		if err := save(); err != nil {
			return nil, err
		}
		worker := config.DefaultWorker(filepath.Join(root, "state"))
		worker.IdentitySocket = filepath.Join(root, "run", "identity.sock")
		configuration := config.IdentityService{StateDir: filepath.Join(root, "identity"), Socket: worker.IdentitySocket,
			WorkerUID: saved.UID, WorkerGID: saved.GID, Worker: worker}
		configurationScript, err := additionJSON(identityConfig, configuration)
		if err != nil {
			return nil, err
		}
		script := "set -eu\numask 077\n" + marker + "mkdir -m 700 " +
			additionQuote(filepath.Join(root, "config")) + " " + additionQuote(filepath.Join(root, "run")) + "\n" +
			cli + " config init >&2\n" + configurationScript +
			identity + " prepare --name " + additionQuote(target.Name) + " --output " + additionQuote(filepath.Join(root, "public-request.json"))
		data, err = native("prepared", script, nil)
		if err != nil {
			return nil, err
		}
		var public domain.PublicIdentity
		if err := additionData(data, &public); err != nil {
			return nil, err
		}
		if _, _, err := device.Validate(public); err != nil {
			return nil, err
		}
		if public.Name != target.Name {
			return nil, domain.Fail(domain.Denied, "target prepared a different agent name")
		}
		saved.Public, saved.Pending, saved.Stage = &public, "", "prepared"
		if err := save(); err != nil {
			return nil, err
		}
	}
	if saved.Public == nil {
		return nil, domain.Fail(domain.Prerequisite, "addition has no acknowledged signed public request; inspect retained evidence")
	}
	if saved.Identity == nil {
		req := domain.RegisterIdentityRequest{Command: domain.Command{OperationID: "add_" + domain.Hash(a.operation)}, Identity: *saved.Public}
		data, err := a.write(ctx, r, "/v1/identity/register", req, "")
		if err != nil {
			return nil, err
		}
		var identity domain.AgentIdentity
		if err := json.Unmarshal(data, &identity); err != nil {
			return nil, err
		}
		if identity.InstanceID != saved.InstanceID || identity.RequestID != saved.Public.RequestID || identity.AgentID == "" {
			return nil, domain.Fail(domain.Denied, "registration result does not match the retained signed request and Foundation instance")
		}
		saved.Identity, saved.Enrolled, saved.Stage = &identity, true, "registered"
		if err := save(); err != nil {
			return nil, err
		}
	}
	profile, err := api.Call[config.ConnectionProfile](ctx, r.client, "GET", "/local/profile", nil)
	if err != nil {
		return nil, err
	}
	profile.Identity = *saved.Identity
	profile.Identity.OwnerKey, profile.Identity.OwnerGeneration = "", 0
	options, err := saved.serviceOptions()
	if err != nil {
		return nil, err
	}
	profilePath, optionsPath := filepath.Join(root, "public-profile.json"), filepath.Join(root, "services.json")
	if saved.Stage == "registered" {
		additionNote(diagnostic, "==> [6/6] Installing native services and verifying live connection...")
		profileScript, err := additionJSON(profilePath, profile)
		if err != nil {
			return nil, err
		}
		optionsScript, err := additionJSON(optionsPath, options)
		if err != nil {
			return nil, err
		}
		maintenanceScript, err := saved.maintenanceInstallScript(options, identityConfig, workerConfig, optionsPath)
		if err != nil {
			return nil, err
		}
		script := "set -eu\numask 077\n" + marker + profileScript + optionsScript +
			identity + " connect --profile " + additionQuote(profilePath) + " >&2\n" +
			binary("agent-identity") + " service install --input " + additionQuote(optionsPath) + " --apply >&2\n" +
			maintenanceScript +
			"i=0\nuntil " + cli + " --timeout 5 connect >&2; do i=$((i + 1)); test \"$i\" -lt 15; sleep 1; done\n" +
			cli + " doctor"
		data, err := native("activated", script, nil)
		if err != nil {
			return nil, err
		}
		var doctor struct {
			AgentID string `json:"agent_id"`
		}
		if err := additionData(data, &doctor); err != nil {
			return nil, err
		}
		if doctor.AgentID != saved.Identity.AgentID {
			return nil, domain.Fail(domain.Denied, "target's connected identity does not match the registered public request")
		}
		saved.Pending, saved.Stage = "", "activated"
		if err := save(); err != nil {
			return nil, err
		}
	}
	status, err := call("set -eu\n"+marker+binary("agent-identity")+" service status --input "+additionQuote(optionsPath), nil, false)
	if err != nil {
		return nil, err
	}
	var services platform.IdentityServiceStatus
	if err := additionData(status, &services); err != nil {
		return nil, err
	}
	if !services.Identity.Registered || !services.Identity.Running || !services.Worker.Registered || !services.Worker.Running {
		return nil, domain.Fail(domain.Prerequisite, "identity is attached but both native user services are not observed running; inspect the target, do not repeat installation")
	}
	agent, err := api.Call[domain.Agent](ctx, r.client, "GET", api.Path("agents", saved.Identity.AgentID), nil)
	if err != nil {
		return nil, err
	}
	if agent.ID != saved.Identity.AgentID || !agent.Active || agent.Founder || (agent.Mode != "ai" && agent.Mode != "manual") {
		return nil, domain.Fail(domain.Denied, "new worker's current identity or authoritative mode is invalid")
	}
	saved.Mode = agent.Mode
	saved.Connected, saved.Stage = true, "connected"
	if err := save(); err != nil {
		return nil, err
	}
	additionNote(diagnostic, "==> %s (%s) is installed, enrolled, and connected!", target.Name, saved.Identity.AgentID)
	return saved, nil
}

func retainedAgentAddition(ctx context.Context, r *resources, operationID string) (agentAddition, error) {
	var saved agentAddition
	if !domain.ValidOperation(operationID) {
		return saved, domain.Fail(domain.Invalid, "invalid addition operation ID")
	}
	found, err := r.state.Get(ctx, "agent-add:"+operationID, &saved)
	if err != nil {
		return saved, err
	}
	var credential config.Credential
	if err := config.Read(r.config.CredentialFile, &credential); err != nil {
		return saved, err
	}
	if !found {
		return saved, domain.Fail(domain.NotFound, "no retained addition exists for this operation")
	}
	if saved.FounderID != credential.AgentID || saved.OperationID != operationID {
		return saved, domain.Fail(domain.Denied, "addition evidence belongs to another identity or operation")
	}
	return saved, nil
}

func additionProxyCommand(executable, configuration, operationID string, timeout int) string {
	args := []string{executable, "--config", configuration, "--timeout", strconv.Itoa(timeout), "agent", "add-relay", operationID}
	for i := range args {
		// OpenSSH expands percent tokens before the proxy shell parses arguments.
		args[i] = additionQuote(strings.ReplaceAll(args[i], "%", "%%"))
	}
	return strings.Join(args, " ")
}

type additionProxyIO struct {
	io.ReadCloser
	output io.Writer
}

func (p additionProxyIO) Write(data []byte) (int, error) { return p.output.Write(data) }

func (s *agentAddition) setFacts(data []byte) error {
	fields := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(fields) != 6 || fields[4] != s.Target.User || !filepath.IsAbs(fields[5]) ||
		filepath.Clean(fields[5]) != fields[5] || fields[5] == "/" || strings.ContainsAny(fields[5], "\x00\r\t") {
		return domain.Fail(domain.Denied, "SSH target did not prove the expected existing user and canonical HOME")
	}
	uid, uidErr := strconv.Atoi(fields[2])
	gid, gidErr := strconv.Atoi(fields[3])
	if uidErr != nil || gidErr != nil || uid <= 0 || uid > 1<<31-1 || gid < 0 || gid > 1<<31-1 {
		return domain.Fail(domain.Denied, "SSH target must be an existing non-root account")
	}
	platforms := map[string]string{"Linux/x86_64": "linux-amd64", "Linux/aarch64": "linux-arm64",
		"Linux/arm64": "linux-arm64", "Darwin/arm64": "darwin-arm64"}
	platform := platforms[fields[0]+"/"+fields[1]]
	if platform == "" {
		return domain.Fail(domain.Prerequisite, "SSH target has no supported native Foundation package")
	}
	s.Home, s.UID, s.GID, s.Release.Platform = fields[5], uid, gid, platform
	return nil
}

func additionJSON(path string, value any) (string, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	delimiter := "FDN_" + domain.Hash(string(data))
	return "set -C\ncat > " + additionQuote(path) + " <<'" + delimiter + "'\n" + string(data) + "\n" + delimiter + "\nset +C\n", nil
}

func additionData(data []byte, target any) error {
	var reply api.Envelope
	if err := json.Unmarshal(bytes.TrimSpace(data), &reply); err != nil {
		return domain.Fail(domain.Unavailable, "target returned an invalid structured result; preserve the addition operation")
	}
	if !reply.OK || reply.Error != nil {
		if reply.Error != nil {
			return reply.Error
		}
		return domain.Fail(domain.Unavailable, "target did not acknowledge the addition step")
	}
	return json.Unmarshal(reply.Data, target)
}

func (s agentAddition) serviceOptions() (platform.IdentityServiceOptions, error) {
	root := filepath.Join(s.Home, ".foundation")
	osName := strings.SplitN(s.Release.Platform, "-", 2)[0]
	name, err := domain.AgentUsername(s.Target.Name)
	if err != nil {
		return platform.IdentityServiceOptions{}, err
	}
	options := platform.IdentityServiceOptions{OS: osName, Name: name, User: s.Target.User, UID: s.UID, GID: s.GID, Home: s.Home,
		IdentityBinary: filepath.Join(root, "bin", "agent-identity"), WorkerBinary: filepath.Join(root, "bin", "agent-service"),
		IdentityConfig: filepath.Join(root, "config", "identity.json"), WorkerConfig: filepath.Join(root, "config", "agent.json"),
		StateDir: filepath.Join(root, "identity"), WorkerStateDir: filepath.Join(root, "state"), SocketDir: filepath.Join(root, "run")}
	if osName == "darwin" {
		options.IdentityDefinition = filepath.Join(s.Home, "Library", "LaunchAgents", "org.foundation.identity."+name+".plist")
		options.WorkerDefinition = filepath.Join(s.Home, "Library", "LaunchAgents", "org.foundation.runner."+name+".plist")
	} else {
		options.IdentityDefinition = filepath.Join(s.Home, ".config", "systemd", "user", "fdn-identity-"+name+".service")
		options.WorkerDefinition = filepath.Join(s.Home, ".config", "systemd", "user", "fdn-worker-"+name+".service")
	}
	_, err = platform.RenderIdentityServices(options)
	return options, err
}

func (s agentAddition) archiveInstallScript(operationID string) (string, error) {
	if s.Release.Version == "" || s.Release.Platform == "" {
		return "", domain.Fail(domain.Invalid, "addition archive script requires a verified release version and platform")
	}
	root := filepath.Join(s.Home, ".foundation")
	libDir := filepath.Join(root, "lib", "fdn")
	releaseDir := filepath.Join(libDir, fmt.Sprintf("fdn-%s-%s", s.Release.Version, s.Release.Platform))
	currentLink := filepath.Join(libDir, "current")
	binDir := filepath.Join(root, "bin")

	var b strings.Builder
	b.WriteString("set -eu\numask 077\n")
	b.WriteString("mkdir -m 700 " + additionQuote(root) + " " + additionQuote(filepath.Join(root, "lib")) + " " + additionQuote(libDir) + " " + additionQuote(releaseDir) + " " + additionQuote(binDir) + "\n")
	b.WriteString("printf '%s' " + additionQuote(operationID) + " > " + additionQuote(filepath.Join(root, "addition-operation")) + "\n")
	b.WriteString("tar -xzf - -C " + additionQuote(releaseDir) + "\n")
	b.WriteString("chmod 755 " + additionQuote(releaseDir) + " " + additionQuote(filepath.Join(releaseDir, "bin")))
	for _, name := range []string{"agent-cli", "agent-service", "agent-identity", "fdn-service"} {
		b.WriteString(" " + additionQuote(filepath.Join(releaseDir, "bin", name)))
	}
	b.WriteString("\n")
	b.WriteString("find " + additionQuote(filepath.Join(releaseDir, "guide")) + " -type d -exec chmod 755 {} +\n")
	b.WriteString("find " + additionQuote(filepath.Join(releaseDir, "guide")) + " -type f -exec chmod 644 {} +\n")
	if s.Release.BundleSHA256 != "" {
		b.WriteString("printf '%s\\n' " + additionQuote(s.Release.BundleSHA256) + " > " + additionQuote(filepath.Join(releaseDir, "bundle.sha256")) + "\n")
	}
	b.WriteString("ln -s " + additionQuote(releaseDir) + " " + additionQuote(currentLink) + "\n")
	for _, name := range []string{"agent-cli", "agent-service", "agent-identity", "fdn-service"} {
		b.WriteString("ln -s " + additionQuote(filepath.Join(currentLink, "bin", name)) + " " + additionQuote(filepath.Join(binDir, name)) + "\n")
	}
	return b.String(), nil
}

func (s agentAddition) maintenancePolicyAndService(options platform.IdentityServiceOptions, identityConfig, workerConfig, optionsPath string) (upgrade.Policy, platform.Definition, error) {
	if s.Identity == nil || s.Identity.AgentID == "" || s.InstanceID == "" {
		return upgrade.Policy{}, platform.Definition{}, domain.Fail(domain.Invalid, "maintenance receiver requires a registered agent identity and instance")
	}
	root := filepath.Join(s.Home, ".foundation")
	updaterBase := filepath.Join(s.Home, ".foundation-updater")
	updaterDir := filepath.Join(updaterBase, options.Name)
	policyPath := filepath.Join(updaterDir, "policy.json")
	stateDir := filepath.Join(updaterDir, "state")
	definitionPath := filepath.Join(s.Home, ".config", "systemd", "user", "fdn-maintenance-"+options.Name+".service")
	if options.OS == "darwin" {
		definitionPath = filepath.Join(s.Home, "Library", "LaunchAgents", "org.foundation.maintenance."+options.Name+".plist")
	}
	policy := upgrade.Policy{
		Role:           "agent",
		Name:           options.Name,
		InstanceID:     s.InstanceID,
		TargetID:       s.Identity.AgentID,
		CAFile:         filepath.Join(root, "identity", "ca.pem"),
		StateDir:       stateDir,
		Method:         "archive",
		Prefix:         root,
		BinaryDir:      filepath.Join(root, "bin"),
		User:           s.Target.User,
		Home:           s.Home,
		ConfigFile:     workerConfig,
		IdentityConfig: identityConfig,
		ServiceOptions: optionsPath,
		BackupPaths: []string{
			options.IdentityDefinition,
			options.WorkerDefinition,
			filepath.Join(root, "lib", "fdn"),
		},
	}
	definition, err := platform.RenderMaintenanceService(platform.MaintenanceServiceOptions{
		OS:            options.OS,
		Name:          options.Name,
		User:          s.Target.User,
		UID:           s.UID,
		GID:           s.GID,
		Home:          s.Home,
		Prefix:        root,
		ServiceBinary: filepath.Join(root, "bin", "agent-service"),
		PolicyFile:    policyPath,
		StateDir:      stateDir,
		Definition:    definitionPath,
	})
	return policy, definition, err
}

func (s agentAddition) maintenanceInstallScript(options platform.IdentityServiceOptions, identityConfig, workerConfig, optionsPath string) (string, error) {
	policy, definition, err := s.maintenancePolicyAndService(options, identityConfig, workerConfig, optionsPath)
	if err != nil {
		return "", err
	}
	updaterBase := filepath.Join(s.Home, ".foundation-updater")
	updaterDir := filepath.Dir(definitionPathForPolicy(policy))
	policyPath := filepath.Join(updaterDir, "policy.json")
	policyScript, err := additionJSON(policyPath, policy)
	if err != nil {
		return "", err
	}
	defDelimiter := "FDN_MAINT_" + domain.Hash(definition.Content)
	var b strings.Builder
	b.WriteString("mkdir -p -m 700 " + additionQuote(updaterBase) + " " + additionQuote(updaterDir) + " " + additionQuote(policy.StateDir) + "\n")
	b.WriteString(policyScript)
	b.WriteString("set -C\ncat > " + additionQuote(definition.Path) + " <<'" + defDelimiter + "'\n" + definition.Content + "\n" + defDelimiter + "\nset +C\n")
	if options.OS == "darwin" {
		target := "gui/" + strconv.Itoa(s.UID)
		serviceTarget := target + "/org.foundation.maintenance." + options.Name
		b.WriteString("if /bin/launchctl print " + additionQuote(serviceTarget) + " >/dev/null 2>&1; then\n")
		b.WriteString("  /bin/launchctl kickstart " + additionQuote(serviceTarget) + " >&2\n")
		b.WriteString("else\n")
		b.WriteString("  /bin/launchctl bootstrap " + additionQuote(target) + " " + additionQuote(definition.Path) + " >&2\n")
		b.WriteString("fi\n")
	} else {
		runtimeDir := "/run/user/" + strconv.Itoa(s.UID)
		envPrefix := "XDG_RUNTIME_DIR=" + additionQuote(runtimeDir) + " DBUS_SESSION_BUS_ADDRESS=" + additionQuote("unix:path="+runtimeDir+"/bus") + " "
		b.WriteString(envPrefix + "/usr/bin/systemctl --user daemon-reload >&2\n")
		b.WriteString(envPrefix + "/usr/bin/systemctl --user enable --now " + additionQuote(filepath.Base(definition.Path)) + " >&2\n")
	}
	return b.String(), nil
}

func definitionPathForPolicy(policy upgrade.Policy) string {
	return filepath.Join(filepath.Dir(policy.StateDir), "policy.json")
}

func additionArchive(ctx context.Context, catalog upgrade.Catalog, saved agentAddition) (*os.File, error) {
	directory, err := os.MkdirTemp(saved.Directory, "payload-")
	if err != nil {
		return nil, err
	}
	bundle := filepath.Join(directory, "release.zip")
	if err := catalog.Download(ctx, saved.Release, bundle); err != nil {
		return nil, err
	}
	unpacked := filepath.Join(directory, "verified")
	if _, err := upgrade.ExtractBundle(bundle, unpacked, saved.Release); err != nil {
		return nil, err
	}
	archive, err := os.Open(filepath.Join(unpacked, fmt.Sprintf("fdn-%s-%s.tar.gz", saved.Release.Version, saved.Release.Platform)))
	if err != nil {
		return nil, err
	}
	if err := validateAdditionArchive(archive); err != nil {
		archive.Close()
		return nil, err
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		archive.Close()
		return nil, err
	}
	return archive, nil
}

func validateAdditionArchive(source io.Reader) error {
	compressed, err := gzip.NewReader(source)
	if err != nil {
		return err
	}
	defer compressed.Close()
	archive := tar.NewReader(io.LimitReader(compressed, upgrade.MaxBundleBytes+1))
	seen := map[string]bool{}
	required := []string{"bin/agent-cli", "bin/agent-identity", "bin/agent-service", "bin/fdn-service", "guide/MANIFEST.json", "guide/AGENTS.md", "THIRD_PARTY_NOTICES"}
	guide := regexp.MustCompile(`^guide/([a-zA-Z0-9._-]+/)*[a-zA-Z0-9._-]+\.md$`)
	var total int64
	for {
		entry, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		valid := false
		for _, name := range required {
			valid = valid || entry.Name == name
		}
		valid = valid || guide.MatchString(entry.Name)
		total += entry.Size
		if !valid || filepath.Clean(entry.Name) != entry.Name || seen[entry.Name] || entry.Typeflag != tar.TypeReg ||
			entry.Size < 0 || total > upgrade.MaxBundleBytes || entry.Mode&07000 != 0 {
			return domain.Fail(domain.Denied, "native package contains an unsafe, duplicate or unbounded worker payload")
		}
		seen[entry.Name] = true
	}
	for _, name := range required {
		if !seen[name] {
			return domain.Fail(domain.Denied, "native package lacks a required binary or embedded guide")
		}
	}
	return nil
}
