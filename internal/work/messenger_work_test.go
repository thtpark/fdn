package work_test

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/filestore"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
	"github.com/thtpark/fdn/internal/testidentity"
	"github.com/thtpark/fdn/internal/work"
)

type roomFakeExecutor struct {
	calls []work.Launch
}

func (f *roomFakeExecutor) Check(_ context.Context, name string) (provider.Health, error) {
	return provider.Health{
		Provider:       name,
		Version:        "1.0.0",
		Path:           "/bin/echo",
		Authentication: "authenticated",
		Models:         []string{"fixture-model"},
	}, nil
}

func (f *roomFakeExecutor) Invoke(_ context.Context, inv provider.Invocation) (provider.Reply, error) {
	_, raw, ok := strings.Cut(inv.Prompt, "\nFDN_CONTEXT_JSON\n")
	if !ok {
		return provider.Reply{}, domain.Fail(domain.Internal, "missing context JSON")
	}
	var launch work.Launch
	if err := config.Decode([]byte(raw), &launch); err != nil {
		return provider.Reply{}, err
	}
	f.calls = append(f.calls, launch)
	if launch.Phase == "onboarding" {
		return provider.Reply{Outcome: "reviewed", Summary: "Ready", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	}
	falseVal := false
	return provider.Reply{
		Outcome:           "responded",
		Summary:           "Reply from " + launch.AgentID + " in " + launch.Room.Kind + " room",
		Evidence:          []string{},
		Questions:         []provider.Question{},
		AnswerIDs:         []string{},
		ResponseRequested: &falseVal,
	}, nil
}

func TestWorkerProcessesGroupAndProjectRoomMessagesWithReadBeforeInvoke(t *testing.T) {
	ctx := context.Background()
	rawRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(root, "server")
	if err := os.MkdirAll(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(storeDir, "foundation.sqlite"),
		foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	founder, err := testidentity.Register(ctx, store, "", "Founder", 5100)
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	srv, err := api.NewAuthenticated(store, logger, func(r *http.Request) (domain.Agent, error) {
		return founder, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	clientFor := func(agentID string) *api.Client {
		pipeCtx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		c := api.NewMessageClient("fixture://foundation", func(context.Context) (net.Conn, error) {
			left, right := net.Pipe()
			wg.Go(func() {
				defer left.Close()
				_ = srv.ServeTrustedMessages(pipeCtx, left, agentID)
			})
			return right, nil
		})
		c.Credential.AgentID = agentID
		t.Cleanup(func() {
			c.Close()
			cancel()
			wg.Wait()
		})
		return c
	}
	founderClient := clientFor(founder.ID)

	nextUID := int64(5101)
	makeWorker := func(name string) (domain.Agent, *work.Engine, *roomFakeExecutor, config.Worker) {
		agent, err := testidentity.Register(ctx, store, founder.ID, name, nextUID)
		if err != nil {
			t.Fatal(err)
		}
		nextUID++
		wDir := filepath.Join(root, name)
		if err := os.MkdirAll(wDir, 0700); err != nil {
			t.Fatal(err)
		}
		cfg := config.DefaultWorker(wDir)
		cfg.Mode = "ai"
		cfg.Provider = "copilot"
		cfg.CAFile = filepath.Join(root, "ca.pem")
		cfg.CredentialFile = filepath.Join(wDir, "cred.json")
		state, err := local.Open(ctx, cfg.StateDir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { state.Close() })
		exec := &roomFakeExecutor{}
		eng := work.New(cfg, "", clientFor(agent.ID), state, exec)
		eng.Log = logger
		// Complete initial onboarding step.
		if _, err := eng.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
		return agent, eng, exec, cfg
	}

	agent1, eng1, exec1, _ := makeWorker("Agent1")
	agent2, eng2, exec2, _ := makeWorker("Agent2")

	// Create a project with Agent1 as delegate and Agent2 as assignee, plus project notes.
	project, err := api.Call[domain.Project](ctx, founderClient, "POST", "/v1/projects", domain.ProjectRequest{
		Command:     domain.Command{OperationID: domain.NewID("op")},
		Name:        "Realtime Platform",
		Description: "Project room test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.Project](ctx, founderClient, "POST", api.Path("projects", project.ID, "delegates"), domain.GrantRequest{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: project.Revision},
		AgentID: agent1.ID,
	}); err != nil {
		t.Fatal(err)
	}
	noteBody := "# Project Guidance\nAlways cite latency numbers."
	if _, err := api.Call[domain.Note](ctx, founderClient, "POST", "/v1/notes", domain.NoteRequest{
		Command:  domain.Command{OperationID: domain.NewID("op")},
		Scope:    domain.ProjectNotes,
		TargetID: project.ID,
		Content:  &noteBody,
		Reason:   "Seed project guidance",
	}); err != nil {
		t.Fatal(err)
	}
	task, err := api.Call[domain.Task](ctx, founderClient, "POST", "/v1/tasks", domain.TaskRequest{
		Command:   domain.Command{OperationID: domain.NewID("op")},
		ProjectID: project.ID,
		Title:     "Spec item",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.Task](ctx, founderClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "assign",
		AgentID: agent2.ID,
		Reason:  "Assign to Agent2",
	}); err != nil {
		t.Fatal(err)
	}

	roomID := domain.ProjectRoomID(project.ID)
	// 1) Unmentioned message in Project Room -> BOTH Agent1 and Agent2 respond!
	sentAll, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", roomID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Body:    "Status check for the whole project team!",
		Origin:  "human",
	})
	if err != nil {
		t.Fatal(err)
	}
	if st1, err := eng1.Step(ctx, false); err != nil || st1.State != "message" {
		t.Fatalf("Agent1 did not process unmentioned project room message: state=%+v err=%v", st1, err)
	}
	if st2, err := eng2.Step(ctx, false); err != nil || st2.State != "message" {
		t.Fatalf("Agent2 did not process unmentioned project room message: state=%+v err=%v", st2, err)
	}

	// Verify read receipts from BOTH agents and quoted replies in the room!
	updatedAll, err := api.Call[domain.RoomMessage](ctx, founderClient, "GET", api.Path("room-messages", sentAll.ID), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(updatedAll.ReadBy) != 2 {
		t.Fatalf("expected read receipts from both Agent1 and Agent2 before invoke, got %+v", updatedAll.ReadBy)
	}
	// Verify project shared notes were supplied to the invocation!
	lastCall := exec1.calls[len(exec1.calls)-1]
	if !slices.ContainsFunc(lastCall.SharedNotes, func(n domain.Note) bool {
		return n.Scope == domain.ProjectNotes && n.TargetID == project.ID && strings.Contains(n.Content, "Always cite latency numbers")
	}) {
		t.Fatalf("project room invocation missed project shared notes: %+v", lastCall.SharedNotes)
	}

	// 2) Mentioned message (@Agent1) -> ONLY Agent1 responds; Agent2 stays idle!
	before2 := len(exec2.calls)
	if _, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", roomID, "messages"), domain.RoomMessageRequest{
		Command:   domain.Command{OperationID: domain.NewID("op")},
		Body:      "@Agent1 follow up on this specifically",
		Origin:    "human",
		ReplyToID: sentAll.ID,
	}); err != nil {
		t.Fatal(err)
	}
	if st1, err := eng1.Step(ctx, false); err != nil || st1.State != "message" {
		t.Fatalf("Agent1 did not process @Agent1 project room message: state=%+v err=%v", st1, err)
	}
	if _, err := eng2.Step(ctx, false); err != nil {
		t.Fatal(err)
	}
	if len(exec2.calls) != before2 {
		t.Fatalf("Agent2 should not have replied when @Agent1 was specifically mentioned")
	}

	page, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", roomID, "messages")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 5 { // sentAll + 2 replies + @Agent1 + 1 reply
		t.Fatalf("expected 5 total messages in project room, got %d", len(page.Items))
	}
}

