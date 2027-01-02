package api

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

// Check both the JSON fixture and the protobuf operation used by a CLI with
// the local identity proxy. Neither path is allowed to fall back to a roster.
func automaticRead[T any](t *testing.T, f *authenticationAPIFixture, actor domain.Agent, client *Client, path, operation string) T {
	t.Helper()
	reply, status := f.request(t, actor, "GET", path, nil)
	var decoded T
	if status != http.StatusOK || !reply.OK || json.Unmarshal(reply.Data, &decoded) != nil {
		t.Fatal(path, status, reply.Error)
	}
	before := f.server.MessageCounts()[operation]
	got, err := Call[T](context.Background(), client, "GET", path, nil)
	if err != nil || !reflect.DeepEqual(got, decoded) || f.server.MessageCounts()[operation] != before+1 {
		t.Fatal("different wire result or operation", path, got, decoded, err)
	}
	return got
}

func TestAutomaticUpgradeFounderViewsAndWorkerDiscovery(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	ctx := context.Background()
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	instance, err := f.store.InstanceID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	server := automaticRead[domain.UpgradeContext](t, f, f.founder, founder, "/v1/upgrades/server", "query.upgrades.server")
	if server.InstanceID != instance || server.Version != domain.Version || server.Commit != domain.Commit ||
		len(server.Agents) != 1 || server.Agents[0].ID != f.founder.ID || !server.Agents[0].Founder {
		t.Fatal("compact view did not identify just the Founder and server", server)
	}
	rows := automaticRead[[]domain.ActivitySummary](t, f, f.founder, founder, "/v1/upgrades/fleet", "query.upgrades.fleet")
	expected := map[string]bool{f.target.ID: true, f.delegate.ID: true}
	for _, row := range rows {
		if !expected[row.ContextKey] || row.State != "waiting" && row.State != "manual" {
			t.Fatal("unexpected worker summary before an approved release", row)
		}
		delete(expected, row.ContextKey)
	}
	if len(expected) != 0 {
		t.Fatal("missing worker summaries", expected)
	}
	for _, actor := range []domain.Agent{f.target, f.delegate} {
		client := messageFixtureClient(t, f.server, actor.ID)
		for _, path := range []string{"/v1/upgrades/server", "/v1/upgrades/fleet"} {
			spoof := actor
			spoof.Founder = true
			reply, code := f.request(t, spoof, "GET", path, nil)
			if code != http.StatusForbidden || reply.Error == nil || reply.Error.Code != domain.Denied {
				t.Fatal("worker accessed Founder view", path, code, reply)
			}
			if err := client.Request(ctx, "GET", path, nil, nil); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal("non-Founder accessed native view", path, err)
			}
		}
		for _, platform := range []string{"linux-amd64", "linux-arm64", "darwin-arm64"} {
			path := Path("upgrades", "current", platform)
			if got := automaticRead[domain.UpgradeRelease](t, f, actor, client, path, "query.upgrades.current.by_id"); got != (domain.UpgradeRelease{}) {
				t.Fatal("discovery advertised an unapproved release", got)
			}
		}
	}
	if f.server.MessageCounts()["query.upgrades.context"] != 0 {
		t.Fatal("compact calls fetched the complete roster")
	}
}

