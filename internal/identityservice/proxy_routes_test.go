package identityservice

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/history/ledger"
)

func TestPublicIdentityStatusAndFounderRevocationRemainOrdinaryRoutes(t *testing.T) {
	for _, item := range []struct {
		method, path string
		allowed      bool
	}{
		{http.MethodGet, "/v1/identity/status", true},
		{http.MethodGet, "/v1/identity/devices", true},
		{http.MethodPost, "/v1/identity/devices", true},
		{http.MethodPost, "/v1/identity/devices/device_fixture/revoke", true},
		{http.MethodGet, "/v1/identity/devices?actor=agent_other", false},
		{http.MethodPost, "/v1/identity/devices?founder=true", false},
		{http.MethodPost, "/v1/identity/devices/device_fixture/revoke?force=true", false},
		{http.MethodGet, "/v1/identity/devices/device_fixture/revoke", false},
		{http.MethodPut, "/v1/identity/devices", false},
		{http.MethodPost, "/v1/identity/devices/device_fixture/revoke/extra", false},
		{http.MethodGet, "/v1/responsibilities", true},
		{http.MethodGet, "/v1/responsibilities?project=project_a&owner=agent_a&cursor=opaque&limit=10", true},
		{http.MethodGet, "/v1/responsibilities/responsibility_a", true},
		{http.MethodPost, "/v1/responsibilities", true},
		{http.MethodPost, "/v1/responsibilities/responsibility_a/report", true},
		{http.MethodGet, "/v1/responsibilities?owner=agent_a&owner=agent_b", false},
		{http.MethodGet, "/v1/responsibilities?project=%zz", false},
		{http.MethodGet, "/v1/responsibilities?actor=agent_b", false},
		{http.MethodGet, "/v1/responsibilities/responsibility_a?owner=agent_a", false},
		{http.MethodPost, "/v1/responsibilities?project=project_a", false},
		{http.MethodPost, "/v1/responsibilities/responsibility_a/report?force=true", false},
		{http.MethodGet, "/v1/responsibilities/responsibility_a/report", false},
		{http.MethodPost, "/v1/responsibilities/responsibility_a", false},
		{http.MethodDelete, "/v1/responsibilities/responsibility_a", false},
		{http.MethodGet, "/v1/notes?scope=company", true},
		{http.MethodGet, "/v1/notes?scope=agent&target=agent_fixture", true},
		{http.MethodGet, "/v1/note-context?project=project_fixture", true},
		{http.MethodPost, "/v1/notes", true},
		{http.MethodPut, "/v1/notes", false},
		{http.MethodDelete, "/v1/notes", false},
		{http.MethodPost, "/v1/note-context", false},
		{http.MethodGet, "/v1/notes/private", false},
		{http.MethodPost, "/v1/notes?scope=company", false},
		{http.MethodGet, "/v1/notes?scope=agent&scope=company", false},
		{http.MethodGet, "/v1/notes?scope=agent&actor=agent_other", false},
		{http.MethodGet, "/v1/note-context?agent=agent_other", false},
		{http.MethodGet, "/v1/note-context?project=project_a&project=project_b", false},
		{http.MethodGet, "/v1/note-context?project=%zz", false},
		{http.MethodPost, "/v1/agents/agent_fixture/revoke", true},
		{http.MethodPost, "/v1/agents/agent_fixture/authentication", true},
		{http.MethodGet, "/v1/agents/agent_fixture/preferences", true},
		{http.MethodPost, "/v1/agents/agent_fixture/preferences", true},
		{http.MethodPut, "/v1/agents/agent_fixture/preferences", false},
		{http.MethodPost, "/v1/agents/agent_fixture/preferences/extra", false},
		{http.MethodPost, "/v1/agents/agent_fixture/preferences?force=true", false},
		{http.MethodGet, "/v1/agents/agent_fixture/preferences?actor=agent_other", false},
		{http.MethodGet, "/v1/agents/agent_fixture/model-options", true},
		{http.MethodPost, "/v1/agents/agent_fixture/model-options", true},
		{http.MethodPut, "/v1/agents/agent_fixture/model-options", false},
		{http.MethodGet, "/v1/agents/agent_fixture/model-options?raw=1", false},
		{http.MethodPost, "/v1/agents/agent_fixture/model-options/extra", false},
		{http.MethodGet, "/v1/agents/agent_fixture/usage", true},
		{http.MethodGet, "/v1/agents/agent_fixture/usage?raw=1", false},
		{http.MethodPost, "/v1/agents/agent_fixture/usage", true},
		{http.MethodPost, "/v1/agents/agent_fixture/usage?force=1", false},
		{http.MethodPost, "/v1/agents/agent_fixture/usage/reset", true},
		{http.MethodGet, "/v1/agents/agent_fixture/usage/reset", false},
		{http.MethodPost, "/v1/agents/agent_fixture/usage/reset?force=1", false},
		{http.MethodGet, "/v1/usage?start=2026-12-01&end=2026-12-07&agent=agent_fixture&limit=50&cursor=opaque", true},
		{http.MethodGet, "/v1/usage?start=2026-12-01&start=2026-12-02", false},
		{http.MethodGet, "/v1/usage?actor=agent_other", false},
		{http.MethodPost, "/v1/usage", false},
		{http.MethodGet, "/v1/announcements/audience?scope=global", true},
		{http.MethodGet, "/v1/announcements/audience?scope=project&project=project_fixture", true},
		{http.MethodGet, "/v1/announcements/audience?scope=global&raw=1", false},
		{http.MethodGet, "/v1/announcements/audience?scope=global&actor=agent_other", false},
		{http.MethodGet, "/v1/announcements/audience?scope=global&scope=project", false},
		{http.MethodGet, "/v1/announcements/audience?scope=project&project=a&project=b", false},
		{http.MethodPost, "/v1/announcements/audience", false},
		{http.MethodPost, "/v1/announcements", true},
		{http.MethodPost, "/v1/announcements?scope=global", false},
		{http.MethodGet, "/v1/tasks/task_fixture/recurrence", true},
		{http.MethodGet, "/v1/task-summary", true},
		{http.MethodGet, "/v1/task-summary?project=project_fixture&assignee=agent_fixture&include_archived=true", true},
		{http.MethodGet, "/v1/task-summary?project=a&project=b", false},
		{http.MethodGet, "/v1/task-summary?actor=agent_other", false},
		{http.MethodPost, "/v1/task-summary", false},
		{http.MethodGet, "/v1/tasks/task_fixture/recurrence?raw=1", false},
		{http.MethodPost, "/v1/tasks/task_fixture/recurrence", false},
		{http.MethodGet, "/v1/tasks/task_fixture/occurrences?limit=25&cursor=opaque", true},
		{http.MethodGet, "/v1/tasks/task_fixture/occurrences?actor=agent_other", false},
		{http.MethodPost, "/v1/tasks/task_fixture/occurrences", true},
		{http.MethodPost, "/v1/tasks/task_fixture/occurrences?force=1", false},
		{http.MethodGet, "/v1/retention", true},
		{http.MethodGet, "/v1/retention?raw=1", false},
		{http.MethodPost, "/v1/retention/prune", true},
		{http.MethodPost, "/v1/retention/prune?force=1", false},
		{http.MethodGet, "/v1/agents/agent_fixture/screens", true},
		{http.MethodGet, "/v1/agents/agent_fixture/diagnostics", true},
		{http.MethodGet, "/v1/messages/message_fixture/diagnostics", true},
		{http.MethodPost, "/v1/messages/message_fixture/read", true},
		{http.MethodGet, "/v1/messages/message_fixture/read", false},
		{http.MethodGet, "/v1/rooms", true},
		{http.MethodGet, "/v1/rooms?kind=group&project=project_fixture", true},
		{http.MethodGet, "/v1/rooms?actor=agent_other", false},
		{http.MethodPost, "/v1/rooms", true},
		{http.MethodPost, "/v1/rooms?kind=group", false},
		{http.MethodGet, "/v1/rooms/room_fixture", true},
		{http.MethodPost, "/v1/rooms/room_fixture/change", true},
		{http.MethodGet, "/v1/rooms/room_fixture/messages?limit=50&cursor=opaque", true},
		{http.MethodGet, "/v1/rooms/room_fixture/messages?actor=other", false},
		{http.MethodPost, "/v1/rooms/room_fixture/messages", true},
		{http.MethodPost, "/v1/rooms/room_fixture/read", true},
		{http.MethodGet, "/v1/room-messages/room_message_fixture", true},
		{http.MethodPost, "/v1/room-messages/room_message_fixture/read", true},
		{http.MethodGet, "/v1/room-deliveries?limit=20&urgent=true", true},
		{http.MethodPost, "/v1/room-deliveries/room_message_fixture/receipt", true},
		{http.MethodPut, "/v1/messages/message_fixture/read", false},
		{http.MethodPost, "/v1/messages/message_fixture/read/extra", false},
		{http.MethodPost, "/v1/messages/message_fixture/read?read_at=1", false},
		{http.MethodPost, "/v1/agents/agent_fixture/diagnostics", true},
		{http.MethodPost, "/v1/agents/agent_fixture/repairs", true},
		{http.MethodPost, "/v1/agents/agent_fixture/reset", true},
		{http.MethodGet, "/v1/agents/agent_fixture/reset", false},
		{http.MethodDelete, "/v1/agents/agent_fixture/reset", false},
		{http.MethodPost, "/v1/agents/agent_fixture/reset/extra", false},
		{http.MethodPost, "/v1/agents/agent_fixture/reset?force=true", false},
		{http.MethodPost, "/v1/agents/agent_fixture/status", true},
		{http.MethodGet, "/v1/agents/agent_fixture/status", false},
		{http.MethodPut, "/v1/agents/agent_fixture/status", false},
		{http.MethodPost, "/v1/agents/agent_fixture/status/extra", false},
		{http.MethodPost, "/v1/agents/agent_fixture/status?force=true", false},
		{http.MethodGet, "/v1/agent-operations", true},
		{http.MethodGet, "/v1/agent-operations?limit=10&cursor=opaque_cursor", true},
		{http.MethodGet, "/v1/agent-operations/message_fixture", true},
		{http.MethodPost, "/v1/agent-operations/message_fixture/result", true},
		{http.MethodPost, "/v1/messages/message_fixture/diagnostics", false},
		{http.MethodPut, "/v1/agents/agent_fixture/diagnostics", false},
		{http.MethodDelete, "/v1/agents/agent_fixture/diagnostics", false},
		{http.MethodGet, "/v1/messages/message_fixture/diagnostics/credentials", false},
		{http.MethodGet, "/v1/agents/agent_fixture/diagnostics/owner", false},
		{http.MethodPost, "/v1/agents/agent_fixture/diagnostics/refresh", false},
		{http.MethodGet, "/v1/agents/agent_fixture/repairs", false},
		{http.MethodPost, "/v1/agents/agent_fixture/repairs/session_fixture", false},
		{http.MethodPost, "/v1/agent-operations", false},
		{http.MethodPost, "/v1/agent-operations/message_fixture", false},
		{http.MethodGet, "/v1/agent-operations/message_fixture/result", false},
		{http.MethodPut, "/v1/agent-operations/message_fixture/result", false},
		{http.MethodGet, "/v1/agent-operations/message_fixture/private", false},
		{http.MethodPost, "/v1/agent-operations/message_fixture/result/extra", false},
		{http.MethodGet, "/v1/agent-operations?actor=agent_other", false},
		{http.MethodGet, "/v1/agent-operations?limit=10&limit=20", false},
		{http.MethodGet, "/v1/agent-operations?limit=%zz", false},
		{http.MethodGet, "/v1/agent-operations/message_fixture?credentials=1", false},
		{http.MethodPost, "/v1/agent-operations/message_fixture/result?force=1", false},
		{http.MethodPost, "/v1/agents/agent_fixture/diagnostics?provider=codex", false},
		{http.MethodPost, "/v1/agents/agent_fixture/repairs?acknowledge_stopped=1", false},
		{http.MethodPost, "/v1/agents/agent_fixture/screens", true},
		{http.MethodPost, "/v1/assistance/requests", true},
		{http.MethodPost, "/v1/identity/register", true},
		{http.MethodPost, "/v1/identity/agent_fixture/recover", true},
		{http.MethodGet, "/v1/identity/owner", false},
		{http.MethodGet, "/v1/identity/challenge", false},
		{http.MethodPost, "/v1/identity/activate", false},
		{http.MethodPost, "/v1/identity/recover-founder", false},
		{http.MethodGet, "/v1/upgrades/context", true},
		{http.MethodPost, "/v1/upgrades/maintenance", true},
		{http.MethodPost, "/v1/upgrades/rollouts", true},
		{http.MethodPost, "/v1/upgrades/rollouts/upgrade_0123456789abcdef0123456789abcdef/recover", true},
		{http.MethodPost, "/v1/upgrades/rollouts/upgrade_fixture/recover", false},
		{http.MethodGet, "/v1/upgrades/rollouts/upgrade_0123456789abcdef0123456789abcdef/recover", false},
		{http.MethodPost, "/v1/upgrades/rollouts/upgrade_0123456789abcdef0123456789abcdef/recover?", false},
		{http.MethodPost, "/v1/upgrades/rollouts/upgrade_0123456789abcdef0123456789abcdef/recover?force=true", false},
		{http.MethodPost, "/v1/upgrades/rollouts/upgrade_0123456789abcdef0123456789abcdef/recover/extra", false},
		{http.MethodPost, "/v1/upgrades/rollouts/upgrade_0123456789abcdef0123456789abcdef%2Frecover", false},
		{http.MethodGet, "/v1/upgrades/rollouts/upgrade_fixture", true},
		{http.MethodPost, "/v1/upgrades/rollouts?force=true", false},
		{http.MethodPost, "/v1/upgrades/rollouts?", false},
		{http.MethodGet, "/v1/upgrades/rollouts/upgrade_fixture?force=true", false},
		{http.MethodGet, "/v1/upgrades/rollouts/upgrade_fixture?", false},
		{http.MethodGet, "/v1/upgrades/rollouts", false},
		{http.MethodPost, "/v1/upgrades/rollouts/upgrade_fixture", false},
		{http.MethodPut, "/v1/upgrades/rollouts", false},
		{http.MethodGet, "/v1/upgrades/rollouts/upgrade_fixture/extra", false},
		{http.MethodGet, "/v1/upgrades/rollouts/upgrade_fixture%2Fextra", false},
		{http.MethodPost, "/v1/upgrades/authorize", true},
		{http.MethodPost, "/v1/upgrades/lease", true},
		{http.MethodGet, "/v1/upgrades/context?force=true", false},
		{http.MethodPost, "/v1/upgrades/maintenance?force=true", false},
		{http.MethodPost, "/v1/upgrades/maintenance/extra", false},
		{http.MethodGet, "/v1/upgrades/maintenance", false},
		{http.MethodPut, "/v1/upgrades/maintenance", false},
		{http.MethodPost, "/v1/upgrades/authorize?sudo=true", false},
		{http.MethodPost, "/v1/upgrades/lease?root=true", false},
		{http.MethodPost, "/v1/upgrades/authorize/extra", false},
		{http.MethodPut, "/v1/upgrades/authorize", false},
		{http.MethodPost, "/local/restart", false},
	} {
		t.Run(item.method+item.path, func(t *testing.T) {
			u, err := url.Parse(item.path)
			if err != nil {
				t.Fatal(err)
			}
			if got := ordinaryPath(item.method, u); got != item.allowed {
				t.Fatalf("ordinary route allowed=%t, want%t", got, item.allowed)
			}
		})
	}
}

