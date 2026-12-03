package foundation

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/database"
	"github.com/thtpark/fdn/internal/domain"
)

func TestSQL15MigrationPreservesSQL14AndRefusesRollback(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "private", "foundation.sqlite")
	oldDB, err := database.Open(ctx, path, serverSchemas()[:14], 5)
	if err != nil {
		t.Fatal(err)
	}
	var ver int
	if err := oldDB.QueryRowContext(ctx, "PRAGMA user_version").Scan(&ver); err != nil || ver != 14 {
		t.Fatalf("expected SQL14 setup, got %d err=%v", ver, err)
	}
	if _, err := oldDB.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES('sql14_sentinel','preserved')"); err != nil {
		t.Fatal(err)
	}
	if err := oldDB.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := OpenWithFiles(ctx, path, FileStoreOptions{Permissions: &recordingFilePermissions{readers: make(map[string][]uint32)}})
	if err != nil {
		t.Fatal(err)
	}
	var newVer int
	var sentinel string
	if err := store.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&newVer); err != nil || newVer != len(serverSchemas()) {
		t.Fatalf("expected SQL15 (%d), got %d err=%v", len(serverSchemas()), newVer, err)
	}
	if err := store.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='sql14_sentinel'").Scan(&sentinel); err != nil || sentinel != "preserved" {
		t.Fatalf("SQL15 lost SQL14 data: %q err=%v", sentinel, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := database.Open(ctx, path, serverSchemas()[:14], 5); err == nil {
		t.Fatal("SQL14 binary unexpectedly opened an upgraded SQL15 database")
	}
}

func prepareRecurringParent(t *testing.T, f *fixture, project domain.Project, rule domain.RecurrenceRule, approverID string, attachmentIDs, inputFileIDs, pubVersionIDs []string) domain.Task {
	t.Helper()
	ctx := context.Background()
	parent, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:               op(),
		ProjectID:             project.ID,
		Title:                 "Weekly security digest",
		Description:           "Compile weekly security summary using pinned checklist.",
		AcceptanceCriteria:    "Publish digest entry with verified checks.",
		Repetitive:            true,
		Recurrence:            &rule,
		AttachmentIDs:         attachmentIDs,
		InputFileIDs:          inputFileIDs,
		PublicationVersionIDs: pubVersionIDs,
	})
	if err != nil {
		t.Fatal(err)
	}
	assign := domain.TaskChange{Command: op(), Kind: "assign", AgentID: f.worker.ID, Provider: "codex", Reason: "Assign recurring worker"}
	assign.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.founder.ID, parent.ID, assign)
	if err != nil {
		t.Fatal(err)
	}
	ws := domain.TaskChange{Command: op(), Kind: "workspace", WorkspaceRef: "ws_recurring_01", Reason: "Bind worker workspace"}
	ws.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.worker.ID, parent.ID, ws)
	if err != nil {
		t.Fatal(err)
	}
	todo := domain.TaskChange{Command: op(), Kind: "status", Status: domain.Todo, Reason: "Enable recurring template"}
	todo.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.founder.ID, parent.ID, todo)
	if err != nil {
		t.Fatal(err)
	}
	approve := domain.TaskChange{Command: op(), Kind: "approve", SpecGeneration: parent.SpecGeneration, Reason: "Approve recurring template"}
	approve.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, approverID, parent.ID, approve)
	if err != nil {
		t.Fatal(err)
	}
	clarity := domain.TaskChange{Command: op(), Kind: "clarity", SpecGeneration: parent.SpecGeneration, AnswerIDs: []string{}, Reason: "Reviewed recurring specification"}
	clarity.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.worker.ID, parent.ID, clarity)
	if err != nil {
		t.Fatal(err)
	}
	return parent
}

