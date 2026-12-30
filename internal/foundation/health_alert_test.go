package foundation

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func TestHealthOneOverdueIncidentAcrossWorkerPhases(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	task := f.ready(t)
	m := directHealthMessage(t, f, f.other.ID, true)
	f.now = f.now.Add(121 * time.Second)
	var original string
	for step := range 72 {
		h := observedHealth(f.now.Unix())
		h.Sequence = int64(step + 1)
		switch step % 4 {
		case 1:
			h.Phase, h.Activity, h.Blocker = "blocked", "clarification", "work-prerequisite"
			h.BlockedSinceAt = h.ObservedAt
			h.ActionKind, h.ActionID, h.TaskID = "task", task.ID, task.ID
		case 3:
			h.Phase, h.DeadlineAt = "invoking", h.ObservedAt+300
			h.ActionKind, h.ActionID, h.TaskID = "task", task.ID, task.ID
		}
		publishHealth(t, f.s, f.worker.ID, h)
		sweepHealth(t, f.s)
		sweepHealth(t, f.s)
		d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
		if d.PendingReplies != 1 || d.Incident == nil || d.Incident.State != "active" || d.Incident.Kind != "reply-overdue" {
			t.Fatalf("lost the pending request at step %d: %+v", step, d)
		}
		if step == 0 {
			original = d.Incident.ID
			var err error
			m, err = f.s.ReadMessage(ctx, f.worker.ID, m.ID, domain.MessageReadRequest{Command: op()})
			if err != nil {
				t.Fatal(err)
			}
		}
		if d.Incident.ID != original {
			t.Fatal("unrelated work changed incident ID", step)
		}
		f.now = f.now.Add(15 * time.Second)
	}
	msgs := healthMessages(t, f.s, f.worker.ID, f.founder.ID)
	if len(msgs) != 1 || !msgs[0].Urgent || msgs[0].ResponseRequest || strings.Contains(msgs[0].Body, m.ID) || strings.Contains(msgs[0].Body, m.Body) {
		t.Fatal("unexpected delivery, looping request, or leaked private source", msgs)
	}

	// A second old request must still be detected on the very next sweep
	// even if there is no new worker report after the first disposition.
	next := directHealthMessage(t, f, f.other.ID, true)
	f.now = f.now.Add(121 * time.Second)
	h := observedHealth(f.now.Unix())
	h.Sequence = 73
	publishHealth(t, f.s, f.worker.ID, h)
	sweepHealth(t, f.s)
	if _, err := f.s.ReceiveMessage(ctx, f.worker.ID, m.ID, domain.MessageReceipt{
		Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: m.Revision}, State: "handled",
	}); err != nil {
		t.Fatal(err)
	}
	sweepHealth(t, f.s)
	sweepHealth(t, f.s)
	d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
	if d.PendingReplies != 1 || d.Incident == nil || d.Incident.ID == original || d.Incident.State != "active" || d.Incident.Since != next.CreatedAt {
		t.Fatal("settling the old delivery hid a new overdue request", d)
	}
	msgs = healthMessages(t, f.s, f.worker.ID, f.founder.ID)
	var settled int
	for _, message := range msgs {
		if !message.Urgent && strings.Contains(message.Body, original) && strings.Contains(message.Body, "reply-request-settled") {
			settled++
		}
	}
	if len(msgs) != 3 || settled != 1 {
		t.Fatal("expected two distinct alerts and one disposition", msgs)
	}
}

