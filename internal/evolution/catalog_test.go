package evolution

import (
	"slices"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestNegotiationAndRetirement(t *testing.T) {
	profile := "query.tasks.v1,command.tasks.by_id.report.v1,command.tasks.by_id.settle.v1,query.future.v2"
	for _, tc := range []struct {
		timeline []string
		status   string
	}{
		{[]string{"0.3.98"}, ""},
		{[]string{"0.3.98", "0.3.99"}, "deprecated"},
		{[]string{"0.3.98", "0.3.99", "0.4.0", "2.0.0"}, "removed"},
	} {
		m, err := Negotiate(profile, tc.timeline)
		if err != nil || Validate(m, profile) != nil || m.Selected["query.tasks"] != "query.tasks.v1" || !slices.Contains(m.Unsupported, "query.future.v2") {
			t.Fatal(m, err)
		}
		if tc.status == "" {
			if len(m.Notices) != 0 {
				t.Fatal("early notice")
			}
			continue
		}
		if len(m.Notices) != 1 || m.Notices[0].Status != tc.status || m.Notices[0].Replacement != Settlement+".v1" || m.Selected[Settlement] == "" {
			t.Fatal(m)
		}
		if tc.status == "removed" && (m.Notices[0].RemovedIn != "0.4.0" || m.Selected[RichReport] != "") {
			t.Fatal("late client missed removal", m)
		}
		if tc.status == "deprecated" && (m.Selected[RichReport] == "" || m.Notices[0].RemovedIn != "next") {
			t.Fatal("retired without a warning period", m)
		}
	}
}
func TestNoUnadvertisedOrRedirectedCalls(t *testing.T) {
	for _, bad := range []string{"", "query.x", "query.tasks.v1,query.tasks.v1", "query.tasks.v0", "query.tasks.v2/abc", "../../x.v1"} {
		if _, err := Negotiate(bad, []string{"1.0.0"}); err == nil {
			t.Fatal(bad)
		}
	}
	m, err := Negotiate(Profile, []string{"0.3.99"})
	if err != nil || Validate(m, Profile) != nil {
		t.Fatal(err)
	}
	m.Selected["query.tasks"] = "command.tasks.v1"
	m.Digest = Digest(m)
	if err := Validate(m, Profile); err == nil || domain.AsFault(err).Code != domain.Invalid {
		t.Fatal("selection substituted operation", err)
	}
}
