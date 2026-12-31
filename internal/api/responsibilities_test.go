package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
)

func TestResponsibilityOperationsRequireMatchingContract(t *testing.T) {
	ctx := t.Context()
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	client := messageFixtureClient(t, f.server, f.delegate.ID)
	session, err := client.MessageSession(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, pattern := range []string{"GET /v1/responsibilities", "GET /v1/responsibilities/{id}", "POST /v1/responsibilities", "POST /v1/responsibilities/{id}/report"} {
		name := operationName(pattern)
		base, ok := strings.CutSuffix(name, "."+message.ResponsibilitySchemaSHA256())
		if !ok {
			t.Fatal("unversioned responsibility operation", name)
		}
		reject := []string{base + "." + domain.Hash("stale")}
		if pattern == "POST /v1/responsibilities" {
			reject = append(reject, base)
		} else {
			r := message.Request{Operation: base}
			if strings.Contains(pattern, "{id}") {
				r.Target = "fixture"
			}
			if err := ValidateOrdinaryMessage(r); err != nil {
				t.Fatal(base, err)
			}
		}
		for _, old := range reject {
			request := message.Request{Operation: old, Payload: []byte{0xff}}
			if err := ValidateOrdinaryMessage(request); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal("unexpected contract passed ingress", old, err)
			}
			if _, err := client.Message(ctx, request); err == nil || domain.AsFault(err).Code != domain.Denied {
				t.Fatal("unexpected contract reached server decoding", old, err)
			}
		}
	}
	if _, err := Call[domain.Page[domain.Task]](ctx, client, http.MethodGet, "/v1/tasks?assignee="+f.delegate.ID, nil); err != nil {
		t.Fatal("unrelated work stopped after a responsibility contract mismatch", err)
	}
	if current, err := client.MessageSession(ctx); err != nil || current != session {
		t.Fatal("a responsibility contract mismatch lost the worker session", err)
	}
}

func TestResponsibilityBinaryAPIPreservesOwnershipAndCheckHistory(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	ctx := context.Background()
	founder := messageFixtureClient(t, f.server, f.founder.ID)
	owner := messageFixtureClient(t, f.server, f.delegate.ID)
	other := messageFixtureClient(t, f.server, f.target.ID)
	const base = "/v1/responsibilities"
	req := domain.ResponsibilityRequest{
		Command:   domain.Command{OperationID: "responsibility-create"},
		ProjectID: f.project.ID, OwnerID: f.delegate.ID, Title: "Review blockers",
		Instructions: "Check open work and flag changes that need review.",
		Trigger:      "schedule", IntervalMinutes: 30,
	}
	if _, err := Call[domain.Responsibility](ctx, owner, http.MethodPost, base, req); err == nil || domain.AsFault(err).Code != domain.Denied {
		t.Fatal("non-Founder created a standing assignment", err)
	}
	created, err := Call[domain.Responsibility](ctx, founder, http.MethodPost, base, req)
	if err != nil || created.ID == "" || created.OwnerID != req.OwnerID || created.Revision != 1 {
		t.Fatal("creation lost the assignment", created, err)
	}
	query := url.Values{"project": {f.project.ID}, "owner": {req.OwnerID}, "limit": {"1"}}
	page, err := Call[domain.Page[domain.Responsibility]](ctx, owner, http.MethodGet, base+"?"+query.Encode(), nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != created.ID {
		t.Fatal("owner list missed assignment", page, err)
	}
	report := domain.ResponsibilityReport{
		Command: domain.Command{OperationID: "responsibility-check", ExpectedRevision: created.Revision},
		Outcome: "clear", Summary: "Nothing needs follow-up.", Fingerprint: domain.Hash("clear"),
	}
	path := Path("responsibilities", created.ID)
	if _, err := Call[domain.Responsibility](ctx, other, http.MethodPost, path+"/report", report); err == nil {
		t.Fatal("unrelated worker submitted a check")
	}
	checked, err := Call[domain.Responsibility](ctx, owner, http.MethodPost, path+"/report", report)
	if err != nil || checked.LastOutcome != report.Outcome || checked.LastSummary != report.Summary || checked.NextCheckAt <= checked.LastCheckedAt {
		t.Fatal("report did not schedule the next check", checked, err)
	}
	shown, err := Call[domain.Responsibility](ctx, founder, http.MethodGet, path, nil)
	if err != nil || len(shown.History) != 1 || shown.History[0].OwnerID != req.OwnerID || shown.History[0].Summary != report.Summary {
		t.Fatal("Founder view missed check history", shown, err)
	}
	req.ID, req.OperationID, req.ExpectedRevision, req.Paused = shown.ID, "responsibility-pause", shown.Revision, true
	paused, err := Call[domain.Responsibility](ctx, founder, http.MethodPost, base, req)
	if err != nil || !paused.Paused || paused.NextCheckAt != 0 || paused.Revision <= shown.Revision {
		t.Fatal("Founder pause was lost", paused, err)
	}
	req.OperationID, req.ExpectedRevision, req.Paused = "responsibility-tools", paused.Revision, false
	req.Trigger, req.Tools = "tools", []string{"inventory", "capacity-report"}
	changed, err := Call[domain.Responsibility](ctx, founder, http.MethodPost, base, req)
	if err != nil || changed.Trigger != req.Trigger || !slices.Equal(changed.Tools, req.Tools) || changed.LastCheckedAt != 0 {
		t.Fatal("switch to named observations", changed, err)
	}
	shown, err = Call[domain.Responsibility](ctx, owner, http.MethodGet, path, nil)
	if err != nil || !slices.Equal(shown.Tools, req.Tools) {
		t.Fatal("owner did not receive the named observations", shown, err)
	}
	req.OperationID, req.ExpectedRevision, req.Tools = "legacy-edit", changed.Revision, nil
	if _, err = Call[domain.Responsibility](ctx, founder, http.MethodPost, base, req); err == nil || domain.AsFault(err).Code != domain.Invalid {
		t.Fatal("lost tool names accepted on edit", err)
	}
}

func TestResponsibilityRoutesRejectAmbiguousSelectorsAndForgedState(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	f.server.health.close()
	ctx := context.Background()
	client := messageFixtureClient(t, f.server, f.founder.ID)
	const base = "/v1/responsibilities"
	for _, path := range []string{base + "?owner=a&owner=b", base + "?actor=other", base + "?limit=101", base + "/responsibility_a?owner=a"} {
		if err := client.Request(ctx, http.MethodGet, path, nil, nil); err == nil || domain.AsFault(err).Code != domain.Invalid {
			t.Fatal("binary read accepted invalid selectors", path, err)
		}
		if envelope, code := f.request(t, f.founder, http.MethodGet, path, nil); code != http.StatusBadRequest || envelope.OK {
			t.Fatal("JSON read accepted invalid selectors", path, envelope)
		}
	}
	for _, field := range []string{"last_outcome", "history", "next_check_at", "revision", "founder", "executable", "arguments", "responsibility_tools"} {
		body := map[string]any{
			"operation_id": domain.NewID("op"), "project_id": f.project.ID, "owner_id": f.delegate.ID,
			"title": "Check inventory", "instructions": "Flag capacity shortages.",
			"trigger": "tools", "tools": []string{"inventory"}, "interval_minutes": 30, field: "forged",
		}
		if envelope, code := f.request(t, f.founder, http.MethodPost, base, body); code != http.StatusBadRequest || envelope.OK {
			t.Fatal("accepted forged responsibility state", field, envelope)
		}
	}
}