func TestRecurrencePhase6PublicationPinsGrantsAndDeletedAttachments(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Ops", Description: "Operations"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Shared attachment, shared skill publication (v1), and private owner-granted input file.
	sharedAtt := publishFile(t, f, readyFile(t, f, f.founder.ID, []byte("shared runbook attachment"), "", false))
	skillAtt := publishFile(t, f, readyFile(t, f, f.founder.ID, []byte("skill v1 helper data"), "", false))
	pubV1, err := f.s.CreatePublication(ctx, f.founder.ID, domain.PublicationRequest{
		Command:       op(),
		Kind:          "skill",
		Scope:         domain.ProjectNotes,
		TargetID:      project.ID,
		Title:         "Audit Skill",
		Body:          "Follow v1 checklist strictly.",
		AttachmentIDs: []string{skillAtt.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Mutable publication IDs must be rejected; pins require immutable publication_version IDs.
	_, err = f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:               op(),
		ProjectID:             project.ID,
		Title:                 "Bad Pin",
		Description:           "Desc",
		AcceptanceCriteria:    "Criteria",
		PublicationVersionIDs: []string{pubV1.ID},
	})
	assertCode(t, err, domain.Invalid)

	privateInput := readyFile(t, f, f.other.ID, []byte("private feed credentials-free input"), "", false)
	// Grant founder (task creator) first, NOT worker yet -> assigning worker must fail without broadening readership!
	grantFounder := domain.FileGrantRequest{Command: op(), AgentID: f.founder.ID, Reason: "allow creator to reference"}
	grantFounder.ExpectedRevision = privateInput.Revision
	privateInput, err = f.s.GrantFile(ctx, f.other.ID, privateInput.ID, grantFounder)
	if err != nil {
		t.Fatal(err)
	}

	f.now = time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC) // Monday 08:00 UTC
	rule := domain.RecurrenceRule{
		Cadence:          domain.CadenceWeekly,
		Interval:         1,
		Timezone:         "UTC",
		Hour:             9,
		Minute:           0,
		Weekdays:         []int{1},
		FirstEligibleAt:  f.now.Unix(),
		MissedPolicy:     domain.MissedPolicySkip,
		InheritReadiness: true,
	}

	draftParent, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:               op(),
		ProjectID:             project.ID,
		Title:                 "Pinned Audit",
		Description:           "Run audit.",
		AcceptanceCriteria:    "Report findings.",
		Repetitive:            true,
		Recurrence:            &rule,
		AttachmentIDs:         []string{sharedAtt.ID},
		InputFileIDs:          []string{privateInput.ID},
		PublicationVersionIDs: []string{pubV1.VersionID},
	})
	if err != nil {
		t.Fatal(err)
	}
	assignFail := domain.TaskChange{Command: op(), Kind: "assign", AgentID: f.worker.ID, Provider: "codex", Reason: "try assign without file grant"}
	assignFail.ExpectedRevision = draftParent.Revision
	_, err = f.s.ChangeTask(ctx, f.founder.ID, draftParent.ID, assignFail)
	assertCode(t, err, domain.Denied)
	// Verify readership was NOT broadened to f.worker!
	_, err = f.s.File(ctx, f.worker.ID, privateInput.ID)
	assertCode(t, err, domain.Denied)

	// Explicit owner grant to f.worker allows setup.
	grantWorker := domain.FileGrantRequest{Command: op(), AgentID: f.worker.ID, Reason: "grant recurring worker"}
	grantWorker.ExpectedRevision = privateInput.Revision
	privateInput, err = f.s.GrantFile(ctx, f.other.ID, privateInput.ID, grantWorker)
	if err != nil {
		t.Fatal(err)
	}

	parent := prepareRecurringParent(t, f, project, rule, f.founder.ID, []string{sharedAtt.ID}, []string{privateInput.ID}, []string{pubV1.VersionID})

	// 2. Update publication to v2 BEFORE first period becomes due -> generated child MUST stay pinned to v1!
	newBody := "Updated v2 instructions that were never approved on the template."
	pubChange := domain.PublicationChange{Command: op(), Body: &newBody, Reason: "publish v2"}
	pubChange.ExpectedRevision = pubV1.Revision
	pubV2, err := f.s.ChangePublication(ctx, f.founder.ID, pubV1.ID, pubChange)
	if err != nil || pubV2.VersionID == pubV1.VersionID {
		t.Fatalf("expected new publication version, got %+v err=%v", pubV2, err)
	}

	// Advance clock to Monday 09:05 UTC (period 1 due).
	f.now = time.Date(2026, 12, 7, 9, 5, 0, 0, time.UTC)
	recStatus, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || !recStatus.Eligible || recStatus.DuePeriod == nil || recStatus.DuePeriod.PeriodKey != "weekly:2026-12-07" {
		t.Fatalf("expected weekly:2026-12-07 due, got %+v err=%v", recStatus, err)
	}
	occ1, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        recStatus.DuePeriod.PeriodKey,
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
		BusyDeferredSec:  120,
	})
	if err != nil {
		t.Fatal(err)
	}
	if occ1.SchedulingLagSec != 300 || occ1.BusyDeferredSec != 120 || occ1.EligibleLatencySec != 180 {
		t.Fatalf("unexpected latency metrics: %+v", occ1)
	}
	child1, err := f.s.Task(ctx, f.worker.ID, occ1.ChildTaskID)
	if err != nil {
		t.Fatal(err)
	}
	if len(child1.PublicationPins) != 1 || child1.PublicationPins[0].VersionID != pubV1.VersionID || child1.PublicationPins[0].SHA256 != pubV1.SHA256 {
		t.Fatalf("child silently drifted from pinned publication v1: %+v", child1.PublicationPins)
	}

	// 3. Withdraw private file grant BEFORE child1 is claimed AND before week 2 is generated!
	revokeWorker := domain.FileGrantRequest{Command: op(), AgentID: f.worker.ID, Revoke: true, Reason: "withdraw grant"}
	revokeWorker.ExpectedRevision = privateInput.Revision
	privateInput, err = f.s.GrantFile(ctx, f.other.ID, privateInput.ID, revokeWorker)
	if err != nil {
		t.Fatal(err)
	}
	// Claiming child1 must fail closed with Denied!
	token1 := domain.NewToken()
	claimReq := domain.ClaimRequest{Command: op(), SpecGeneration: child1.SpecGeneration, TokenHash: domain.Hash(token1), Provider: "codex"}
	claimReq.ExpectedRevision = child1.Revision
	_, err = f.s.Claim(ctx, f.worker.ID, child1.ID, claimReq)
	assertCode(t, err, domain.Denied)

	// Week 2 generation must ALSO block with file-grant-withdrawn!
	f.now = time.Date(2026, 12, 14, 9, 5, 0, 0, time.UTC)
	blockedGrantStatus, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || blockedGrantStatus.Eligible || blockedGrantStatus.BlockedCode != "file-grant-withdrawn" {
		t.Fatalf("expected file-grant-withdrawn block, got %+v err=%v", blockedGrantStatus, err)
	}
	_, err = f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "weekly:2026-12-14",
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	})
	assertCode(t, err, domain.Denied)

	// Restore grant, then delete the pinned skill attachment -> blocks with attachment-unavailable!
	regrant := domain.FileGrantRequest{Command: op(), AgentID: f.worker.ID, Reason: "regrant worker"}
	regrant.ExpectedRevision = privateInput.Revision
	if _, err := f.s.GrantFile(ctx, f.other.ID, privateInput.ID, regrant); err != nil {
		t.Fatal(err)
	}
	delAtt := domain.FileChangeRequest{Command: op(), Reason: "remove attachment bytes"}
	delAtt.ExpectedRevision = skillAtt.Revision
	if _, err := f.s.DeleteFile(ctx, f.founder.ID, skillAtt.ID, delAtt); err != nil {
		t.Fatal(err)
	}
	blockedAttStatus, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || blockedAttStatus.Eligible || blockedAttStatus.BlockedCode != "attachment-unavailable" {
		t.Fatalf("expected attachment-unavailable block, got %+v err=%v", blockedAttStatus, err)
	}
	_, err = f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "weekly:2026-12-14",
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	})
	assertCode(t, err, domain.Prerequisite)
}

