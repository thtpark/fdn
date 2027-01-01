package evolution

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestNegotiationAndRetirement(t *testing.T) {
	profile := "query.tasks.v1,command.tasks.by_id.report.v1,command.tasks.by_id.settle.v1,query.future.v2"
	for _, tc := range []struct {
		release    string
		successors map[string]string
		status     string
	}{
		{"0.3.98", nil, ""},
		{"0.3.99", map[string]string{"0.3.99": ""}, "deprecated"},
		{"0.4.0", map[string]string{"0.3.99": "0.4.0"}, "removed"},
		{"2.0.0", map[string]string{"0.3.99": "0.4.0"}, "removed"},
	} {
		m, err := Negotiate(profile, tc.release, tc.successors)
		if err != nil || m.Release != tc.release || Validate(m, profile) != nil || m.Selected["query.tasks"] != "query.tasks.v1" || !slices.Contains(m.Unsupported, "query.future.v2") {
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
		if _, err := Negotiate(bad, "1.0.0", nil); err == nil {
			t.Fatal(bad)
		}
	}
	m, err := Negotiate(Profile, "0.3.99", map[string]string{"0.3.99": ""})
	if err != nil || Validate(m, Profile) != nil {
		t.Fatal(err)
	}
	m.Selected["query.tasks"] = "command.tasks.v1"
	m.Digest = Digest(m)
	if err := Validate(m, Profile); err == nil || domain.AsFault(err).Code != domain.Invalid {
		t.Fatal("selection substituted operation", err)
	}
}

func TestNegotiationProfileStaysFrozen(t *testing.T) {
	names, err := offers("foundation-1")
	if err != nil || domain.Hash(strings.Join(names, ",")) != "ef966aa5d65c0c0468769f955142628d07d456843323bb159bfb498f71db6e7b" {
		t.Fatal("keep foundation-1 offers stable and introduce a new profile for new operations")
	}
	for _, operation := range []string{"query.history.v1", "query.version-history.v1"} {
		m, err := Negotiate(operation, "0.3.99", map[string]string{"0.3.99": ""})
		if err != nil || Validate(m, operation) != nil || len(m.Notices) != 0 || len(m.Selected) != 1 || m.Selected[strings.TrimSuffix(operation, ".v1")] != operation {
			t.Fatal("history operations must negotiate independently", err, m)
		}
	}
}

func TestResponsibilityOfferOnlySelectsOfferedRevisions(t *testing.T) {
	const base = "command.responsibilities"
	for _, tc := range []struct {
		profile, want string
		unsupported   int
	}{
		{Profile, base + ".v1", 0},
		{ResponsibilityOffer, base + ".v2", 0},
		{base + ".v1," + base + ".v2,query.history.v2", base + ".v2", 2},
		{base + ".v2," + base + ".v1", base + ".v2", 1},
	} {
		m, err := Negotiate(tc.profile, "1.0.0", nil)
		if err != nil || Validate(m, tc.profile) != nil || m.Selected[base] != tc.want || len(m.Unsupported) != tc.unsupported {
			t.Fatal("unexpected capability selection", tc, m, err)
		}
		if tc.profile == ResponsibilityOffer && len(m.Selected) != 4 {
			t.Fatal("handoff offer changed", m)
		}
	}
	for _, profile := range []string{ResponsibilityOffer, "query.history.v2"} {
		m, err := Negotiate(profile, "1.0.0", nil)
		if err != nil {
			t.Fatal(err)
		}
		if profile == ResponsibilityOffer {
			m.Selected[base] = base + ".v1"
		} else {
			m.Unsupported = nil
			m.Selected["query.history"] = "query.history.v2"
		}
		m.Digest = Digest(m)
		if Validate(m, profile) == nil {
			t.Fatal("accepted unoffered or unregistered capability", m)
		}
	}
}

func syntheticIndex(size int) map[string]string {
	index := make(map[string]string, size)
	index["0.3.99"] = "0.4.0"
	for i := 1; i < size; i++ {
		index["1.0."+strconv.Itoa(i)] = "1.0." + strconv.Itoa(i+1)
	}
	return index
}

func TestNegotiationUsesOnlyRelevantSuccessors(t *testing.T) {
	versions := Deprecations()
	if !slices.Contains(versions, "0.3.99") || !slices.IsSorted(versions) || len(versions) != len(slices.Compact(versions)) {
		t.Fatal("release generator needs the warning versions, once each", versions)
	}
	if _, err := Negotiate(Profile, "1.0.0", map[string]string{"0.3.99": ""}); err == nil {
		t.Fatal("a missed retirement cannot become a new warning")
	}
	want, err := Negotiate(Profile, "2.0.0", syntheticIndex(1))
	if err != nil {
		t.Fatal(err)
	}
	m, err := Negotiate(Profile, "2.0.0", syntheticIndex(100000))
	if err != nil || Validate(m, Profile) != nil || m.Digest != want.Digest {
		t.Fatal("unrelated release dates changed the protocol manifest", err)
	}
}

func BenchmarkNegotiation(b *testing.B) {
	for _, size := range []int{1, 100000} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			index := syntheticIndex(size)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := Negotiate(Profile, "2.0.0", index); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
