package work

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/provider"
)

const delayedA = `{"public_id":"order_9","revision":"r3","summary":"late private detail"}`
const delayedB = `{"public_id":"order_8","revision":"r1","summary":"needs dispatch"}`

func batchOf(items ...string) string { return `{"items":[` + strings.Join(items, ",") + `]}` }

func TestReaderObservationRequiresExplicitBinding(t *testing.T) {
	raw := []readerResult{{Name: "orders", Output: batchOf(delayedA, delayedB)}}
	grants := []config.ResponsibilityTool{{Name: "orders"}}
	plain, err := readerObservation("scope", grants, raw)
	old, _ := json.Marshal(raw)
	if err != nil || len(plain.Subjects) != 0 || plain.Fingerprint != domain.Hash("scope/"+string(old)) {
		t.Fatal(plain, err)
	}
	grants[0].Format = config.ObservationItemsV1
	first, err := readerObservation("scope", grants, raw)
	if err != nil || len(first.Subjects) != 2 || !strings.HasPrefix(first.Subjects[0], "item.order_8.r1.") {
		t.Fatal(first, err)
	}
	raw[0].Output = batchOf(delayedB, delayedA)
	again, err := readerObservation("scope", grants, raw)
	if err != nil || first.Fingerprint != again.Fingerprint || !slices.Equal(first.Subjects, again.Subjects) {
		t.Fatal("output order changed signal", again, err)
	}
	grants[0].Description = "Reworded guidance"
	notes, err := readerObservation("new notes", grants, raw)
	if err != nil || notes.Fingerprint == first.Fingerprint || !slices.Equal(first.Subjects, notes.Subjects) {
		t.Fatal("context duplicated work", notes, err)
	}
	grants[0].Arguments = []string{"--another-account"}
	changed, err := readerObservation("changed", grants, raw)
	if err != nil || changed.Subjects[0] == first.Subjects[0] {
		t.Fatal("different source shared a subject", changed, err)
	}
	raw[0].Output = batchOf()
	empty, err := readerObservation("scope", grants, raw)
	if err != nil || empty.EmptySummary == "" || !domain.ValidHash(empty.Fingerprint) {
		t.Fatal(empty, err)
	}
	mixed, err := readerObservation("scope", append(grants, config.ResponsibilityTool{Name: "traffic"}), append(raw, readerResult{Name: "traffic", Output: "delay"}))
	if err != nil || mixed.EmptySummary != "" || len(mixed.Subjects) != 0 {
		t.Fatal("a text source was ignored", mixed, err)
	}
}

func TestReaderObservationRejectsAmbiguousOrIncompleteReports(t *testing.T) {
	grants := []config.ResponsibilityTool{{Name: "orders", Format: config.ObservationItemsV1}, {Name: "returns", Format: config.ObservationItemsV1}}
	var tooMany []string
	for i := 0; i <= domain.MaxObservationItems; i++ {
		tooMany = append(tooMany, fmt.Sprintf(`{"public_id":"id%d","revision":"r"}`, i))
	}
	for _, raw := range []string{"", "null", "{}", `{"items":null}`, `{"Items":[]}`, batchOf() + " {}",
		batchOf(delayedA, delayedA), batchOf(tooMany...),
		`{"items":[` + delayedA + `],"items":[]}`, `{"items":[` + delayedA + `],"ITEMS":[]}`,
		batchOf(`{"public_id":"ok","revision":"v1","revision":"v2"}`),
		batchOf(`{"public_id":"a","revision":"b","execute":"change"}`),
		batchOf(`{"public_id":"not safe","revision":"b"}`), batchOf(`{"public_id":"ok","revision":""}`)} {
		got, err := readerObservation("scope", grants, []readerResult{{Name: "orders", Output: raw}})
		if err != invalidItems || got.Fingerprint != "" || got.EmptySummary != "" || len(got.Subjects) > 0 {
			t.Fatalf("unsafe input %.48s returned %+v %v", raw, got, err)
		}
	}
	if _, err := readerObservation("scope", grants, []readerResult{{"orders", batchOf(delayedA)}, {"returns", batchOf(delayedA)}}); err != invalidItems {
		t.Fatal("duplicate reference across readers", err)
	}
}

