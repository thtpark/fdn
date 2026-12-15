package provider

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/secure"
)

type fixtureRunner struct{ specs []process.Spec }

func (r *fixtureRunner) Run(_ context.Context, s process.Spec) error {
	r.specs = append(r.specs, s)
	if s.Started != nil {
		if err := s.Started(123); err != nil {
			return err
		}
	}
	if slices.Contains(s.Args, "--version") {
		_, err := io.WriteString(s.Stdout, "codex-cli 1.2.3\n")
		return err
	}
	if slices.Contains(s.Args, "--help") {
		_, err := io.WriteString(s.Stdout, "--available-tools --allow-all --disable-builtin-mcps --no-custom-instructions --no-ask-user --no-auto-update --output-format --dangerously-bypass-approvals-and-sandbox --ask-for-approval --json --output-last-message --ephemeral --sandbox --skip-git-repo-check")
		return err
	}
	if slices.Contains(s.Args, "login") {
		return nil
	}
	body, err := io.ReadAll(s.Stdin)
	if err != nil {
		return err
	}
	if !strings.Contains(string(body), "private prompt") {
		return io.ErrUnexpectedEOF
	}
	reply := Reply{Outcome: "completed", Summary: "fixture", Evidence: []string{"local"}, Questions: []Question{}, AnswerIDs: []string{}}
	data, err := json.Marshal(reply)
	if err != nil {
		return err
	}
	if i := slices.Index(s.Args, "--output-last-message"); i >= 0 {
		return secure.Write(s.Args[i+1], data)
	}
	encoder := json.NewEncoder(s.Stdout)
	if err := encoder.Encode(map[string]any{"type": "assistant.message", "data": map[string]string{"content": string(data)}}); err != nil {
		return err
	}
	return encoder.Encode(map[string]any{"type": "result", "exitCode": 0})
}

