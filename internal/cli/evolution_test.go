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
	for _, role := range []string{"foundation", "agent", "service"} {
		e, code := invoke(t, role, []string{"history", "--from", "0.3.96", "--to", "0.3.98"}, nil)
		var h domain.VersionHistory
		if code != 0 || json.Unmarshal(e.Data, &h) != nil || h.From != "0.3.96" || len(h.Entries) != 2 {
			t.Fatal(role, e, code)
		}
		_, code = invoke(t, role, []string{"history", "--from", "0.3.98", "--to", "0.3.96"}, nil)
		if code == 0 {
			t.Fatal("reversed bounds")
		}
	}
	raw, err := EmbeddedOffline(t.Context(), observe.Query{Kind: "foundationHistory", Start: "0.3.94", End: "0.3.96"})
	if err != nil || !strings.Contains(string(raw), "0.3.95") {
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