// Negotiation precedes the first versioned operation on a local session.
// Keep it separate from the exact business requests recorded by these tests.
func proxyDiscoveryReply(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet || r.URL.Path != "/v1/protocol" {
		return nil, domain.Fail(domain.Invalid, "unexpected protocol discovery request")
	}
	var profile string
	switch r.URL.RequestURI() {
	case "/v1/protocol?profile=" + url.QueryEscape(evolution.Profile):
		profile = evolution.Profile
	case "/v1/protocol?profile=" + url.QueryEscape(evolution.AlertGroupingOffer):
		profile = evolution.AlertGroupingOffer
	default:
		return nil, domain.Fail(domain.Invalid, "unexpected protocol discovery request")
	}
	manifest, err := evolution.Negotiate(profile, ledger.Latest, ledger.Successors)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		return nil, err
	}
	reply, err := json.Marshal(api.Envelope{OK: true, Data: data, Warnings: []string{}})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}, "X-Fdn-Api-Version": {strconv.Itoa(domain.APIVersion)}},
		Body:       io.NopCloser(bytes.NewReader(reply)), Request: r,
	}, nil
}

func TestProxyDiscoveryReplyNegotiatesSupportedProfiles(t *testing.T) {
	for _, tc := range []struct {
		name     string
		uri      string
		wantOp   string
		wantSel  string
		wantFail bool
	}{
		{
			name:    "base-profile",
			uri:     "/v1/protocol?profile=" + url.QueryEscape(evolution.Profile),
			wantOp:  "query.projects",
			wantSel: "query.projects.v1",
		},
		{
			name:    "alert-grouping-offer",
			uri:     "/v1/protocol?profile=" + url.QueryEscape(evolution.AlertGroupingOffer),
			wantOp:  "command.messages.by_id.read",
			wantSel: "command.messages.by_id.read.v2",
		},
		{
			name:     "unexpected-profile",
			uri:      "/v1/protocol?profile=unexpected",
			wantFail: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, "https://localhost:8443"+tc.uri, nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := proxyDiscoveryReply(req)
			if tc.wantFail {
				if err == nil {
					t.Fatal("expected unexpected profile discovery to fail")
				}
				return
			}
			if err != nil {
				t.Fatalf("proxyDiscoveryReply failed: %v", err)
			}
			defer resp.Body.Close()
			var env api.Envelope
			if err := json.NewDecoder(resp.Body).Decode(&env); err != nil {
				t.Fatal(err)
			}
			var manifest domain.ProtocolManifest
			if err := json.Unmarshal(env.Data, &manifest); err != nil {
				t.Fatal(err)
			}
			if got := manifest.Selected[tc.wantOp]; got != tc.wantSel {
				t.Fatalf("selected[%s]=%q, want %q", tc.wantOp, got, tc.wantSel)
			}
		})
	}
}

