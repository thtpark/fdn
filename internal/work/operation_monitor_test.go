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
