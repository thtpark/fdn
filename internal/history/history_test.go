package history_test

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/history"
	"github.com/thtpark/fdn/internal/history/archive"
	"github.com/thtpark/fdn/internal/message"
)

func legacy(from, to string) (history.Report, error) {
	idx, err := archive.Load()
	if err != nil {
		return history.Report{}, err
	}
	return idx.Between(from, to, 4096)
}

func TestBetweenIncludesUnpublishedChangesWithoutOfferingARelease(t *testing.T) {
	report, err := legacy("v0.3.96", "0.3.98-dev")
	if err != nil {
		t.Fatal(err)
	}
	if report.From != "0.3.96" || report.To != "0.3.98" || len(report.Entries) != 2 {
		t.Fatalf("unexpected range %+v", report)
	}
	first, second := report.Entries[0], report.Entries[1]
	if first.Version != "0.3.97" || first.Status != "unpublished" || second.Version != "0.3.98" || second.Status != "published" {
		t.Fatalf("wrong publication history %+v", report.Entries)
	}
	for _, want := range []string{"0.3.97 (unpublished)", "readers", "dependencies", "SQL18"} {
		if !strings.Contains(report.Summary, want) {
			t.Errorf("missing %q in %q", want, report.Summary)
		}
	}
	if strings.Contains(report.Summary, "0.3.99") {
		t.Error("included a later milestone")
	}
	// Mutating a caller's report must never affect another query.
	second.Migrations[0] = "modified"
	report.Entries[0].Version = "modified"
	again, err := legacy("0.3.96", "v0.3.98")
	if err != nil || again.Summary != report.Summary || again.Entries[0].Version != first.Version {
		t.Fatalf("history changed between queries: %v", err)
	}
}

func TestBoundaries(t *testing.T) {
	for _, tc := range []struct {
		from, to, first, last string
	}{
		{"", "0.1.0", "0.1.0", "0.1.0"},
		{"0.1.9", "0.2.0", "0.2.0", "0.2.0"},
		{"0.3.9", "0.3.11", "0.3.10", "0.3.11"},
		{"0.3.36", "0.3.38", "0.3.38", "0.3.38"},
		{"v0.3.98-dev", "0.3.99", "0.3.99", "0.3.99"},
	} {
		r, err := legacy(tc.from, tc.to)
		if err != nil || len(r.Entries) == 0 || r.Entries[0].Version != tc.first || r.Entries[len(r.Entries)-1].Version != tc.last || r.To != tc.last {
			t.Errorf("range (%q, %q] returned %+v, %v", tc.from, tc.to, r, err)
		}
	}
	r, err := legacy("0.3.96", "v0.3.96")
	if err != nil || len(r.Entries) != 0 || r.Entries == nil || !strings.Contains(r.Summary, "No changes") {
		t.Fatalf("same-version range returned %+v, %v", r, err)
	}
}

func TestRejectUnknownOrReversedVersions(t *testing.T) {
	for _, version := range []string{"v", "00.3.97", "0.3.37", "0.3", "0.3.98 ", "0.3.98-rc1", "0.3.98-dev-dev", "vv0.3.96", "9.0.0", "0.3.98\x00"} {
		if _, err := legacy(version, ""); err == nil {
			t.Errorf("accepted invalid from %q", version)
		}
		if _, err := legacy("", version); err == nil {
			t.Errorf("accepted invalid to %q", version)
		}
	}
	if _, err := legacy("0.3.10", "0.3.9"); err == nil {
		t.Error("accepted a reversed range")
	}
}

func TestCatalogTracksSourceAndMigrationsInOrder(t *testing.T) {
	raw, err := os.ReadFile("../../VERSION")
	if err != nil {
		t.Fatal(err)
	}
	v := strings.TrimSpace(string(raw))
	if v != history.Latest() {
		t.Fatalf("update history to match source version %q", v)
	}
	catalog, err := archive.Records()
	if err != nil || len(catalog) == 0 || catalog[len(catalog)-1].Version != v {
		t.Fatal(err)
	}
	var previous []int
	for i, e := range catalog {
		var major, minor, patch int
		if _, err := fmt.Sscanf(e.Version, "%d.%d.%d", &major, &minor, &patch); err != nil || fmt.Sprintf("%d.%d.%d", major, minor, patch) != e.Version {
			t.Fatalf("invalid version %q", e.Version)
		}
		order := []int{major, minor, patch}
		if slices.Compare(order, previous) <= 0 || e.Summary == "" || e.Status == "" || e.Status == "unreleased" && i != len(catalog)-1 {
			t.Fatalf("misordered or incomplete entry %+v", e)
		}
		previous = order
	}
	r, err := legacy("", "0.3.99")
	if err != nil || len(r.Entries) != 121 || r.To != "0.3.99" {
		t.Fatalf("incomplete history: %v", err)
	}
	for sql := 1; sql <= 18; sql++ {
		_, tail, found := strings.Cut(r.Summary, fmt.Sprintf("Server SQL%d ", sql))
		if !found {
			t.Fatalf("missing or misordered SQL%d migration", sql)
		}
		r.Summary = tail
	}
}

func TestCompleteAndEmptyReportsRoundTrip(t *testing.T) {
	for _, from := range []string{"", "0.3.99"} {
		want, err := legacy(from, "0.3.99")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		var decoded history.Report
		if err := json.Unmarshal(raw, &decoded); err != nil || !reflect.DeepEqual(decoded, want) {
			t.Fatalf("JSON round trip changed history: %v", err)
		}
		data, err := message.MarshalPayload(want)
		if err != nil {
			t.Fatal(err)
		}
		var native history.Report
		if err := message.UnmarshalPayload(data, &native); err != nil || !reflect.DeepEqual(native, want) {
			t.Fatalf("native round trip changed history: %v", err)
		}
	}
}