func TestWorkerProxyForwardsExactDiagnosticAndOperationRoutes(t *testing.T) {
	f := newFixture(t)
	type recordedRequest struct {
		request *http.Request
		body    []byte
	}
	forwarded := make(chan recordedRequest, 1)
	f.remote.ordinary = func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/v1/protocol" {
			return proxyDiscoveryReply(request)
		}
		var body []byte
		if request.Body != nil {
			var err error
			body, err = io.ReadAll(request.Body)
			if err != nil {
				return nil, err
			}
		}
		forwarded <- recordedRequest{request.Clone(context.Background()), body}
		var value any = domain.AgentOperation{Version: domain.AgentOperationVersion, ID: "message_fixture", State: "queued", CreatedAt: 1800000000, ExpiresAt: 1800000900, ServerObservedAt: 1800000002}
		switch request.URL.Path {
		case "/v1/upgrades/rollouts", "/v1/upgrades/rollouts/upgrade_fixture", "/v1/upgrades/rollouts/upgrade_0123456789abcdef0123456789abcdef/recover":
			value = domain.UpgradeRollout{ID: "upgrade_fixture", FounderID: "agent_fixture", WindowSeconds: 14400}
		case "/v1/notes":
			value = domain.Note{ID: "note_company", Scope: domain.CompanyNotes}
		case "/v1/note-context":
			value = []domain.Note{{ID: "note_company", Scope: domain.CompanyNotes},
				{ID: "note_project_fixture", Scope: domain.ProjectNotes, TargetID: "project_fixture"},
				{ID: "note_agent_fixture", Scope: domain.AgentNotes, TargetID: "agent_fixture"}}
		case "/v1/announcements/audience":
			value = domain.AnnouncementAudience{ActorID: "agent_fixture", Scope: request.URL.Query().Get("scope"), ProjectID: request.URL.Query().Get("project"), Recipients: []domain.AnnouncementRecipient{}}
		}
		data, _ := json.Marshal(value)
		envelope, _ := json.Marshal(api.Envelope{OK: true, Data: data, Warnings: []string{}})
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}, "X-Fdn-Api-Version": {strconv.Itoa(domain.APIVersion)}, "X-Identity-Proof": {"fixture-private-proof"}, "Set-Cookie": {"fixture-private-cookie"}}, Body: io.NopCloser(bytes.NewReader(envelope)), Request: request}, nil
	}
	_, stop := startService(t, f, rootlessBoundary{})
	defer stop()
	client, err := api.NewLocalClient(config.Worker{IdentitySocket: f.config.Socket})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	publicText := "Running local tests"
	for _, item := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPost, "/v1/agents/agent_fixture/status", domain.AgentStatusRequest{Command: domain.Command{OperationID: "status-fixture"}, Text: &publicText}},
		{http.MethodPost, "/v1/upgrades/rollouts", domain.UpgradeRolloutRequest{Command: domain.Command{OperationID: "upgrade_fixture.rollout"}, ID: "upgrade_fixture", WindowSeconds: 14400}},
		{http.MethodPost, "/v1/upgrades/rollouts/upgrade_0123456789abcdef0123456789abcdef/recover", domain.UpgradeRolloutRequest{Command: domain.Command{OperationID: "upgrade_fixture.recover.upgrade_0123456789abcdef0123456789abcdef"}, ID: "upgrade_fixture", WindowSeconds: 14400}},
		{http.MethodGet, "/v1/upgrades/rollouts/upgrade_fixture", nil},
		{http.MethodGet, "/v1/notes?scope=company", nil},
		{http.MethodGet, "/v1/note-context?project=project_fixture", nil},
		{http.MethodGet, "/v1/announcements/audience?scope=global", nil},
		{http.MethodGet, "/v1/announcements/audience?scope=project&project=project_fixture", nil},
		{http.MethodPost, "/v1/notes", domain.NoteRequest{Command: domain.Command{OperationID: "note-fixture"}, Scope: domain.CompanyNotes, Content: &publicText, Reason: "Set shared company notes"}},
		{http.MethodGet, "/v1/agents/agent_fixture/diagnostics", nil},
		{http.MethodGet, "/v1/messages/message_fixture/diagnostics", nil},
		{http.MethodGet, "/v1/agent-operations?limit=10&cursor=opaque_cursor", nil},
		{http.MethodGet, "/v1/agent-operations/message_fixture", nil},
		{http.MethodPost, "/v1/agents/agent_fixture/diagnostics", domain.DiagnosticRefreshRequest{Command: domain.Command{OperationID: "refresh-fixture"}, Reason: "Founder requested fresh diagnostics"}},
		{http.MethodPost, "/v1/agents/agent_fixture/reset", domain.AgentResetRequest{Command: domain.Command{OperationID: "reset-fixture"}, Reason: "Founder requested runtime reset"}},
		{http.MethodPost, "/v1/agents/agent_fixture/repairs", domain.SessionRecoveryRequest{Command: domain.Command{OperationID: "repair-fixture"}, SessionID: "session_fixture", ExpectedFence: domain.Hash("exact fixture fence"), Reason: "Recover observed closed session"}},
		{http.MethodPost, "/v1/agent-operations/message_fixture/result", domain.AgentOperationReport{Command: domain.Command{OperationID: "result-fixture"}, State: "refreshed", Result: &domain.AgentOperationResult{Code: "observed", CapturedAt: 1800000001, ModeAtCheck: "manual"}}},
		{http.MethodPost, "/v1/messages/message_fixture/read", domain.MessageReadRequest{Command: domain.Command{OperationID: "read-fixture"}}},
	} {
		t.Run(item.method+item.path, func(t *testing.T) {
			var body []byte
			if item.body != nil {
				body, err = json.Marshal(item.body)
				if err != nil {
					t.Fatal(err)
				}
			}
			if err := client.Request(ctx, item.method, item.path, item.body, nil); err != nil {
				t.Fatal("ordinary typed operation blocked before server policy", err)
			}
			if client.HTTP != nil {
				t.Fatal("runner retained an HTTP metadata channel")
			}
			var got recordedRequest
			select {
			case got = <-forwarded:
			case <-ctx.Done():
				t.Fatal("ordinary operation never reached server transport")
			}
			expected, err := url.ParseRequestURI(item.path)
			if err != nil {
				t.Fatal(err)
			}
			if got.request.Method != item.method || got.request.URL.Path != expected.Path ||
				got.request.URL.Query().Encode() != expected.Query().Encode() ||
				got.request.Host != "localhost:8443" || !bytes.Equal(got.body, body) {
				t.Fatal("proxy changed exact method/path/query/body", got.request.Method, got.request.URL, string(got.body))
			}
			for _, name := range []string{"Authorization", "Proxy-Authorization", "X-Fdn-Agent", "X-Fdn-Identity", "X-Identity", "X-Client-Cert", "X-Worker-UID", "Forwarded", "X-Forwarded-User", "Cookie"} {
				if got.request.Header.Get(name) != "" {
					t.Fatal("proxy forwarded private caller identity metadata", name)
				}
			}
			if got.request.Header.Get("Accept") != "application/json" || item.body != nil && got.request.Header.Get("Content-Type") != "application/json" {
				t.Fatal("ordinary content headers changed")
			}
		})
	}
}

