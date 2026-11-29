package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/device"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/platform"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/upgrade"
)

func TestAgentAdditionRequiresFounderBeforeSSHOrHumanTerminal(t *testing.T) {
	_, file, requests := operationCLIFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("non-Founder reached an addition operation")
		diagnosticsEnvelope(t, w, nil, domain.AsFault(domain.Fail(domain.Denied, "fixture denial")))
	}, false)
	var out bytes.Buffer
	code := RunAgent(context.Background(), []string{"--config", file, "--json", "agent", "add",
		"--host", "192.0.2.10", "--user", "worker", "--name", "NewAgent"}, strings.NewReader(""), &out, io.Discard)
	var envelope api.Envelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if code != domain.ExitCode(domain.Fail(domain.Denied, "")) || envelope.Error == nil || envelope.Error.Code != domain.Denied {
		t.Fatalf("non-Founder addition was not denied: code=%d error=%v", code, envelope.Error)
	}
	for _, request := range requests() {
		if request.path != "/v1/me" {
			t.Errorf("non-Founder reached %s", request.path)
		}
	}
}

func TestAgentAdditionSSHInputPinsAndQuoting(t *testing.T) {
	for _, args := range [][]string{
		{"--host", "host.example", "--user", "worker", "--name", "NewAgent"},
		{"--host", "192.0.2.1", "--user", "root", "--name", "NewAgent"},
		{"--host", "192.0.2.1", "--user", "worker;id", "--name", "NewAgent"},
		{"--host", "192.0.2.1", "--user", "worker", "--name", "NewAgent", "--port", "0"},
		{"--host", "192.0.2.1", "--user", "worker", "--name", "NewAgent", "--identity-file", "relative"},
	} {
		if _, err := parseAdditionTarget(args); err == nil {
			t.Errorf("accepted invalid target %q", args)
		}
	}
	target, err := parseAdditionTarget([]string{"--host", "2001:db8::1", "--user", "existing_user", "--name", "NewAgent"})
	if err != nil {
		t.Fatal(err)
	}
	if target.ViaFoundation {
		t.Fatal("direct SSH is no longer the default")
	}
	relayed, err := parseAdditionTarget([]string{"--host", "2001:db8::1", "--user", "existing_user", "--name", "NewAgent", "--via-foundation"})
	if err != nil || !relayed.ViaFoundation {
		t.Fatal("explicit via-Foundation route was not parsed", relayed, err)
	}
	args := strings.Join(additionSSH(target, "/private/known_hosts", false), " ")
	for _, required := range []string{"StrictHostKeyChecking=yes", "ForwardAgent=no", "ClearAllForwardings=yes", "ControlMaster=no", "PermitLocalCommand=no", "-F /dev/null"} {
		if !strings.Contains(args, required) {
			t.Errorf("missing SSH protection %s", required)
		}
	}
	value := "a'b; $(printf unexpected) \nquoted"
	output, err := exec.Command("/bin/sh", "-c", "printf '%s' "+additionQuote(value)).Output()
	if err != nil || string(output) != value {
		t.Fatal("remote shell literal did not preserve data", err)
	}
}

type additionRunner struct {
	t             *testing.T
	public        domain.PublicIdentity
	agentID       string
	calls         []string
	fail          string
	stopped       bool
	wrongVersion  bool
	viaFoundation bool
}