func TestRecurrenceUniquenessReplayCompetingProposalsInheritanceAndCatchUp(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	delegate := f.enroll(t, "delegate")
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Platform", Description: "Platform"})
	if err != nil {
		t.Fatal(err)
	}
	grantDel := domain.GrantRequest{Command: op(), AgentID: delegate.ID}
	grantDel.ExpectedRevision = project.Revision
	project, err = f.s.Delegate(ctx, f.founder.ID, project.ID, grantDel)
	if err != nil {
		t.Fatal(err)
	}

	// Marker-only repetitive parent stays completely inert.
	inert, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:            op(),
		ProjectID:          project.ID,
		Title:              "Inert Marker",
		Description:        "Marker only",
		AcceptanceCriteria: "None",
		Repetitive:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	inertStatus, err := f.s.RecurrenceStatus(ctx, f.founder.ID, inert.ID)
	if err != nil || inertStatus.Configured || inertStatus.Eligible || inertStatus.BlockedCode != "schedule-unconfigured" {
		t.Fatalf("marker-only parent did not stay inert: %+v err=%v", inertStatus, err)
	}

	// 1. Default InheritReadiness=false, MissedPolicy=catch-up (MaxCatchUp=2) across 4 missed daily periods.
	f.now = time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	rule := domain.RecurrenceRule{
		Cadence:          domain.CadenceDaily,
		Interval:         1,
		Timezone:         "UTC",
		Hour:             9,
		Minute:           0,
		FirstEligibleAt:  f.now.Unix(),
		MissedPolicy:     domain.MissedPolicyCatchUp,
		MaxCatchUp:       2,
		InheritReadiness: false,
	}
	parent := prepareRecurringParent(t, f, project, rule, delegate.ID, nil, nil, nil)

	// Offline across Dec 1, Dec 2, Dec 3, Dec 4 -> wake at Dec 4 10:00 UTC.
	// Only Dec 3 and Dec 4 (last 2 periods) are eligible, in chronological order!
	f.now = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	st, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || !st.Eligible || st.PendingDueCount != 2 || st.DuePeriod.PeriodKey != "daily:2026-12-03" {
		t.Fatalf("expected 2 bounded catch-up periods starting at daily:2026-12-03, got %+v err=%v", st, err)
	}

	// Lost-response replay (same operation_id) resolves to exact same child; competing proposal (new operation_id) gets Conflict!
	reqDec3 := domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "daily:2026-12-03",
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	}
	occDec3, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, reqDec3)
	if err != nil {
		t.Fatal(err)
	}
	replayedDec3, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, reqDec3)
	if err != nil || replayedDec3.ID != occDec3.ID || replayedDec3.ChildTaskID != occDec3.ChildTaskID {
		t.Fatalf("lost-response replay did not resolve to same child: %+v vs %+v err=%v", replayedDec3, occDec3, err)
	}
	competingDec3 := reqDec3
	competingDec3.Command = op()
	_, err = f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, competingDec3)
	assertCode(t, err, domain.Conflict)

	// Default InheritReadiness=false creates child with Readiness==nil (cannot be claimed without per-child approval!).
	childDec3, err := f.s.Task(ctx, f.worker.ID, occDec3.ChildTaskID)
	if err != nil || childDec3.Readiness != nil {
		t.Fatalf("expected unapproved child under default InheritReadiness=false, got %+v err=%v", childDec3, err)
	}
	tok := domain.NewToken()
	badClaim := domain.ClaimRequest{Command: op(), SpecGeneration: childDec3.SpecGeneration, TokenHash: domain.Hash(tok), Provider: "codex"}
	badClaim.ExpectedRevision = childDec3.Revision
	_, err = f.s.Claim(ctx, f.worker.ID, childDec3.ID, badClaim)
	assertCode(t, err, domain.Prerequisite)

	// Generate second catch-up period (daily:2026-12-04); after that, 0 periods remain due!
	reqDec4 := reqDec3
	reqDec4.Command = op()
	reqDec4.PeriodKey = "daily:2026-12-04"
	occDec4, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, reqDec4)
	if err != nil || occDec4.ChildTaskID == occDec3.ChildTaskID {
		t.Fatalf("failed second catch-up period: %+v err=%v", occDec4, err)
	}
	afterCatchUp, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || !afterCatchUp.Eligible || afterCatchUp.DuePeriod != nil || afterCatchUp.TotalGenerated != 2 || afterCatchUp.NextPeriod.PeriodKey != "daily:2026-12-05" {
		t.Fatalf("expected catch-up complete and next=daily:2026-12-05, got %+v err=%v", afterCatchUp, err)
	}

	// 2. Enable InheritReadiness=true with IndependentVerification=true, then test revocation & withdrawal between generation and claim!
	inheritRule := rule
	inheritRule.InheritReadiness = true
	changeRec := domain.TaskChange{Command: op(), Kind: "recurrence", Recurrence: &inheritRule, Reason: "Enable readiness inheritance"}
	changeRec.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.founder.ID, parent.ID, changeRec)
	if err != nil {
		t.Fatal(err)
	}
	// Stale proposal referencing old SpecGeneration/ScheduleRevision must fail with Conflict!
	f.now = time.Date(2026, 12, 5, 9, 10, 0, 0, time.UTC)
	_, err = f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "daily:2026-12-05",
		SpecGeneration:   parent.SpecGeneration - 1,
		ScheduleRevision: parent.Recurrence.Revision - 1,
		ProjectEpoch:     project.Epoch,
	})
	assertCode(t, err, domain.Conflict)

	// Re-approve & re-clarify changed parent specification by delegate.
	policyReq := domain.TaskChange{
		Command: op(),
		Kind:    "policy",
		Policy:  &domain.ApprovalPolicy{RequiredActors: []string{delegate.ID, f.founder.ID}, IndependentReadiness: true, IndependentVerification: true},
		Reason:  "Require named independent approvers",
	}
	policyReq.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.founder.ID, parent.ID, policyReq)
	if err != nil {
		t.Fatal(err)
	}
	reApprove := domain.TaskChange{Command: op(), Kind: "approve", SpecGeneration: parent.SpecGeneration, Reason: "Delegate approves template"}
	reApprove.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, delegate.ID, parent.ID, reApprove)
	if err != nil {
		t.Fatal(err)
	}
	reClarity := domain.TaskChange{Command: op(), Kind: "clarity", SpecGeneration: parent.SpecGeneration, AnswerIDs: []string{}, Reason: "Worker reviewed updated template"}
	reClarity.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.worker.ID, parent.ID, reClarity)
	if err != nil {
		t.Fatal(err)
	}

	occDec5, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "daily:2026-12-05",
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	})
	if err != nil || !occDec5.InheritedReadiness {
		t.Fatalf("expected inherited readiness on Dec 5 child, got %+v err=%v", occDec5, err)
	}
	childDec5, err := f.s.Task(ctx, f.worker.ID, occDec5.ChildTaskID)
	if err != nil || childDec5.Readiness == nil || !childDec5.Readiness.Inherited {
		t.Fatalf("expected Inherited=true approval on childDec5, got %+v err=%v", childDec5, err)
	}

	// Withdraw approval on parent BEFORE childDec5 is claimed -> childDec5 claim MUST fail!
	withdraw := domain.TaskChange{Command: op(), Kind: "withdraw", Reason: "Pause template authority"}
	withdraw.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, f.founder.ID, parent.ID, withdraw)
	if err != nil {
		t.Fatal(err)
	}
	claimDec5 := domain.ClaimRequest{Command: op(), SpecGeneration: childDec5.SpecGeneration, TokenHash: domain.Hash(tok), Provider: "codex"}
	claimDec5.ExpectedRevision = childDec5.Revision
	_, err = f.s.Claim(ctx, f.worker.ID, childDec5.ID, claimDec5)
	assertCode(t, err, domain.Prerequisite)

	// Re-approve parent by delegate, claim and complete childDec5 -> completed remains distinct from done and requires independent verify!
	reApprove2 := domain.TaskChange{Command: op(), Kind: "approve", SpecGeneration: parent.SpecGeneration, Reason: "Restore template approval"}
	reApprove2.ExpectedRevision = parent.Revision
	parent, err = f.s.ChangeTask(ctx, delegate.ID, parent.ID, reApprove2)
	if err != nil {
		t.Fatal(err)
	}
	run, err := f.s.Claim(ctx, f.worker.ID, childDec5.ID, claimDec5)
	if err != nil {
		t.Fatal(err)
	}
	repOut, err := f.s.Report(ctx, f.worker.ID, childDec5.ID, domain.ReportRequest{
		Command:        op(),
		RunID:          run.ID,
		Token:          tok,
		SpecGeneration: childDec5.SpecGeneration,
		Outcome:        "completed",
		Summary:        "Completed Dec 5 audit",
		Evidence:       []string{"verified logs"},
	})
	if err != nil || !repOut.Accepted || repOut.Task.Status != domain.Completed {
		t.Fatalf("expected completed (not done) child outcome, got %+v err=%v", repOut, err)
	}
	// Self-verification by worker is denied; independent verification by Founder succeeds -> Done!
	badVerify := domain.TaskChange{Command: op(), Kind: "verify", SpecGeneration: repOut.Task.SpecGeneration, ResultGeneration: repOut.Task.ResultGeneration, Decision: "accept", Reason: "self"}
	badVerify.ExpectedRevision = repOut.Task.Revision
	_, err = f.s.ChangeTask(ctx, f.worker.ID, childDec5.ID, badVerify)
	assertCode(t, err, domain.Denied)

	goodVerify := badVerify
	goodVerify.OperationID = op().OperationID
	goodVerify.Reason = "Independent Founder verification"
	doneChild, err := f.s.ChangeTask(ctx, f.founder.ID, childDec5.ID, goodVerify)
	if err != nil || doneChild.Status != domain.Done {
		t.Fatalf("expected verified done child, got %+v err=%v", doneChild, err)
	}

	// Revoke delegate from project -> inherited readiness on parent immediately becomes ineligible!
	revokeDel := domain.GrantRequest{Command: op(), AgentID: delegate.ID, Revoke: true}
	revokeDel.ExpectedRevision = project.Revision
	project, err = f.s.Delegate(ctx, f.founder.ID, project.ID, revokeDel)
	if err != nil {
		t.Fatal(err)
	}
	f.now = time.Date(2026, 12, 6, 9, 5, 0, 0, time.UTC)
	revokedStatus, err := f.s.RecurrenceStatus(ctx, f.worker.ID, parent.ID)
	if err != nil || revokedStatus.Eligible || revokedStatus.BlockedCode != "inheritance-withdrawn" {
		t.Fatalf("expected inheritance-withdrawn after delegate revocation, got %+v err=%v", revokedStatus, err)
	}
}

