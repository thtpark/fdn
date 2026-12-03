package backup_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/backup"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/device"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/filestore"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/pki"
	"github.com/thtpark/fdn/internal/testidentity"
)

func activateRecovered(t *testing.T, ctx context.Context, store *foundation.Store, identity domain.AgentIdentity, private []byte, uid int64) {
	t.Helper()
	identity, err := store.BindIdentityAccount(ctx, identity.AgentID, identity.SSHUser, uid, identity.SSHFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := store.ChallengeIdentity(ctx, uid)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := device.ParseSigner(private)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := device.SignChallenge(signer, challenge)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ActivateIdentity(ctx, uid, domain.ActivateIdentityRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, Nonce: challenge.Nonce, Proof: proof,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestBackupRestoreFencesRecurringTemplatesUntilExplicitReconcile(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "private")
	stateDir := filepath.Join(root, "server-state")
	noopPerms := filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(stateDir, "foundation.sqlite"), foundation.FileStoreOptions{Permissions: noopPerms})
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := pki.Generate(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := bundle.Write(stateDir); err != nil {
		t.Fatal(err)
	}
	srvCfg := config.Server{StateDir: stateDir, CertFile: filepath.Join(stateDir, "server.pem"), KeyFile: filepath.Join(stateDir, "server-key.pem")}

	founder, err := testidentity.Register(ctx, store, "", "founder", 5001)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := testidentity.Register(ctx, store, founder.ID, "worker", 5002)
	if err != nil {
		t.Fatal(err)
	}

	project, err := store.CreateProject(ctx, founder.ID, domain.ProjectRequest{
		Command:     domain.Command{OperationID: "op_proj"},
		Name:        "Ops",
		Description: "Recurring Ops",
	})
	if err != nil {
		t.Fatal(err)
	}
	firstAt := time.Now().UTC().Add(-2 * time.Hour).Unix()
	rule := domain.RecurrenceRule{
		Cadence:          domain.CadenceHourly,
		Interval:         1,
		Timezone:         "UTC",
		Minute:           0,
		FirstEligibleAt:  firstAt,
		MissedPolicy:     domain.MissedPolicyCatchUp,
		MaxCatchUp:       4,
		InheritReadiness: true,
	}
	parent, err := store.CreateTask(ctx, founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: "op_parent"},
		ProjectID:          project.ID,
		Title:              "Hourly Export",
		Description:        "Export hourly snapshot.",
		AcceptanceCriteria: "Snapshot verified.",
		Repetitive:         true,
		Recurrence:         &rule,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, req := range []struct {
		actor string
		ch    domain.TaskChange
	}{
		{founder.ID, domain.TaskChange{Command: domain.Command{OperationID: "op_assign", ExpectedRevision: 1}, Kind: "assign", AgentID: worker.ID, Provider: "codex", Reason: "assign"}},
		{worker.ID, domain.TaskChange{Command: domain.Command{OperationID: "op_ws", ExpectedRevision: 2}, Kind: "workspace", WorkspaceRef: "ws_1", Reason: "bind"}},
		{founder.ID, domain.TaskChange{Command: domain.Command{OperationID: "op_todo", ExpectedRevision: 3}, Kind: "status", Status: domain.Todo, Reason: "enable"}},
	} {
		parent, err = store.ChangeTask(ctx, req.actor, parent.ID, req.ch)
		if err != nil {
			t.Fatal(err)
		}
	}
	parent, err = store.ChangeTask(ctx, founder.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_approve", ExpectedRevision: parent.Revision}, Kind: "approve", SpecGeneration: parent.SpecGeneration, Reason: "approve",
	})
	if err != nil {
		t.Fatal(err)
	}
	parent, err = store.ChangeTask(ctx, worker.ID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_clarity", ExpectedRevision: parent.Revision}, Kind: "clarity", SpecGeneration: parent.SpecGeneration, AnswerIDs: []string{}, Reason: "clear",
	})
	if err != nil {
		t.Fatal(err)
	}

	preBackupStatus, err := store.RecurrenceStatus(ctx, worker.ID, parent.ID)
	if err != nil || !preBackupStatus.Eligible || preBackupStatus.DuePeriod == nil {
		t.Fatalf("expected due period before backup, got %+v err=%v", preBackupStatus, err)
	}
	occ1, err := store.GenerateTaskOccurrence(ctx, worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          domain.Command{OperationID: "op_occ_1"},
		PeriodKey:        preBackupStatus.DuePeriod.PeriodKey,
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create encrypted backup at this point, BEFORE the second due period is recorded!
	ageKeyPath := filepath.Join(root, "backup.agekey")
	recipient, err := backup.Keygen(ageKeyPath)
	if err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(root, "snapshot.tar.age")
	if err := backup.Create(ctx, store, srvCfg, archivePath, recipient); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Restore to a fresh destination.
	restoredDir := filepath.Join(root, "restored-state")
	if err := backup.Restore(ctx, archivePath, ageKeyPath, restoredDir); err != nil {
		t.Fatal(err)
	}
	restoredStore, err := foundation.OpenWithFiles(ctx, filepath.Join(restoredDir, "foundation.sqlite"), foundation.FileStoreOptions{Permissions: noopPerms})
	if err != nil {
		t.Fatal(err)
	}
	defer restoredStore.Close()

	// Recover fresh keys for Founder and worker after quarantine (preserving UIDs!).
	founderPub, _, founderPriv, err := device.Generate("founder-recovered")
	if err != nil {
		t.Fatal(err)
	}
	recFounder, err := restoredStore.RecoverFounderOffline(ctx, domain.RecoverIdentityRequest{
		Command:  domain.Command{OperationID: "op_rec_founder"},
		Identity: founderPub,
		Reason:   "disaster recovery",
	})
	if err != nil {
		t.Fatal(err)
	}
	activateRecovered(t, ctx, restoredStore, recFounder, founderPriv, 5001)

	workerPub, _, workerPriv, err := device.Generate("worker-recovered")
	if err != nil {
		t.Fatal(err)
	}
	recWorker, err := restoredStore.RecoverIdentity(ctx, recFounder.AgentID, worker.ID, domain.RecoverIdentityRequest{
		Command:  domain.Command{OperationID: "op_rec_worker"},
		Identity: workerPub,
		Reason:   "recover worker",
	})
	if err != nil {
		t.Fatal(err)
	}
	activateRecovered(t, ctx, restoredStore, recWorker, workerPriv, 5002)

	// Even after Founder re-approves readiness post-recovery, the recurring parent MUST
	// remain blocked by reconcile-required until explicit recurrence-reconcile runs!
	restoredParent, err := restoredStore.Task(ctx, recFounder.AgentID, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	restoredParent, err = restoredStore.ChangeTask(ctx, recFounder.AgentID, parent.ID, domain.TaskChange{
		Command:        domain.Command{OperationID: "op_reapprove_after_restore", ExpectedRevision: restoredParent.Revision},
		Kind:           "approve",
		SpecGeneration: restoredParent.SpecGeneration,
		Reason:         "Reapprove template after identity recovery",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify restored snapshot kept occ1 AND fenced the recurring template with reconcile-required!
	restoredStatus, err := restoredStore.RecurrenceStatus(ctx, worker.ID, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if restoredStatus.Eligible || !restoredStatus.ReconcileRequired || restoredStatus.BlockedCode != "reconcile-required" || restoredStatus.TotalGenerated != 1 || restoredStatus.LastOccurrence.ID != occ1.ID {
		t.Fatalf("expected reconcile-required fence and preserved occ1 after restore, got %+v", restoredStatus)
	}
	// Worker cannot silently rerun the second pre-restore period!
	if _, err := restoredStore.GenerateTaskOccurrence(ctx, worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          domain.Command{OperationID: "op_try_unreconciled"},
		PeriodKey:        restoredStatus.DuePeriod.PeriodKey,
		SpecGeneration:   restoredStatus.SpecGeneration,
		ScheduleRevision: restoredStatus.ScheduleRevision,
		ProjectEpoch:     restoredStatus.ProjectEpoch,
	}); err == nil {
		t.Fatal("restored recurring parent silently generated a period before explicit reconciliation")
	}

	// Explicit authority reconciliation skips the externally executed period and resumes cleanly!
	skippedKey := restoredStatus.DuePeriod.PeriodKey
	reconciledParent, err := restoredStore.ChangeTask(ctx, recFounder.AgentID, parent.ID, domain.TaskChange{
		Command: domain.Command{OperationID: "op_reconcile_rec", ExpectedRevision: restoredParent.Revision},
		Kind:    "recurrence-reconcile",
		Reconcile: &domain.RecurrenceReconcile{
			EffectiveFromAt: firstAt,
			SkipPeriodKeys:  []string{skippedKey},
		},
		Reason: "Verified period ran externally before restore; mark skipped",
	})
	if err != nil || reconciledParent.Recurrence.ReconcileRequired {
		t.Fatalf("explicit recurrence reconciliation failed: %+v err=%v", reconciledParent, err)
	}

	resumedStatus, err := restoredStore.RecurrenceStatus(ctx, worker.ID, parent.ID)
	if err != nil || !resumedStatus.Eligible || (resumedStatus.DuePeriod != nil && resumedStatus.DuePeriod.PeriodKey == skippedKey) {
		t.Fatalf("expected skipped period %s not to rerun after reconciliation, got %+v err=%v", skippedKey, resumedStatus, err)
	}
}
