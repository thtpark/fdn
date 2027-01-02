package main

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/releasepolicy"
)

func TestReleasePolicyRetirementEvidence(t *testing.T) {
	record := releasepolicy.Record{Version: "0.3.99", Compatibility: "deprecating"}
	next := map[string]string{"0.3.99": ""}
	if err := checkNotices(record, next); err == nil {
		t.Fatal("unannounced retirement")
	}
	record.Migrations = []string{evolution.RichReport + ".v1 moves to " + evolution.Settlement + ".v1"}
	if err := checkNotices(record, next); err != nil {
		t.Fatal(err)
	}
	record.Version = "0.4.0"
	next["0.3.99"] = record.Version
	if err := checkNotices(record, next); err == nil {
		t.Fatal("retirement classified as a warning")
	}
	record.Compatibility = "breaking"
	if err := checkNotices(record, next); err != nil {
		t.Fatal(err)
	}
}

func TestFoundationRequiresClientAssessment(t *testing.T) {
	const policy = `{"schema":1,"products":[{"id":"foundation","version_file":"VERSION","history_file":"internal/history/archive/releases.jsonl","require_compatibility":true,"requirements":[{"role":"author","text":"Explain the release."},{"role":"reviewer","text":"Verify the release."}]}]}`
	files := map[string]string{
		releasepolicy.Path: policy,
		"VERSION":          "1.2.3",
		"internal/history/archive/releases.jsonl": `{"version":"1.2.3","status":"prepared","summary":"A new workflow.","rationale":"Remove redundant steps.","compatibility":"compatible"}`,
	}
	read := func(name string, _ int64) ([]byte, error) {
		v, ok := files[name]
		if !ok {
			return nil, fs.ErrNotExist
		}
		return []byte(v), nil
	}
	if _, err := checkCandidate(read, "1.2.3", true); err == nil {
		t.Fatal("Foundation dropped client compatibility from its policy")
	}
	files[releasepolicy.Path] = strings.Replace(policy, `"requirements":`, `"client_compatibility":{"clients":["console"],"directory":"proof"},"requirements":`, 1)
	if _, err := checkCandidate(read, "1.2.3", true); err == nil {
		t.Fatal("Foundation omitted the version-specific assessment")
	}
	files["proof/1.2.3.json"] = `{"product":"foundation","version":"1.2.3","changes":[{"id":"workflow","summary":"A new workflow.","clients":[{"client":"console","status":"gap","evidence":"Console workflow unavailable.","next_step":"Add an editor."}]}]}`
	if _, err := checkCandidate(read, "1.2.3", true); err == nil {
		t.Fatal("Foundation dropped the reliability scope")
	}
	files[releasepolicy.Path] = strings.Replace(files[releasepolicy.Path], `"requirements":`, `"reliability":{"schema":1,"directory":"safety"},"requirements":`, 1)
	if _, err := checkCandidate(read, "1.2.3", false); err == nil {
		t.Fatal("development checks ignored missing reliability evidence")
	}
	files["safety/1.2.3.json"] = `{"schema":1,"product":"foundation","version":"1.2.3","changes":[{"id":"workflow",
		"interruption":"The local draft survives a disconnect.","replay":"Keep the same draft key.","recovery":"Resume from the last saved edit.",
		"scope_release":"Only the interrupted draft remains locked.","upgrade":"Read the previous draft format.",
		"failure_tests":[{"source":"draft_test.go","case":"TestRestoreDraft","fault":"Disconnect during submission.","expected":"The saved draft is accessible."}]}]}`
	files["draft_test.go"] = "package draft\nfunc TestRestoreDraft() {}"
	r, err := checkCandidate(read, "1.2.3", true)
	if err != nil {
		t.Fatal(err)
	}
	notes := clientNotes(r.ClientCompatibility)
	if !strings.Contains(notes, "`console` gap") || !strings.Contains(notes, "proof/1.2.3.json") {
		t.Fatalf("outcome or evidence path missing from public notes: %s", notes)
	}
}
