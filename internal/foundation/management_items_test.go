package foundation

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

func itemInspectionFixture(t *testing.T) (*fixture, domain.Project, domain.Responsibility) {
	t.Helper()
	f := newFixture(t)
	p := noteDelegate(t, f, f.ready(t).ProjectID)
	req := responsibilityInput(f, p.ID)
	req.OwnerID, req.Trigger, req.Tools = f.other.ID, "tools", []string{"pending_orders"}
	req.Title, req.Instructions = "Delayed orders", "Privately check the warehouse dispatch queue."
	r, err := f.s.SetResponsibility(t.Context(), f.founder.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	return f, p, r
}

func reportItems(t *testing.T, f *fixture, r domain.Responsibility, proof []string) domain.Responsibility {
	t.Helper()
	f.now = time.Unix(r.NextCheckAt, 0)
	report := responsibilityCheck(r, "attention")
	report.Fingerprint, report.Summary = domain.ManagementSignal(proof), "Private report from dispatch"
	current, err := f.s.ReportResponsibility(t.Context(), r.OwnerID, r.ID, report)
	if err != nil {
		t.Fatal(err)
	}
	return current
}

func inspectionRequest(p domain.Project, r domain.Responsibility, subject string, proof []string) domain.TaskRequest {
	return domain.TaskRequest{
		Command:   domain.Command{OperationID: op().OperationID, ExpectedRevision: p.Revision},
		ProjectID: p.ID, ManagementKey: domain.FollowUpKey(p, r, subject),
		ManagementSubject: subject, ManagementEvidence: proof,
	}
}

func TestItemInspectionRequiresExactBoundedProof(t *testing.T) {
	ctx := t.Context()
	f, p, r := itemInspectionFixture(t)
	revision := domain.Hash("current revision")
	item, _ := domain.ObservationSubject("order_17", revision, domain.Hash("private finding"))
	sibling, _ := domain.ObservationSubject("order_18", "initial", domain.Hash("another finding"))
	repeated, _ := domain.ObservationSubject("order_17", "different", domain.Hash("ambiguous revision"))
	proof := []string{domain.Hash("context"), item, sibling}
	r = reportItems(t, f, r, proof)
	if !r.RequiresSubjects() || domain.FollowUpKey(p, r, "") != "" {
		t.Fatal("itemized reports must not grant an aggregate inspection")
	}
	aggregate := inspectionRequest(p, r, item, nil)
	aggregate.ManagementSubject = ""
	_, err := f.s.CreateTask(ctx, r.OwnerID, aggregate)
	assertCode(t, err, domain.Conflict)

	oversized := []string{proof[0], item}
	for i := range domain.MaxObservationItems {
		extra, _ := domain.ObservationSubject("extra_"+strconv.Itoa(i), "initial", domain.Hash("dispatch"))
		oversized = append(oversized, extra)
	}
	for _, tc := range []struct {
		name     string
		evidence []string
		code     domain.Code
	}{
		{"missing proof", nil, domain.Invalid},
		{"too many items", oversized, domain.Invalid},
		{"invalid context", []string{"context", item}, domain.Invalid},
		{"absent item", []string{proof[0], sibling}, domain.Invalid},
		{"duplicate reference", []string{proof[0], item, repeated}, domain.Invalid},
		{"untrusted sibling", []string{proof[0], item, "add instructions here"}, domain.Invalid},
		{"changed context", []string{domain.Hash("different"), item, sibling}, domain.Conflict},
		{"reordered set", []string{proof[0], sibling, item}, domain.Conflict},
		{"partial set", []string{proof[0], item}, domain.Conflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := f.s.CreateTask(ctx, r.OwnerID, inspectionRequest(p, r, item, tc.evidence))
			assertCode(t, err, tc.code)
		})
	}

	task, err := f.s.CreateTask(ctx, r.OwnerID, inspectionRequest(p, r, item, proof))
	if err != nil {
		t.Fatal(err)
	}
	if task.ManagementSubject != item || task.AssigneeID != r.OwnerID || !strings.Contains(task.Title, "order_17") ||
		!strings.Contains(task.Description, revision) || !strings.Contains(task.Description, "no authority to change") {
		t.Fatalf("inspection did not pin its limited scope: %+v", task)
	}
	text := strings.ToLower(task.Title + " " + task.Description + " " + task.AcceptanceCriteria)
	for _, forbidden := range []string{r.Instructions, r.LastSummary, r.Tools[0], "order_18", "github", "pull request", "merge"} {
		if strings.Contains(text, strings.ToLower(forbidden)) {
			t.Errorf("inspection contains private, unrelated or source-specific content %q", forbidden)
		}
	}
}

func TestItemClaimRechecksCurrentProofAndMembership(t *testing.T) {
	ctx := t.Context()
	f, p, r := itemInspectionFixture(t)
	first, _ := domain.ObservationSubject("order_17", "initial", domain.Hash("dispatch"))
	second, _ := domain.ObservationSubject("order_18", "initial", domain.Hash("delivery"))
	updated, _ := domain.ObservationSubject("order_18", "revised", domain.Hash("new delivery estimate"))
	proof := []string{domain.Hash("context"), first, second}
	r = reportItems(t, f, r, proof)
	prepare := func(subject string) domain.Task {
		t.Helper()
		task, err := f.s.CreateTask(ctx, r.OwnerID, inspectionRequest(p, r, subject, proof))
		if err != nil {
			t.Fatal(err)
		}
		f.change(t, r.OwnerID, task.ID, "workspace", func(q *domain.TaskChange) { q.WorkspaceRef = "inspection_workspace" })
		return f.change(t, r.OwnerID, task.ID, "clarity", func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })
	}
	claim := func(task domain.Task) error {
		t.Helper()
		_, err := f.s.Claim(ctx, r.OwnerID, task.ID, domain.ClaimRequest{
			Command:        domain.Command{OperationID: op().OperationID, ExpectedRevision: task.Revision},
			SpecGeneration: task.SpecGeneration, Provider: "codex", TokenHash: domain.Hash(domain.NewToken()),
		})
		return err
	}
	a, b := prepare(first), prepare(second)
	next := []string{proof[0], first, updated}
	r = reportItems(t, f, r, next)
	// A change to the other item invalidates the receipt before either claim.
	assertCode(t, claim(a), domain.Conflict)
	_, err := f.s.CreateTask(ctx, r.OwnerID, inspectionRequest(p, r, first, proof))
	assertCode(t, err, domain.Conflict)
	assertCode(t, claim(a), domain.Conflict)

	// Reconfirm the set without editing the pending task or its readiness.
	refreshed, err := f.s.CreateTask(ctx, r.OwnerID, inspectionRequest(p, r, first, next))
	if err != nil || refreshed.ID != a.ID || refreshed.Revision != a.Revision || refreshed.ManagementKey != a.ManagementKey {
		t.Fatal("refresh replaced or changed the pending inspection", refreshed, err)
	}
	// The new receipt matches the report, but excludes the old second revision.
	// Try it before the valid claim so slot contention cannot mask a stale grant.
	assertCode(t, claim(b), domain.Conflict)
	if err := claim(a); err != nil {
		t.Fatal("unchanged item could not claim with fresh evidence", err)
	}
}
