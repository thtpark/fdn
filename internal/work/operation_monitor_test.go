package work

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
)

func TestOperationMonitorRecheckOnlyWakesEligibility(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	launch, reply := queuedExecution(f)
	j := savePreparedReview(t, f.engine, launch, reply)
	if err := f.engine.waitForPrerequisite(ctx, &j, launch); err == nil {
		t.Fatal("missing prerequisite")
	}
	var monitor recoveryMonitor
	var deliveries int
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/protocol":
			profile := r.URL.Query().Get("profile")
			if profile != evolution.RecoveryOffer && profile != evolution.RecoverWorkOffer {
				t.Fatal(profile)
			}
			m, err := evolution.Negotiate(profile, "fixture", nil)
			if err != nil {
				t.Fatal(err)
			}
			return f.response(m, nil)
		case "/v1/agents/" + f.me.ID + "/recovery-status":
			deliveries++
			var in domain.OperationRecoveryReport
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Fatal(err)
			}
			if in.Mode != "ai" || in.AgentRevision != f.me.Revision {
				t.Fatalf("missing observation-time mode authority: %+v", in)
			}
			if len(in.Items) != 1 || in.Items[0].WaitingCount != 1 || !in.Items[0].CanRecheck {
				t.Fatal(in)
			}
			if deliveries == 1 {
				return f.response(domain.OperationRecheckReceipt{AgentID: f.me.ID, RecoveryID: in.Items[0].ID, RequestID: "recheck_new", State: "queued"}, nil)
			}
			if in.AcknowledgedID != "recheck_new" {
				t.Fatal("missing exact acknowledgement")
			}
			return f.response(domain.OperationRecheckReceipt{AgentID: f.me.ID, State: "observed"}, nil)
		}
		return f.RoundTrip(r)
	})
	for range 2 {
		if err := f.engine.syncRecovery(ctx, &monitor); err != nil {
			t.Fatal(err)
		}
	}
	if deliveries != 2 || f.executor.invocations.Load() != 0 || len(f.engine.workWake) != 1 || monitor.acknowledged != "" {
		t.Fatal("unexpected recheck effects", deliveries, monitor)
	}
	if err := f.engine.textResponseBlocked(ctx, f.engine.Config, launch); err == nil {
		t.Fatal("wake bypassed missing prerequisite")
	}
}

func TestRecoveryMonitorNeverDiscoversByMutation(t *testing.T) {
	f := newPushFixture(t)
	calls := 0
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" || r.URL.Path != "/v1/protocol" {
			t.Fatal("attempted unsupported write", r.URL)
		}
		calls++
		return f.response(nil, domain.Fail(domain.Denied, "no protocol discovery"))
	})
	m := recoveryMonitor{}
	for range 3 {
		if err := f.engine.syncRecovery(t.Context(), &m); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 1 || m.supported || m.discoverAt.Before(f.engine.Now().Add(time.Minute)) {
		t.Fatal(calls, m)
	}
}

func TestRecoveryMonitorFallsBackToOriginalReport(t *testing.T) {
	f := newPushFixture(t)
	var legacy, extension int
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/protocol":
			profile := r.URL.Query().Get("profile")
			if profile == evolution.RecoverWorkOffer {
				extension++
				return f.response(nil, domain.Fail(domain.Denied, "unsupported extension"))
			}
			m, err := evolution.Negotiate(profile, "original", nil)
			if profile != evolution.RecoveryOffer || err != nil {
				t.Fatal(profile, err)
			}
			return f.response(m, nil)
		case "/v1/agents/" + f.me.ID + "/recovery":
			legacy++
			var in domain.OperationRecoveryReport
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Fatal(err)
			}
			if in.Mode != "" || in.AgentRevision != 0 {
				t.Fatalf("legacy report leaked mode authority fields: %+v", in)
			}
			return f.response(domain.OperationRecheckReceipt{AgentID: f.me.ID, State: "observed"}, nil)
		default:
			t.Fatal("unexpected write to old peer", r.URL)
			return nil, nil
		}
	})
	var m recoveryMonitor
	if err := f.engine.syncRecovery(t.Context(), &m); err != nil || !m.supported || m.recoverWork || legacy != 1 || extension != 1 {
		t.Fatal("original capability lost", m, legacy, extension, err)
	}
}

