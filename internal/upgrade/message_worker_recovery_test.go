package upgrade

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

func TestNativeDeniedExecutionDoesNotPrepareAfterFailureAcknowledgement(t *testing.T) {
	n, rec, signer, key := nativeFixture(t)
	permit := preparePermit(t, n, rec, signer, key)
	source := domain.Message{ID: "message_revoked", SenderID: permit.ActorID, RecipientID: n.Policy.TargetID, Revision: 1,
		Request: &domain.MessageActionState{State: "queued", Action: domain.MessageAction{Kind: "upgrade", Upgrade: &permit}}}
	var states []string
	n.Mailbox = func(_ context.Context, req domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
		if req.Report == nil {
			return domain.MessageWorkerReply{Messages: []domain.Message{source}}, nil
		}
		states = append(states, req.Report.State)
		if req.Report.State == "executing" {
			return domain.MessageWorkerReply{}, domain.Fail(domain.Denied, "authorization expired after acceptance")
		}
		source.Request.State = req.Report.State
		source.Revision++
		return domain.MessageWorkerReply{Message: &source}, nil
	}
	before := len(rec.calls)
	if handled, err := n.MessageStep(context.Background()); err != nil || !handled || len(rec.calls) != before ||
		!slices.Equal(states, []string{"accepted", "executing", "failed"}) {
		t.Fatalf("denied execution reached preparation or lost its refusal: states=%v calls=%d err=%v", states, len(rec.calls)-before, err)
	}
	for _, path := range []string{"message-inflight.json", filepath.Join(permit.Proposal.Challenge.ID, "job.json")} {
		if _, err := os.Lstat(filepath.Join(n.Policy.StateDir, path)); !os.IsNotExist(err) {
			t.Fatal("unexpected active record after terminal failure", path, err)
		}
	}
}

