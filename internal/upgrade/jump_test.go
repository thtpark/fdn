package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
)

func TestDirectJumpChecksDestinationBeforeStartingWorker(t *testing.T) {
	for _, failure := range []string{"mismatched service", "unreadable state", "pending report", "changed fence", "running"} {
		t.Run(failure, func(t *testing.T) {
			n, recorder, signer, key := nativeFixture(t)
			permit := preparePermit(t, n, recorder, signer, key)
			req := domain.UpgradeNativeRequest{Action: "prepare", ID: permit.Proposal.Challenge.ID, Permit: &permit}
			prepared, err := n.Handle(t.Context(), req)
			if err != nil || prepared.State != "prepared" {
				t.Fatal(prepared, err)
			}
			probed := false
			n.Runner = healthRunner(func(ctx context.Context, spec process.Spec) error {
				if recorder.newSource {
					args := strings.Join(spec.Args, " ")
					if strings.Contains(args, "bootstrap") || strings.Contains(args, " start ") || strings.Contains(args, "agent identity") {
						t.Fatal("attempted service startup on unverified state", args)
					}
					if failure == "mismatched service" && filepath.Base(spec.Path) == "agent-service" {
						probed = true
						return json.NewEncoder(spec.Stdout).Encode(map[string]any{"ok": true, "data": map[string]string{"version": "0.3.2", "commit": strings.Repeat("b", 40)}})
					}
					if strings.HasSuffix(args, "work status") {
						if failure == "mismatched service" {
							t.Fatal("opened state with a mixed package")
						}
						probed = true
						if lock, err := n.lockApplication(); err == nil {
							lock.Close()
							t.Fatal("state opened without maintenance lock")
						}
						if failure == "unreadable state" {
							return errors.New("invalid conversion")
						}
						pending := 0
						if failure == "pending report" {
							pending = 1
						}
						return json.NewEncoder(spec.Stdout).Encode(map[string]any{"ok": true, "data": map[string]any{
							"daemon_running": failure == "running", "pending_invocations": []string{},
							"session_fence": map[string]any{"active": failure != "changed fence", "session_id": "session_retained"},
							"work":          map[string]any{"mode": "manual", "pending_reports": pending},
						}})
					}
				}
				return recorder.Run(ctx, spec)
			})
			req.Action = "apply"
			if _, err := n.Handle(t.Context(), req); err == nil || !probed {
				t.Fatal("activation ignored destination failure", probed, err)
			}
			if err := n.verifyColdBackup(filepath.Join(n.Policy.StateDir, req.ID), prepared.BackupSHA256); err != nil {
				t.Fatal("rollback lost", err)
			}
			if _, err := n.Handle(t.Context(), req); err == nil || domain.AsFault(err).Code != domain.Conflict {
				t.Fatal("uncertain installation replayed", err)
			}
		})
	}
}
