package upgrade

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/user"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/process"
)

type healthRunner func(context.Context, process.Spec) error

func (run healthRunner) Run(ctx context.Context, spec process.Spec) error { return run(ctx, spec) }

func TestServerVerificationWaitsForReadyAndRequiresFullHealth(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []string{"ready", "denied", "cancelled", "timeout", "missing TLS", "wrong schema", "database failure", "restart"} {
		t.Run(tc, func(t *testing.T) {
			n := NewNative(Policy{Role: "foundation", Home: account.HomeDir, User: account.Username, ConfigFile: "/fixture/config", BinaryDir: "/usr/bin"})
			ctx, cancel := context.WithTimeout(context.Background(), 320*time.Second)
			defer cancel()
			release := domain.UpgradeRelease{Version: "0.3.89", Commit: strings.Repeat("b", 40)}
			job := nativeJob{State: "verified", Backup: strings.Repeat("a", 64)}
			job.Permit.Proposal.Release = release
			var steps []string
			n.Mailbox = func(probe context.Context, cmd domain.MessageWorkerCommand) (domain.MessageWorkerReply, error) {
				if cmd != (domain.MessageWorkerCommand{Preflight: true}) {
					t.Fatal("unexpected maintenance action")
				}
				steps = append(steps, "readiness")
				if tc == "denied" {
					return domain.MessageWorkerReply{Error: domain.Fail(domain.Denied, "wrong peer")}, nil
				}
				if tc == "cancelled" {
					cancel()
					return domain.MessageWorkerReply{}, os.ErrNotExist
				}
				if tc == "ready" && len(steps) == 1 {
					return domain.MessageWorkerReply{}, os.ErrNotExist
				}
				return domain.MessageWorkerReply{}, nil
			}
			n.CheckServices = func(context.Context) error {
				if tc == "restart" && slices.Contains(steps, "doctor") {
					return domain.Fail(domain.Unavailable, "service restarted")
				}
				steps = append(steps, "services")
				return nil
			}
			n.Runner = healthRunner(func(runCtx context.Context, spec process.Spec) error {
				if spec.Path != "/usr/bin/fdn-service" {
					t.Fatalf("unexpected binary %s", spec.Path)
				}
				send := func(data any) error {
					return json.NewEncoder(spec.Stdout).Encode(map[string]any{"ok": true, "data": data})
				}
				if slices.Equal(spec.Args, []string{"--version"}) {
					steps = append(steps, "source")
					return send(release)
				}
				if !slices.Equal(spec.Args, []string{"--config", n.Policy.ConfigFile, "--timeout", "300", "doctor"}) {
					t.Fatal(spec.Args)
				}
				steps = append(steps, "doctor")
				end, ok := runCtx.Deadline()
				parent, _ := ctx.Deadline()
				if !ok || end.After(parent) || time.Until(end) < 300*time.Second {
					t.Fatal("doctor did not receive a full bounded window")
				}
				data := map[string]any{"database": "ok", "tls_key_pair": "ok", "schema_version": domain.SchemaVersion}
				switch tc {
				case "timeout":
					return context.DeadlineExceeded
				case "missing TLS":
					delete(data, "tls_key_pair")
				case "wrong schema":
					data["schema_version"] = domain.SchemaVersion + 1
				case "database failure":
					data["database"] = "error"
				}
				return send(data)
			})
			reply, err := n.verifyActivation(ctx, job)
			if tc == "ready" {
				want := []string{"readiness", "readiness", "source", "services", "doctor", "services"}
				if err != nil || !reply.ResumeSafe || reply.BackupSHA256 != job.Backup || !slices.Equal(steps, want) {
					t.Fatal(reply, err, steps)
				}
				return
			}
			if err == nil || reply.ResumeSafe {
				t.Fatal("unsafe confirmation", reply, err)
			}
			if tc == "denied" || tc == "cancelled" {
				if len(steps) != 1 || tc == "cancelled" && !errors.Is(err, context.Canceled) {
					t.Fatal("continued past failed startup", steps, err)
				}
			} else if !slices.Equal(steps, []string{"readiness", "source", "services", "doctor"}) {
				t.Fatal("missed or repeated doctor", steps)
			}
		})
	}
}