func TestNativeExecutingRecoveryChecksExactEvidenceWithoutRunningInstallation(t *testing.T) {
	for _, scenario := range []string{"expired-after-start", "changed-permit", "changed-archive", "interrupted-check", "delayed-services"} {
		t.Run(scenario, func(t *testing.T) {
			n, rec, signer, key := nativeFixture(t)
			rec.clearFence = true
			permit := preparePermit(t, n, rec, signer, key)
			// The native start lease was valid at admission. The backup and
			// installation can legitimately outlast the short admission window.
			rec.afterBackup = func() { n.Now = func() time.Time { return time.Unix(permit.ExpiresAt+3600, 0) } }
			ctx := context.Background()
			var verified domain.UpgradeNativeReply
			for _, action := range []string{"prepare", "apply"} {
				var err error
				verified, err = n.Handle(ctx, domain.UpgradeNativeRequest{Action: action, ID: permit.Proposal.Challenge.ID, Permit: &permit})
				if err != nil {
					t.Fatal(err)
				}
			}
			if verified.State != "verified" || !verified.ResumeSafe || n.Now().Unix() <= permit.ExpiresAt {
				t.Fatal("fixture did not outlive authorization")
			}
			path := filepath.Join(n.Policy.StateDir, "message-inflight.json")
			if scenario == "changed-permit" {
				permit.Proposal.Reason = "An unrelated later request"
				var err error
				permit.Signature, err = SignPermit(permit, signer)
				if err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "changed-archive" {
				if err := os.WriteFile(filepath.Join(n.Policy.StateDir, permit.Proposal.Challenge.ID, coldBackupArchive), []byte("changed"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			progress := nativeMessageProgress{Message: domain.Message{ID: "message_admitted", SenderID: permit.ActorID, RecipientID: n.Policy.TargetID, Revision: 3,
				Request: &domain.MessageActionState{State: "executing", Action: domain.MessageAction{Kind: "upgrade", Upgrade: &permit}}}}
			if err := config.Write(path, progress); err != nil {
				t.Fatal(err)
			}
			n.Lease = func(context.Context, domain.UpgradeLeaseRequest) (domain.UpgradeLease, error) {
				t.Fatal("recovery asked for fresh execution authority")
				return domain.UpgradeLease{}, nil
			}
			before := len(rec.calls)
			var reports []domain.MessageActionReport
			n.Mailbox = func(_ context.Context, req domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
				if req.MessageID != progress.ID || req.Report == nil || req.Report.ExpectedRevision != progress.Revision {
					t.Fatal("wrong recovery request", req)
				}
				reports = append(reports, *req.Report)
				if req.Report.State == "completed" && len(reports) == 1 {
					return domain.MessageWorkerReply{}, io.ErrUnexpectedEOF
				}
				ack := progress.Message
				ack.Revision++
				state := *ack.Request
				state.State = req.Report.State
				state.UpgradeResult = req.Report.UpgradeResult
				ack.Request = &state
				return domain.MessageWorkerReply{Message: &ack}, nil
			}
			if scenario == "interrupted-check" {
				stopped, cancel := context.WithCancel(ctx)
				cancel()
				if handled, err := n.ControlStep(stopped); !handled || !errors.Is(err, context.Canceled) || len(reports) != 0 {
					t.Fatal("interruption manufactured a terminal result", err, reports)
				}
				var retained nativeMessageProgress
				if err := config.Read(path, &retained); err != nil || !reflect.DeepEqual(retained, progress) {
					t.Fatal("verified request not preserved", err)
				}
			}
			if scenario == "delayed-services" {
				n.CheckServices = func(context.Context) error {
					n.CheckServices = func(context.Context) error { return nil }
					return domain.Fail(domain.Unavailable, "services are starting")
				}
			}
			handled, err := n.ControlStep(ctx)
			if !handled || len(reports) != 1 {
				t.Fatal("missing exact report", handled, err)
			}
			if scenario == "changed-permit" || scenario == "changed-archive" {
				if domain.AsFault(err).Code != domain.Conflict || reports[0].State != "failed" || reports[0].UpgradeResult != nil {
					t.Fatal("mismatched evidence adopted", err, reports)
				}
			} else {
				if !errors.Is(err, io.ErrUnexpectedEOF) || reports[0].State != "completed" || reports[0].UpgradeResult == nil {
					t.Fatal("lost delivery was hidden or valid completion was lost", err, reports)
				}
				got := *reports[0].UpgradeResult
				if ValidateResult(permit, got) != nil || got.BackupSHA256 != verified.BackupSHA256 || !got.ResumeSafe {
					t.Fatal("unbound native result", got)
				}
				observations := len(rec.calls)
				if handled, err := n.ControlStep(ctx); err != nil || !handled || len(rec.calls) != observations || len(reports) != 2 || !reflect.DeepEqual(reports[0], reports[1]) {
					t.Fatal("lost completion was not replayed exactly", err)
				}
			}
			if _, err := os.Lstat(path); !os.IsNotExist(err) {
				t.Fatal("terminal receipt left an active outbox", err)
			}
			for _, call := range rec.calls[before:] {
				switch call.Path {
				case "/usr/bin/tar", "/bin/sh", "/usr/bin/systemctl", "/bin/launchctl", "/usr/bin/dpkg":
					t.Fatal("replayed native mutation", call.Path)
				}
			}
		})
	}
}

func TestNativeRecoveryRejectsChangedAcknowledgementParties(t *testing.T) {
	for _, change := range []string{"sender", "sender-generation", "recipient-generation"} {
		t.Run(change, func(t *testing.T) {
			n, rec, signer, key := nativeFixture(t)
			permit := preparePermit(t, n, rec, signer, key)
			const id = "message_replay"
			progress := nativeMessageProgress{
				Message: domain.Message{
					ID: id, SenderID: permit.ActorID, RecipientID: n.Policy.TargetID, Revision: 3,
					Request: &domain.MessageActionState{
						State: "executing", Action: domain.MessageAction{Kind: "upgrade", Upgrade: &permit},
						SenderGeneration: permit.ActorGeneration, RecipientGeneration: permit.Proposal.Challenge.Generation,
					},
				},
				PendingReport: &domain.MessageActionReport{Command: domain.Command{
					OperationID: "native-request." + id + ".failed", ExpectedRevision: 3},
					State: "failed", Reason: "Inspect retained native evidence.",
				},
			}
			path := filepath.Join(n.Policy.StateDir, "message-inflight.json")
			if err := config.Write(path, progress); err != nil {
				t.Fatal(err)
			}
			n.Mailbox = func(_ context.Context, cmd domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
				if cmd.MessageID != id || !reflect.DeepEqual(cmd.Report, progress.PendingReport) {
					t.Fatal("original outbox proposal changed")
				}
				ack := progress.Message
				ack.Revision++
				state := *ack.Request
				state.State = "failed"
				ack.Request = &state
				switch change {
				case "sender":
					ack.SenderID = "agent_other"
				case "sender-generation":
					state.SenderGeneration++
				case "recipient-generation":
					state.RecipientGeneration++
				}
				return domain.MessageWorkerReply{Message: &ack}, nil
			}
			before := len(rec.calls)
			if handled, err := n.ControlStep(context.Background()); !handled || err == nil || domain.AsFault(err).Code != domain.Unavailable || len(rec.calls) != before {
				t.Fatal("changed acknowledgement accepted", handled, err)
			}
			var retained nativeMessageProgress
			if err := config.Read(path, &retained); err != nil || !reflect.DeepEqual(retained, progress) {
				t.Fatal("mismatched acknowledgement erased original proposal", err)
			}
		})
	}
}
