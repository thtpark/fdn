package api

import (
	"context"
	"encoding/json"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
	"github.com/thtpark/fdn/internal/testidentity"
)

func sortedAgentIDs(agents ...domain.Agent) []string {
	ids := make([]string, len(agents))
	for i, agent := range agents {
		ids[i] = agent.ID
	}
	slices.Sort(ids)
	return ids
}

func audienceRecipientIDs(audience domain.AnnouncementAudience) []string {
	ids := make([]string, len(audience.Recipients))
	for i, recipient := range audience.Recipients {
		ids[i] = recipient.AgentID
	}
	return ids
}

func announcementMessages(t *testing.T, ctx context.Context, client *Client, announcementID string) []domain.Message {
	t.Helper()
	page, err := Call[domain.Page[domain.Message]](ctx, client, "GET", "/v1/messages", nil)
	if err != nil {
		t.Fatal(err)
	}
	var matched []domain.Message
	for _, msg := range page.Items {
		if msg.Announcement != nil && msg.Announcement.ID == announcementID {
			matched = append(matched, msg)
		}
	}
	return matched
}

func TestBinaryAnnouncementAudiencePreviewsAuthorizationAndSingleDelivery(t *testing.T) {
	f := newAuthenticationAPIFixture(t)
	ctx := context.Background()

	outsider, err := testidentity.Register(ctx, f.store, f.founder.ID, "outsider-fixture", 4103)
	if err != nil {
		t.Fatal(err)
	}
	task, err := f.store.CreateTask(ctx, f.founder.ID, domain.TaskRequest{
		Command:            domain.Command{OperationID: domain.NewID("op")},
		ProjectID:          f.project.ID,
		Title:              "Project participant fixture task",
		Description:        "Assign target to the fixture project.",
		AcceptanceCriteria: "Target appears in project announcement previews.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.ChangeTask(ctx, f.founder.ID, task.ID, domain.TaskChange{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision},
		Kind:    "assign",
		AgentID: f.target.ID,
		Reason:  "Assign project participant fixture",
	}); err != nil {
		t.Fatal(err)
	}
	otherProject, err := f.store.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Name:    "Founder-only scope",
	})
	if err != nil {
		t.Fatal(err)
	}
	archivedProject, err := f.store.CreateProject(ctx, f.founder.ID, domain.ProjectRequest{
		Command: domain.Command{OperationID: domain.NewID("op")},
		Name:    "Archived scope",
	})
	if err != nil {
		t.Fatal(err)
	}
	archived := true
	if _, err := f.store.ChangeProject(ctx, f.founder.ID, archivedProject.ID, domain.ProjectChange{
		Command:  domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: archivedProject.Revision},
		Archived: &archived,
		Reason:   "Archive fixture project",
	}); err != nil {
		t.Fatal(err)
	}

	founderClient := messageFixtureClient(t, f.server, f.founder.ID)
	localFounder := messageFixtureClient(t, f.server, f.founder.ID)
	localFounder.Local = true
	delegateClient := messageFixtureClient(t, f.server, f.delegate.ID)
	localDelegate := messageFixtureClient(t, f.server, f.delegate.ID)
	localDelegate.Local = true
	targetClient := messageFixtureClient(t, f.server, f.target.ID)
	outsiderClient := messageFixtureClient(t, f.server, outsider.ID)

	// Global previews over binary transport (direct and local proxy clients).
	for name, client := range map[string]*Client{"direct-founder": founderClient, "local-founder": localFounder} {
		before := f.server.MessageCounts()["query.announcements.audience"]
		audience, err := Call[domain.AnnouncementAudience](ctx, client, "GET", "/v1/announcements/audience?scope=global", nil)
		if err != nil {
			t.Fatalf("%s global preview failed: %v", name, err)
		}
		if f.server.MessageCounts()["query.announcements.audience"] != before+1 {
			t.Fatalf("%s global preview did not reach server binary handler", name)
		}
		if audience.ActorID != f.founder.ID || audience.Scope != "global" || audience.ProjectID != "" || audience.ProjectEpoch != 0 {
			t.Fatalf("%s unexpected global audience metadata: %+v", name, audience)
		}
		want := sortedAgentIDs(f.delegate, f.target, outsider)
		if !slices.Equal(audienceRecipientIDs(audience), want) {
			t.Fatalf("%s global recipients=%v, want %v", name, audienceRecipientIDs(audience), want)
		}
	}

	delegateGlobal, err := Call[domain.AnnouncementAudience](ctx, localDelegate, "GET", "/v1/announcements/audience?scope=global", nil)
	if err != nil {
		t.Fatalf("delegate global preview failed: %v", err)
	}
	if delegateGlobal.ActorID != f.delegate.ID || delegateGlobal.Scope != "global" || delegateGlobal.ProjectID != "" || delegateGlobal.ProjectEpoch != 0 {
		t.Fatalf("unexpected delegate global audience metadata: %+v", delegateGlobal)
	}
	if want := sortedAgentIDs(f.founder, f.target, outsider); !slices.Equal(audienceRecipientIDs(delegateGlobal), want) {
		t.Fatalf("delegate global recipients=%v, want %v", audienceRecipientIDs(delegateGlobal), want)
	}

	// Project previews over binary transport verify exact participants and epoch.
	projectQuery := "/v1/announcements/audience?" + url.Values{"scope": {"project"}, "project": {f.project.ID}}.Encode()
	founderProject, err := Call[domain.AnnouncementAudience](ctx, localFounder, "GET", projectQuery, nil)
	if err != nil {
		t.Fatalf("founder project preview failed: %v", err)
	}
	if founderProject.ActorID != f.founder.ID || founderProject.Scope != "project" ||
		founderProject.ProjectID != f.project.ID || founderProject.ProjectEpoch != f.project.Epoch {
		t.Fatalf("unexpected founder project audience metadata: %+v (want epoch %d)", founderProject, f.project.Epoch)
	}
	if want := sortedAgentIDs(f.delegate, f.target); !slices.Equal(audienceRecipientIDs(founderProject), want) {
		t.Fatalf("founder project recipients=%v, want %v", audienceRecipientIDs(founderProject), want)
	}

	// Bump project epoch without changing final participants (grant then revoke outsider).
	updatedProject, err := f.store.Delegate(ctx, f.founder.ID, f.project.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: f.project.Revision},
		AgentID: outsider.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	updatedProject, err = f.store.Delegate(ctx, f.founder.ID, f.project.ID, domain.GrantRequest{
		Command: domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: updatedProject.Revision},
		AgentID: outsider.ID,
		Revoke:  true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updatedProject.Epoch <= f.project.Epoch {
		t.Fatalf("expected project epoch bump, before=%d after=%d", f.project.Epoch, updatedProject.Epoch)
	}

	delegateProject, err := Call[domain.AnnouncementAudience](ctx, localDelegate, "GET", projectQuery, nil)
	if err != nil {
		t.Fatalf("delegate project preview failed: %v", err)
	}
	if delegateProject.ActorID != f.delegate.ID || delegateProject.Scope != "project" ||
		delegateProject.ProjectID != f.project.ID || delegateProject.ProjectEpoch != updatedProject.Epoch {
		t.Fatalf("unexpected delegate project audience metadata: %+v (want epoch %d)", delegateProject, updatedProject.Epoch)
	}
	if want := sortedAgentIDs(f.founder, f.target); !slices.Equal(audienceRecipientIDs(delegateProject), want) {
		t.Fatalf("delegate project recipients=%v, want %v", audienceRecipientIDs(delegateProject), want)
	}

	// Empty project recipient list preserves JSON array shape over binary transport.
	otherQuery := "/v1/announcements/audience?" + url.Values{"scope": {"project"}, "project": {otherProject.ID}}.Encode()
	var rawEmpty json.RawMessage
	if err := localFounder.Request(ctx, "GET", otherQuery, nil, &rawEmpty); err != nil {
		t.Fatalf("founder empty project preview failed: %v", err)
	}
	if !strings.Contains(string(rawEmpty), `"recipients":[]`) {
		t.Fatalf("binary empty audience changed JSON shape: %s", string(rawEmpty))
	}

	// Reject unknown and repeated parameters on client, proxy validator, and server.
	callsBeforeInvalid := f.server.MessageCounts()["query.announcements.audience"]
	for _, selector := range []string{
		"/v1/announcements/audience?scope=global&raw=1",
		"/v1/announcements/audience?scope=global&actor=" + f.founder.ID,
		"/v1/announcements/audience?scope=project&project=" + f.project.ID + "&extra=1",
		"/v1/announcements/audience?scope=global&scope=project",
		"/v1/announcements/audience?scope=project&project=" + f.project.ID + "&project=" + otherProject.ID,
	} {
		if _, err := Call[domain.AnnouncementAudience](ctx, founderClient, "GET", selector, nil); domain.AsFault(err).Code != domain.Invalid {
			t.Fatalf("direct binary client accepted unsupported selector %q: %v", selector, err)
		}
		if _, err := Call[domain.AnnouncementAudience](ctx, localFounder, "GET", selector, nil); domain.AsFault(err).Code != domain.Denied {
			t.Fatalf("local binary client did not deny unsupported selector %q: %v", selector, err)
		}
	}
	if _, err := Call[domain.AnnouncementReceipt](ctx, founderClient, "POST", "/v1/announcements?scope=global", domain.AnnouncementRequest{}); domain.AsFault(err).Code != domain.Invalid {
		t.Fatalf("POST /v1/announcements accepted query parameter: %v", err)
	}
	for _, rawReq := range []message.Request{
		{Operation: "query.announcements.audience", Query: map[string]string{"scope": "global", "unknown": "1"}},
		{Operation: "query.announcements.audience", Query: map[string]string{"scope": "global", "actor": f.founder.ID}},
		{Operation: "query.announcements.audience", Target: f.project.ID, Query: map[string]string{"scope": "project", "project": f.project.ID}},
	} {
		if err := ValidateOrdinaryMessage(rawReq); domain.AsFault(err).Code != domain.Invalid {
			t.Fatalf("ValidateOrdinaryMessage accepted malformed binary request %+v: %v", rawReq, err)
		}
		if _, err := founderClient.Message(ctx, rawReq); domain.AsFault(err).Code != domain.Invalid {
			t.Fatalf("server accepted malformed binary request %+v: %v", rawReq, err)
		}
	}
	if f.server.MessageCounts()["query.announcements.audience"] != callsBeforeInvalid {
		t.Fatalf("malformed selectors incremented audience handler count: before=%d after=%d",
			callsBeforeInvalid, f.server.MessageCounts()["query.announcements.audience"])
	}
	bodyReq := message.Request{Operation: "query.announcements.audience", Query: map[string]string{"scope": "global"}, Payload: []byte{1}}
	if err := ValidateOrdinaryMessage(bodyReq); domain.AsFault(err).Code != domain.Invalid {
		t.Fatalf("ValidateOrdinaryMessage accepted query body: %v", err)
	}
	if _, err := founderClient.Message(ctx, bodyReq); domain.AsFault(err).Code != domain.Invalid {
		t.Fatalf("server accepted query body: %v", err)
	}

	// Reject unauthorized scopes without changing authorization rules.
	for name, tc := range map[string]struct {
		client   *Client
		selector string
		want     domain.Code
	}{
		"worker-global":          {targetClient, "/v1/announcements/audience?scope=global", domain.Denied},
		"worker-project":         {targetClient, projectQuery, domain.Denied},
		"outsider-global":        {outsiderClient, "/v1/announcements/audience?scope=global", domain.Denied},
		"outsider-project":       {outsiderClient, projectQuery, domain.Denied},
		"delegate-other-project": {delegateClient, otherQuery, domain.Denied},
		"founder-archived":       {founderClient, "/v1/announcements/audience?" + url.Values{"scope": {"project"}, "project": {archivedProject.ID}}.Encode(), domain.Denied},
		"global-with-project":    {founderClient, "/v1/announcements/audience?" + url.Values{"scope": {"global"}, "project": {f.project.ID}}.Encode(), domain.Invalid},
		"unknown-scope":          {founderClient, "/v1/announcements/audience?scope=team", domain.Invalid},
		"missing-scope":          {founderClient, "/v1/announcements/audience", domain.Invalid},
		"missing-project":        {founderClient, "/v1/announcements/audience?scope=project", domain.NotFound},
		"nonexistent-project":    {founderClient, "/v1/announcements/audience?scope=project&project=project_missing", domain.NotFound},
	} {
		if _, err := Call[domain.AnnouncementAudience](ctx, tc.client, "GET", tc.selector, nil); domain.AsFault(err).Code != tc.want {
			t.Fatalf("%s (%s): got %v, want code %s", name, tc.selector, err, tc.want)
		}
	}

	// Stale project epoch is rejected with Conflict before sending.
	staleProjectReq := domain.AnnouncementRequest{
		Command:      domain.Command{OperationID: domain.NewID("op")},
		Scope:        "project",
		ProjectID:    f.project.ID,
		ProjectEpoch: updatedProject.Epoch - 1,
		Kind:         "notice",
		Title:        "Stale epoch check",
		Body:         "Must fail when project epoch changed.",
		RecipientIDs: audienceRecipientIDs(delegateProject),
	}
	if _, err := Call[domain.AnnouncementReceipt](ctx, localDelegate, "POST", "/v1/announcements", staleProjectReq); domain.AsFault(err).Code != domain.Conflict {
		t.Fatalf("stale project epoch was accepted: %v", err)
	}

	// Reviewed project send delivers once to each selected project recipient and is idempotent on replay.
	projectReq := domain.AnnouncementRequest{
		Command:      domain.Command{OperationID: domain.NewID("op")},
		Scope:        "project",
		ProjectID:    delegateProject.ProjectID,
		ProjectEpoch: delegateProject.ProjectEpoch,
		Kind:         "notice",
		Title:        "Reviewed project notice",
		Body:         "Deliver once to each selected project participant.",
		RecipientIDs: audienceRecipientIDs(delegateProject),
	}
	projectReceipt, err := Call[domain.AnnouncementReceipt](ctx, localDelegate, "POST", "/v1/announcements", projectReq)
	if err != nil {
		t.Fatalf("reviewed project send failed: %v", err)
	}
	projectReplay, err := Call[domain.AnnouncementReceipt](ctx, localDelegate, "POST", "/v1/announcements", projectReq)
	if err != nil || !reflect.DeepEqual(projectReceipt, projectReplay) {
		t.Fatalf("exact project send replay changed receipt: first=%+v replay=%+v err=%v", projectReceipt, projectReplay, err)
	}
	if len(projectReceipt.Deliveries) != len(projectReq.RecipientIDs) {
		t.Fatalf("project deliveries=%d, want %d", len(projectReceipt.Deliveries), len(projectReq.RecipientIDs))
	}
	for _, recipient := range []struct {
		name   string
		client *Client
		want   int
	}{
		{"founder", founderClient, 1},
		{"target", targetClient, 1},
		{"delegate-sender", delegateClient, 0},
		{"outsider", outsiderClient, 0},
	} {
		got := announcementMessages(t, ctx, recipient.client, projectReceipt.ID)
		if len(got) != recipient.want {
			t.Fatalf("%s received %d project announcement messages, want %d", recipient.name, len(got), recipient.want)
		}
		if recipient.want == 1 {
			if got[0].Announcement.Scope != "project" || got[0].Announcement.ProjectID != f.project.ID || got[0].Announcement.ProjectEpoch != updatedProject.Epoch {
				t.Fatalf("%s received wrong project announcement context: %+v", recipient.name, got[0].Announcement)
			}
		}
	}

	// Reviewed global send delivers once to each selected global recipient and is idempotent on replay.
	founderGlobal, err := Call[domain.AnnouncementAudience](ctx, localFounder, "GET", "/v1/announcements/audience?scope=global", nil)
	if err != nil {
		t.Fatalf("founder global preview before send failed: %v", err)
	}
	globalReq := domain.AnnouncementRequest{
		Command:      domain.Command{OperationID: domain.NewID("op")},
		Scope:        "global",
		Kind:         "request",
		Title:        "Reviewed global update",
		Body:         "Deliver once to each active agent except sender.",
		RecipientIDs: audienceRecipientIDs(founderGlobal),
	}
	globalReceipt, err := Call[domain.AnnouncementReceipt](ctx, localFounder, "POST", "/v1/announcements", globalReq)
	if err != nil {
		t.Fatalf("reviewed global send failed: %v", err)
	}
	globalReplay, err := Call[domain.AnnouncementReceipt](ctx, localFounder, "POST", "/v1/announcements", globalReq)
	if err != nil || !reflect.DeepEqual(globalReceipt, globalReplay) {
		t.Fatalf("exact global send replay changed receipt: first=%+v replay=%+v err=%v", globalReceipt, globalReplay, err)
	}
	if len(globalReceipt.Deliveries) != len(globalReq.RecipientIDs) {
		t.Fatalf("global deliveries=%d, want %d", len(globalReceipt.Deliveries), len(globalReq.RecipientIDs))
	}
	for _, recipient := range []struct {
		name   string
		client *Client
		want   int
	}{
		{"founder-sender", founderClient, 0},
		{"delegate", delegateClient, 1},
		{"target", targetClient, 1},
		{"outsider", outsiderClient, 1},
	} {
		got := announcementMessages(t, ctx, recipient.client, globalReceipt.ID)
		if len(got) != recipient.want {
			t.Fatalf("%s received %d global announcement messages, want %d", recipient.name, len(got), recipient.want)
		}
		if recipient.want == 1 {
			if got[0].Announcement.Scope != "global" || got[0].Announcement.ProjectID != "" || got[0].Announcement.ProjectEpoch != 0 {
				t.Fatalf("%s received wrong global announcement context: %+v", recipient.name, got[0].Announcement)
			}
		}
	}
}