func TestWorkerProxyDeniesDiagnosticAndOperationEscapes(t *testing.T) {
	f := newFixture(t)
	_, stop := startService(t, f, rootlessBoundary{})
	defer stop()
	client, err := api.NewLocalClient(config.Worker{IdentitySocket: f.config.Socket})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	for _, item := range []struct{ method, path string }{
		{http.MethodPost, "/v1/messages/message_fixture/diagnostics"},
		{http.MethodPut, "/v1/agents/agent_fixture/diagnostics"},
		{http.MethodPatch, "/v1/agents/agent_fixture/diagnostics"},
		{http.MethodDelete, "/v1/agents/agent_fixture/diagnostics"},
		{http.MethodHead, "/v1/agents/agent_fixture/diagnostics"},
		{http.MethodOptions, "/v1/agents/agent_fixture/diagnostics"},
		{http.MethodGet, "/v1/agents/agent_fixture/repairs"},
		{http.MethodDelete, "/v1/agents/agent_fixture/repairs"},
		{http.MethodPost, "/v1/agents/agent_fixture/repairs/session_fixture"},
		{http.MethodGet, "/v1/agents/agent_fixture/diagnostics/private"},
		{http.MethodPost, "/v1/agents/agent_fixture/diagnostics/refresh"},
		{http.MethodPost, "/v1/agent-operations"},
		{http.MethodDelete, "/v1/agent-operations/message_fixture"},
		{http.MethodPost, "/v1/agent-operations/message_fixture"},
		{http.MethodGet, "/v1/agent-operations/message_fixture/result"},
		{http.MethodPut, "/v1/agent-operations/message_fixture/result"},
		{http.MethodPost, "/v1/agent-operations/message_fixture/result/private"},
		{http.MethodPost, "/v1/agent-operations/message_fixture/result?force=1"},
		{http.MethodGet, "/v1/agent-operations?target=agent_other"},
		{http.MethodGet, "/v1/agent-operations?cursor=a&cursor=b"},
		{http.MethodGet, "/v1/announcements/audience?scope=global&raw=1"},
		{http.MethodGet, "/v1/announcements/audience?scope=global&actor=agent_other"},
		{http.MethodGet, "/v1/announcements/audience?scope=global&scope=project"},
		{http.MethodGet, "/v1/announcements/audience?scope=project&project=a&project=b"},
		{http.MethodPost, "/v1/announcements?scope=global"},
		{http.MethodPost, "/v1/agents/agent_fixture/repairs?acknowledge_stopped=1"},
		{http.MethodPost, "/v1/agents/agent_fixture/diagnostics?provider=codex"},
		{http.MethodPost, "/v1/agent-operations/message_fixture/../../identity/activate"},
		{http.MethodPost, "/v1/agent-operations/message_fixture/result%2fprivate"},
		{http.MethodPost, "/v1/identity/owner"},
		{http.MethodPost, "/v1/identity/recover-founder"},
		{http.MethodPost, "/local/restart"},
		{http.MethodPost, "/local/service/stop"},
	} {
		t.Run(item.method+item.path, func(t *testing.T) {
			if err := client.Request(context.Background(), item.method, item.path, domain.Command{OperationID: "denied-fixture"}, nil); domain.AsFault(err).Code != domain.Denied {
				t.Fatal("operation escape was not denied at the Unix proxy", err)
			}
			select {
			case request := <-f.remote.requests:
				t.Fatal("denied control/write reached Foundation", request.Method, request.URL)
			default:
			}
		})
	}
}

