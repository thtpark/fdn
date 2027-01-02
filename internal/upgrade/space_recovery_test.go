package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
)

type recoveryRecorder struct {
	*nativeRecorder
	starts                 []string
	stops                  int
	running, workerRunning bool
	tar                    func(process.Spec) error
}

func (r *recoveryRecorder) Run(ctx context.Context, spec process.Spec) error {
	switch filepath.Base(spec.Path) {
	case "tar":
		return r.tar(spec)
	case "systemctl", "launchctl":
		if slices.Contains(spec.Args, "stop") || slices.Contains(spec.Args, "bootout") {
			r.stops++
		} else if slices.Contains(spec.Args, "start") || slices.Contains(spec.Args, "bootstrap") {
			r.starts = append(r.starts, filepath.Base(spec.Args[len(spec.Args)-1]))
			r.running = true
		}
	case "agent-identity":
		if len(spec.Args) > 1 && spec.Args[0] == "service" && spec.Args[1] == "status" {
			return json.NewEncoder(spec.Stdout).Encode(map[string]any{"ok": true, "data": map[string]any{
				"os": runtime.GOOS, "name": "fixture", "identity": map[string]bool{"running": r.running},
				"worker": map[string]bool{"running": r.workerRunning}}})
		}
	}
	return r.nativeRecorder.Run(ctx, spec)
}