func TestPhase8RetentionPruningPreservesOccurrencesRecoveryEvidenceAndUpdateFloor(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.now = time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "RetentionProj", Description: "Retention"})
	if err != nil {
		t.Fatal(err)
	}
	rule := domain.RecurrenceRule{
		Cadence:          domain.CadenceDaily,
		Interval:         1,
		Timezone:         "UTC",
		Hour:             9,
		Minute:           0,
		FirstEligibleAt:  f.now.Unix(),
		MissedPolicy:     domain.MissedPolicySkip,
		InheritReadiness: true,
	}
	// Capture an early update cursor before Nov 1 mutations so pruning Nov 1 leaves this cursor behind floor_sequence.
	initialUpdates, err := f.s.Updates(ctx, f.worker.ID, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	parent := prepareRecurringParent(t, f, project, rule, f.founder.ID, nil, nil, nil)
	occ, err := f.s.GenerateTaskOccurrence(ctx, f.worker.ID, parent.ID, domain.TaskOccurrenceRequest{
		Command:          op(),
		PeriodKey:        "daily:2026-11-01",
		SpecGeneration:   parent.SpecGeneration,
		ScheduleRevision: parent.Recurrence.Revision,
		ProjectEpoch:     project.Epoch,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Make one more recent change 40 days later so newest records stay within retention.
	f.now = time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	if _, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "RecentProj", Description: "Recent"}); err != nil {
		t.Fatal(err)
	}

	// Non-Founder cannot inspect or prune server retention.
	_, err = f.s.RetentionStatus(ctx, f.worker.ID)
	assertCode(t, err, domain.Denied)
	_, err = f.s.PruneRetention(ctx, f.worker.ID, domain.RetentionPruneRequest{
		Command:             op(),
		EventsMaxAgeSeconds: 7 * 86400,
		Reason:              "worker attempt",
	})
	assertCode(t, err, domain.Denied)

	before, err := f.s.RetentionStatus(ctx, f.founder.ID)
	if err != nil || len(before.Classes) == 0 {
		t.Fatalf("unexpected retention report: %+v err=%v", before, err)
	}

	// Dry-run reports counts without deleting rows.
	dryOut, err := f.s.PruneRetention(ctx, f.founder.ID, domain.RetentionPruneRequest{
		Command:                 op(),
		EventsMaxAgeSeconds:     7 * 86400,
		EventsMinKeep:           1,
		UpdateFeedMaxAgeSeconds: 7 * 86400,
		UpdateFeedMinKeep:       1,
		AuditMaxAgeSeconds:      7 * 86400,
		AuditMinKeep:            1,
		DryRun:                  true,
		Reason:                  "Preview 7-day retention",
	})
	if err != nil || !dryOut.DryRun || dryOut.EventsPruned == 0 || dryOut.UpdateFeedPruned == 0 || dryOut.AuditPruned == 0 {
		t.Fatalf("expected non-zero dry-run prune counts, got %+v err=%v", dryOut, err)
	}

	// Actual prune removes aged events/update_feed/audit, advances update_state.floor_sequence,
	// and preserves task_occurrences deduplication so daily:2026-11-01 still cannot regenerate!
	realOut, err := f.s.PruneRetention(ctx, f.founder.ID, domain.RetentionPruneRequest{
		Command:                 op(),
		EventsMaxAgeSeconds:     7 * 86400,
		EventsMinKeep:           1,
		UpdateFeedMaxAgeSeconds: 7 * 86400,
		UpdateFeedMinKeep:       1,
		AuditMaxAgeSeconds:      7 * 86400,
		AuditMinKeep:            1,
		Reason:                  "Apply 7-day retention",
	})
	if err != nil || realOut.NewUpdateFloorSeq == 0 || realOut.OccurrencesKept != 1 {
		t.Fatalf("unexpected prune outcome: %+v err=%v", realOut, err)
	}

	// Stale pre-prune update cursor fails with Conflict requiring resnapshot.
	_, err = f.s.Updates(ctx, f.worker.ID, initialUpdates.NextCursor, 50)
	assertCode(t, err, domain.Conflict)

	// Occurrence identity was retained despite event/audit/feed pruning!
	pageOcc, err := f.s.TaskOccurrences(ctx, f.worker.ID, parent.ID, "", 10)
	if err != nil || len(pageOcc.Items) != 1 || pageOcc.Items[0].ID != occ.ID {
		t.Fatalf("occurrence deduplication record was lost during retention prune: %+v err=%v", pageOcc, err)
	}
}