func TestEmbeddedFounderDeviceForwardsRolloutRecovery(t *testing.T) {
	f := newFixture(t)
	f.profile.Identity.DeviceID = domain.NewID("device")
	f.remote.profile = f.profile
	old, fresh := domain.NewID("upgrade"), domain.NewID("upgrade")
	path := api.Path("upgrades", "rollouts", old, "recover")
	request := domain.UpgradeRolloutRequest{
		Command: domain.Command{OperationID: fresh + ".recover." + old},
		ID:      fresh, WindowSeconds: 14400,
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	var discoveries atomic.Int32
	f.remote.ordinary = func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/v1/protocol" {
			discoveries.Add(1)
			return proxyDiscoveryReply(r)
		}
		data, err := io.ReadAll(r.Body)
		if err != nil || r.Method != "POST" || r.URL.RequestURI() != path || !bytes.Equal(data, body) {
			return nil, domain.Fail(domain.Invalid, "recovery scope changed while forwarding")
		}
		result, _ := json.Marshal(domain.UpgradeRollout{ID: fresh, State: "running", FounderID: f.profile.Identity.AgentID, WindowSeconds: 14400})
		reply, _ := json.Marshal(api.Envelope{OK: true, Data: result})
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}, "X-Fdn-Api-Version": {strconv.Itoa(domain.APIVersion)}}, Body: io.NopCloser(bytes.NewReader(reply)), Request: r}, nil
	}
	attachment, err := NewEmbeddedAttachment(f.config)
	if err != nil {
		t.Fatal(err)
	}
	_, stop := startService(t, f, attachment)
	defer stop()
	client := api.NewMessageClient("embedded://identity.local", attachment.Dial)
	client.Local = true
	defer client.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	got, err := api.Call[domain.UpgradeRollout](ctx, client, "POST", path, request)
	if err != nil || got.ID != fresh || got.FounderID != f.profile.Identity.AgentID || got.State != "running" {
		t.Fatal("Founder device lost recovery acknowledgement", got, err)
	}
	if n := discoveries.Load(); n != 1 {
		t.Fatalf("expected one discovery before rollout recovery, got %d", n)
	}
}
