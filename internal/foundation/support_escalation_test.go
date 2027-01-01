package foundation

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func setupDelegatedSupport(t *testing.T, automatic bool, extraDelegates int) (*fixture, domain.Project, []domain.Agent, domain.Agent, domain.Agent, domain.Task, domain.Task) {
	t.Helper()
	f := newFixture(t)
	ctx := t.Context()
	project, err := f.s.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{Command: op(), Name: "Delegated Support Escalation"})
	if err != nil {
		t.Fatal(err)
	}
	lead1 := f.enroll(t, "LeadOne")
	delegates := []domain.Agent{lead1}
	for i := 0; i < extraDelegates; i++ {
		delegates = append(delegates, f.enroll(t, "LeadExtra"))
	}
	for _, d := range delegates {
		project, err = f.s.Delegate(ctx, f.founder.ID, project.ID, domain.GrantRequest{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			AgentID: d.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		publishHealth(t, f.s, d.ID, observedHealth(f.now.Unix()))
	}
	helper := f.other
	backup := f.enroll(t, "BackupHelper")
	routes := []domain.SupportRoute{{Capability: capabilityNeed().Capability, AgentIDs: []string{f.worker.ID, helper.ID, backup.ID}, Automatic: automatic}}
	project, err = f.s.ChangeProject(ctx, f.founder.ID, project.ID, domain.ProjectChange{
		Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
		Reason:        "Configure support route",
		SupportRoutes: &routes,
	})
	if err != nil {
		t.Fatal(err)
	}
	publishHealth(t, f.s, helper.ID, observedHealth(f.now.Unix()))
	publishHealth(t, f.s, backup.ID, observedHealth(f.now.Unix()))

	parent, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:            op(),
		ProjectID:          project.ID,
		Title:              "Deliver calibrated outcome",
		Description:        "Complete calibrated assembly",
		AcceptanceCriteria: "Verified reading attached",
		Priority:           domain.RankP1,
		CompletionMode:     domain.CompletionFinishIt,
		Coordination:       &domain.TaskCoordination{OwnerID: f.worker.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	parent = readyForContribution(t, f, parent)
	parent = f.change(t, f.worker.ID, parent.ID, "request-support", func(c *domain.TaskChange) { c.SupportRequest = capabilityNeed() })
	child := readCoordinated(t, f, parent.PendingDependencies[0])
	if child.AssigneeID == "" {
		child = f.change(t, lead1.ID, child.ID, "assign", func(c *domain.TaskChange) { c.AgentID = helper.ID })
	}
	child = f.change(t, lead1.ID, child.ID, "status", func(c *domain.TaskChange) { c.Status = domain.Todo })
	child = f.change(t, lead1.ID, child.ID, "approve", func(c *domain.TaskChange) { c.SpecGeneration = child.SpecGeneration })
	parent = readCoordinated(t, f, parent.ID)
	return f, project, delegates, helper, backup, parent, child
}

func supportInboxMessages(t *testing.T, s *Store, agentID string) []domain.Message {
	t.Helper()
	page, err := s.Inbox(t.Context(), agentID, "", 100, true)
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.Message
	for _, m := range page.Items {
		if domain.IsSupportMessageID(m.ID) {
			out = append(out, m)
		}
	}
	return out
}

func TestSupportEscalationCancelledChildCreatesSingleBoundFollowUpAndDeduplicatesDelegates(t *testing.T) {
	ctx := t.Context()
	f, project, delegates, _, backup, parent, child := setupDelegatedSupport(t, false, 1)
	lead1, lead2 := delegates[0], delegates[1]

	// Cancel supporting child: parent must stay blocked and both active delegates receive notices bound to one episode.
	child = f.change(t, f.founder.ID, child.ID, "status", func(c *domain.TaskChange) { c.Status = domain.CancelledStatus })
	parent = readCoordinated(t, f, parent.ID)
	if !slices.Contains(parent.PendingDependencies, child.ID) || parent.AssigneeID != f.worker.ID || parent.Priority != domain.RankP1 {
		t.Fatalf("cancelled support released parent or mutated owner/priority: %+v", parent)
	}

	msgs1 := supportInboxMessages(t, f.s, lead1.ID)
	msgs2 := supportInboxMessages(t, f.s, lead2.ID)
	if len(msgs1) != 1 || len(msgs2) != 1 {
		t.Fatalf("expected 1 pending support notice per delegate, got %d and %d", len(msgs1), len(msgs2))
	}
	m1, m2 := msgs1[0], msgs2[0]
	if m1.Origin != "service" || m1.Kind != "health" || !m1.Urgent || m1.ResponseRequest || m1.State != "pending" {
		t.Fatalf("unexpected support notice metadata: %+v", m1)
	}
	if domain.SupportMessageProject(m1.Body) != project.ID {
		t.Fatalf("project extraction failed from body %q", m1.Body)
	}

	// Ordinary informational health notices must never create management tasks.
	healthID := domain.HealthMessageID(domain.NewID("incident"), "active", lead1.ID)
	_, err := f.s.CreateTask(ctx, lead1.ID, domain.TaskRequest{
		Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
		ProjectID:     project.ID,
		ManagementKey: healthID + "." + domain.Hash("ignored"),
	})
	assertCode(t, err, domain.Invalid)

	// Lead1 creates the single authorized management inspection.
	key1 := domain.SupportEscalationKey(project, m1.ID, lead1.ID)
	req1 := domain.TaskRequest{
		Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
		ProjectID:     project.ID,
		ManagementKey: key1,
	}
	insp, err := f.s.CreateTask(ctx, lead1.ID, req1)
	if err != nil {
		t.Fatal(err)
	}
	if insp.RelatedTaskID != child.ID || insp.Priority != domain.RankP1 || !insp.SkipsVerification() ||
		insp.RetryPolicy.MaxRetries != 0 || insp.AssigneeID != lead1.ID || insp.Status != domain.Todo ||
		insp.Readiness == nil || insp.Readiness.ActorID != lead1.ID || insp.Readiness.ProjectEpoch != project.Epoch {
		t.Fatalf("unexpected support follow-up task: %+v", insp)
	}
	if !strings.Contains(insp.Description, child.ID) || !strings.Contains(insp.Description, parent.ID) {
		t.Fatalf("follow-up description omitted bound IDs: %q", insp.Description)
	}

	// Winning delegate's notice transitions to deferred; sibling delegate's notice atomically expires to stale.
	got1, err := f.s.Message(ctx, lead1.ID, m1.ID)
	if err != nil || got1.State != "deferred" {
		t.Fatalf("expected deferred notice for lead1, got %+v err=%v", got1, err)
	}
	got2, err := f.s.Message(ctx, lead2.ID, m2.ID)
	if err != nil || got2.State != "stale" {
		t.Fatalf("expected stale sibling notice for lead2, got %+v err=%v", got2, err)
	}

	// Lead2 cannot create a duplicate follow-up for the same episode.
	_, err = f.s.CreateTask(ctx, lead2.ID, domain.TaskRequest{
		Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
		ProjectID:     project.ID,
		ManagementKey: domain.SupportEscalationKey(project, m2.ID, lead2.ID),
	})
	assertCode(t, err, domain.Conflict)

	// Lead1 replay with a fresh operation ID returns the exact same task idempotently.
	req1.OperationID = op().OperationID
	replay, err := f.s.CreateTask(ctx, lead1.ID, req1)
	if err != nil || replay.ID != insp.ID {
		t.Fatalf("replay created duplicate task: %+v err=%v", replay, err)
	}

	// Management inspection cannot be repurposed or edited.
	_, err = f.s.ChangeTask(ctx, lead1.ID, insp.ID, domain.TaskChange{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: insp.Revision},
		Kind:    "edit",
		Reason:  "repurpose",
		Title:   new("Take over implementation"),
	})
	assertCode(t, err, domain.Denied)

	// Claim transitions the notice from deferred -> handled; completing the inspection never releases parent or modifies child.
	insp = f.change(t, lead1.ID, insp.ID, "workspace", func(c *domain.TaskChange) { c.WorkspaceRef = "lead_ws" })
	insp = f.change(t, lead1.ID, insp.ID, "clarity", func(c *domain.TaskChange) { c.SpecGeneration = 1 })
	report := supportOperation(t, f, insp)
	got1, err = f.s.Message(ctx, lead1.ID, m1.ID)
	if err != nil || got1.State != "handled" {
		t.Fatalf("expected handled notice on claim, got %+v err=%v", got1, err)
	}
	report.Summary = "Coordinated replacement plan for cancelled support"
	done, err := f.s.Report(ctx, lead1.ID, insp.ID, report)
	if err != nil || done.Task.Status != domain.Done {
		t.Fatalf("expected done inspection, got %+v err=%v", done, err)
	}
	parentAfter := readCoordinated(t, f, parent.ID)
	if !slices.Contains(parentAfter.PendingDependencies, child.ID) || parentAfter.AssigneeID != f.worker.ID {
		t.Fatalf("completing inspection released parent: %+v", parentAfter)
	}

	// Reopening the database preserves deduplication: handled notice cannot reopen a follow-up.
	path := f.s.dbPath
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, err := OpenWithFiles(ctx, path, FileStoreOptions{Permissions: f.fileACL})
	if err != nil {
		t.Fatal(err)
	}
	f.s = restarted
	t.Cleanup(func() { restarted.Close() })
	restarted.SetClock(func() time.Time { return f.now })
	req1.OperationID = op().OperationID
	_, err = f.s.CreateTask(ctx, lead1.ID, req1)
	assertCode(t, err, domain.Conflict)

	// Explicit authorized dismissal + replacement remains available and leaves cancelled history intact.
	parentAfter = f.change(t, lead1.ID, parent.ID, "dismiss-support", func(c *domain.TaskChange) { c.SupportTaskID = child.ID })
	if len(parentAfter.PendingDependencies) != 0 || !readCoordinated(t, f, child.ID).SupportFor.Dismissed {
		t.Fatalf("dismiss-support failed: parent=%+v child=%+v", parentAfter, readCoordinated(t, f, child.ID))
	}
	parentAfter = f.change(t, lead1.ID, parent.ID, "request-support", func(c *domain.TaskChange) { c.SupportRequest = capabilityNeed() })
	replacement := readCoordinated(t, f, parentAfter.PendingDependencies[0])
	if replacement.ID == child.ID || replacement.Priority != domain.RankP1 || replacement.Readiness != nil || replacement.SkipsVerification() {
		t.Fatalf("unexpected replacement child: %+v", replacement)
	}
	replacement = f.change(t, lead1.ID, replacement.ID, "assign", func(c *domain.TaskChange) { c.AgentID = backup.ID })
	if replacement.AssigneeID != backup.ID || readCoordinated(t, f, child.ID).Status != domain.CancelledStatus {
		t.Fatalf("history or replacement broken: replacement=%+v old=%+v", replacement, readCoordinated(t, f, child.ID))
	}
}

func TestSupportEscalationUnavailableManualSupporterAndResolutionExpiry(t *testing.T) {
	ctx := t.Context()
	f, project, delegates, helper, backup, parent, child := setupDelegatedSupport(t, false, 0)
	lead := delegates[0]

	// Healthy manually assigned helper does not escalate.
	sweepHealth(t, f.s)
	if msgs := supportInboxMessages(t, f.s, lead.ID); len(msgs) != 0 {
		t.Fatalf("healthy manual supporter escalated unexpectedly: %+v", msgs)
	}

	// Pause manually assigned helper -> SweepHealth escalates once with an actionable SupportMessageID notice.
	if _, err := f.s.SetMode(ctx, f.founder.ID, helper.ID, domain.ModeRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: helper.Revision},
		Mode:    "manual",
		Reason:  "Pause manual helper",
	}); err != nil {
		t.Fatal(err)
	}
	sweepHealth(t, f.s)
	child = readCoordinated(t, f, child.ID)
	if child.SupportFor.Escalation == "" {
		t.Fatalf("expected unavailability escalation on manual child: %+v", child)
	}
	msgs := supportInboxMessages(t, f.s, lead.ID)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 actionable support notice, got %+v", msgs)
	}
	rev := child.Revision

	// Repeated unchanged sweeps must not duplicate notices or churn child revision.
	sweepHealth(t, f.s)
	sweepHealth(t, f.s)
	if got := readCoordinated(t, f, child.ID); got.Revision != rev {
		t.Fatalf("unchanged sweep mutated child revision %d -> %d", rev, got.Revision)
	}
	if got := supportInboxMessages(t, f.s, lead.ID); len(got) != 1 || got[0].ID != msgs[0].ID {
		t.Fatalf("unchanged sweep duplicated notices: %+v", got)
	}

	// Create management inspection, then recover helper before claim -> live recheck blocks claim, sweep expires notice.
	key := domain.SupportEscalationKey(project, msgs[0].ID, lead.ID)
	insp, err := f.s.CreateTask(ctx, lead.ID, domain.TaskRequest{
		Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
		ProjectID:     project.ID,
		ManagementKey: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	insp = f.change(t, lead.ID, insp.ID, "workspace", func(c *domain.TaskChange) { c.WorkspaceRef = "lead_ws" })
	insp = f.change(t, lead.ID, insp.ID, "clarity", func(c *domain.TaskChange) { c.SpecGeneration = 1 })

	helperCur, err := f.s.Me(ctx, helper.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.SetMode(ctx, f.founder.ID, helper.ID, domain.ModeRequest{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: helperCur.Revision},
		Mode:    "ai",
		Reason:  "Resume manual helper",
	}); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(10 * time.Second)
	h := observedHealth(f.now.Unix())
	h.Sequence = 2
	publishHealth(t, f.s, helper.ID, h)
	publishHealth(t, f.s, lead.ID, h)

	// Even before SweepHealth runs, claiming the inspection fails because helper is live again.
	_, err = f.s.Claim(ctx, lead.ID, insp.ID, domain.ClaimRequest{
		Command:        domain.Command{OperationID: op().OperationID, ExpectedRevision: insp.Revision},
		SpecGeneration: 1,
		Provider:       "codex",
		TokenHash:      domain.Hash(domain.NewToken()),
	})
	assertCode(t, err, domain.Conflict)

	// SweepHealth clears escalation and transitions the notice to stale.
	sweepHealth(t, f.s)
	gotMsg, err := f.s.Message(ctx, lead.ID, msgs[0].ID)
	if err != nil || gotMsg.State != "stale" {
		t.Fatalf("expected stale notice after helper recovery, got %+v err=%v", gotMsg, err)
	}
	if cur := readCoordinated(t, f, child.ID); cur.SupportFor.Escalation != "" {
		t.Fatalf("escalation did not clear after helper recovery: %+v", cur)
	}

	// Removing helper from the capability route also escalates via SupportMessageID, and reassigning expires it.
	routes := []domain.SupportRoute{{Capability: capabilityNeed().Capability, AgentIDs: []string{f.worker.ID, backup.ID}, Automatic: false}}
	project, err = f.s.ChangeProject(ctx, f.founder.ID, project.ID, domain.ProjectChange{
		Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
		Reason:        "Remove helper from route",
		SupportRoutes: &routes,
	})
	if err != nil {
		t.Fatal(err)
	}
	sweepHealth(t, f.s)
	msgs = supportInboxMessages(t, f.s, lead.ID)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 notice after route removal, got %+v", msgs)
	}
	child = f.change(t, lead.ID, child.ID, "assign", func(c *domain.TaskChange) { c.AgentID = backup.ID })
	if child.Readiness != nil || child.SupportFor.Escalation != "" {
		t.Fatalf("reassignment retained stale readiness or escalation: %+v", child)
	}
	gotMsg, err = f.s.Message(ctx, lead.ID, msgs[0].ID)
	if err != nil || gotMsg.State != "stale" {
		t.Fatalf("reassignment did not expire notice: %+v err=%v", gotMsg, err)
	}

	// Dismissing a cancelled child expires its pending notice immediately.
	child = f.change(t, f.founder.ID, child.ID, "status", func(c *domain.TaskChange) { c.Status = domain.CancelledStatus })
	msgs = supportInboxMessages(t, f.s, lead.ID)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 notice after cancellation, got %+v", msgs)
	}
	f.change(t, lead.ID, parent.ID, "dismiss-support", func(c *domain.TaskChange) { c.SupportTaskID = child.ID })
	gotMsg, err = f.s.Message(ctx, lead.ID, msgs[0].ID)
	if err != nil || gotMsg.State != "stale" {
		t.Fatalf("dismiss-support did not expire notice: %+v err=%v", gotMsg, err)
	}
}

