package cli

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

// Both independent receivers can be idle while the other activates a new
// build. Check the managed executable between mailbox steps, never from a
// concurrent watchdog that could interrupt prepare/apply or a durable report.
type receiverSource struct {
	native   *upgrade.Native
	observed os.FileInfo
}

func sameReceiverImage(a, b os.FileInfo) bool {
	return a != nil && os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (s *receiverSource) advanced(ctx context.Context, version, commit string) (bool, error) {
	if s.native == nil || version == "dev" || strings.HasSuffix(version, "-dev") {
		return false, nil
	}
	binary := "agent-service"
	if s.native.Policy.Role == "foundation" {
		binary = "fdn-service"
	}
	path := filepath.Join(s.native.Policy.BinaryDir, binary)
	image, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if sameReceiverImage(s.observed, image) {
		return false, nil
	}
	// Run the version probes only at startup or after a package replacement
	// or archive link switch. An unavailable probe is retried on a later poll.
	check, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	advanced, err := s.native.ProcessSourceChanged(check, version, commit)
	if err != nil {
		return false, err
	}
	after, err := os.Stat(path)
	if err != nil {
		return false, err
	}
	if !sameReceiverImage(image, after) {
		return false, domain.Fail(domain.Conflict, "receiver changed while observing the installed source")
	}
	s.observed = after
	return advanced, nil
}

func (a *app) runMaintenanceReceiver(ctx context.Context, native *upgrade.Native, once bool, step func(context.Context) (bool, error)) (any, error) {
	return a.runReceiver(ctx, native, once, step, false)
}

// Poll immediately on startup. A brief disconnect (including a Foundation
// restart) gets a fast reconnect, with jitter and a bounded backoff so a
// large fleet does not synchronize its steady-state requests.
func workerPollDelay(failures int) time.Duration {
	if failures == 0 {
		return 20*time.Second + rand.N(10*time.Second)
	}
	return (time.Second << min(failures, 4)) + rand.N(time.Second)
}

func (a *app) runReceiver(ctx context.Context, native *upgrade.Native, once bool, step func(context.Context) (bool, error), discovery bool) (any, error) {
	source := receiverSource{native: native}
	failures := 0
	for {
		next := step
		if !once {
			changed, err := source.advanced(ctx, domain.Version, domain.Commit)
			if changed {
				return nil, domain.Fail(domain.Unavailable, "activated native source changed; the independent supervisor must restart this receiver; exact pending reports and native receipts are retained")
			}
			// Probe failures cannot prevent delivery of a retained outbox.
			if err != nil {
				if discovery {
					// A partially switched package may deliver retained work,
					// but must not originate a new challenge.
					next = native.ControlStep
				}
				if _, writeErr := fmt.Fprintln(a.diagnostic, domain.AsFault(err)); writeErr != nil {
					return nil, errors.Join(err, writeErr)
				}
			}
		}
		handled, err := next(ctx)
		if once {
			return map[string]bool{"request_processed": handled}, err
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if _, writeErr := fmt.Fprintln(a.diagnostic, domain.AsFault(err)); writeErr != nil {
				return nil, errors.Join(err, writeErr)
			}
		}
		delay := 30 * time.Second
		if discovery {
			if err == nil {
				failures = 0
			} else {
				failures = min(failures+1, 4)
			}
			delay = workerPollDelay(failures)
		}
		if handled && err == nil {
			delay = time.Second
		} else if native != nil && native.AwaitingUpgrade() {
			// Fast response during a planned handoff, normal idle traffic otherwise.
			delay = 2 * time.Second
			if err != nil {
				delay = 5 * time.Second
			}
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}
