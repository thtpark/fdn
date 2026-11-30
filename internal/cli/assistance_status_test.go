package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestAssistanceStatusOnlyReadsRetainedSessionAndNeverOpensLogin(t *testing.T) {
	sessionID := domain.NewID("session")
	_, file, requests := operationCLIFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/sessions/"+sessionID {
			t.Error("assistance status performed an unexpected operation", r.Method, r.URL.Path)
		}
		diagnosticsEnvelope(t, w, domain.Session{ID: sessionID, State: "closed"}, nil)
	})
	a := &app{configFile: file, operation: "op_status", json: true, nonInteractive: true}
	r, err := a.load(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	defer r.close()
	proposal := assistanceOpenProposal{GrantID: "grant_fixture", SessionID: sessionID}
	if err := r.state.Put(context.Background(), "assistance-open:op_open", proposal); err != nil {
		t.Fatal(err)
	}
	result, err := a.assistanceCommand(context.Background(), r, []string{"status", "op_open"})
	if err != nil {
		t.Fatal(err)
	}
	if result.(domain.Session).State != "closed" {
		t.Fatal("status did not return observed closure")
	}
	for _, request := range requests() {
		if request.method != "GET" {
			t.Error("status mutated the target", request.method, request.path)
		}
	}
	proposal.SessionID = ""
	if err := r.state.Put(context.Background(), "assistance-open:op_unknown", proposal); err != nil {
		t.Fatal(err)
	}
	if _, err := a.assistanceCommand(context.Background(), r, []string{"status", "op_unknown"}); domain.AsFault(err).Code != domain.Prerequisite {
		t.Fatal("unknown session was not retained without a retry", err)
	}
}

func TestShareRequestDefaultsPermanentForFounderAndBoundedForDelegates(t *testing.T) {
	ctx := context.Background()
	var posted []domain.SessionRequest
	_, founderFile, _ := operationCLIFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/agents/agent_worker/sharing":
			diagnosticsEnvelope(t, w, domain.Sharing{AgentID: "agent_worker", TerminalID: "shell", SelectionRevision: 2}, nil)
		case r.Method == "POST" && r.URL.Path == "/v1/sessions":
			var req domain.SessionRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			posted = append(posted, req)
			diagnosticsEnvelope(t, w, domain.Session{ID: "session_founder", Purpose: "sharing", Mode: req.Mode, State: "consented", ExpiresAt: 0}, nil)
		default:
			t.Error("unexpected Founder share request", r.Method, r.URL.Path)
		}
	})
	founderApp := &app{configFile: founderFile, operation: "op_founder_share", json: true, nonInteractive: true}
	founderRes, err := founderApp.load(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer founderRes.close()
	result, err := founderApp.sharingCommand(ctx, founderRes, []string{"request", "agent_worker", "--mode", "tmux"})
	if err != nil {
		t.Fatal(err)
	}
	if len(posted) != 1 || posted[0].LifetimeSeconds != 0 || result.(domain.Session).ExpiresAt != 0 {
		t.Fatalf("Founder share request did not default to permanent: %+v %+v", posted, result)
	}

	var delegateID string
	var delegatePosted []domain.SessionRequest
	_, delegateFile, _ := operationCLIFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/v1/assistance/grant_delegate":
			diagnosticsEnvelope(t, w, domain.AssistanceGrant{
				ID: "grant_delegate", RequesterID: delegateID, TargetID: "agent_worker",
				Mode: "both", Purpose: "sharing", Active: true, ExpiresAt: 1800003600,
			}, nil)
		case r.Method == "GET" && r.URL.Path == "/v1/agents/agent_worker/sharing":
			diagnosticsEnvelope(t, w, domain.Sharing{AgentID: "agent_worker", TerminalID: "shell", SelectionRevision: 2}, nil)
		case r.Method == "POST" && r.URL.Path == "/v1/sessions":
			var req domain.SessionRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			delegatePosted = append(delegatePosted, req)
			diagnosticsEnvelope(t, w, domain.Session{ID: "session_delegate", Purpose: "sharing", Mode: req.Mode, GrantID: req.GrantID, State: "consented", ExpiresAt: 1800003600}, nil)
		default:
			t.Error("unexpected delegate share request", r.Method, r.URL.Path)
		}
	}, false)
	delegateApp := &app{configFile: delegateFile, operation: "op_delegate_zero", json: true, nonInteractive: true}
	delegateRes, err := delegateApp.load(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer delegateRes.close()
	delegateID = delegateRes.client.Credential.AgentID
	if _, err := delegateApp.sharingCommand(ctx, delegateRes, []string{"request", "agent_worker", "--mode", "tmux", "--grant", "grant_delegate", "--ttl", "0"}); domain.AsFault(err).Code != domain.Invalid {
		t.Fatalf("delegate zero-TTL share request was accepted: %v", err)
	}
	delegateApp.operation = "op_delegate_default"
	result, err = delegateApp.sharingCommand(ctx, delegateRes, []string{"request", "agent_worker", "--mode", "tmux", "--grant", "grant_delegate"})
	if err != nil {
		t.Fatal(err)
	}
	if len(delegatePosted) != 1 || delegatePosted[0].LifetimeSeconds != domain.MaxSharingSeconds || result.(domain.Session).ExpiresAt != 1800003600 {
		t.Fatalf("delegate share request lost its bounded default lifetime: %+v %+v", delegatePosted, result)
	}
}