func recoveryFixture(t *testing.T) (*Native, *recoveryRecorder, domain.UpgradePermit) {
	t.Helper()
	n, recorder, signer, key := nativeFixture(t)
	root := filepath.Dir(n.Policy.ConfigFile)
	if err := os.WriteFile(filepath.Join(root, "worker", "daemon.lock"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := config.Write(filepath.Join(root, "identity", "connection.json"), config.ConnectionProfile{Identity: domain.AgentIdentity{
		AgentID: n.Policy.TargetID, InstanceID: n.Policy.InstanceID, Generation: recorder.generation, State: "active"}}); err != nil {
		t.Fatal(err)
	}
	recorder.clearFence = true
	r := &recoveryRecorder{nativeRecorder: recorder}
	n.Runner = r
	n.freeBytes = func(string) (int64, error) { return 100 << 30, nil }
	return n, r, preparePermit(t, n, recorder, signer, key)
}

func fixtureArchiveReserve(t *testing.T, n *Native) int64 {
	t.Helper()
	plan := &coldBackupPlan{}
	if err := n.checkBackupSpace(n.Policy.StateDir, plan); err != nil {
		t.Fatal(err)
	}
	if plan.reserve < operatingReserve+1024*spaceMiB {
		t.Fatal("missing install reserve", plan.reserve)
	}
	return plan.reserve
}

func TestBackupSpaceRecoveryOnlyRestartsIdentityAndPreservesReport(t *testing.T) {
	n, r, permit := recoveryFixture(t)
	// Leave room for the age header after shutdown, then hit the live guard
	// during streaming and simulate tar masking that failure with SIGPIPE.
	reserve := fixtureArchiveReserve(t, n)
	full := false
	n.freeBytes = func(string) (int64, error) {
		if full {
			return reportReserve, nil
		}
		if r.stops == 2 {
			return reserve + (128 << 10), nil
		}
		return 100 << 30, nil
	}
	r.tar = func(spec process.Spec) error {
		if r.stops != 2 {
			t.Fatal("tar started before both units stopped")
		}
		if err := spec.Started(3456); err != nil {
			return err
		}
		full = true
		if _, err := spec.Stdout.Write(make([]byte, 512<<10)); !errors.Is(err, syscall.ENOSPC) {
			t.Fatal("live guard did not stop archive", err)
		}
		return syscall.EPIPE
	}
	source := domain.Message{ID: "message_space_fixture", RecipientID: n.Policy.TargetID, Revision: 1, Request: &domain.MessageActionState{
		State: "queued", Action: domain.MessageAction{Kind: "upgrade", Upgrade: &permit}}}
	var first *domain.MessageActionReport
	n.Mailbox = func(_ context.Context, req domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
		if req.Report == nil {
			return domain.MessageWorkerReply{Messages: []domain.Message{source}}, nil
		}
		if req.Report.State == "failed" {
			if first == nil {
				first = req.Report
				return domain.MessageWorkerReply{}, domain.Fail(domain.Unavailable, "mailbox offline")
			}
			if *req.Report != *first {
				t.Fatal("pending report changed during redelivery")
			}
		}
		source.Request.State, source.Revision = req.Report.State, source.Revision+1
		return domain.MessageWorkerReply{Message: &source}, nil
	}
	handled, err := n.MessageStep(context.Background())
	if !handled || !errors.Is(err, syscall.ENOSPC) || !errors.Is(err, syscall.EPIPE) || r.newSource || first == nil {
		t.Fatal("failed backup was hidden or installed", handled, err)
	}
	unit := "fdn-identity-fixture.service"
	if runtime.GOOS == "darwin" {
		unit = "org.foundation.identity.fixture.plist"
	}
	if !slices.Equal(r.starts, []string{unit}) {
		t.Fatal("expected only identity to restart", r.starts, err)
	}
	dir := filepath.Join(n.Policy.StateDir, permit.Proposal.Challenge.ID)
	var job nativeJob
	if err := config.Read(filepath.Join(dir, "job.json"), &job); err != nil || job.State != "stopping" || job.Backup != "" {
		t.Fatal("interrupted journal changed", job.State, err)
	}
	for _, path := range []string{coldBackupArchive, "backup-command/started.json", "backup-command/result.json", "backup-result.json"} {
		if _, err := os.Stat(filepath.Join(dir, path)); err != nil {
			t.Fatal(err)
		}
	}
	calls := len(r.calls)
	if handled, err := n.MessageStep(context.Background()); !handled || err != nil || len(r.calls) != calls || source.Request.State != "failed" || len(r.starts) != 1 {
		t.Fatal("report delivery repeated recovery or installation", err)
	}
}

func TestBackupSpaceRecoveryRequiresUnchangedStoppedWorker(t *testing.T) {
	for _, tc := range []string{"unjoined", "no-start", "non-space", "source", "identity", "pending-work", "fence", "busy-daemon", "running-worker", "installing", "canceled"} {
		t.Run(tc, func(t *testing.T) {
			n, r, permit := recoveryFixture(t)
			id := permit.Proposal.Challenge.ID
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r.tar = func(spec process.Spec) error {
				if tc == "no-start" {
					return syscall.ENOSPC
				}
				if err := spec.Started(2345); err != nil {
					return err
				}
				switch tc {
				case "unjoined":
					return &process.CleanupError{Err: syscall.ENOSPC}
				case "non-space":
					return errors.New("no space left on device")
				case "source":
					r.newSource = true
				case "identity":
					if err := os.Remove(filepath.Join(filepath.Dir(n.Policy.ConfigFile), "identity", "connection.json")); err != nil {
						t.Fatal(err)
					}
				case "pending-work":
					r.busy = true
				case "fence":
					r.clearFence = false
				case "busy-daemon":
					f, err := n.applicationLock(filepath.Join(filepath.Dir(n.Policy.ConfigFile), "worker", "daemon.lock"))
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { f.Close() })
				case "running-worker":
					r.workerRunning = true
				case "installing":
					if err := config.Write(filepath.Join(n.Policy.StateDir, id, "job.json"), nativeJob{Permit: permit, State: "installing"}); err != nil {
						t.Fatal(err)
					}
				case "canceled":
					cancel()
				}
				return syscall.ENOSPC
			}
			reply, err := n.Handle(ctx, domain.UpgradeNativeRequest{Action: "prepare", ID: id, Permit: &permit})
			if err == nil || r.stops != 2 || len(r.starts) != 0 || reply.State == "prepared" || !strings.Contains(err.Error(), "no space left on device") {
				t.Fatal("unsafe recovery or failure hidden", reply, err, r.starts)
			}
		})
	}
}

func TestBackupSpaceRecoveryHeaderAndFinalBlock(t *testing.T) {
	for _, when := range []string{"header", "close"} {
		t.Run(when, func(t *testing.T) {
			n, r, permit := recoveryFixture(t)
			id := permit.Proposal.Challenge.ID
			dir := filepath.Join(n.Policy.StateDir, id)
			reserve := fixtureArchiveReserve(t, n)
			inTar := false
			n.freeBytes = func(string) (int64, error) {
				if r.stops < 2 {
					return 100 << 30, nil
				}
				if when == "header" || inTar {
					return reportReserve, nil
				}
				return reserve + 4096, nil
			}
			r.tar = func(spec process.Spec) error {
				inTar = true
				if when == "header" {
					t.Fatal("archive command launched after header failure")
				}
				if err := spec.Started(3456); err != nil {
					return err
				}
				_, err := spec.Stdout.Write(make([]byte, 8192)) // held in age until Close
				return err
			}
			reply, err := n.Handle(context.Background(), domain.UpgradeNativeRequest{Action: "prepare", ID: id, Permit: &permit})
			if !errors.Is(err, syscall.ENOSPC) || len(r.starts) != 1 || r.newSource || reply.State == "prepared" {
				t.Fatal("unsafe restart or lost storage failure", reply.State, err, r.starts)
			}
			var result backupStreamResult
			if err := config.Read(filepath.Join(dir, "backup-result.json"), &result); err != nil || result.State != "failed" {
				t.Fatal(result, err)
			}
			if when == "header" {
				if _, err := os.Lstat(filepath.Join(dir, "backup-command")); !os.IsNotExist(err) {
					t.Fatal("fabricated command evidence", err)
				}
			} else if !inTar {
				t.Fatal("archive command was not reached")
			}
		})
	}
}

func TestBackupSpaceRecoveryRejectsStaleOrContradictoryEvidence(t *testing.T) {
	for _, tc := range []string{"missing-results", "stale", "changed-result", "complete-stream", "linked-archive"} {
		t.Run(tc, func(t *testing.T) {
			n, r, permit := recoveryFixture(t)
			ctx := context.Background()
			dir := filepath.Join(n.Policy.StateDir, permit.Proposal.Challenge.ID)
			fence, err := n.idle(ctx)
			if err != nil {
				t.Fatal(err)
			}
			job := nativeJob{Permit: permit, State: "stopping", Fence: fence}
			if err := config.Write(filepath.Join(dir, "job.json"), job); err != nil {
				t.Fatal(err)
			}
			r.tar = func(spec process.Spec) error {
				if err := spec.Started(1234); err != nil {
					return err
				}
				return syscall.ENOSPC
			}
			_, cause := n.backup(ctx, dir, permit.Proposal.BackupRecipient, nil)
			if !errors.Is(cause, syscall.ENOSPC) {
				t.Fatal(cause)
			}
			commandPath := filepath.Join(dir, "backup-command", "result.json")
			streamPath := filepath.Join(dir, "backup-result.json")
			switch tc {
			case "missing-results":
				for _, path := range []string{commandPath, streamPath} {
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
				}
			case "stale":
				cause = syscall.ENOSPC
			case "changed-result":
				if err := config.Write(commandPath, backupCommandEvidence{PID: 5678, ProcessJoined: true}); err != nil {
					t.Fatal(err)
				}
			case "complete-stream":
				if err := config.Write(streamPath, backupStreamResult{State: "complete"}); err != nil {
					t.Fatal(err)
				}
			case "linked-archive":
				if err := os.Link(filepath.Join(dir, coldBackupArchive), filepath.Join(dir, "link")); err != nil {
					t.Fatal(err)
				}
			}
			err = n.recoverBackupSpace(ctx, dir, job, cause)
			if !errors.Is(err, syscall.ENOSPC) || (len(r.starts) == 1) != (tc == "missing-results") {
				t.Fatal("inconsistent backup proof handling", r.starts, err)
			}
		})
	}
}