func (f *additionRunner) Run(_ context.Context, spec process.Spec) error {
	f.t.Helper()
	if spec.Path != "ssh" || !strings.Contains(strings.Join(spec.Args, " "), "StrictHostKeyChecking=yes") {
		f.t.Fatal("addition did not use pinned SSH")
	}
	proxied := strings.Contains(strings.Join(spec.Args, " "), "ProxyCommand=")
	if proxied != f.viaFoundation {
		f.t.Fatal("addition changed its explicit direct/Foundation route")
	}
	command := spec.Args[len(spec.Args)-1]
	stage := ""
	var data any
	switch {
	case strings.Contains(command, "--version"):
		stage = "version"
		version := "0.3.15"
		if f.wrongVersion {
			version = "0.3.14"
		}
		data = map[string]any{"version": version, "commit": strings.Repeat("a", 40), "api_version": domain.APIVersion, "schema_version": domain.SchemaVersion}
	case strings.Contains(command, " prepare --name "):
		stage, data = "prepare", f.public
	case strings.Contains(command, " service install "):
		stage, data = "activate", map[string]string{"agent_id": f.agentID}
	case strings.Contains(command, " service status "):
		stage = "status"
		data = platform.IdentityServiceStatus{Identity: platform.IdentityUnitStatus{Registered: true, Running: true},
			Worker: platform.IdentityUnitStatus{Registered: true, Running: !f.stopped}}
	default:
		f.t.Fatal("unexpected remote addition command")
	}
	for _, forbidden := range []string{"sudo ", "useradd ", "runuser ", "provider login", "work run", "chmod 700 '/home/worker'"} {
		if strings.Contains(command, forbidden) {
			f.t.Errorf("addition performed forbidden native action %s", forbidden)
		}
	}
	f.calls = append(f.calls, stage)
	if stage == f.fail {
		return errors.New("fixture lost native acknowledgement")
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return json.NewEncoder(spec.Stdout).Encode(api.Envelope{OK: true, Data: raw, Warnings: []string{}})
}

func additionFixture(t *testing.T) (*app, *resources, *additionRunner) {
	t.Helper()
	public, _, _, err := device.Generate("NewAgent")
	if err != nil {
		t.Fatal(err)
	}
	instance, commit, agentID := "instance_fixture", strings.Repeat("a", 40), domain.NewID("agent")
	_, file, _ := operationCLIFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/upgrades/context":
			diagnosticsEnvelope(t, w, domain.UpgradeContext{InstanceID: instance, Version: "0.3.15", Commit: commit}, nil)
		case "/v1/identity/register":
			var request domain.RegisterIdentityRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if !reflect.DeepEqual(request.Identity, public) || request.OperationID == "" {
				t.Error("addition changed the signed request or omitted exact replay")
			}
			diagnosticsEnvelope(t, w, domain.AgentIdentity{AgentID: agentID, InstanceID: instance, RequestID: public.RequestID,
				Generation: 1, State: "registered"}, nil)
		case "/local/profile":
			diagnosticsEnvelope(t, w, config.ConnectionProfile{}, nil)
		case "/v1/agents/" + agentID:
			diagnosticsEnvelope(t, w, domain.Agent{ID: agentID, Name: "NewAgent", Active: true, Mode: "ai"}, nil)
		default:
			t.Error("unexpected addition API call", r.URL.Path)
		}
	})
	a := &app{configFile: file, operation: domain.NewID("op"), timeout: 60}
	resources, err := a.load(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resources.close() })
	saved := agentAddition{OperationID: a.operation, FounderID: resources.client.Credential.AgentID,
		InstanceID: instance, Target: additionTarget{Host: "192.0.2.1", Port: 22, User: "worker", Name: "NewAgent"},
		Stage: "installed", Installed: true, Directory: t.TempDir(), Home: "/home/worker", UID: 1001, GID: 1001,
		Release: domain.UpgradeRelease{Version: "0.3.15", Commit: commit, Platform: "linux-amd64"}}
	if err := resources.state.Put(context.Background(), "agent-add:"+a.operation, saved); err != nil {
		t.Fatal(err)
	}
	return a, resources, &additionRunner{t: t, public: public, agentID: agentID}
}

