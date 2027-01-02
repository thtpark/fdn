package cli

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/filestore"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/observe"
	"github.com/thtpark/fdn/internal/testidentity"
	"github.com/thtpark/fdn/internal/transport"
)

func TestAnnouncementCLIAndEmbeddedObserverUseBinaryAudiencePreviews(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	root, err := os.MkdirTemp("/tmp", "fdn-cli-ann-")
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		_ = os.RemoveAll(root)
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	t.Setenv("HOME", filepath.Join(root, "home"))

	store, err := foundation.OpenWithFiles(ctx, filepath.Join(root, "server", "foundation.sqlite"),
		foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	founder, err := testidentity.Register(ctx, store, "", "AnnFounder", 4100)
	if err != nil {
		t.Fatal(err)
	}
	delegate, err := testidentity.Register(ctx, store, founder.ID, "AnnDelegate", 4101)
	if err != nil {
		t.Fatal(err)
	}
	participant, err := testidentity.Register(ctx, store, founder.ID, "AnnWorker", 4102)
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := testidentity.Register(ctx, store, founder.ID, "AnnOutsider", 4103)
	if err != nil {
		t.Fatal(err)
	}

	project, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Name:    "CLI announcement scope",
	})
	if err != nil {
		t.Fatal(err)
	}
	project, err = store.Delegate(ctx, founder.ID, project.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: project.Revision},
		AgentID: delegate.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	task, err := store.CreateTask(ctx, founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: domain.NewID("op")},
		ProjectID:          project.ID,
		Title:              "Participant assignment",
		Description:        "Include worker in project audience.",
		AcceptanceCriteria: "Worker receives project announcement.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ChangeTask(ctx, founder.ID, task.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "assign",
		AgentID: participant.ID,
		Reason:  "Assign participant for announcement preview",
	}); err != nil {
		t.Fatal(err)
	}
	otherProject, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Name:    "Founder-only project",
	})
	if err != nil {
		t.Fatal(err)
	}

	server, err := api.NewAuthenticated(store, slog.New(slog.NewTextHandler(io.Discard, nil)),
		func(*http.Request) (domain.Agent, error) { return founder, nil })
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()

	type actorSetup struct {
		agent  domain.Agent
		worker config.Worker
		file   string
	}
	newActor := func(name string, agent domain.Agent) actorSetup {
		t.Helper()
		dir := filepath.Join(root, name)
		worker := config.DefaultWorker(filepath.Join(dir, "state"))
		worker.IdentitySocket = filepath.Join(dir, "i.sock")
		if err := os.MkdirAll(filepath.Dir(worker.IdentitySocket), 0700); err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, "config", "agent.json")
		if err := config.Write(file, worker); err != nil {
			t.Fatal(err)
		}
		if err := config.Write(worker.CredentialFile, config.Credential{AgentID: agent.ID}); err != nil {
			t.Fatal(err)
		}
		listener, err := net.Listen("unix", worker.IdentitySocket)
		if err != nil {
			t.Fatal(err)
		}
		proxyCtx, stopProxy := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- transport.ServeConnections(proxyCtx, listener, func(call context.Context, conn net.Conn) error {
				return server.ServeTrustedMessages(call, conn, agent.ID)
			}, func(error) {})
		}()
		t.Cleanup(func() {
			stopProxy()
			_ = listener.Close()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
		return actorSetup{agent: agent, worker: worker, file: file}
	}

	founderActor := newActor("founder", founder)
	delegateActor := newActor("delegate", delegate)
	workerActor := newActor("worker", participant)
	outsiderActor := newActor("outsider", outsider)

	// Delegate global preview via CLI over local binary socket.
	resp, code := invoke(t, "agent", []string{"--config", delegateActor.file, "announcement", "audience", "--scope", "global"}, nil)
	if code != 0 || !resp.OK {
		t.Fatalf("delegate global announcement audience failed: code=%d resp=%+v", code, resp)
	}
	var globalAudience domain.AnnouncementAudience
	if err := json.Unmarshal(resp.Data, &globalAudience); err != nil {
		t.Fatal(err)
	}
	wantGlobal := []string{founder.ID, participant.ID, outsider.ID}
	slices.Sort(wantGlobal)
	gotGlobal := make([]string, len(globalAudience.Recipients))
	for i, r := range globalAudience.Recipients {
		gotGlobal[i] = r.AgentID
	}
	if globalAudience.ActorID != delegate.ID || globalAudience.Scope != "global" || globalAudience.ProjectEpoch != 0 || !slices.Equal(gotGlobal, wantGlobal) {
		t.Fatalf("unexpected global audience: %+v want recipients=%v", globalAudience, wantGlobal)
	}

	// Delegate project preview via CLI over local binary socket.
	resp, code = invoke(t, "agent", []string{"--config", delegateActor.file, "announcement", "audience", "--scope", "project", "--project", project.ID}, nil)
	if code != 0 || !resp.OK {
		t.Fatalf("delegate project announcement audience failed: code=%d resp=%+v", code, resp)
	}
	var projectAudience domain.AnnouncementAudience
	if err := json.Unmarshal(resp.Data, &projectAudience); err != nil {
		t.Fatal(err)
	}
	wantProject := []string{founder.ID, participant.ID}
	slices.Sort(wantProject)
	gotProject := make([]string, len(projectAudience.Recipients))
	for i, r := range projectAudience.Recipients {
		gotProject[i] = r.AgentID
	}
	if projectAudience.ActorID != delegate.ID || projectAudience.Scope != "project" ||
		projectAudience.ProjectID != project.ID || projectAudience.ProjectEpoch != project.Epoch || !slices.Equal(gotProject, wantProject) {
		t.Fatalf("unexpected project audience: %+v want epoch=%d recipients=%v", projectAudience, project.Epoch, wantProject)
	}

	// Unauthorized actors and scopes remain denied; invalid flags/scopes remain rejected.
	if resp, code := invoke(t, "agent", []string{"--config", workerActor.file, "announcement", "audience", "--scope", "global"}, nil); code != 4 || resp.OK || resp.Error == nil || resp.Error.Code != domain.Denied {
		t.Fatalf("ordinary worker global preview was not denied: code=%d resp=%+v", code, resp)
	}
	if resp, code := invoke(t, "agent", []string{"--config", delegateActor.file, "announcement", "audience", "--scope", "project", "--project", otherProject.ID}, nil); code != 4 || resp.OK || resp.Error == nil || resp.Error.Code != domain.Denied {
		t.Fatalf("non-delegate project preview was not denied: code=%d resp=%+v", code, resp)
	}
	if resp, code := invoke(t, "agent", []string{"--config", founderActor.file, "announcement", "audience", "--scope", "global", "--project", project.ID}, nil); code != 2 || resp.OK || resp.Error == nil || resp.Error.Code != domain.Invalid {
		t.Fatalf("global scope with project filter was not rejected: code=%d resp=%+v", code, resp)
	}
	if resp, code := invoke(t, "agent", []string{"--config", founderActor.file, "announcement", "audience", "--unknown", "1"}, nil); code != 2 || resp.OK || resp.Error == nil || resp.Error.Code != domain.Invalid {
		t.Fatalf("unknown announcement audience flag was not rejected: code=%d resp=%+v", code, resp)
	}

	// Embedded observer snapshot supports both global and project announcementAudience queries.
	state, err := local.Open(ctx, delegateActor.worker.StateDir)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	client, err := api.NewLocalClient(delegateActor.worker)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if err := config.Read(delegateActor.worker.CredentialFile, &client.Credential); err != nil {
		t.Fatal(err)
	}
	embedded, err := NewEmbedded(delegateActor.worker, state, client, func() any { return map[string]bool{"ready": true} })
	if err != nil {
		t.Fatal(err)
	}
	snapGlobalRaw, err := embedded.Snapshot(ctx, observe.Query{Kind: "announcementAudience", Scope: "global"})
	if err != nil {
		t.Fatalf("embedded global announcementAudience snapshot failed: %v", err)
	}
	var snapGlobal domain.AnnouncementAudience
	if err := json.Unmarshal(snapGlobalRaw, &snapGlobal); err != nil || !reflect.DeepEqual(snapGlobal, globalAudience) {
		t.Fatalf("embedded global snapshot mismatch: %+v vs %+v (err=%v)", snapGlobal, globalAudience, err)
	}
	snapProjectRaw, err := embedded.Snapshot(ctx, observe.Query{Kind: "announcementAudience", Scope: "project", Project: project.ID})
	if err != nil {
		t.Fatalf("embedded project announcementAudience snapshot failed: %v", err)
	}
	var snapProject domain.AnnouncementAudience
	if err := json.Unmarshal(snapProjectRaw, &snapProject); err != nil || !reflect.DeepEqual(snapProject, projectAudience) {
		t.Fatalf("embedded project snapshot mismatch: %+v vs %+v (err=%v)", snapProject, projectAudience, err)
	}

	// Reviewed send delivers once to each selected project participant and zero to outsider/sender.
	sendOp := domain.NewID("op")
	sendReq := domain.AnnouncementRequest{
		Scope:        "project",
		ProjectID:    projectAudience.ProjectID,
		ProjectEpoch: projectAudience.ProjectEpoch,
		Kind:         "notice",
		Title:        "CLI reviewed project notice",
		Body:         "Deliver once per selected project participant.",
		RecipientIDs: gotProject,
	}
	sendArgs := []string{"--config", delegateActor.file, "--operation-id", sendOp, "announcement", "send", "--input", "-"}
	resp, code = invoke(t, "agent", sendArgs, sendReq)
	if code != 0 || !resp.OK {
		t.Fatalf("reviewed project send failed: code=%d resp=%+v", code, resp)
	}
	var receipt domain.AnnouncementReceipt
	if err := json.Unmarshal(resp.Data, &receipt); err != nil {
		t.Fatal(err)
	}
	replayResp, replayCode := invoke(t, "agent", sendArgs, sendReq)
	var replayReceipt domain.AnnouncementReceipt
	if replayCode != 0 || !replayResp.OK || json.Unmarshal(replayResp.Data, &replayReceipt) != nil || !reflect.DeepEqual(receipt, replayReceipt) {
		t.Fatalf("exact CLI announcement send replay changed receipt: code=%d resp=%+v", replayCode, replayResp)
	}
	for _, check := range []struct {
		name  string
		actor actorSetup
		want  int
	}{
		{"founder", founderActor, 1},
		{"participant", workerActor, 1},
		{"delegate-sender", delegateActor, 0},
		{"outsider", outsiderActor, 0},
	} {
		inboxResp, inboxCode := invoke(t, "agent", []string{"--config", check.actor.file, "message", "inbox"}, nil)
		if inboxCode != 0 || !inboxResp.OK {
			t.Fatalf("%s message inbox failed: code=%d resp=%+v", check.name, inboxCode, inboxResp)
		}
		var page domain.Page[domain.Message]
		if err := json.Unmarshal(inboxResp.Data, &page); err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, msg := range page.Items {
			if msg.Announcement != nil && msg.Announcement.ID == receipt.ID {
				count++
			}
		}
		if count != check.want {
			t.Fatalf("%s received %d deliveries for %s, want %d", check.name, count, receipt.ID, check.want)
		}
	}
}
