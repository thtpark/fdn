package foundation

import (
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestOfflineReportChecksInterveningModeBeforeAcceptingResult(t *testing.T) {
	for _, scenario := range []string{"unchanged", "manual", "paused-and-resumed", "ai-reaffirmed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t)
			ctx := t.Context()
			task := f.ready(t)
			report := claimForVerificationPolicy(t, f, task)
			worker := f.worker
			change := func(mode string) {
				var err error
				worker, err = f.s.SetMode(ctx, f.founder.ID, worker.ID, domain.ModeRequest{Command: domain.Command{OperationID: op().OperationID, ExpectedRevision: worker.Revision}, Mode: mode, Reason: "Test disconnected authorization"})
				if err != nil {
					t.Fatal(err)
				}
			}
			if scenario == "manual" || scenario == "paused-and-resumed" {
				change("manual")
			}
			if scenario == "paused-and-resumed" || scenario == "ai-reaffirmed" {
				change("ai")
			}
			result, err := f.s.Report(ctx, worker.ID, task.ID, report)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "unchanged" || scenario == "ai-reaffirmed" {
				if !result.Accepted || result.Stale || result.Task.Status != domain.Completed {
					t.Fatal(result)
				}
			} else if result.Accepted || !result.Stale || result.Task.Status != domain.Paused || !result.Task.UnsafeRetry || result.Task.Result != nil || result.Task.ActiveRun != nil || result.Run.Summary != report.Summary {
				t.Fatal(result)
			}
			again, err := f.s.Report(ctx, worker.ID, task.ID, report)
			if err != nil || again.Run.ID != result.Run.ID || again.Task.Revision != result.Task.Revision || again.Stale != result.Stale {
				t.Fatal("duplicate report", err)
			}
		})
	}
}