func TestAgentAdditionSignedEnrollmentAndNativeVerification(t *testing.T) {
	a, r, runner := additionFixture(t)
	target := additionTarget{Host: "192.0.2.1", Port: 22, User: "worker", Name: "NewAgent"}
	result, err := a.addAgentWith(context.Background(), r, target, upgrade.NewCatalog(), runner, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	saved := result.(agentAddition)
	if !saved.Installed || !saved.Enrolled || !saved.Connected || saved.Pending != "" || saved.Stage != "connected" {
		t.Fatalf("addition did not verify separate stages: %+v", saved)
	}
	if saved.Mode != "ai" || saved.Version != saved.Release.Version || saved.Commit != saved.Release.Commit {
		t.Fatal("addition did not record actual version/source and authoritative AI mode")
	}
	if !reflect.DeepEqual(runner.calls, []string{"version", "prepare", "activate", "status"}) {
		t.Fatal("unexpected native actions", runner.calls)
	}
	if _, err := a.addAgentWith(context.Background(), r, target, upgrade.NewCatalog(), runner, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(runner.calls) != 4 {
		t.Fatal("acknowledged addition repeated native effects")
	}
	other := target
	other.Host = "192.0.2.2"
	if _, err := a.addAgentWith(context.Background(), r, other, upgrade.NewCatalog(), runner, nil, nil); domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("addition operation accepted a changed target", err)
	}
}

func TestAgentAdditionUncertainNativeStageNeverReruns(t *testing.T) {
	a, r, runner := additionFixture(t)
	runner.fail = "activate"
	target := additionTarget{Host: "192.0.2.1", Port: 22, User: "worker", Name: "NewAgent"}
	if _, err := a.addAgentWith(context.Background(), r, target, upgrade.NewCatalog(), runner, nil, nil); err == nil {
		t.Fatal("lost native acknowledgement was reported as success")
	}
	runner.fail = ""
	if _, err := a.addAgentWith(context.Background(), r, target, upgrade.NewCatalog(), runner, nil, nil); domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("uncertain native mutation was not fenced", err)
	}
	if !reflect.DeepEqual(runner.calls, []string{"version", "prepare", "activate"}) {
		t.Fatal("uncertain activation was repeated", runner.calls)
	}
	var saved agentAddition
	if _, err := r.state.Get(context.Background(), "agent-add:"+a.operation, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Pending != "activated" || !saved.Enrolled || !saved.Installed || saved.Connected {
		t.Fatal("uncertain enrollment evidence was lost")
	}
}

func TestAgentAdditionViaFoundationPreservesRouteAndNativeFences(t *testing.T) {
	a, r, runner := additionFixture(t)
	ctx := context.Background()
	var saved agentAddition
	if _, err := r.state.Get(ctx, "agent-add:"+a.operation, &saved); err != nil {
		t.Fatal(err)
	}
	saved.Target.ViaFoundation = true
	if err := r.state.Put(ctx, "agent-add:"+a.operation, saved); err != nil {
		t.Fatal(err)
	}
	runner.viaFoundation, runner.fail = true, "activate"
	if _, err := a.addAgentWith(ctx, r, saved.Target, upgrade.NewCatalog(), runner, nil, nil); err == nil {
		t.Fatal("uncertain relayed activation was reported as connected")
	}
	runner.fail = ""
	if _, err := a.addAgentWith(ctx, r, saved.Target, upgrade.NewCatalog(), runner, nil, nil); domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("relayed native mutation was automatically retried", err)
	}
	direct := saved.Target
	direct.ViaFoundation = false
	if _, err := a.addAgentWith(ctx, r, direct, upgrade.NewCatalog(), runner, nil, nil); domain.AsFault(err).Code != domain.Conflict {
		t.Fatal("addition replay silently changed to direct SSH", err)
	}
	if !reflect.DeepEqual(runner.calls, []string{"version", "prepare", "activate"}) {
		t.Fatal("via-Foundation addition bypassed the native uncertainty fence", runner.calls)
	}
	retained, err := retainedAgentAddition(ctx, r, a.operation)
	if err != nil || !retained.Target.ViaFoundation || retained.Pending != "activated" || !retained.Enrolled || retained.Connected {
		t.Fatal("retained relayed addition lost its exact route or observed stages", retained, err)
	}
}

