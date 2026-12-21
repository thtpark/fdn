package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	guidance "github.com/thtpark/fdn"
	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/apitest"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
)

func invoke(t *testing.T, role string, args []string, input any) (api.Envelope, int) {
	t.Helper()
	var in, out, diagnostic bytes.Buffer
	if input != nil {
		if err := json.NewEncoder(&in).Encode(input); err != nil {
			t.Fatal(err)
		}
	}
	code := run(context.Background(), role, args, &in, &out, &diagnostic)
	var envelope api.Envelope
	if err := json.Unmarshal(out.Bytes(), &envelope); err != nil {
		t.Fatal(out.String(), err)
	}
	return envelope, code
}

func TestRequeueVerificationRequiresInspectedRevisionBeforeTransport(t *testing.T) {
	a := app{operation: domain.NewID("op"), in: strings.NewReader(`{
		"kind":"requeue-verification","reason":"Verified no external writes.",
		"run_id":"run_fixture","project_epoch":2,"spec_generation":1,
		"result_generation":1,"external_effects_inspected":true
	}`)}
	_, err := a.taskCommand(context.Background(), nil, []string{"change", domain.NewID("task"), "--input", "-"})
	if err == nil || domain.AsFault(err).Code != domain.Invalid || !strings.Contains(err.Error(), "expected_revision") {
		t.Fatalf("requeue must reject missing expected_revision before fetching a newer revision: %v", err)
	}
}

func TestEveryCLILeafHasOfflineHelp(t *testing.T) {
	for _, role := range []string{"agent", "foundation", "service"} {
		for _, command := range commands(role) {
			t.Run(role+"/"+command, func(t *testing.T) {
				args := append(strings.Fields(command), "--help")
				envelope, code := invoke(t, role, args, nil)
				if code != 0 || !envelope.OK {
					t.Fatal(command, envelope.Error)
				}
			})
		}
		for _, args := range [][]string{{"--version"}, {"--help"}, {"help"}} {
			if envelope, code := invoke(t, role, args, nil); code != 0 || !envelope.OK {
				t.Fatal(args, envelope.Error)
			}
		}
	}
	for _, args := range [][]string{{"--timeout", "0", "status"}, {"--operation-id", "../bad", "status"}, {"unknown", "--help"}, {"--bad-flag"}} {
		if envelope, code := invoke(t, "agent", args, nil); code != 2 || envelope.OK {
			t.Fatal(args, code)
		}
	}
}

func TestOfflineCLIUsesPrivatePersistentState(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	t.Setenv("HOME", filepath.Join(root, "home"))
	configFile := filepath.Join(root, "config", "agent.json")
	base := []string{"--config", configFile}
	call := func(args []string, input any) api.Envelope {
		t.Helper()
		envelope, code := invoke(t, "agent", append(append([]string{}, base...), args...), input)
		if code != 0 || !envelope.OK {
			t.Fatalf("%v: %v (%d)", args, envelope.Error, code)
		}

		return envelope
	}
	call([]string{"config", "init", "--state", filepath.Join(root, "state")}, nil)
	call([]string{"config", "show"}, nil)
	call([]string{"config", "set", "--input", "-"}, map[string]any{"poll_seconds": 2, "automatic_provider_updates": false})
	if envelope, code := invoke(t, "agent", append(append([]string{}, base...), "mode", "set", "manual"), nil); code != 6 || envelope.OK {
		t.Fatal("offline local command changed protected automation mode")
	}
	call([]string{"mode", "show"}, nil)
	call([]string{"preferences", "set", "--input", "-"}, map[string]string{"provider": "copilot", "model": "fixture-model"})
	call([]string{"preferences", "show"}, nil)
	call([]string{"inventory", "refresh"}, nil)
	call([]string{"inventory", "show"}, nil)
	for revision := int64(0); revision < 4; revision++ {
		call([]string{"knowledge", "put", "--input", "-"}, local.KnowledgeChange{Kind: "skill", Name: "test", Content: "private offline content", ExpectedRevision: revision, Selected: true})
	}
	call([]string{"knowledge", "list"}, nil)
	call([]string{"knowledge", "show", "skill:test"}, nil)
	history := call([]string{"knowledge", "history", "skill:test"}, nil)
	var records []local.Knowledge
	if err := json.Unmarshal(history.Data, &records); err != nil || len(records) != 3 {
		t.Fatal(len(records), err)
	}
	call([]string{"work", "prompt"}, nil)
	call([]string{"work", "status"}, nil)
	call([]string{"service", "status"}, nil)
	envelope, code := invoke(t, "agent", append(base, "provider", "login"), nil)
	if code != 6 || envelope.OK {
		t.Fatal("protected login opened without human terminal", code)
	}
	envelope, code = invoke(t, "agent", append(base, "config", "init", "--state", filepath.Join(root, "state")), nil)
	if code != 5 || envelope.OK {
		t.Fatal("configuration reset existing state", code)
	}
}