type scriptedRoomAdhocExecutor struct {
	engine          *work.Engine
	agentClient     *api.Client
	founderID       string
	cancelExecution func()
	executionCount  int
	transferredID   string
}

func (s *scriptedRoomAdhocExecutor) Check(_ context.Context, name string) (provider.Health, error) {
	return provider.Health{
		Provider:       name,
		Version:        "1.0.0",
		Path:           "/bin/echo",
		Authentication: "authenticated",
		Models:         []string{"fixture-model"},
	}, nil
}

func (s *scriptedRoomAdhocExecutor) Invoke(ctx context.Context, inv provider.Invocation) (provider.Reply, error) {
	if inv.Started != nil {
		if err := inv.Started(4242); err != nil {
			return provider.Reply{}, err
		}
	}
	_, raw, ok := strings.Cut(inv.Prompt, "\nFDN_CONTEXT_JSON\n")
	if !ok {
		return provider.Reply{}, domain.Fail(domain.Internal, "missing context JSON")
	}
	var launch work.Launch
	if err := config.Decode([]byte(raw), &launch); err != nil {
		return provider.Reply{}, err
	}
	falseVal := false
	switch launch.Phase {
	case "onboarding":
		return provider.Reply{Outcome: "reviewed", Summary: "Ready", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	case "message":
		return provider.Reply{
			Outcome:           "responded",
			Summary:           "Planning standalone SSH key action.",
			Evidence:          []string{},
			Questions:         []provider.Question{},
			AnswerIDs:         []string{},
			ResponseRequested: &falseVal,
			Action: &provider.ConversationAction{
				Title:              "Generate dedicated Ed25519 SSH keypair",
				Description:        "Generate SSH keypair and share the public key.",
				AcceptanceCriteria: "Verified .pub key is shared privately with Founder.",
				Instructions:       "Generate keypair and transfer .pub to Founder.",
			},
		}, nil
	case domain.RecoveryRun:
		receipt, err := s.engine.InspectRecovery(ctx, "op_recovery_inspect_room_01", work.RecoveryInspectionRequest{
			TaskID:      launch.Task.ID,
			SourceRunID: launch.Recovery.SourceRun.ID,
			Paths:       []string{inv.Workspace},
		})
		if err != nil {
			return provider.Reply{}, err
		}
		return provider.Reply{
			Outcome:     "reconciled",
			Summary:     "Workspace inspected cleanly; safe to continue.",
			Evidence:    []string{"Verified clean workspace directory."},
			Questions:   []provider.Question{},
			AnswerIDs:   []string{},
			SafeToRetry: true,
			Recovery:    &provider.RecoveryResult{InspectionID: receipt.InspectionID},
		}, nil
	case domain.ExecutionRun:
		s.executionCount++
		if s.executionCount == 1 {
			if s.cancelExecution != nil {
				s.cancelExecution()
			}
			<-ctx.Done()
			return provider.Reply{}, ctx.Err()
		}
		pubBytes := []byte("ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIFixtureKey macagent-github\n")
		pubPath := filepath.Join(inv.Workspace, "macagent_github_ed25519.pub")
		if err := os.WriteFile(pubPath, pubBytes, 0600); err != nil {
			return provider.Reply{}, err
		}
		srcFile, err := os.Open(pubPath)
		if err != nil {
			return provider.Reply{}, err
		}
		defer srcFile.Close()
		uploaded, err := s.agentClient.UploadFile(ctx, domain.FileUploadRequest{
			Command:             domain.Command{OperationID: "op_transfer_pub_01"},
			Name:                "macagent_github_ed25519.pub",
			MediaType:           "text/plain",
			Size:                int64(len(pubBytes)),
			SHA256:              domain.Hash(string(pubBytes)),
			TransferTo:          s.founderID,
			DeleteAfterDownload: false,
		}, srcFile)
		if err != nil {
			return provider.Reply{}, err
		}
		s.transferredID = uploaded.ID
		return provider.Reply{
			Outcome:           "completed",
			Summary:           "Generated and verified the SSH public key; shared as @" + uploaded.ID + ".",
			Evidence:          []string{"Verified public key fingerprint."},
			Questions:         []provider.Question{},
			AnswerIDs:         []string{},
			ResponseRequested: &falseVal,
			PublicReport: &provider.PublicReport{
				Summary:  "Generated dedicated Ed25519 SSH keypair and transferred public key.",
				Evidence: []string{"Verified non-interactively."},
			},
		}, nil
	default:
		return provider.Reply{}, domain.Fail(domain.Internal, "unexpected phase "+launch.Phase)
	}
}

func TestDirectRoomAdhocActionReconcilesStoppedRunAndAttachesPrivateTransfer(t *testing.T) {
	ctx := context.Background()
	rawRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(root, "server")
	if err := os.MkdirAll(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(storeDir, "foundation.sqlite"),
		foundation.FileStoreOptions{
			Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil }),
		})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	founder, err := testidentity.Register(ctx, store, "", "Founder", 5200)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := testidentity.Register(ctx, store, founder.ID, "MacAgent", 5201)
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	srv, err := api.NewAuthenticated(store, logger, func(*http.Request) (domain.Agent, error) {
		return founder, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	clientFor := func(agentID string) *api.Client {
		pipeCtx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		c := api.NewMessageClient("fixture://foundation", func(context.Context) (net.Conn, error) {
			left, right := net.Pipe()
			wg.Go(func() {
				defer left.Close()
				_ = srv.ServeTrustedMessages(pipeCtx, left, agentID)
			})
			return right, nil
		})
		c.Credential.AgentID = agentID
		t.Cleanup(func() {
			c.Close()
			cancel()
			wg.Wait()
		})
		return c
	}
	founderClient := clientFor(founder.ID)
	agentClient := clientFor(agent.ID)

	wDir := filepath.Join(root, "macagent")
	if err := os.MkdirAll(wDir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultWorker(filepath.Join(wDir, "state"))
	cfg.WorkspaceRoot = filepath.Join(wDir, "workspaces")
	cfg.AllowWorkspaceTools = true
	cfg.Mode = "ai"
	cfg.Provider = "antigravity"
	cfg.CAFile = filepath.Join(wDir, "state", "ca.pem")
	cfg.CredentialFile = filepath.Join(wDir, "state", "cred.json")
	state, err := local.Open(ctx, cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()

	exec := &scriptedRoomAdhocExecutor{agentClient: agentClient, founderID: founder.ID}
	eng := work.New(cfg, "", agentClient, state, exec)
	eng.Log = logger
	now := time.Now()
	eng.Now = func() time.Time { return now }
	exec.engine = eng

	// Onboarding step.
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}

	// Founder opens 1:1 direct room and requests SSH key generation.
	room, err := api.Call[domain.MessageRoom](ctx, founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command:   domain.Command{OperationID: domain.NewID("op")},
		Kind:      domain.RoomKindDirect,
		MemberIDs: []string{agent.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Body:    "Can you generate a ssh key and give it to me?",
		Origin:  "human",
	}); err != nil {
		t.Fatal(err)
	}

	// Step 1: message planning queues the Adhoc action.
	if st, err := eng.Step(ctx, false); err != nil || st.State != "message" {
		t.Fatalf("expected message planning step, got state=%+v err=%v", st, err)
	}

	// Step 2: Execution attempt 1 is cancelled mid-flight (simulating transient feed interruption),
	// recording a stopped run and handling the original room delivery.
	stepCtx, cancelStep := context.WithCancel(ctx)
	exec.cancelExecution = cancelStep
	_, _ = eng.Step(stepCtx, false)
	cancelStep()
	now = now.Add(35 * time.Second)

	// Drive bounded reconciliation, continuation queueing, and Attempt 2 execution without any new Founder message.
	for step := range 4 {
		st, stepErr := eng.Step(ctx, false)
		if stepErr != nil {
			t.Fatalf("unexpected error on continuation step %d: state=%+v err=%v", step, st, stepErr)
		}
		if exec.transferredID != "" {
			break
		}
	}
	if exec.transferredID == "" {
		t.Fatal("expected transferred public key file ID")
	}

	messages, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	var finalReply *domain.RoomMessage
	for i := range messages.Items {
		if messages.Items[i].SenderID == agent.ID && strings.Contains(messages.Items[i].Body, "Generated and verified") {
			finalReply = &messages.Items[i]
			break
		}
	}
	if finalReply == nil {
		t.Fatalf("missing completed room reply in %+v", messages.Items)
	}
	if len(finalReply.Attachments) != 1 || finalReply.Attachments[0].ID != exec.transferredID {
		t.Fatalf("expected 1:1 room reply to attach transferred file %s, got %+v", exec.transferredID, finalReply.Attachments)
	}
}

type progressRoomExecutor struct {
	agentClient      *api.Client
	sendCustomUpdate bool
	planningSummary  string
	estimatedMinutes int
	executionDelay   time.Duration
}

func (p *progressRoomExecutor) Check(_ context.Context, name string) (provider.Health, error) {
	return provider.Health{
		Provider:       name,
		Version:        "1.0.0",
		Path:           "/bin/echo",
		Authentication: "authenticated",
		Models:         []string{"fixture-model"},
	}, nil
}

func (p *progressRoomExecutor) Invoke(ctx context.Context, inv provider.Invocation) (provider.Reply, error) {
	if inv.Started != nil {
		if err := inv.Started(5150); err != nil {
			return provider.Reply{}, err
		}
	}
	_, raw, ok := strings.Cut(inv.Prompt, "\nFDN_CONTEXT_JSON\n")
	if !ok {
		return provider.Reply{}, domain.Fail(domain.Internal, "missing context JSON")
	}
	var launch work.Launch
	if err := config.Decode([]byte(raw), &launch); err != nil {
		return provider.Reply{}, err
	}
	falseVal := false
	switch launch.Phase {
	case "onboarding":
		return provider.Reply{Outcome: "reviewed", Summary: "Ready", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	case "scope", "acceptance", "preflight":
		return provider.Reply{Outcome: "clear", Summary: "Scope and checks verified.", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	case "message":
		return provider.Reply{
			Outcome:           "responded",
			Summary:           p.planningSummary,
			Evidence:          []string{},
			Questions:         []provider.Question{},
			AnswerIDs:         []string{},
			ResponseRequested: &falseVal,
			Action: &provider.ConversationAction{
				Title:              "Run full test suite",
				Description:        "Execute the suite and summarize pass/fail counts.",
				AcceptanceCriteria: "All targeted packages run and exit status verified.",
				Instructions:       "Run the test suite and report concise findings.",
				EstimatedMinutes:   p.estimatedMinutes,
			},
		}, nil
	case domain.ExecutionRun:
		if p.sendCustomUpdate && launch.RoomMessage != nil {
			_, err := api.Call[domain.RoomMessage](ctx, p.agentClient, "POST", api.Path("rooms", launch.RoomMessage.RoomID, "messages"), domain.RoomMessageRequest{
				Command:         domain.Command{OperationID: domain.NewID("op")},
				Body:            "Halfway through the suite — 14/28 packages green so far.",
				Origin:          "ai",
				ReplyToID:       launch.RoomMessage.ID,
				ResponseRequest: &falseVal,
			})
			if err != nil {
				return provider.Reply{}, err
			}
			select {
			case <-ctx.Done():
				return provider.Reply{}, ctx.Err()
			case <-time.After(p.executionDelay):
			}
		} else if launch.RoomMessage != nil {
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				page, err := api.Call[domain.Page[domain.RoomMessage]](ctx, p.agentClient, "GET", api.Path("rooms", launch.RoomMessage.RoomID, "messages")+"?limit=10", nil)
				if err == nil && slices.ContainsFunc(page.Items, func(m domain.RoomMessage) bool {
					return strings.Contains(m.Body, "Still working on @")
				}) {
					break
				}
				select {
				case <-ctx.Done():
					return provider.Reply{}, ctx.Err()
				case <-time.After(15 * time.Millisecond):
				}
			}
		} else if launch.Task != nil {
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				page, err := api.Call[domain.Page[domain.Entry]](ctx, p.agentClient, "GET", api.Path("tasks", launch.Task.ID, "entries")+"?limit=50", nil)
				if err == nil && slices.ContainsFunc(page.Items, func(entry domain.Entry) bool {
					return entry.Kind == "worklog" && strings.Contains(entry.Body, "Progress update (@run_")
				}) {
					break
				}
				select {
				case <-ctx.Done():
					return provider.Reply{}, ctx.Err()
				case <-time.After(15 * time.Millisecond):
				}
			}
		}
		if launch.ConversationID != "" {
			return provider.Reply{
				Outcome:           "completed",
				Summary:           "All 28 packages passed in 4m 12s with zero flakes.",
				Evidence:          []string{"28/28 packages passed"},
				Questions:         []provider.Question{},
				AnswerIDs:         []string{},
				ResponseRequested: &falseVal,
				PublicReport: &provider.PublicReport{
					Summary:  "Ran full 28-package suite; all passed.",
					Evidence: []string{"28/28 packages passed"},
				},
			}, nil
		}
		return provider.Reply{
			Outcome:   "completed",
			Summary:   "Completed assigned task checks.",
			Evidence:  []string{"Verified build output"},
			Questions: []provider.Question{},
			AnswerIDs: []string{},
		}, nil
	default:
		return provider.Reply{}, domain.Fail(domain.Internal, "unexpected phase "+launch.Phase)
	}
}

func TestRoomActionImmediateReceiptEstimateOverdueProgressAndTaskWorklog(t *testing.T) {
	ctx := context.Background()
	rawRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(root, "server")
	if err := os.MkdirAll(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(storeDir, "foundation.sqlite"),
		foundation.FileStoreOptions{
			Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil }),
		})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	founder, err := testidentity.Register(ctx, store, "", "Founder", 5300)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := testidentity.Register(ctx, store, founder.ID, "RunnerAgent", 5301)
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	srv, err := api.NewAuthenticated(store, logger, func(*http.Request) (domain.Agent, error) {
		return founder, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	clientFor := func(agentID string) *api.Client {
		pipeCtx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		c := api.NewMessageClient("fixture://foundation", func(context.Context) (net.Conn, error) {
			left, right := net.Pipe()
			wg.Go(func() {
				defer left.Close()
				_ = srv.ServeTrustedMessages(pipeCtx, left, agentID)
			})
			return right, nil
		})
		c.Credential.AgentID = agentID
		t.Cleanup(func() {
			c.Close()
			cancel()
			wg.Wait()
		})
		return c
	}
	founderClient := clientFor(founder.ID)
	agentClient := clientFor(agent.ID)

	wDir := filepath.Join(root, "runner")
	if err := os.MkdirAll(wDir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultWorker(filepath.Join(wDir, "state"))
	cfg.WorkspaceRoot = filepath.Join(wDir, "workspaces")
	cfg.AllowWorkspaceTools = true
	cfg.Mode = "ai"
	cfg.Provider = "copilot"
	cfg.CAFile = filepath.Join(wDir, "state", "ca.pem")
	cfg.CredentialFile = filepath.Join(wDir, "state", "cred.json")
	state, err := local.Open(ctx, cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()

	exec := &progressRoomExecutor{
		agentClient:      agentClient,
		planningSummary:  "On it — running the regression suite.",
		estimatedMinutes: 4,
		executionDelay:   90 * time.Millisecond,
	}
	eng := work.New(cfg, "", agentClient, state, exec)
	eng.Log = logger
	eng.ProgressNotifyAfter = 35 * time.Millisecond
	eng.ProgressRepeatInterval = 500 * time.Millisecond

	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}

	room, err := api.Call[domain.MessageRoom](ctx, founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command:   domain.Command{OperationID: domain.NewID("op")},
		Kind:      domain.RoomKindDirect,
		MemberIDs: []string{agent.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	reqMsg, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Body:    "Run the full test suite and tell me how it looks.",
		Origin:  "human",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Step 1: Planning queues the Adhoc action AND immediately sends the receipt ack with rough estimate!
	if st, err := eng.Step(ctx, false); err != nil || st.State != "message" {
		t.Fatalf("expected message planning step, got state=%+v err=%v", st, err)
	}
	afterPlan, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=10", nil)
	if err != nil {
		t.Fatal(err)
	}
	var ackMsg *domain.RoomMessage
	for i := range afterPlan.Items {
		m := &afterPlan.Items[i]
		if m.SenderID == agent.ID && m.ReplyToID == reqMsg.ID {
			ackMsg = m
			break
		}
	}
	if ackMsg == nil || ackMsg.ResponseRequest || ackMsg.Body != "On it — running the regression suite (~4 min)." {
		t.Fatalf("expected immediate non-prompting room ack with estimate before execution, got %+v", ackMsg)
	}

	// Step 2: Long execution triggers overdue progress update, then delivers concise final result with @ID links.
	if st, err := eng.Step(ctx, false); err != nil || st.State != "task" {
		t.Fatalf("expected Adhoc execution step, got state=%+v err=%v", st, err)
	}
	afterExec, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=10", nil)
	if err != nil {
		t.Fatal(err)
	}
	sawOverdue := false
	sawFinal := false
	for _, m := range afterExec.Items {
		if m.SenderID != agent.ID {
			continue
		}
		if strings.Contains(m.Body, "taking longer than the ~4m estimate") && strings.Contains(m.Body, "@task_") && strings.Contains(m.Body, "@run_") && !m.ResponseRequest {
			sawOverdue = true
		}
		if strings.Contains(m.Body, "All 28 packages passed") && strings.Contains(m.Body, "Checks:\n- ") && strings.Contains(m.Body, "Task: @task_") && strings.Contains(m.Body, "Run: @run_") {
			sawFinal = true
		}
	}
	if !sawOverdue || !sawFinal {
		t.Fatalf("expected both overdue progress update (%v) and final result (%v) in %+v", sawOverdue, sawFinal, afterExec.Items)
	}

	// Case 2: If the coding agent already sent its own custom room progress update, controller fallback is suppressed.
	exec.sendCustomUpdate = true
	exec.planningSummary = "On it — running the second pass (~2 min)."
	exec.estimatedMinutes = 2
	eng.ProgressNotifyAfter = 1200 * time.Millisecond
	eng.ProgressRepeatInterval = 10 * time.Second
	exec.executionDelay = 1400 * time.Millisecond
	reqMsg2, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Body:    "Run a second pass please.",
		Origin:  "human",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}
	afterSecond, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	sawCustom := false
	for _, m := range afterSecond.Items {
		if m.ReplyToID != reqMsg2.ID {
			continue
		}
		if m.Body == "On it — running the second pass (~2 min)." && strings.Count(m.Body, "min") != 1 {
			t.Fatalf("duplicated estimate suffix when summary already included time: %q", m.Body)
		}
		if strings.Contains(m.Body, "Halfway through the suite") {
			sawCustom = true
		}
		if strings.Contains(m.Body, "taking longer than the ~2m estimate") {
			t.Fatalf("controller posted redundant overdue message despite fresh agent room update: %+v", m)
		}
	}
	if !sawCustom {
		t.Fatalf("expected coding agent's custom room update in %+v", afterSecond.Items)
	}

	// Case 3: Assigned project task running past ProgressNotifyAfter records a progress worklog without breaking guardTask.
	exec.sendCustomUpdate = false
	eng.ProgressNotifyAfter = 35 * time.Millisecond
	eng.ProgressRepeatInterval = 500 * time.Millisecond
	project, err := api.Call[domain.Project](ctx, founderClient, "POST", "/v1/projects", domain.ProjectRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Name:    "Core Engine",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := api.Call[domain.Task](ctx, founderClient, "POST", "/v1/tasks", domain.TaskRequest{
		Command:            domain.Command{OperationID: domain.NewID("op")},
		ProjectID:          project.ID,
		Title:              "Long build check",
		Description:        "Verify full build.",
		AcceptanceCriteria: "Build passes.",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = api.Call[domain.Task](ctx, founderClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "assign",
		AgentID: agent.ID,
		Reason:  "Assign to RunnerAgent",
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err = api.Call[domain.Task](ctx, founderClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "status",
		Status:  domain.Todo,
		Reason:  "Move to todo",
	})
	if err != nil {
		t.Fatal(err)
	}
	taskDir := filepath.Join(cfg.WorkspaceRoot, project.ID)
	if err := os.MkdirAll(taskDir, 0700); err != nil {
		t.Fatal(err)
	}
	binding, err := state.BindWorkspace(ctx, taskDir, true, 300, nil)
	if err != nil {
		t.Fatal(err)
	}
	task, err = api.Call[domain.Task](ctx, agentClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command:      domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:         "workspace",
		WorkspaceRef: binding.Ref,
		Reason:       "Attach owned workspace",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.Call[domain.Task](ctx, founderClient, "POST", api.Path("tasks", task.ID, "change"), domain.TaskChange{
		Command:        domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:           "approve",
		SpecGeneration: task.SpecGeneration,
		Reason:         "Approve spec",
	}); err != nil {
		t.Fatal(err)
	}
	// Preflight + Execution steps.
	for range 2 {
		if _, err := eng.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := api.Call[domain.Page[domain.Entry]](ctx, founderClient, "GET", api.Path("tasks", task.ID, "entries")+"?limit=50", nil)
	if err != nil {
		t.Fatal(err)
	}
	sawProgressWorklog := false
	for _, entry := range entries.Items {
		if entry.Kind == "worklog" && strings.Contains(entry.Body, "Progress update (@run_") {
			sawProgressWorklog = true
		}
	}
	if !sawProgressWorklog {
		t.Fatalf("expected automatic progress worklog on long-running project task, got %+v", entries.Items)
	}
}

type multiPartRoomExecutor struct {
	textParts []string
	execParts []string
}

func (m *multiPartRoomExecutor) Check(_ context.Context, name string) (provider.Health, error) {
	return provider.Health{Provider: name, Version: "1.0.0", Path: "/synthetic/" + name, Authentication: "authenticated", Models: []string{"gpt-5.4"}}, nil
}

func (m *multiPartRoomExecutor) Invoke(_ context.Context, inv provider.Invocation) (provider.Reply, error) {
	if inv.Started != nil {
		if err := inv.Started(5250); err != nil {
			return provider.Reply{}, err
		}
	}
	_, raw, ok := strings.Cut(inv.Prompt, "\nFDN_CONTEXT_JSON\n")
	if !ok {
		return provider.Reply{}, domain.Fail(domain.Internal, "missing context JSON")
	}
	var launch work.Launch
	if err := config.Decode([]byte(raw), &launch); err != nil {
		return provider.Reply{}, err
	}
	trueVal := true
	falseVal := false
	switch launch.Phase {
	case "onboarding":
		return provider.Reply{Outcome: "reviewed", Summary: "Ready", Evidence: []string{}, Questions: []provider.Question{}, AnswerIDs: []string{}}, nil
	case "message":
		if launch.RoomMessage != nil && strings.Contains(launch.RoomMessage.Body, "run a check") {
			return provider.Reply{
				Outcome:           "responded",
				Summary:           "On it — checking now (~1 min).",
				Evidence:          []string{},
				Questions:         []provider.Question{},
				AnswerIDs:         []string{},
				ResponseRequested: &falseVal,
				Action: &provider.ConversationAction{
					Title:              "Check status",
					Description:        "Check current state and report briefly.",
					AcceptanceCriteria: "Status verified.",
					Instructions:       "Check state and reply in short messages.",
					EstimatedMinutes:   1,
				},
			}, nil
		}
		return provider.Reply{
			Outcome:           "responded",
			Summary:           "Answered in short bubbles.",
			Messages:          m.textParts,
			Evidence:          []string{},
			Questions:         []provider.Question{},
			AnswerIDs:         []string{},
			ResponseRequested: &trueVal,
		}, nil
	case domain.ExecutionRun:
		return provider.Reply{
			Outcome:           "completed",
			Summary:           "Check passed.",
			Messages:          m.execParts,
			Evidence:          []string{"status ok"},
			Questions:         []provider.Question{},
			AnswerIDs:         []string{},
			ResponseRequested: &falseVal,
			PublicReport: &provider.PublicReport{
				Summary:  "Verified status.",
				Evidence: []string{"status ok"},
			},
		}, nil
	default:
		return provider.Reply{}, domain.Fail(domain.Internal, "unexpected phase "+launch.Phase)
	}
}

func TestMultiPartConversationRepliesInRoomsAndDirectMessages(t *testing.T) {
	ctx := context.Background()
	rawRoot := t.TempDir()
	root, err := filepath.EvalSymlinks(rawRoot)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(root, "server")
	if err := os.MkdirAll(storeDir, 0700); err != nil {
		t.Fatal(err)
	}
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(storeDir, "foundation.sqlite"),
		foundation.FileStoreOptions{
			Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil }),
		})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	founder, err := testidentity.Register(ctx, store, "", "Founder", 5400)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := testidentity.Register(ctx, store, founder.ID, "ChatAgent", 5401)
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
	srv, err := api.NewAuthenticated(store, logger, func(*http.Request) (domain.Agent, error) {
		return founder, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	clientFor := func(agentID string) *api.Client {
		pipeCtx, cancel := context.WithCancel(context.Background())
		var wg sync.WaitGroup
		c := api.NewMessageClient("fixture://foundation", func(context.Context) (net.Conn, error) {
			left, right := net.Pipe()
			wg.Go(func() {
				defer left.Close()
				_ = srv.ServeTrustedMessages(pipeCtx, left, agentID)
			})
			return right, nil
		})
		c.Credential.AgentID = agentID
		t.Cleanup(func() {
			c.Close()
			cancel()
			wg.Wait()
		})
		return c
	}
	founderClient := clientFor(founder.ID)
	agentClient := clientFor(agent.ID)

	wDir := filepath.Join(root, "runner")
	if err := os.MkdirAll(wDir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultWorker(filepath.Join(wDir, "state"))
	cfg.WorkspaceRoot = filepath.Join(wDir, "workspaces")
	cfg.AllowWorkspaceTools = true
	cfg.Mode = "ai"
	cfg.Provider = "copilot"
	cfg.CAFile = filepath.Join(wDir, "state", "ca.pem")
	cfg.CredentialFile = filepath.Join(wDir, "state", "cred.json")
	state, err := local.Open(ctx, cfg.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()

	exec := &multiPartRoomExecutor{
		textParts: []string{
			"Posting the public key here works.",
			"The previous run timed out, so it needs retry approval first.",
			"Want the exact CLI command?",
		},
		execParts: []string{
			"All good — service is healthy.",
			"Let me know if you want the full logs.",
		},
	}
	eng := work.New(cfg, "", agentClient, state, exec)
	eng.Log = logger

	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}

	room, err := api.Call[domain.MessageRoom](ctx, founderClient, "POST", "/v1/rooms", domain.RoomCreateRequest{
		Command:   domain.Command{OperationID: domain.NewID("op")},
		Kind:      domain.RoomKindDirect,
		MemberIDs: []string{agent.ID},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Multi-part text reply in a room: first quotes source with response_requested=false,
	// follow-ups omit reply_to_id, and only the final bubble carries response_requested=true.
	reqMsg, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Body:    "Can you post it here?",
		Origin:  "human",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}
	page, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	var agentMsgs []domain.RoomMessage
	for _, m := range page.Items {
		if m.SenderID == agent.ID {
			agentMsgs = append(agentMsgs, m)
		}
	}
	slices.Reverse(agentMsgs)
	if len(agentMsgs) != 3 {
		t.Fatalf("expected 3 room chat bubbles, got %d: %+v", len(agentMsgs), agentMsgs)
	}
	if agentMsgs[0].Body != exec.textParts[0] || agentMsgs[0].ReplyToID != reqMsg.ID || agentMsgs[0].ResponseRequest {
		t.Fatalf("unexpected first room bubble: %+v", agentMsgs[0])
	}
	if agentMsgs[1].Body != exec.textParts[1] || agentMsgs[1].ReplyToID != "" || agentMsgs[1].ResponseRequest {
		t.Fatalf("unexpected second room bubble: %+v", agentMsgs[1])
	}
	if agentMsgs[2].Body != exec.textParts[2] || agentMsgs[2].ReplyToID != "" || !agentMsgs[2].ResponseRequest {
		t.Fatalf("unexpected final room bubble: %+v", agentMsgs[2])
	}

	// 2. Multi-part conversation execution reply attaches Checks footer only to the final bubble.
	reqAction, err := api.Call[domain.RoomMessage](ctx, founderClient, "POST", api.Path("rooms", room.ID, "messages"), domain.RoomMessageRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Body:    "Please run a check.",
		Origin:  "human",
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := eng.Step(ctx, false); err != nil {
			t.Fatal(err)
		}
	}
	page2, err := api.Call[domain.Page[domain.RoomMessage]](ctx, founderClient, "GET", api.Path("rooms", room.ID, "messages")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	var actionBubbles []domain.RoomMessage
	for _, m := range page2.Items {
		if m.SenderID == agent.ID && (strings.Contains(m.Body, "All good") || strings.Contains(m.Body, "full logs")) {
			actionBubbles = append(actionBubbles, m)
		}
	}
	slices.Reverse(actionBubbles)
	if len(actionBubbles) != 2 {
		t.Fatalf("expected 2 execution result bubbles, got %d: %+v", len(actionBubbles), actionBubbles)
	}
	if actionBubbles[0].ReplyToID != reqAction.ID || strings.Contains(actionBubbles[0].Body, "Checks:") || actionBubbles[0].ResponseRequest {
		t.Fatalf("unexpected first execution bubble: %+v", actionBubbles[0])
	}
	if actionBubbles[1].ReplyToID != "" || !strings.Contains(actionBubbles[1].Body, "Checks:\n- status ok") || !strings.Contains(actionBubbles[1].Body, "Task: @task_") || actionBubbles[1].ResponseRequest {
		t.Fatalf("unexpected final execution bubble: %+v", actionBubbles[1])
	}

	// 3. Multi-part legacy direct message reply keeps thread linkage and sets response_requested only on final part.
	dm, err := api.Call[domain.Message](ctx, founderClient, "POST", "/v1/messages", domain.MessageRequest{
		Command:         domain.Command{OperationID: domain.NewID("op")},
		RecipientID:     agent.ID,
		Body:            "Quick DM check?",
		Origin:          "human",
		Kind:            "direct",
		ResponseRequest: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.Step(ctx, false); err != nil {
		t.Fatal(err)
	}
	thread, err := api.Call[domain.Page[domain.Message]](ctx, founderClient, "GET", api.Path("messages", dm.ID, "thread-page")+"?limit=20", nil)
	if err != nil {
		t.Fatal(err)
	}
	var dmReplies []domain.Message
	for _, m := range thread.Items {
		if m.SenderID == agent.ID {
			dmReplies = append(dmReplies, m)
		}
	}
	slices.Reverse(dmReplies)
	if len(dmReplies) != 3 {
		t.Fatalf("expected 3 DM reply parts, got %d: %+v", len(dmReplies), dmReplies)
	}
	if dmReplies[0].Body != exec.textParts[0] || dmReplies[0].ReplyToID != dm.ID || dmReplies[0].ResponseRequest {
		t.Fatalf("unexpected first DM part: %+v", dmReplies[0])
	}
	if dmReplies[1].Body != exec.textParts[1] || dmReplies[1].ReplyToID != dm.ID || dmReplies[1].ResponseRequest {
		t.Fatalf("unexpected second DM part: %+v", dmReplies[1])
	}
	if dmReplies[2].Body != exec.textParts[2] || dmReplies[2].ReplyToID != dm.ID || !dmReplies[2].ResponseRequest {
		t.Fatalf("unexpected final DM part: %+v", dmReplies[2])
	}
}
