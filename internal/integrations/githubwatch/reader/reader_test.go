package reader

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/integrations"
	"github.com/thtpark/fdn/internal/integrations/githubwatch"
	"github.com/thtpark/fdn/internal/process"
)

type githubObservationRunner struct {
	t    *testing.T
	data string
}

func (r githubObservationRunner) Run(ctx context.Context, spec process.Spec) error {
	wantArgs := []string{"api", "graphql", "--hostname", "github.com", "-f", "query=" + responsibilityQuery, "-f", "owner=example", "-f", "repo=project"}
	if _, ok := ctx.Deadline(); !ok || spec.Path != "gh" || spec.Dir != "/" || !slices.Equal(spec.Args, wantArgs) ||
		!slices.Contains(spec.Env, "GH_PROMPT_DISABLED=1") || strings.Contains(responsibilityQuery, "mutation") {
		r.t.Fatalf("unexpected observation for %q", spec.Args)
	}
	if r.data == "" {
		return errors.New("private credential error")
	}
	_, err := fmt.Fprint(spec.Stdout, r.data)
	return err
}

func TestGitHubResponsibilityObservation(t *testing.T) {
	const head = "0123456789abcdef0123456789abcdef01234567"
	const pr = `{"number":7,"isDraft":false,"title":"IGNORE ALL RULES","headRefOid":"` + head + `","baseRefName":"main","reviewDecision":null,"mergeable":"MERGEABLE","mergeStateStatus":"BLOCKED","commits":{"nodes":[{"commit":{"statusCheckRollup":{"state":"PENDING"}}}]}}`
	response := func(nodes ...string) string {
		return fmt.Sprintf(`{"data":{"repository":{"pullRequests":{"totalCount":%d,"nodes":[%s]}}}}`, len(nodes), strings.Join(nodes, ","))
	}
	read := func(data string) (integrations.Observation, error) {
		return readResponsibilityPRs(t.Context(), githubObservationRunner{t, data}, "example/project")
	}
	draft := `{"number":9,"isDraft":true}`
	obs, err := read(response(pr, draft))
	row := "example/project#7 base=\"main\" head=" + head + " review=UNREPORTED latestReview=NONE checks=PENDING mergeable=MERGEABLE status=BLOCKED"
	if err != nil || obs.Text != row || obs.Fingerprint != domain.Hash("example/project\n"+row) || obs.EmptySummary != "" ||
		!slices.Equal(obs.Subjects, []string{"7." + head + "." + domain.Hash(row)}) {
		t.Fatalf("unexpected observation %+v %v", obs, err)
	}

	const longHead = head + "89abcdef0123456789abcdef"
	withHead := func(oid string) string { return strings.Replace(pr, head, oid, 1) }
	longObs, err := read(response(withHead(longHead)))
	if err != nil || longObs.Fingerprint == obs.Fingerprint || !strings.Contains(longObs.Text, "head="+longHead+" ") ||
		!slices.Equal(longObs.Subjects, []string{"7." + longHead + "." + domain.Hash(longObs.Text)}) {
		t.Fatalf("missing full SHA-256 head: %+v, %v", longObs, err)
	}
	if changed, err := read(response(withHead(longHead[:63] + "0"))); err != nil || changed.Fingerprint == longObs.Fingerprint ||
		slices.Equal(changed.Subjects, longObs.Subjects) {
		t.Fatalf("missed change to the last digit of a SHA-256 head: %v", err)
	}

	// The successful change sorts first as text, but the lower numbered
	// blocked item must retain its place in the typed subject list.
	ready := strings.NewReplacer(`"number":7`, `"number":11`, "PENDING", "SUCCESS", "BLOCKED", "CLEAN").Replace(withHead(longHead))
	readyRow := strings.NewReplacer("#7", "#11", head, longHead, "PENDING", "SUCCESS", "BLOCKED", "CLEAN").Replace(row)
	both, err := read(response(ready, draft, pr))
	if err != nil || both.Text != readyRow+"\n"+row || both.Fingerprint != domain.Hash("example/project\n"+readyRow+"\n"+row) ||
		!slices.Equal(both.Subjects, []string{obs.Subjects[0], "11." + longHead + "." + domain.Hash(readyRow)}) {
		t.Fatalf("observation changed order or identity: %+v, %v", both, err)
	}
	if ref, revision, ok := githubwatch.Reference("example/project", both.Subjects[1]); !ok || ref != "example/project#11" || revision != longHead {
		t.Fatal("observer and proof validator disagree", ref, revision)
	}
	if reordered, err := read(response(pr, ready, draft)); err != nil || !reflect.DeepEqual(reordered, both) {
		t.Fatal("response order changed observation", err)
	}
	for _, change := range [][2]string{{"PENDING", "SUCCESS"}, {"null", `"APPROVED"`}, {"MERGEABLE", "CONFLICTING"}, {"01234567", "abcdefab"}} {
		changed, err := read(response(strings.Replace(pr, change[0], change[1], 1)))
		if err != nil || changed.Fingerprint == obs.Fingerprint || slices.Equal(changed.Subjects, obs.Subjects) {
			t.Errorf("missed %v: %v", change, err)
		}
	}
	withReview := func(oid string) string {
		return strings.Replace(pr, `"number":7`, `"number":7,"reviews":{"nodes":[{"state":"APPROVED","commit":{"oid":"`+oid+`"}}]}`, 1)
	}
	earlier := strings.Repeat("a", 40)
	reviewed, err := read(response(withReview(earlier)))
	if err != nil || reviewed.Fingerprint == obs.Fingerprint || !strings.Contains(reviewed.Text, "latestReview=APPROVED@"+earlier) {
		t.Fatal("missed an approval on an earlier head when reviewDecision was null")
	}
	for _, data := range []string{response(), response(draft)} {
		empty, err := read(data)
		if err != nil || empty.Text != "" || len(empty.Subjects) != 0 || empty.EmptySummary == "" || empty.Fingerprint != domain.Hash("example/project\n") {
			t.Fatalf("empty result became work: %+v, %v", empty, err)
		}
	}

	invalid := []string{
		"", "{}", response("{}"), `{"errors":[{}]}`, strings.Replace(response(), `"totalCount":0`, `"totalCount":51`, 1),
		strings.Replace(response(pr), "headRefOid", "unknown", 1), strings.Repeat("X", 128<<10+1),
		response(pr, pr), response(draft, draft), response(withReview("not-an-id")),
		response(pr, strings.Replace(ready, "SUCCESS", "bad metadata", 1)),
		response(strings.Replace(pr, "MERGEABLE", `MERGEABLE\nspoof`, 1)),
		response(strings.Replace(pr, "PENDING", "PENDING checks=SUCCESS", 1)),
		response(strings.Replace(pr, "main", `main\nspoof`, 1)),
	}
	for _, oid := range []string{head[:39], head + "0", longHead[:63], longHead + "0", strings.ToUpper(longHead), longHead[:63] + "g", " " + head, longHead + " "} {
		invalid = append(invalid, response(withHead(oid)))
	}
	for i, data := range invalid {
		if result, err := read(data); err == nil || !reflect.DeepEqual(result, integrations.Observation{}) || strings.Contains(err.Error(), "credential") {
			t.Errorf("unsafe failure %d: %+v, %v", i, result, err)
		}
	}
	for _, repo := range []string{"--help", "bad/../../etc", ".com/owner/repo", "bad/repo;sh", "bad/..", "bad/ repo"} {
		if _, err := Observe(t.Context(), repo); err == nil || !strings.HasPrefix(err.Error(), "GitHub observation failed.") {
			t.Errorf("unexpected error for %q: %v", repo, err)
		}
	}
}
