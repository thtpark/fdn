//go:build historical

package api

import (
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

// TestHistoricalClients runs the actual old client in its own process, so the
// current descriptor registry cannot influence what gets sent or accepted.
// The socket pair starts at the already authenticated business-session seam.
func TestHistoricalClients(t *testing.T) {
	dir := os.Getenv("FDN_HISTORICAL_CLIENTS")
	if !filepath.IsAbs(dir) {
		t.Fatal("run scripts/test-historical-clients.sh to build the pinned clients")
	}
	for _, version := range []string{"0.3.84", "0.3.86", "0.3.94", "0.3.96", "0.3.98"} {
		t.Run(version, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			f := newAuthenticationAPIFixture(t)
			f.server.health.close()
			task, err := f.store.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
				Command: domain.Command{OperationID: domain.NewID("op")}, ProjectID: f.project.ID, Title: "Ship a receipt",
				Description: "Publish a receipt", AcceptanceCriteria: "Delivery recorded",
				Coordination: &domain.TaskCoordination{OwnerID: f.delegate.ID},
			})
			if err != nil {
				t.Fatal(err)
			}
			change := func(actor string, c domain.TaskChange) {
				t.Helper()
				c.Command = domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision}
				c.Reason = "Prepare a cross-version report"
				task, err = f.store.ChangeTask(ctx, actor, task.ID, c)
				if err != nil {
					t.Fatal(err)
				}
			}
			change(f.founder.ID, domain.TaskChange{Kind: "assign", AgentID: f.target.ID, Provider: "codex"})
			change(f.target.ID, domain.TaskChange{Kind: "workspace", WorkspaceRef: "workspace_fixture"})
			change(f.target.ID, domain.TaskChange{Kind: "status", Status: domain.Todo})
			change(f.target.ID, domain.TaskChange{Kind: "clarity", SpecGeneration: task.SpecGeneration})
			change(f.founder.ID, domain.TaskChange{Kind: "approve", SpecGeneration: task.SpecGeneration})

			pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
			if err != nil {
				t.Fatal(err)
			}
			serverFD := os.NewFile(uintptr(pair[0]), "server")
			clientFD := os.NewFile(uintptr(pair[1]), "client")
			defer clientFD.Close()
			conn, err := net.FileConn(serverFD)
			serverFD.Close()
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			done := make(chan error, 1)
			go func() { done <- f.server.ServeTrustedMessages(ctx, conn, f.target.ID) }()
			probe := exec.CommandContext(ctx, filepath.Join(dir, "client-"+version), version, f.target.ID, f.project.ID, task.ID)
			probe.ExtraFiles = []*os.File{clientFD}
			probe.Env = []string{"HOME=" + t.TempDir()}
			output, err := probe.CombinedOutput()
			clientFD.Close()
			conn.Close()
			serveErr := <-done
			if err != nil {
				t.Fatalf("historical client: %v, %s (server: %v)", err, output, serveErr)
			}
			current, err := f.store.Task(ctx, f.founder.ID, task.ID)
			if err != nil || current.ResultGeneration != 1 || current.ActiveRun != nil || current.Coordination == nil || current.Coordination.OwnerID != f.delegate.ID {
				t.Fatal("result replay or current-only policy was lost", err)
			}
		})
	}
}