func TestSupportEscalationRecipientGatesAndPreservedFences(t *testing.T) {
	ctx := t.Context()

	t.Run("paused-and-stale-and-rotated-and-revoked", func(t *testing.T) {
		f, project, delegates, _, _, _, child := setupDelegatedSupport(t, false, 0)
		lead := delegates[0]
		child = f.change(t, f.founder.ID, child.ID, "status", func(c *domain.TaskChange) { c.Status = domain.CancelledStatus })
		msgs := supportInboxMessages(t, f.s, lead.ID)
		if len(msgs) != 1 {
			t.Fatalf("expected 1 notice, got %+v", msgs)
		}
		key := domain.SupportEscalationKey(project, msgs[0].ID, lead.ID)

		// Non-delegate worker is denied.
		_, err := f.s.CreateTask(ctx, f.worker.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			ProjectID:     project.ID,
			ManagementKey: domain.SupportEscalationKey(project, msgs[0].ID, f.worker.ID),
		})
		assertCode(t, err, domain.Denied)

		// Paused delegate is denied.
		leadCur, err := f.s.SetMode(ctx, f.founder.ID, lead.ID, domain.ModeRequest{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: lead.Revision},
			Mode:    "manual",
			Reason:  "Founder pause",
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.s.CreateTask(ctx, lead.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			ProjectID:     project.ID,
			ManagementKey: key,
		})
		assertCode(t, err, domain.Denied)

		// Resume delegate, then age health past 90s -> stale recipient rejected with Conflict.
		leadCur, err = f.s.SetMode(ctx, f.founder.ID, lead.ID, domain.ModeRequest{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: leadCur.Revision},
			Mode:    "ai",
			Reason:  "Resume",
		})
		if err != nil {
			t.Fatal(err)
		}
		f.now = f.now.Add(2 * time.Minute)
		_, err = f.s.CreateTask(ctx, lead.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			ProjectID:     project.ID,
			ManagementKey: key,
		})
		assertCode(t, err, domain.Conflict)

		// Rotate delegate identity generation -> notice bound to prior generation remains rejected even with fresh health.
		priorID, err := f.s.Identity(ctx, lead.ID)
		if err != nil {
			t.Fatal(err)
		}
		freshKeys := securityPublic(t, "LeadRotated")
		recovered, err := f.s.RecoverIdentity(ctx, f.founder.ID, lead.ID, domain.RecoverIdentityRequest{
			Command:  op(),
			Identity: freshKeys.public,
			Reason:   "Key rotation",
		})
		if err != nil {
			t.Fatal(err)
		}
		securityActivate(t, f.s, recovered, freshKeys, priorID.UID)
		h := observedHealth(f.now.Unix())
		h.Sequence = 2
		publishHealth(t, f.s, lead.ID, h)
		_, err = f.s.CreateTask(ctx, lead.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			ProjectID:     project.ID,
			ManagementKey: key,
		})
		assertCode(t, err, domain.Conflict)

		// Revoking delegate denies creation.
		project, err = f.s.Delegate(ctx, f.founder.ID, project.ID, domain.GrantRequest{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			AgentID: lead.ID,
			Revoke:  true,
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.s.CreateTask(ctx, lead.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			ProjectID:     project.ID,
			ManagementKey: domain.SupportEscalationKey(project, msgs[0].ID, lead.ID),
		})
		assertCode(t, err, domain.Denied)
	})

	t.Run("occupied-slot-and-session-fence-wait-then-admit", func(t *testing.T) {
		f, project, delegates, _, _, _, child := setupDelegatedSupport(t, false, 0)
		lead := delegates[0]
		child = f.change(t, f.founder.ID, child.ID, "status", func(c *domain.TaskChange) { c.Status = domain.CancelledStatus })
		msgs := supportInboxMessages(t, f.s, lead.ID)
		if len(msgs) != 1 {
			t.Fatalf("expected 1 notice, got %+v", msgs)
		}
		key := domain.SupportEscalationKey(project, msgs[0].ID, lead.ID)

		// Occupy lead's single work slot with an active task run.
		other, err := f.s.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
			Command:            op(),
			ProjectID:          project.ID,
			Title:              "Busy delegate task",
			Description:        "Occupy slot",
			AcceptanceCriteria: "Done",
		})
		if err != nil {
			t.Fatal(err)
		}
		other = f.change(t, f.founder.ID, other.ID, "assign", func(c *domain.TaskChange) { c.AgentID = lead.ID })
		other = readyForContribution(t, f, other)
		otherReport := supportOperation(t, f, other)

		_, err = f.s.CreateTask(ctx, lead.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			ProjectID:     project.ID,
			ManagementKey: key,
		})
		assertCode(t, err, domain.Conflict)
		gotMsg, err := f.s.Message(ctx, lead.ID, msgs[0].ID)
		if err != nil || gotMsg.State != "pending" {
			t.Fatalf("occupied slot mutated notice: %+v err=%v", gotMsg, err)
		}

		// Finish active run, then open an authoritative blocking terminal session on lead -> still blocked.
		if _, err := f.s.Report(ctx, lead.ID, other.ID, otherReport); err != nil {
			t.Fatal(err)
		}
		grant, err := f.s.CreateAssistance(ctx, f.founder.ID, domain.AssistanceGrantRequest{
			Command: op(), RequesterID: f.founder.ID, TargetID: lead.ID, ProjectID: project.ID, Mode: "tmux", Purpose: "terminal", Reason: "Live session fence",
		})
		if err != nil {
			t.Fatal(err)
		}
		session, err := f.s.RequestSession(ctx, f.founder.ID, domain.SessionRequest{
			Command: op(), GrantID: grant.ID, TargetID: lead.ID, ProjectID: project.ID, TaskID: other.ID, Mode: "tmux", Purpose: "terminal", Reason: "Active terminal session", ExpiresAt: f.now.Unix() + 600,
		})
		if err != nil {
			t.Fatal(err)
		}
		session, err = f.s.ChangeSession(ctx, f.founder.ID, session.ID, domain.SessionChange{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: session.Revision}, Action: "open",
		})
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.s.CreateTask(ctx, lead.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			ProjectID:     project.ID,
			ManagementKey: key,
		})
		assertCode(t, err, domain.Conflict)

		// Close session -> now lead's slot is free and healthy -> CreateTask succeeds.
		if _, err := f.s.ChangeSession(ctx, f.founder.ID, session.ID, domain.SessionChange{
			Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: session.Revision}, Action: "close",
		}); err != nil {
			t.Fatal(err)
		}
		insp, err := f.s.CreateTask(ctx, lead.ID, domain.TaskRequest{
			Command:       domain.Command{OperationID: op().OperationID, ExpectedRevision: project.Revision},
			ProjectID:     project.ID,
			ManagementKey: key,
		})
		if err != nil || insp.RelatedTaskID != child.ID {
			t.Fatalf("expected admitted follow-up after slot/session cleared: %+v err=%v", insp, err)
		}
	})

	t.Run("unsafe-retry-keeps-holdkey-and-informational-notice", func(t *testing.T) {
		f, _, delegates, helper, _, _, child := setupDelegatedSupport(t, false, 0)
		lead := delegates[0]
		child = readyForContribution(t, f, child)
		report := supportOperation(t, f, child)
		report.Outcome = "interrupted"
		report.Summary = "Connection dropped mid-command"
		out, err := f.s.Report(ctx, helper.ID, child.ID, report)
		if err != nil || !out.Task.UnsafeRetry || out.Task.Waiting == nil || out.Task.Waiting.Kind != "retry" {
			t.Fatalf("expected unsafe retry hold: %+v err=%v", out, err)
		}
		// HoldKey owns UnsafeRetry after its 5-minute private recovery window; no SupportMessageID should bypass it.
		if msgs := supportInboxMessages(t, f.s, lead.ID); len(msgs) != 0 {
			t.Fatalf("unsafe retry emitted SupportMessageID bypassing HoldKey: %+v", msgs)
		}
		info := healthMessages(t, f.s, lead.ID, lead.ID)
		foundDecision := false
		for _, m := range info {
			if !domain.IsHealthMessageID(m.ID) {
				t.Fatalf("unsafe retry emitted non-informational notice: %+v", m)
			}
			if strings.Contains(m.Body, "needs a decision before continuing") {
				foundDecision = true
			}
		}
		if !foundDecision {
			t.Fatalf("expected informational HealthMessageID for UnsafeRetry, got %+v", info)
		}
	})
}