func TestAdaptersPinPermissionsStdinAndPrivateOutput(t *testing.T) {
	for _, name := range []string{"codex", "copilot"} {
		for _, coding := range []bool{false, true} {
			t.Run(name+map[bool]string{true: "-coding", false: "-text"}[coding], func(t *testing.T) {
				root := filepath.Join(t.TempDir(), "state")
				c := config.DefaultWorker(root)
				c.ProviderPaths = map[string]string{name: "/fixture/" + name}
				runner := &fixtureRunner{}
				manager := &Manager{Config: c, Runner: runner}
				workspace := filepath.Join(t.TempDir(), "workspace")
				if err := os.Mkdir(workspace, 0700); err != nil {
					t.Fatal(err)
				}
				reply, err := manager.Invoke(context.Background(), Invocation{ID: "invocation-one", Provider: name, Path: c.ProviderPaths[name], Prompt: "private prompt", Workspace: workspace, Coding: coding, Timeout: time.Second})
				if err != nil || reply.Outcome != "completed" {
					t.Fatal(reply, err)
				}
				spec := runner.specs[len(runner.specs)-1]
				args := strings.Join(spec.Args, " ")
				if strings.Contains(args, "private prompt") {
					t.Fatal("prompt exposed in argv")
				}
				if coding {
					if spec.Dir != workspace || (!strings.Contains(args, "--allow-all") && !strings.Contains(args, "--dangerously-bypass-approvals-and-sandbox")) {
						t.Fatal("coding approvals not explicit", args)
					}
				} else {
					if spec.Dir == workspace || strings.Contains(args, "--allow-all") || strings.Contains(args, "--dangerously-bypass-approvals-and-sandbox") {
						t.Fatal("text call acquired tools", args)
					}
					if name == "codex" && !strings.Contains(args, "features.shell_tool=false") {
						t.Fatal("shell tool enabled")
					}
				}
				if name == "copilot" {
					index := slices.Index(spec.Args, "--output-format")
					if index < 0 || index+1 >= len(spec.Args) || spec.Args[index+1] != "json" || slices.Contains(spec.Args, "--silent") {
						t.Fatal("Copilot reply still used human-formatted output", spec.Args)
					}
				}
				if _, err := secure.Read(filepath.Join(root, "invocations", "invocation-one", "reply.json"), 256<<10); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestNativeProviderCommandsKeepManagedUpdateAuthority(t *testing.T) {
	for _, input := range [][]string{nil, {"login"}, {"--version"}, {"--no-auto-update", "login"}} {
		output, err := NativeArguments("copilot", input)
		if err != nil || len(output) == 0 || !slices.Contains(output, "--no-auto-update") {
			t.Fatal("native command enabled the vendor self-updater", input, output, err)
		}
		if slices.Contains(input, "--no-auto-update") && !slices.Equal(input, output) {
			t.Fatal("duplicated an existing update guard")
		}
	}
	if _, err := NativeArguments("copilot", []string{"update"}); err == nil {
		t.Fatal("bypassed managed integrity/signature verification")
	}
	input := []string{"login"}
	output, err := NativeArguments("codex", input)
	if err != nil || !slices.Equal(output, input) {
		t.Fatal("changed unrelated native arguments", err)
	}
	output[0] = "changed"
	if input[0] != "login" {
		t.Fatal("mutated caller arguments")
	}
}

func TestFileInvestigationToolsAreOnlyAvailableDuringCoding(t *testing.T) {
	for _, name := range []string{"codex", "copilot"} {
		for _, coding := range []bool{false, true} {
			args, err := Arguments(name, "/owned/workspace", "/private/reply.json", "fixture-model", coding)
			if err != nil {
				t.Fatal(err)
			}
			if name == "copilot" {
				index := slices.Index(args, "--available-tools")
				if index < 0 || index+1 >= len(args) || !slices.Contains(args, "--disable-builtin-mcps") {
					t.Fatal("missing bounded tool policy", args)
				}
				tools := strings.Split(args[index+1], ",")
				for _, tool := range []string{"bash", "view", "web_fetch"} {
					if slices.Contains(tools, tool) != coding {
						t.Fatal("file/web tools escaped the coding boundary", name, coding, tool, args)
					}
				}
				for _, tool := range []string{"task", "ask_user", "list_agents", "write_agent"} {
					if slices.Contains(tools, tool) {
						t.Fatal("investigation enabled human prompts or another worker", tool)
					}
				}
				continue
			}
			if !slices.Contains(args, "mcp_servers={}") || !slices.Contains(args, "features.multi_agent=false") {
				t.Fatal("investigation enabled arbitrary MCPs or another worker", args)
			}
			for _, feature := range []string{"shell_tool", "browser_use", "computer_use", "view_image", "search_tool"} {
				if slices.Contains(args, "features."+feature+"=false") == coding {
					t.Fatal("file/browser tools escaped the coding boundary", name, coding, feature, args)
				}
			}
		}
	}
}

func TestProviderHealthAndReplyValidation(t *testing.T) {
	c := config.DefaultWorker(filepath.Join(t.TempDir(), "state"))
	c.ProviderPaths = map[string]string{"codex": "/fixture/codex"}
	manager := &Manager{Config: c, Runner: &fixtureRunner{}}
	health, err := manager.Check(context.Background(), "codex")
	if err != nil || health.Authentication != "credentials-present-unverified" || health.Version != "1.2.3" {
		t.Fatal(health, err)
	}
	if _, err := manager.Resolve("unknown"); err == nil {
		t.Fatal("unknown adapter")
	}
	if _, err := Arguments("unknown", "", "", "", false); err == nil {
		t.Fatal("unknown adapter arguments")
	}
	if err := (Reply{Outcome: "completed", Summary: ""}).Validate(); err == nil {
		t.Fatal("empty success accepted")
	}
	if err := (Reply{Outcome: "done", Summary: "unverified"}).Validate(); err == nil {
		t.Fatal("provider can accept its own result")
	}
	validAction := Reply{
		Outcome: "responded",
		Summary: "On it — checking the build.",
		Action: &ConversationAction{
			Title:              "Check build",
			Description:        "Run build and inspect failures.",
			AcceptanceCriteria: "Build exit status and failing package identified.",
			Instructions:       "Run go test and report.",
			EstimatedMinutes:   5,
		},
	}
	if err := validAction.Validate(); err != nil {
		t.Fatal("valid estimated_minutes rejected", err)
	}
	for _, invalidMinutes := range []int{-1, 1441} {
		bad := validAction
		plan := *validAction.Action
		plan.EstimatedMinutes = invalidMinutes
		bad.Action = &plan
		if err := bad.Validate(); err == nil {
			t.Fatal("out-of-range estimated_minutes accepted", invalidMinutes)
		}
	}

	validMulti := Reply{
		Outcome:  "responded",
		Summary:  "Shared status and next step.",
		Messages: []string{"Posting the public key here works.", "Hit a timeout on the last run — want me to retry once approved?"},
	}
	if err := validMulti.Validate(); err != nil {
		t.Fatal("valid multi-part messages rejected", err)
	}
	tooMany := validMulti
	tooMany.Messages = make([]string, MaxReplyMessages+1)
	for i := range tooMany.Messages {
		tooMany.Messages[i] = "short part"
	}
	if err := tooMany.Validate(); err == nil {
		t.Fatal("multi-part messages above MaxReplyMessages accepted")
	}
	emptyPart := validMulti
	emptyPart.Messages = []string{"First part", "   "}
	if err := emptyPart.Validate(); err == nil {
		t.Fatal("blank multi-part message accepted")
	}
}

func TestLocalReplySchemaExposesMessagesForChatReplies(t *testing.T) {
	phase, isConv := promptPhaseMeta("prefix\nFDN_CONTEXT_JSON\n" + `{"phase":"execution","conversation_action_id":"conversation.abc"}`)
	if phase != "execution" || !isConv {
		t.Fatalf("expected conversation execution meta, got phase=%q isConv=%v", phase, isConv)
	}
	for _, tc := range []struct {
		name           string
		phase          string
		coding, isConv bool
		wantMessages   bool
	}{
		{"message-text", "message", false, false, true},
		{"conversation-exec", "execution", true, true, true},
		{"attention-comment", "attention", false, false, false},
		{"regular-exec", "execution", true, false, false},
		{"scope", "scope", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := localReplySchema(tc.phase, tc.coding, tc.isConv)
			props, _ := schema["properties"].(map[string]any)
			_, has := props["messages"]
			if has != tc.wantMessages {
				t.Fatalf("schema messages presence=%v want=%v", has, tc.wantMessages)
			}
		})
	}
}
