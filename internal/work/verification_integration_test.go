package work

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

func TestHostedVerificationBeforeReport(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	git := func(args ...string) []byte {
		t.Helper()
		out, err := GitCommand(ctx, dir, "", args...)
		if err != nil {
			t.Fatal(args, err)
		}
		return out
	}
	commit := func(message string) string {
		t.Helper()
		git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "--quiet", "--allow-empty", "-m", message)
		return strings.TrimSpace(string(git("rev-parse", "HEAD")))
	}
	git("init", "--quiet", "-b", "main")
	first := commit("Initial contribution")
	git("checkout", "--quiet", "-b", "next")
	second := commit("Follow-up")
	// Both commits occur in the same artifact. Only next contains both in its history.
	bundle := git("bundle", "create", "--version=2", "-", "--branches")
	const repoID = "repository_test"
	const ref = "refs/heads/work/agent_author/change"
	source := &domain.TaskSource{RepositoryID: repoID, Ref: ref, Commit: first}
	newer := &domain.TaskSource{RepositoryID: repoID, Ref: ref, Commit: second}
	pinned := &domain.TaskSource{RepositoryID: repoID, Commit: first}
	for _, tc := range []struct {
		name     string
		source   *domain.TaskSource
		branch   string
		decision string
		want     string
	}{
		{"missing main", source, "", "accept", ""},
		{"exact result", source, "main", "accept", "accept"},
		{"descendant", source, "next", "accept", "accept"},
		{"present outside default history", newer, "main", "accept", ""},
		{"wrong repository", source, "main", "accept", ""},
		{"access denied", source, "main", "accept", ""},
		{"external review", nil, "", "accept", "accept"},
		{"no work ref", pinned, "", "accept", "accept"},
		{"rework", source, "", "rework", "rework"},
		{"verification only", nil, "", "rework", "rework"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPushFixture(t)
			f.task.Status, f.task.AssigneeID, f.task.ResultSource = domain.Completed, "agent_author", tc.source
			f.task.ActiveRun.Kind = domain.VerificationRun
			f.task.Result = &domain.Result{RunID: "run_author", SpecGeneration: f.task.SpecGeneration}
			if tc.name == "verification only" {
				f.project.Verifiers, f.project.Delegates = []string{f.me.ID}, nil
			}
			launch := Launch{Phase: domain.VerificationRun, AgentID: f.me.ID, ExecutorAgent: &f.me, Project: &f.project, Task: &f.task}
			reply := provider.Reply{Outcome: "reviewed", Decision: tc.decision, Summary: "Review complete", Evidence: []string{"Checked the fixture"}}
			raw, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			j := local.Journal{ID: "invocation_review", Kind: domain.VerificationRun, TaskID: f.task.ID, RunID: f.task.ActiveRun.ID,
				SpecGeneration: f.task.SpecGeneration, Claim: &domain.ClaimRequest{ResultGeneration: f.task.ResultGeneration},
				CreatedAt: time.Now().Unix(), State: "reply-prepared", Reply: bytes.Clone(raw)}
			if err := f.engine.State.SaveJournal(ctx, j); err != nil {
				t.Fatal(err)
			}
			artifact := domain.DeliveryArtifact{ID: "artifact_test", RepositoryID: repoID, ProjectID: f.project.ID, Kind: "git-bundle",
				Size: int64(len(bundle)), SHA256: domain.Hash(string(bundle))}
			var report domain.ReportRequest
			var reports, reads, downloads int
			f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				switch r.Method + " " + r.URL.Path {
				case "GET " + api.Path("repositories", repoID):
					reads++
					if tc.name == "access denied" {
						return f.response(nil, domain.Fail(domain.Denied, "private diagnostic"))
					}
					repo := domain.HostedRepository{ID: repoID, ProjectID: f.project.ID, DefaultBranch: "main"}
					if tc.name == "wrong repository" {
						repo.ID = "repository_other"
					}
					if tc.source != nil {
						repo.Refs = []domain.GitRef{{Name: ref, Commit: tc.source.Commit, ArtifactID: artifact.ID}}
					}
					if tc.branch != "" {
						repo.DefaultBranch = tc.branch
						head := map[string]string{"main": first, "next": second}[tc.branch]
						repo.Refs = append(repo.Refs, domain.GitRef{Name: "refs/heads/" + tc.branch, Commit: head, ArtifactID: artifact.ID})
					}
					return f.response(repo, nil)
				case "GET " + api.Path("artifacts", artifact.ID):
					downloads++
					return f.response(artifact, nil)
				case "GET " + api.Path("artifacts", artifact.ID, "chunks"):
					return f.response(domain.FileChunk{FileID: artifact.ID, SHA256: artifact.SHA256, Data: bundle}, nil)
				case "POST " + api.Path("tasks", f.task.ID, "report"):
					reports++
					if err := json.NewDecoder(r.Body).Decode(&report); err != nil {
						return nil, err
					}
					return f.response(domain.ReportOutcome{Accepted: true, Task: f.task, Run: domain.Run{ID: j.RunID, State: report.Outcome}}, nil)
				default:
					t.Errorf("unexpected verification request %s %s", r.Method, r.URL.Path)
					return f.response(nil, domain.Fail(domain.Invalid, "unexpected request"))
				}
			})
			if err := f.engine.finishExecution(ctx, &j, launch, reply); err != nil {
				t.Fatal(err)
			}
			wantOutcome := "completed"
			if tc.want == "" {
				wantOutcome = "paused"
				if len(report.Evidence) != 0 || report.Summary == "" || report.Summary == reply.Summary || strings.Contains(report.Summary, "private diagnostic") {
					t.Errorf("missing or unsafe pause explanation: %q", report.Summary)
				}
			}
			wantApproval := tc.want == "rework" && tc.name != "verification only"
			if reports != 1 || report.Outcome != wantOutcome || report.Decision != tc.want || report.ApproveRework != wantApproval ||
				report.SafeToRetry || report.RunID != j.RunID || report.ResultGeneration != f.task.ResultGeneration || report.OperationID != j.ID+".report" {
				t.Fatalf("unexpected verification report (%d calls): %+v", reports, report)
			}
			checkRequired := tc.source != nil && tc.source.Ref != "" && tc.decision == "accept"
			ancestryRequired := tc.branch == "next" || tc.source == newer
			if (reads == 1) != checkRequired || reads > 1 || (downloads == 1) != ancestryRequired || downloads > 1 || f.executor.invocations.Load() != 0 {
				t.Fatal("unexpected repository checks, downloads or inference", reads, downloads, f.executor.invocations.Load())
			}
			saved, err := f.engine.State.Journal(ctx, j.ID)
			if err != nil || saved.State != "done" || !bytes.Equal(saved.Reply, raw) {
				t.Fatal("private verification reply changed or did not settle", saved.State, err)
			}
			if pending, err := f.engine.State.Outbox(ctx); err != nil || len(pending) != 0 {
				t.Fatal("verification report left in outbox", len(pending), err)
			}
		})
	}
}