func TestWorkspaceTimeoutCLI(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", filepath.Join(root, "home"))
	configFile := filepath.Join(root, "config", "agent.json")
	call := func(wantCode int, args ...string) json.RawMessage {
		t.Helper()
		env, code := invoke(t, "agent", append([]string{"--config", configFile}, args...), nil)
		if code != wantCode || env.OK != (wantCode == 0) {
			t.Fatalf("%v: code %d, error %v", args, code, env.Error)
		}
		return env.Data
	}
	call(0, "config", "init", "--state", filepath.Join(root, "state"))
	path := t.TempDir()
	if err := os.Chmod(path, 0700); err != nil {
		t.Fatal(err)
	}
	bind := func(seconds string) local.Binding {
		t.Helper()
		var b local.Binding
		data := call(0, "workspace", "bind", "--path", path, "--allow-tools", "--timeout", seconds)
		if err := json.Unmarshal(data, &b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := bind("900")
	if bind("3600") != b {
		t.Fatal("rebinding silently changed the timeout")
	}
	call(2, "workspace", "timeout", b.Ref, "--seconds", "3600")
	call(2, "workspace", "timeout", b.Ref, "--expected-seconds", "900", "--seconds", "86401")
	call(0, "workspace", "timeout", b.Ref, "--expected-seconds", "900", "--seconds", "3600")
	call(5, "workspace", "timeout", b.Ref, "--expected-seconds", "900", "--seconds", "1200")
	b.TimeoutSeconds = 3600
	if got := bind("900"); got != b {
		t.Fatalf("unexpected binding after timeout change: %+v", got)
	}
}

func TestGuideCommandsNeedNoConfigurationNetworkOrEnrollment(t *testing.T) {
	home := filepath.Join(t.TempDir(), "home")
	t.Setenv("HOME", home)
	configFile := filepath.Join(home, "missing", "agent.json")
	for _, role := range []string{"agent", "foundation", "service"} {
		for _, args := range [][]string{{"guide", "list"}, {"guide", "show", "COMMANDS.md"}, {"guide", "show", ".agents/skills/foundation-work/SKILL.md"}} {
			envelope, code := invoke(t, role, append([]string{"--config", configFile}, args...), nil)
			if code != 0 || !envelope.OK {
				t.Fatal("offline guide failed", role, args, envelope.Error)
			}
		}
		envelope, code := invoke(t, role, []string{"guide", "install", "--home", home}, nil)
		if code != 0 || !envelope.OK {
			t.Fatal("own-account guide installation failed", role, envelope.Error)
		}
		for _, invalid := range [][]string{{"guide", "show", "../credential.json"}, {"guide", "show", "/etc/passwd"}, {"guide", "show", "."}} {
			if envelope, code := invoke(t, role, invalid, nil); code != 3 || envelope.OK {
				t.Fatal("guide read accepted a non-catalog file", role, invalid, code)
			}
		}
	}
	if _, err := os.Stat(configFile); !os.IsNotExist(err) {
		t.Fatal("offline guide created an application configuration")
	}
	envelope, code := invoke(t, "agent", []string{"--config", configFile, "work", "prompt"}, nil)
	if code != 0 || !envelope.OK {
		t.Fatal("shared prompt requires initialization", envelope.Error)
	}
	var prompt struct {
		Prompt string `json:"prompt"`
	}
	if err := json.Unmarshal(envelope.Data, &prompt); err != nil || !strings.Contains(prompt.Prompt, "FDN_OPERATING_GUIDANCE") || !strings.Contains(prompt.Prompt, "name: foundation-work") {
		t.Fatal("manual prompt omitted operating guidance", err)
	}
	catalog, err := guidance.Catalog()
	if err != nil || len(catalog.Skills) != 8 {
		t.Fatal("wrong skill catalog", err)
	}
}

func TestBinaryWorkerCommandsNeverEmitJSONToStdoutWhenTransportFails(t *testing.T) {
	root, err := os.MkdirTemp(".", ".bin-worker-cli-")
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Setenv("HOME", filepath.Join(root, "home"))
	worker := config.DefaultWorker(filepath.Join(root, "state"))
	worker.IdentitySocket = filepath.Join(root, "i.sock")
	configFile := filepath.Join(root, "config", "agent.json")
	if err := config.Write(configFile, worker); err != nil {
		t.Fatal(err)
	}
	if err := config.Write(worker.CredentialFile, config.Credential{AgentID: "agent_0123456789abcdef0123456789abcdef"}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", worker.IdentitySocket)
	if err != nil {
		t.Fatal(err)
	}
	server := &apitest.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(api.Envelope{
			OK:       false,
			Error:    domain.Fail(domain.Denied, "identity owner authority was withdrawn or expired"),
			Warnings: []string{},
		})
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.Close(); <-done })

	for _, cmd := range []string{"message-worker", "software-mailbox", "upgrade-lease"} {
		var in, out, diag bytes.Buffer
		code := run(context.Background(), "agent", []string{"--config", configFile, cmd}, &in, &out, &diag)
		if code == 0 {
			t.Fatalf("expected non-zero exit code for %s when transport denied", cmd)
		}
		if out.Len() != 0 {
			t.Fatalf("%s wrote JSON/bytes to binary protobuf stdout on transport failure: %q", cmd, out.String())
		}
		if !strings.Contains(diag.String(), "permission-denied") {
			t.Fatalf("%s omitted stderr diagnostic: %q", cmd, diag.String())
		}
	}
}

func TestTaskAssignAndApproveWarnWhenAssigneeIsOfflineOrPaused(t *testing.T) {
	root, err := os.MkdirTemp(".", ".task-warn-cli-")
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.Abs(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	t.Setenv("HOME", filepath.Join(root, "home"))
	founderID := "agent_424ae33d8b9b5bfa1c15977bef5465fe"
	offlineID := "agent_1d6b15bcbd87b7b3953bc81598f1c35c"
	taskID := "task_c8ce27465b80b5f1857fef74c19f5a17"

	worker := config.DefaultWorker(filepath.Join(root, "state"))
	worker.IdentitySocket = filepath.Join(root, "i.sock")
	configFile := filepath.Join(root, "config", "agent.json")
	if err := config.Write(configFile, worker); err != nil {
		t.Fatal(err)
	}
	if err := config.Write(worker.CredentialFile, config.Credential{AgentID: founderID}); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("unix", worker.IdentitySocket)
	if err != nil {
		t.Fatal(err)
	}
	server := &apitest.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		writeOK := func(v any) {
			raw, _ := json.Marshal(v)
			_ = json.NewEncoder(w).Encode(api.Envelope{OK: true, Data: raw, Warnings: []string{}})
		}
		switch r.URL.Path {
		case "/v1/me":
			writeOK(domain.Agent{ID: founderID, Name: "Founder", Founder: true, Active: true, Mode: "manual"})
		case "/v1/tasks/" + taskID:
			writeOK(domain.Task{ID: taskID, Title: "Website", Status: domain.Todo, Revision: 2, AssigneeID: offlineID})
		case "/v1/tasks/" + taskID + "/change":
			writeOK(domain.Task{ID: taskID, Title: "Website", Status: domain.Todo, Revision: 3, AssigneeID: offlineID})
		case "/v1/agents/" + offlineID:
			writeOK(domain.Agent{
				ID: offlineID, Name: "Agent2", Founder: false, Active: true, Mode: "manual",
				Status: &domain.AgentTextStatus{Text: "Paused", State: "paused", Stale: true},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	t.Cleanup(func() { server.Close(); <-done })

	env, code := invoke(t, "agent", []string{"--config", configFile, "task", "change", taskID, "--input", "-"},
		domain.TaskChange{Kind: "assign", AgentID: offlineID, Reason: "Assign website task"})
	if code != 0 || !env.OK {
		t.Fatalf("task change failed: code=%d err=%v", code, env.Error)
	}
	if len(env.Warnings) != 2 || !strings.Contains(env.Warnings[0], "manual mode") || !strings.Contains(env.Warnings[1], "stale heartbeats") {
		t.Fatalf("expected paused + stale warnings, got %+v", env.Warnings)
	}
}