func TestRecoveryMonitorConflictRefreshesAuthorityAndRecapturesItems(t *testing.T) {
	f := newPushFixture(t)
	ctx := t.Context()
	launch, reply := queuedExecution(f)
	j := savePreparedReview(t, f.engine, launch, reply)
	if err := f.engine.waitForPrerequisite(ctx, &j, launch); err == nil {
		t.Fatal("missing prerequisite")
	}
	if err := f.engine.State.Put(ctx, "automation-control", ModeControl{AgentID: f.me.ID, Mode: "ai", Revision: 1}); err != nil {
		t.Fatal(err)
	}

	var reports []domain.OperationRecoveryReport
	var meCalls int
	f.engine.Client.HTTP.Transport = pushRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/protocol":
			m, err := evolution.Negotiate(r.URL.Query().Get("profile"), "fixture", nil)
			if err != nil {
				t.Fatal(err)
			}
			return f.response(m, nil)
		case "/v1/me":
			meCalls++
			if meCalls == 1 {
				// Simulate server having advanced through pause/resume (rev 3) and
				// clear the pre-pause local item before recapture so relabeling old
				// items would be caught immediately.
				f.me.Mode = "ai"
				f.me.Revision = 3
				f.me.ModeRequestedBy = "agent_founder"
				if err := f.engine.State.Put(ctx, "text-response:"+textActionHash(launch), TextResponseBlock{
					Version: textResponseFormat, ActionHash: textActionHash(launch), JournalID: j.ID, State: "recovered",
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				f.me.Mode = "manual"
				f.me.Revision = 4
				f.me.ModeRequestedBy = "agent_founder"
			}
			return f.response(f.me, nil)
		case "/v1/agents/" + f.me.ID + "/recovery-status":
			var in domain.OperationRecoveryReport
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
				t.Fatal(err)
			}
			reports = append(reports, in)
			if len(reports) == 1 || len(reports) == 3 {
				return f.response(nil, domain.Fail(domain.Conflict, "stale observation mode authority"))
			}
			return f.response(domain.OperationRecheckReceipt{AgentID: f.me.ID, State: "observed"}, nil)
		}
		return f.RoundTrip(r)
	})

	var m recoveryMonitor
	if err := f.engine.syncRecovery(ctx, &m); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 2 || meCalls != 1 {
		t.Fatalf("expected conflict refresh and single retry, got reports=%d meCalls=%d", len(reports), meCalls)
	}
	if reports[0].Mode != "ai" || reports[0].AgentRevision != 1 || len(reports[0].Items) != 1 {
		t.Fatalf("unexpected initial pre-pause report: %+v", reports[0])
	}
	if reports[1].Mode != "ai" || reports[1].AgentRevision != 3 || len(reports[1].Items) != 0 {
		t.Fatalf("retry relabeled pre-capture items instead of recapturing under rev 3: %+v", reports[1])
	}

	// Next tick (idle throttle expired) hits another Conflict due to Founder pause -> reconciles manual mode before recapture.
	m.emptyAt = time.Time{}
	if err := f.engine.syncRecovery(ctx, &m); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 4 || meCalls != 2 {
		t.Fatalf("expected pause conflict refresh, got reports=%d meCalls=%d", len(reports), meCalls)
	}
	if reports[3].Mode != "manual" || reports[3].AgentRevision != 4 || f.engine.Config.Mode != "manual" {
		t.Fatalf("monitor did not reconcile manual mode authority before reporting: report=%+v mode=%s", reports[3], f.engine.Config.Mode)
	}
}