func TestHealthOverdueRoomDeliveryAndIndependentBlocker(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	worker, _, _ := f.register(t, "room recipient", 4101)
	sender, _, _ := f.register(t, "room sender", 4102)
	room, err := f.s.CreateRoom(ctx, sender.AgentID, domain.RoomCreateRequest{
		Command: op(), Kind: domain.RoomKindDirect, MemberIDs: []string{worker.AgentID},
	})
	if err != nil {
		t.Fatal(err)
	}
	m, err := f.s.SendRoomMessage(ctx, sender.AgentID, room.ID, domain.RoomMessageRequest{
		Command: op(), Body: "private fixture request", Origin: "human",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(121 * time.Second)
	observe := func(sequence int64, blocker string) domain.AgentDiagnostics {
		h := observedHealth(f.now.Unix())
		h.Sequence = sequence
		if blocker != "" {
			h.Phase, h.Blocker, h.BlockedSinceAt = "blocked", blocker, h.ObservedAt
		}
		publishHealth(t, f.s, worker.AgentID, h)
		sweepHealth(t, f.s)
		f.now = f.now.Add(time.Second)
		return diagnoseHealth(t, f.s, f.founder.AgentID, worker.AgentID)
	}
	first := observe(1, "")
	if first.Incident == nil || first.Incident.Kind != "reply-overdue" {
		t.Fatal("missing room incident", first)
	}
	if _, err := f.s.ReadRoomMessage(ctx, worker.AgentID, m.ID, domain.MessageReadRequest{Command: op()}); err != nil {
		t.Fatal(err)
	}
	second := observe(2, "invocation-uncertain")
	if second.Incident == nil || second.Incident.Kind != "invocation-uncertain" || second.Incident.State != "active" ||
		len(healthMessages(t, f.s, worker.AgentID, f.founder.AgentID)) != 2 {
		t.Fatal("pending room reply masked the safety fence or falsely resolved", second)
	}
	if err := f.s.Close(); err != nil {
		t.Fatal(err)
	}
	f.s, err = Open(ctx, f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = func() time.Time { return f.now }
	third := observe(3, "")
	if third.Incident == nil || third.Incident.ID != first.Incident.ID || third.Incident.State != "active" ||
		len(healthMessages(t, f.s, worker.AgentID, f.founder.AgentID)) != 3 {
		t.Fatal("reopening store lost the pending episode or worker recovery", third)
	}
	if _, err := f.s.ReceiveRoomDelivery(ctx, worker.AgentID, m.ID, domain.RoomDeliveryReceipt{Command: op(), State: "stale"}); err != nil {
		t.Fatal(err)
	}
	sweepHealth(t, f.s)
	sweepHealth(t, f.s)
	last := diagnoseHealth(t, f.s, f.founder.AgentID, worker.AgentID)
	msgs := healthMessages(t, f.s, worker.AgentID, f.founder.AgentID)
	if last.PendingReplies != 0 || last.Incident == nil || last.Incident.ID != first.Incident.ID || last.Incident.State != "resolved" || len(msgs) != 4 {
		t.Fatal("expected one settlement of the stale room delivery", last, msgs)
	}
	for _, message := range msgs {
		if strings.Contains(message.Body, m.ID) || strings.Contains(message.Body, m.Body) || strings.Contains(message.Body, room.ID) {
			t.Fatal("private source leaked", message)
		}
	}
}

func TestHealthAdoptsLegacyOverdueAndFencesNewIdentity(t *testing.T) {
	f := newSecurityFixture(t)
	ctx := context.Background()
	worker, _, _ := f.register(t, "old worker", 4101)
	_, err := f.s.SendMessage(ctx, f.founder.AgentID, domain.MessageRequest{
		Command: op(), RecipientID: worker.AgentID, Body: "private question", Origin: "human", Kind: "direct", ResponseRequest: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(121 * time.Second)
	publishHealth(t, f.s, worker.AgentID, observedHealth(f.now.Unix()))
	sweepHealth(t, f.s)
	key := healthIncidentKey + worker.AgentID
	// Restore just the single flat, delivered episode persisted before the upgrade.
	if _, err := f.s.db.ExecContext(ctx, "UPDATE settings SET value=json_extract(value,'$.reply_overdue') WHERE key=?", key); err != nil {
		t.Fatal(err)
	}
	first := diagnoseHealth(t, f.s, f.founder.AgentID, worker.AgentID)
	if first.Incident == nil || first.Incident.Kind != "reply-overdue" {
		t.Fatal("missing legacy incident", first)
	}
	h := observedHealth(f.now.Unix())
	h.Sequence, h.Phase, h.Blocker, h.BlockedSinceAt = 2, "blocked", "work-prerequisite", h.ObservedAt
	publishHealth(t, f.s, worker.AgentID, h)
	sweepHealth(t, f.s)
	d := diagnoseHealth(t, f.s, f.founder.AgentID, worker.AgentID)
	if d.Incident == nil || d.Incident.ID != first.Incident.ID || d.Incident.State != "active" || len(healthMessages(t, f.s, worker.AgentID, f.founder.AgentID)) != 1 {
		t.Fatal("upgrade duplicated or closed the existing overdue alert", d)
	}
	keys := securityPublic(t, "replacement worker")
	recovered, err := f.s.RecoverIdentity(securityOwnerContext(t, f.s, f.founder), f.founder.AgentID, worker.AgentID,
		domain.RecoverIdentityRequest{Command: op(), Identity: keys.public, Reason: "fixture identity recovery"})
	if err != nil {
		t.Fatal(err)
	}
	recovered, _ = securityActivate(t, f.s, recovered, keys, worker.UID)
	f.now = f.now.Add(time.Second)
	h = observedHealth(f.now.Unix())
	if _, err := f.s.HeartbeatWithHealth(securityOwnerContext(t, f.s, recovered), worker.AgentID, &h); err != nil {
		t.Fatal(err)
	}
	sweepHealth(t, f.s)
	d = diagnoseHealth(t, f.s, f.founder.AgentID, worker.AgentID)
	if d.Incident == nil || d.Incident.ID == first.Incident.ID || d.Incident.State != "active" || len(healthMessages(t, f.s, worker.AgentID, f.founder.AgentID)) != 2 {
		t.Fatal("prior generation suppressed the current alert or fabricated a recovery", d)
	}
}

func TestHealthProviderFailuresCoalesceOnlyWhileUnchanged(t *testing.T) {
	f := newFixture(t)
	task, other := f.ready(t), f.ready(t)
	var sequence int64
	observe := func(phase, blocker, taskID string) *domain.HealthIncident {
		t.Helper()
		sequence++
		h := observedHealth(f.now.Unix())
		h.Sequence, h.Phase, h.Blocker = sequence, phase, blocker
		if blocker != "" {
			h.BlockedSinceAt = h.ObservedAt
		}
		if taskID != "" {
			h.ActionKind, h.TaskID, h.ActionID = "task", taskID, taskID
		}
		publishHealth(t, f.s, f.worker.ID, h)
		sweepHealth(t, f.s)
		f.now = f.now.Add(15 * time.Second)
		d := diagnoseHealth(t, f.s, f.founder.ID, f.worker.ID)
		if d.Incident == nil {
			t.Fatal("missing incident", d)
		}
		return d.Incident
	}
	const invalid = "provider-reply-invalid"
	original := observe("blocked", invalid, task.ID)
	for range 8 {
		observe("checking", invalid, "")
		observe("blocked", "approval-required", other.ID)
		again := observe("blocked", invalid, task.ID)
		if again.ID != original.ID || again.State != "active" || len(healthMessages(t, f.s, f.worker.ID, f.founder.ID)) != 1 {
			t.Fatal("transient scan triggered another notice", again)
		}
	}
	// Only fresh observations can complete the five-minute quiet interval.
	for range int(providerClearWindow / (15 * time.Second)) {
		if incident := observe("idle", "", ""); incident.State != "active" {
			t.Fatal("premature recovery", incident)
		}
	}
	sweepHealth(t, f.s)
	if len(healthMessages(t, f.s, f.worker.ID, f.founder.ID)) != 1 {
		t.Fatal("polling an old snapshot manufactured recovery")
	}
	cleared := observe("idle", "", "")
	if cleared.ID != original.ID || cleared.State != "resolved" || len(healthMessages(t, f.s, f.worker.ID, f.founder.ID)) != 2 {
		t.Fatal("lost sustained recovery", cleared)
	}
	recurrence := observe("blocked", invalid, task.ID)
	observe("blocked", "work-prerequisite", other.ID)
	distinct := observe("blocked", invalid, other.ID)
	fence := observe("blocked", "invocation-uncertain", other.ID)
	if recurrence.ID == original.ID || recurrence.ID == distinct.ID || distinct.ID == fence.ID || fence.Kind != "invocation-uncertain" {
		t.Fatal("suppressed a different action, a real recurrence or an urgent fence")
	}
	var urgent int
	for _, m := range healthMessages(t, f.s, f.worker.ID, f.founder.ID) {
		if m.Urgent {
			urgent++
		}
	}
	if urgent != 4 {
		t.Fatal("unexpected number of urgent notifications", urgent)
	}
}