func TestAgentAdditionViaFoundationSignedEnrollmentAndNativeVerification(t *testing.T) {
	a, r, runner := additionFixture(t)
	ctx := context.Background()
	var saved agentAddition
	if _, err := r.state.Get(ctx, "agent-add:"+a.operation, &saved); err != nil {
		t.Fatal(err)
	}
	saved.Target.ViaFoundation = true
	if err := r.state.Put(ctx, "agent-add:"+a.operation, saved); err != nil {
		t.Fatal(err)
	}
	runner.viaFoundation = true
	result, err := a.addAgentWith(ctx, r, saved.Target, upgrade.NewCatalog(), runner, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	completed := result.(agentAddition)
	if !completed.Target.ViaFoundation || !completed.Installed || !completed.Enrolled || !completed.Connected ||
		completed.Mode != "ai" || completed.Pending != "" || completed.Stage != "connected" {
		t.Fatal("relayed addition did not verify native services and identity in the normal AI mode", completed)
	}
	if !reflect.DeepEqual(runner.calls, []string{"version", "prepare", "activate", "status"}) {
		t.Fatal("relayed addition bypassed verification or repeated native effects", runner.calls)
	}
}

func TestAgentAdditionRelayHelperRejectsDirectAndCompletedOperationsWithoutStdout(t *testing.T) {
	a, r, _ := additionFixture(t)
	for _, stage := range []string{"installed", "connected"} {
		var saved agentAddition
		if _, err := r.state.Get(context.Background(), "agent-add:"+a.operation, &saved); err != nil {
			t.Fatal(err)
		}
		saved.Stage, saved.Target.ViaFoundation = stage, stage == "connected"
		if err := r.state.Put(context.Background(), "agent-add:"+a.operation, saved); err != nil {
			t.Fatal(err)
		}
		var output, diagnostic bytes.Buffer
		code := RunAgent(context.Background(), []string{"--config", a.configFile, "agent", "add-relay", a.operation},
			io.NopCloser(strings.NewReader("")), &output, &diagnostic)
		if code == 0 || output.Len() != 0 || diagnostic.Len() == 0 {
			t.Fatal("invalid raw SSH helper emitted success or structured stdout", code, output.String(), diagnostic.String())
		}
	}
}

func TestAgentAdditionStoppedServicesAreNotCompletedAndInspectionDoesNotReinstall(t *testing.T) {
	a, r, runner := additionFixture(t)
	runner.stopped = true
	target := additionTarget{Host: "192.0.2.1", Port: 22, User: "worker", Name: "NewAgent"}
	if _, err := a.addAgentWith(context.Background(), r, target, upgrade.NewCatalog(), runner, nil, nil); domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("stopped services were reported as connected", err)
	}
	runner.stopped = false
	if _, err := a.addAgentWith(context.Background(), r, target, upgrade.NewCatalog(), runner, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(runner.calls, []string{"version", "prepare", "activate", "status", "status"}) {
		t.Fatal("read-only verification repeated native installation", runner.calls)
	}

}

func TestAgentAdditionWrongInstalledSourceStopsBeforeKeyPreparation(t *testing.T) {
	a, r, runner := additionFixture(t)
	runner.wrongVersion = true
	target := additionTarget{Host: "192.0.2.1", Port: 22, User: "worker", Name: "NewAgent"}
	if _, err := a.addAgentWith(context.Background(), r, target, upgrade.NewCatalog(), runner, nil, nil); domain.AsFault(err).Code != domain.Denied {
		t.Fatal("different installed source was accepted", err)
	}
	if !reflect.DeepEqual(runner.calls, []string{"version"}) {
		t.Fatal("wrong-source target prepared or registered keys", runner.calls)
	}
}

func TestAgentAdditionArchiveRejectsLinksTraversalDuplicatesAndIncompletePayloads(t *testing.T) {
	required := []string{"bin/agent-cli", "bin/agent-identity", "bin/agent-service", "bin/fdn-service", "guide/MANIFEST.json", "guide/AGENTS.md", "THIRD_PARTY_NOTICES"}
	for _, invalid := range []string{"", "link", "traversal", "duplicate", "missing"} {
		t.Run(invalid, func(t *testing.T) {
			var data bytes.Buffer
			compressed := gzip.NewWriter(&data)
			archive := tar.NewWriter(compressed)
			for index, name := range required {
				if invalid == "missing" && index == 0 {
					continue
				}
				if err := archive.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0755}); err != nil {
					t.Fatal(err)
				}
			}
			extra := &tar.Header{Name: "guide/extra.md", Typeflag: tar.TypeReg, Mode: 0644}
			switch invalid {
			case "link":
				extra.Typeflag, extra.Linkname = tar.TypeSymlink, "/outside"
			case "traversal":
				extra.Name = "guide/../outside.md"
			case "duplicate":
				extra.Name = "bin/agent-cli"
			}
			if err := archive.WriteHeader(extra); err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(archive.Close(), compressed.Close()); err != nil {
				t.Fatal(err)
			}
			err := validateAdditionArchive(bytes.NewReader(data.Bytes()))
			if (invalid == "") != (err == nil) {
				t.Fatal("unexpected archive validation", invalid, err)
			}
		})
	}
}