func TestAutomaticUpgradeRoutesRejectAuthorityAndArgumentOverrides(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	ctx := context.Background()
	worker := messageFixtureClient(t, f.server, f.target.ID)
	instance, err := f.store.InstanceID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	claim := func() domain.UpgradeAuthorizationRequest {
		id := domain.NewID("upgrade") + ".0"
		return domain.UpgradeAuthorizationRequest{
			Command: domain.Command{OperationID: id + ".claim"},
			Proposal: domain.UpgradeProposal{
				Challenge: domain.UpgradeChallenge{ID: id, Role: "agent", TargetID: f.target.ID, InstanceID: instance,
					Generation: 1, ExpiresAt: time.Now().Unix() + 600, Nonce: domain.NewToken(), PolicySHA256: domain.Hash("policy"),
					CurrentVersion: "0.3.94", CurrentCommit: strings.Repeat("a", 40)},
				Release: domain.UpgradeRelease{Version: "0.3.95", Platform: "linux-amd64", Commit: strings.Repeat("c", 40),
					BundleURL:    "https://github.com/thtpark/fdn/releases/download/v0.3.95/fdn-0.3.95-linux-amd64.zip",
					BundleSHA256: domain.Hash("bundle"), BundleBytes: 1234},
			},
		}
	}
	const route = "/v1/upgrades/claim"
	// A well-formed worker request still has no authority before the Founder
	// approves and verifies the server. Preserve its exact operation ID.
	request := claim()
	reply, code := f.request(t, f.target, "POST", route, request)
	if code != http.StatusConflict || reply.Error == nil || reply.Error.Code != domain.Conflict || reply.OperationID != request.OperationID {
		t.Fatal("unapproved claim", code, reply)
	}
	if _, err := Call[domain.UpgradePermit](ctx, worker, "POST", route, request); err == nil || domain.AsFault(err).Code != domain.Conflict ||
		f.server.MessageCounts()["command.upgrades.claim"] != 1 {
		t.Fatal("native unapproved claim", err)
	}
	reject := func(method, path string, body any) {
		t.Helper()
		reply, code := f.request(t, f.target, method, path, body)
		if code != http.StatusBadRequest || reply.Error == nil || reply.Error.Code != domain.Invalid {
			t.Fatalf("accepted override %s %s: %d %+v", method, path, code, reply)
		}
	}
	for _, path := range []string{"/v1/upgrades/server", "/v1/upgrades/fleet", "/v1/upgrades/current/linux-amd64"} {
		reject("GET", path, request)
		for _, suffix := range []string{"?", "?&", "?target=other"} {
			reject("GET", path+suffix, nil)
		}
	}
	for _, suffix := range []string{"?", "?&", "?force=true"} {
		reject("POST", route+suffix, request)
	}
	reject("GET", "/v1/upgrades/current/windows-amd64", nil)
	reject("POST", route, map[string]any{"operation_id": request.OperationID, "force": true})
	for _, change := range []func(*domain.UpgradeAuthorizationRequest){
		func(r *domain.UpgradeAuthorizationRequest) { r.Proposal.Challenge.TargetID = f.delegate.ID },
		func(r *domain.UpgradeAuthorizationRequest) { r.Proposal.Challenge.Role = "foundation" },
		func(r *domain.UpgradeAuthorizationRequest) { r.MaintenanceID = domain.NewID("upgrade") },
		func(r *domain.UpgradeAuthorizationRequest) { r.Proposal.BackupRecipient = "different-key" },
		func(r *domain.UpgradeAuthorizationRequest) { r.OperationID = domain.NewID("op") },
	} {
		bad := claim()
		change(&bad)
		reject("POST", route, bad)
		if err := worker.Request(ctx, "POST", route, bad, nil); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("native worker claim accepted an override", err)
		}
	}
	data, err := message.MarshalPayload(request)
	if err != nil {
		t.Fatal(err)
	}
	for _, packet := range []message.Request{
		{Operation: "query.upgrades.server", Payload: data},
		{Operation: "query.upgrades.fleet", Query: map[string]string{"target": f.delegate.ID}},
		{Operation: "query.upgrades.current.by_id"},
		{Operation: "query.upgrades.current.by_id", Target: "windows-amd64"},
		{Operation: "query.upgrades.current.by_id", Target: "linux-amd64", Query: map[string]string{"agent": f.target.ID}},
		{Operation: "command.upgrades.claim", Payload: data, Target: f.delegate.ID},
		{Operation: "command.upgrades.claim", Payload: data, Query: map[string]string{"force": "true"}},
	} {
		if _, err := worker.Message(ctx, packet); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("native route accepted invalid metadata", packet.Operation, err)
		}
	}
}