func TestResponsibilityItemizedReaderDelegateLifecycle(t *testing.T) {
	ctx := t.Context()
	f := newCheckFixture(t, "tools", "orders")
	project, err := f.store.Delegate(ctx, f.founder.ID, f.project.ID, domain.GrantRequest{Command: domain.Command{OperationID: "delegate", ExpectedRevision: f.project.Revision}, AgentID: f.owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(t.TempDir(), "inbox")
	tool := responsibilityReaderFixture(t, `cat "$1"`)
	tool.Name, tool.ProjectID, tool.OwnerID, tool.Format = "orders", project.ID, f.owner.ID, config.ObservationItemsV1
	tool.Arguments = []string{source}
	f.conf.ResponsibilityTools = []config.ResponsibilityTool{tool}
	calls := 0
	e := New(f.conf, "", f.client, f.state, scriptedWorkExecutor{reply: func(inv provider.Invocation) (provider.Reply, error) {
		calls++
		if inv.Coding || !strings.Contains(inv.Prompt, "late private detail") || !strings.Contains(inv.Prompt, "a separate inspection for each outstanding item") {
			t.Fatal("unexpected review")
		}
		return provider.Reply{Outcome: "reviewed", Summary: "Follow up on delayed orders."}, nil
	}})
	e.Now = f.now
	r, err := f.store.Responsibility(ctx, f.owner.ID, f.item.ID)
	if err != nil {
		t.Fatal(err)
	}
	run := func(raw string) {
		t.Helper()
		if err := os.WriteFile(source, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		f.clock.Store(r.NextCheckAt)
		if err := e.evaluateResponsibility(ctx, f.conf, r, false); err != nil {
			t.Fatal(err)
		}
		r, err = f.store.Responsibility(ctx, f.owner.ID, r.ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	take := func() string {
		t.Helper()
		e.nextManagementAt.Store(0)
		id, err := e.manageProject(ctx, f.owner, nil)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	read := func(id string) domain.Task {
		t.Helper()
		task, err := f.store.Task(ctx, f.owner.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	run(batchOf(delayedA, delayedB))
	if !r.ItemizedReader() || r.LastOutcome != "attention" || domain.FollowUpKey(project, r, "") != "" {
		t.Fatal(r)
	}
	first := read(take())
	second := read(take())
	if !strings.Contains(first.Title, "order_8") || !strings.Contains(second.Title, "order_9") || strings.Contains(second.Description, "private detail") || take() != "" {
		t.Fatal(first, second)
	}
	signal := r.Fingerprint
	run(batchOf(delayedB, delayedA))
	if r.Fingerprint != signal || calls != 1 || take() != "" {
		t.Fatal("reordered data opened work", calls, r)
	}
	if err := e.State.Put(ctx, observationKey(r.ID), observedItems{}); err != nil {
		t.Fatal(err)
	}
	if take() != "" {
		t.Fatal("missing proof created broad inspection")
	}
	if retired, err := e.staleInspection(ctx, first, project); retired || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("missing proof cancelled pending work", retired, err)
	}
	run("private failure detail")
	if r.LastOutcome != "blocked" || r.Fingerprint != "" || strings.Contains(r.LastSummary, "private failure") || calls != 1 {
		t.Fatal(r, calls)
	}
	if retired, err := e.staleInspection(ctx, second, project); retired || domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("transient failure cancelled work", retired, err)
	}
	run(batchOf(delayedA, strings.Replace(delayedB, "r1", "r2", 1)))
	if retired, err := e.staleInspection(ctx, second, project); retired || err != nil {
		t.Fatal("unchanged item was lost", retired, err)
	}
	if retired, err := e.staleInspection(ctx, first, project); !retired || err != nil {
		t.Fatal("old revision still eligible", retired, err)
	}
	if replacement := read(take()); replacement.ID == first.ID || !strings.Contains(replacement.Title, "order_8 at r2") || take() != "" {
		t.Fatal("wrong replacement", replacement)
	}
	run(batchOf())
	if calls != 2 || r.LastOutcome != "clear" || take() != "" {
		t.Fatal("empty source still actionable", r, calls)
	}
	if retired, err := e.staleInspection(ctx, second, project); !retired || err != nil {
		t.Fatal("closed item still eligible", retired, err)
	}
}