func TestAgentAdditionJSONUsesLiteralDataAndExclusiveFiles(t *testing.T) {
	directory := t.TempDir()
	path := filepath.Join(directory, "quoted'file.json")
	value := map[string]string{"value": "$(printf not-a-command)\n'quoted'"}
	script, err := additionJSON(path, value)
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("/bin/sh", "-eu", "-c", script).CombinedOutput(); err != nil {
		t.Fatalf("write fixture failed: %s %v", output, err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var actual map[string]string
	if err := json.Unmarshal(data, &actual); err != nil || !reflect.DeepEqual(value, actual) {
		t.Fatal("JSON data was evaluated or changed", err)
	}
	if err := exec.Command("/bin/sh", "-eu", "-c", script).Run(); err == nil {
		t.Fatal("addition overwrote an existing configuration")
	}
	if _, err := additionJSON(path, make(chan int)); err == nil {
		t.Fatal("invalid configuration was not surfaced")
	}
}

func TestAgentAdditionProvisionsManagedArchiveLayoutAndIndependentRequestWorker(t *testing.T) {
	tempHome := t.TempDir()
	saved := agentAddition{
		OperationID: "op_managed_archive_test",
		InstanceID:  "instance_fixture",
		Target:      additionTarget{Host: "192.0.2.10", Port: 22, User: "worker", Name: "MacAgent"},
		Home:        tempHome,
		UID:         1001,
		GID:         1001,
		Release: domain.UpgradeRelease{
			Version:      "0.3.66",
			Commit:       strings.Repeat("a", 40),
			Platform:     "darwin-arm64",
			BundleSHA256: strings.Repeat("b", 64),
		},
		Identity: &domain.AgentIdentity{
			AgentID:    "agent_macagent_fixture",
			InstanceID: "instance_fixture",
			Generation: 1,
		},
	}

	var tarBuf bytes.Buffer
	gz := gzip.NewWriter(&tarBuf)
	tw := tar.NewWriter(gz)
	for _, entry := range []struct {
		name string
		mode int64
		body string
	}{
		{"bin/agent-cli", 0755, "#!/bin/sh\necho cli\n"},
		{"bin/agent-service", 0755, "#!/bin/sh\necho service\n"},
		{"bin/agent-identity", 0755, "#!/bin/sh\necho identity\n"},
		{"bin/fdn-service", 0755, "#!/bin/sh\necho fdn\n"},
		{"guide/MANIFEST.json", 0644, "{}"},
		{"guide/AGENTS.md", 0644, "# Guide\n"},
		{"THIRD_PARTY_NOTICES", 0644, "notices\n"},
	} {
		if err := tw.WriteHeader(&tar.Header{Name: entry.name, Mode: entry.mode, Size: int64(len(entry.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(entry.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}

	installScript, err := saved.archiveInstallScript(saved.OperationID)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("/bin/sh", "-c", installScript)
	cmd.Stdin = bytes.NewReader(tarBuf.Bytes())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("archiveInstallScript failed: %s (%v)", out, err)
	}

	root := filepath.Join(tempHome, ".foundation")
	expectedRelease := filepath.Join(root, "lib", "fdn", "fdn-0.3.66-darwin-arm64")
	currentTarget, err := os.Readlink(filepath.Join(root, "lib", "fdn", "current"))
	if err != nil || currentTarget != expectedRelease {
		t.Fatalf("expected current symlink -> %s, got %q (%v)", expectedRelease, currentTarget, err)
	}
	for _, bin := range []string{"agent-cli", "agent-service", "agent-identity", "fdn-service"} {
		linkTarget, err := os.Readlink(filepath.Join(root, "bin", bin))
		want := filepath.Join(root, "lib", "fdn", "current", "bin", bin)
		if err != nil || linkTarget != want {
			t.Fatalf("expected bin/%s -> %s, got %q (%v)", bin, want, linkTarget, err)
		}
	}

	for _, platformName := range []string{"darwin-arm64", "linux-amd64"} {
		t.Run(platformName, func(t *testing.T) {
			s := saved
			s.Release.Platform = platformName
			opts, err := s.serviceOptions()
			if err != nil {
				t.Fatal(err)
			}
			identityCfg := filepath.Join(s.Home, ".foundation", "config", "identity.json")
			workerCfg := filepath.Join(s.Home, ".foundation", "config", "agent.json")
			optsPath := filepath.Join(s.Home, ".foundation", "services.json")
			policy, def, err := s.maintenancePolicyAndService(opts, identityCfg, workerCfg, optsPath)
			if err != nil {
				t.Fatal(err)
			}
			if policy.Method != "archive" || policy.Prefix != filepath.Join(s.Home, ".foundation") || policy.TargetID != s.Identity.AgentID {
				t.Fatalf("unexpected maintenance policy: %+v", policy)
			}
			script, err := s.maintenanceInstallScript(opts, identityCfg, workerCfg, optsPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(script, "request-worker") || !strings.Contains(def.Content, "request-worker") {
				t.Fatalf("maintenance install script omitted request-worker: %s", script)
			}
		})
	}

	if os.Geteuid() != 0 && (runtime.GOOS == "darwin" || runtime.GOOS == "linux") {
		acct, err := user.Current()
		if err != nil {
			t.Fatal(err)
		}
		uid, _ := strconv.Atoi(acct.Uid)
		gid, _ := strconv.Atoi(acct.Gid)
		realUser := saved
		realUser.Target.User = acct.Username
		realUser.Home = acct.HomeDir
		realUser.UID, realUser.GID = uid, gid
		if runtime.GOOS == "linux" {
			realUser.Release.Platform = "linux-amd64"
		} else {
			realUser.Release.Platform = "darwin-arm64"
		}
		opts, err := realUser.serviceOptions()
		if err != nil {
			t.Fatal(err)
		}
		policy, _, err := realUser.maintenancePolicyAndService(
			opts,
			filepath.Join(acct.HomeDir, ".foundation", "config", "identity.json"),
			filepath.Join(acct.HomeDir, ".foundation", "config", "agent.json"),
			filepath.Join(acct.HomeDir, ".foundation", "services.json"),
		)
		if err != nil {
			t.Fatal(err)
		}
		if err := policy.Validate(); err != nil {
			t.Fatalf("generated maintenance policy failed upgrade.Policy.Validate(): %v", err)
		}
	}
}
