package foundation

import (
	"context"
	"testing"
	"time"
)

func TestSnapshotFailureDoesNotBreakNextDeliveryPoll(t *testing.T) {
	for _, phase := range []string{"begin", "rollback"} {
		t.Run(phase, func(t *testing.T) {
			f := newFixture(t)
			f.s.db.SetMaxOpenConns(1)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			snapshot, err := f.s.readSnapshot(ctx)
			if err != nil {
				t.Fatal(err)
			}
			switch phase {
			case "begin":
				// Reproduce a lease returned after SQLite executed BEGIN but
				// the canceled caller saw an error instead of a snapshot.
				if err := snapshot.Conn.Close(); err != nil {
					t.Fatal(err)
				}
				if _, err := f.s.readSnapshot(ctx); err == nil {
					t.Fatal("expected nested BEGIN to fail")
				}
			case "rollback":
				// Simulate SQLite ending a transaction before cleanup.
				if _, err := snapshot.ExecContext(ctx, "ROLLBACK"); err != nil {
					t.Fatal(err)
				}
				if err := snapshot.Close(); err == nil {
					t.Fatal("expected ROLLBACK failure")
				}
				if f.s.db.Stats().OpenConnections != 0 {
					t.Fatal("failed rollback left its connection available for reuse")
				}
			}
			if _, err := f.s.RoomDeliveries(ctx, f.worker.ID, "", 10, false); err != nil {
				t.Fatalf("next delivery poll failed after %s error: %v", phase, err)
			}
		})
	}
}
