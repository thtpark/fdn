package cli

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/migration"
	"github.com/thtpark/fdn/internal/observe"
)

func TestFoundationHistoryAvailableOffline(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	first, err := EmbeddedOffline(t.Context(), observe.Query{Kind: "foundationHistory", Limit: 3})
	var recent domain.HistoryPage
	if err != nil || json.Unmarshal(first, &recent) != nil || len(recent.Entries) != 3 {
		t.Fatal(string(first), err)
	}
	from, to := recent.Entries[2].Version, recent.Entries[0].Version
	for _, role := range []string{"foundation", "agent", "service"} {
		e, code := invoke(t, role, []string{"history", "--from", from, "--to", to}, nil)
		var h domain.HistoryPage
		if code != 0 || json.Unmarshal(e.Data, &h) != nil || h.From != from || len(h.Entries) != 2 || h.Entries[0].Version != to || !h.Partial {
			t.Fatal(role, e, code)
		}
		_, code = invoke(t, role, []string{"history", "--from", to, "--to", from}, nil)
		if code == 0 {
			t.Fatal("reversed bounds")
		}
	}
	raw, err := EmbeddedOffline(t.Context(), observe.Query{Kind: "foundationHistory", Start: from, End: to})
	if err != nil || !strings.Contains(string(raw), recent.Entries[1].Version) {
		t.Fatal(err, string(raw))
	}
	if _, err := EmbeddedOffline(t.Context(), observe.Query{Kind: "serverHistory"}); err == nil {
		t.Fatal("server history requires a connection")
	}
}
func TestConverterAuthorAndReuse(t *testing.T) {
	c := migration.Candidate{Source: 1, Target: 2, Fixture: migration.Record{"language": "private-fixture"}, Expected: migration.Record{"locale": "private-fixture"}}
	out, code := invoke(t, "agent", []string{"migration", "test", "--input", "-"}, c)
	var result migration.Result
	if code != 0 || json.Unmarshal(out.Data, &result) != nil || !result.DryRun || result.Output["locale"] != "private-fixture" {
		t.Fatal(out, code)
	}
	req, err := converterPublication(c)
	if err != nil || strings.Contains(req.Body, "private-fixture") {
		t.Fatal("leaked fixture", req, err)
	}
	p := domain.Publication{Kind: req.Kind, TargetID: req.TargetID, Scope: req.Scope, Body: req.Body, Title: req.Title}
	artifact, err := converterArtifact(p)
	if err != nil || !reflect.DeepEqual(artifact, result.Artifact) {
		t.Fatal(artifact, err)
	}
	p.Body = strings.Replace(p.Body, "locale", "malicious", 1)
	if _, err := converterArtifact(p); err == nil {
		t.Fatal("modified proposal accepted")
	}
	if _, code := invoke(t, "agent", []string{"migration", "test", "--input", "-"}, map[string]any{"shell": "echo"}); code == 0 {
		t.Fatal("arbitrary program accepted")
	}
}

func TestFoundationHistoryPagingAndObserver(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	e, code := invoke(t, "agent", []string{"history", "--limit", "2", "--view", "releases"}, nil)
	var p domain.HistoryPage
	if code != 0 || json.Unmarshal(e.Data, &p) != nil || len(p.Entries) != 2 || p.NextCursor == "" {
		t.Fatal(e, code)
	}
	raw, err := EmbeddedOffline(t.Context(), observe.Query{Kind: "foundationHistory", Limit: 2, Cursor: p.NextCursor, View: "releases"})
	var page domain.HistoryPage
	if err != nil || json.Unmarshal(raw, &page) != nil || len(page.Entries) != 2 || page.Entries[0].Version == p.Entries[0].Version {
		t.Fatal(err, string(raw))
	}
	for _, args := range [][]string{{"--limit", "101"}, {"--limit", "0"}, {"--cursor", "invalid"}, {"--view", "impact", "--search", "0."}} {
		if _, code := invoke(t, "agent", append([]string{"history"}, args...), nil); code == 0 {
			t.Fatal(args)
		}
	}
}
