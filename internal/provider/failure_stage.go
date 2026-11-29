package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/thtpark/fdn/internal/domain"
)

// FailureStage identifies the safe, non-secret stage where a provider invocation failed.
type FailureStage string

const (
	StageProtocol         FailureStage = "provider-protocol-error"
	StageReplyInvalid     FailureStage = "provider-reply-invalid"
	StageStalled          FailureStage = "provider-stalled"
	StageTimeoutStreaming FailureStage = "provider-timeout-streaming"
	StageProcessFailed    FailureStage = "provider-process-failed"
)

func ValidFailureStage(stage string) bool {
	return slices.Contains([]string{
		string(StageProtocol),
		string(StageReplyInvalid),
		string(StageStalled),
		string(StageTimeoutStreaming),
		string(StageProcessFailed),
	}, stage)
}

type StageError struct {
	Stage FailureStage
	Err   error
}

func (e *StageError) Error() string { return e.Err.Error() }
func (e *StageError) Unwrap() error { return e.Err }

func WithFailureStage(stage FailureStage, err error) error {
	if err == nil || stage == "" {
		return err
	}
	if ProviderFailureStage(err) != "" {
		return err
	}
	return &StageError{Stage: stage, Err: err}
}

func FailProviderStage(stage FailureStage, message string) error {
	return WithFailureStage(stage, domain.Fail(domain.Provider, message))
}

func ProviderFailureStage(err error) FailureStage {
	var staged *StageError
	if errors.As(err, &staged) && staged != nil {
		return staged.Stage
	}
	return ""
}

// decodeExternalJSON decodes one UTF-8 JSON value from an external provider CLI
// without DisallowUnknownFields, tolerating vendor telemetry/metadata additions
// while rejecting malformed UTF-8 or trailing values.
func decodeExternalJSON(data []byte, value any) error {
	if !utf8.Valid(data) {
		return domain.Fail(domain.Provider, "provider emitted invalid UTF-8 machine output")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(value); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return domain.Fail(domain.Provider, "provider emitted multiple JSON values in a single frame")
	}
	return nil
}

type activityWriter struct {
	dst       io.Writer
	onObserve func()
}

func (w activityWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if n > 0 && w.onObserve != nil {
		w.onObserve()
	}
	return n, err
}

const progressReportMinStep = 15 * time.Second

type invocationWatchdog struct {
	parent         context.Context
	ctx            context.Context
	cancel         context.CancelFunc
	now            func() time.Time
	initialTimeout time.Duration
	stallTimeout   time.Duration
	maxTimeout     time.Duration
	startedAt      time.Time
	ceilingAt      time.Time
	onProgress     func(time.Time)

	mu                   sync.Mutex
	stopped              bool
	timer                *time.Timer
	deadlineAt           time.Time
	lastActivityAt       time.Time
	activityCount        int64
	firedStage           FailureStage
	lastReportedAt       time.Time
	lastReportedDeadline time.Time
}

func newInvocationWatchdog(parent context.Context, inv Invocation, nowFn func() time.Time) *invocationWatchdog {
	if nowFn == nil {
		nowFn = time.Now
	}
	initial := inv.Timeout
	stall := inv.StallTimeout
	if stall <= 0 {
		stall = initial
	}
	ceiling := inv.MaxTimeout
	if ceiling <= 0 || ceiling < initial {
		ceiling = initial
	}
	if stall > ceiling {
		stall = ceiling
	}
	now := nowFn()
	firstWindow := min(initial, ceiling)
	if inv.StallTimeout > 0 && stall < firstWindow {
		firstWindow = stall
	}
	ctx, cancel := context.WithCancel(parent)
	w := &invocationWatchdog{
		parent:               parent,
		ctx:                  ctx,
		cancel:               cancel,
		now:                  nowFn,
		initialTimeout:       initial,
		stallTimeout:         stall,
		maxTimeout:           ceiling,
		startedAt:            now,
		ceilingAt:            now.Add(ceiling),
		deadlineAt:           now.Add(firstWindow),
		lastReportedAt:       now,
		lastReportedDeadline: now.Add(firstWindow),
		onProgress:           inv.OnProgress,
	}
	w.timer = time.AfterFunc(firstWindow, w.onTimeout)
	return w
}

func (w *invocationWatchdog) Context() context.Context { return w.ctx }

func (w *invocationWatchdog) ObserveActivity() {
	var notifyDeadline time.Time
	var shouldNotify bool

	w.mu.Lock()
	if w.stopped || w.firedStage != "" {
		w.mu.Unlock()
		return
	}
	now := w.now()
	w.activityCount++
	w.lastActivityAt = now
	candidate := now.Add(w.stallTimeout)
	if candidate.After(w.ceilingAt) {
		candidate = w.ceilingAt
	}
	if candidate.After(w.deadlineAt) {
		w.deadlineAt = candidate
		remaining := max(time.Duration(0), w.deadlineAt.Sub(now))
		w.timer.Reset(remaining)
	}
	if w.onProgress != nil && (w.deadlineAt.Sub(w.lastReportedDeadline) >= progressReportMinStep || now.Sub(w.lastReportedAt) >= progressReportMinStep) {
		w.lastReportedAt = now
		w.lastReportedDeadline = w.deadlineAt
		notifyDeadline = w.deadlineAt
		shouldNotify = true
	}
	w.mu.Unlock()

	if shouldNotify {
		w.onProgress(notifyDeadline)
	}
}

func (w *invocationWatchdog) onTimeout() {
	w.mu.Lock()
	if w.stopped || w.firedStage != "" {
		w.mu.Unlock()
		return
	}
	now := w.now()
	if now.Before(w.deadlineAt) {
		w.timer.Reset(w.deadlineAt.Sub(now))
		w.mu.Unlock()
		return
	}
	stage := StageStalled
	if w.maxTimeout > w.stallTimeout {
		if w.activityCount > 0 && !w.deadlineAt.Before(w.ceilingAt) && now.Sub(w.lastActivityAt) < w.stallTimeout {
			stage = StageTimeoutStreaming
		}
	} else if w.activityCount >= 2 && now.Sub(w.lastActivityAt) <= max(w.initialTimeout/3, 25*time.Millisecond) {
		stage = StageTimeoutStreaming
	}
	w.firedStage = stage
	w.mu.Unlock()

	w.cancel()
}

func (w *invocationWatchdog) Stop() {
	w.mu.Lock()
	w.stopped = true
	if w.timer != nil {
		w.timer.Stop()
	}
	w.mu.Unlock()
	w.cancel()
}

func (w *invocationWatchdog) Stage() FailureStage {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.parent.Err() != nil {
		return ""
	}
	return w.firedStage
}

func (w *invocationWatchdog) WrapError(err error) error {
	stage := w.Stage()
	if stage == "" {
		return err
	}
	timeoutErr := fmt.Errorf("provider timed out (%s): %w", stage, context.DeadlineExceeded)
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return WithFailureStage(stage, timeoutErr)
	}
	return WithFailureStage(stage, errors.Join(timeoutErr, err))
}
