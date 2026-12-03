package local_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/secure"
)

func TestLocalJournalRetentionPreservesPendingOutboxAndLatestContinuation(t *testing.T) {
	ctx := context.Background()
	root := filepath.Join(t.TempDir(), "state")
	if err := secure.Dir(root); err != nil {
		t.Fatal(err)
	}
	state, err := local.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()

	oldAt := time.Now().UTC().Add(-48 * time.Hour).Unix()
	newerAt := time.Now().UTC().Add(-24 * time.Hour).Unix()

	// 1. Older settled ('done') journal for task_1 -> prunable because superseded by j2!
	j1 := local.Journal{ID: "inv_old_done", Kind: domain.ExecutionRun, State: "done", TaskID: "task_1", Provider: "codex", CreatedAt: oldAt}
	// 2. Latest settled ('done') journal for task_1 -> protected for continuation/inspection!
	j2 := local.Journal{ID: "inv_latest_done", Kind: domain.ExecutionRun, State: "done", TaskID: "task_1", Provider: "codex", CreatedAt: newerAt}
	// 3. Uncertain recovery journal -> strictly protected!
	j3 := local.Journal{ID: "inv_uncertain", Kind: domain.ExecutionRun, State: "uncertain", TaskID: "task_2", Provider: "codex", CreatedAt: oldAt}
	// 4. Outbox-referenced done journal for task_3 -> strictly protected while outbox is unacknowledged!
	rep := domain.ReportRequest{Command: domain.Command{OperationID: "op_outbox_1"}, RunID: "run_3", Token: domain.NewToken(), SpecGeneration: 1, Outcome: "completed", Summary: "ok"}
	j4 := local.Journal{ID: "inv_outbox_done", Kind: domain.ExecutionRun, State: "done", TaskID: "task_3", Provider: "codex", Report: &rep, CreatedAt: oldAt}
	// 5. Newer done journal for task_3 so j4 is NOT latest, testing that outbox reference alone protects j4!
	j5 := local.Journal{ID: "inv_task3_latest", Kind: domain.ExecutionRun, State: "done", TaskID: "task_3", Provider: "codex", CreatedAt: newerAt}

	for _, j := range []local.Journal{j1, j2, j3, j4, j5} {
		if err := state.SaveJournal(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	body, _ := json.Marshal(rep)
	if err := state.Enqueue(ctx, local.Outbox{OperationID: rep.OperationID, Method: "POST", Path: "/v1/tasks/task_3/report", Body: body, CreatedAt: oldAt}); err != nil {
		t.Fatal(err)
	}

	// Occupied work.lock blocks destructive prune.
	lock, err := secure.Acquire(filepath.Join(root, "work.lock"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Retention(ctx, true, 3600, false); err == nil {
		t.Fatal("expected work.lock contention to block local journal pruning")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}

	dry, err := state.Retention(ctx, true, 3600, true)
	if err != nil || dry.TotalJournals != 5 || dry.PendingJournals != 1 || dry.PrunableJournals != 1 || dry.JournalsPruned != 1 {
		t.Fatalf("unexpected dry-run local retention: %+v err=%v", dry, err)
	}

	applied, err := state.Retention(ctx, true, 3600, false)
	if err != nil || applied.JournalsPruned != 1 {
		t.Fatalf("expected 1 pruned superseded journal, got %+v err=%v", applied, err)
	}

	remaining, err := state.Journals(ctx, false)
	if err != nil || len(remaining) != 4 {
		t.Fatalf("expected 4 protected journals retained, got %d err=%v", len(remaining), err)
	}
	for _, rem := range remaining {
		if rem.ID == j1.ID {
			t.Fatal("superseded journal was not pruned")
		}
	}
}
