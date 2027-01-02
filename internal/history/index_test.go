package history_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/history"
	"github.com/thtpark/fdn/internal/history/archive"
	"github.com/thtpark/fdn/internal/message"
)

func sample(t testing.TB, n int) []history.Entry {
	t.Helper()
	original, err := archive.Records()
	if err != nil {
		t.Fatal(err)
	}
	rows := make([]history.Entry, n)
	for i := range rows {
		rows[i] = original[i%len(original)]
		rows[i].Version = fmt.Sprintf("1.%d.%d", i/100, i%100)
		rows[i].Status = "published"
	}
	return rows
}

func buildIndex(t testing.TB, rows []history.Entry) *history.Index {
	t.Helper()
	idx, err := history.New(rows, history.Chapters(rows, nil), "")
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func checkWire(t testing.TB, p domain.HistoryPage) {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil || len(b) > history.MaxPageBytes {
		t.Fatal("page JSON", len(b), err)
	}
	data, err := message.MarshalPayload(p)
	if err != nil {
		t.Fatal(err)
	}
	var got domain.HistoryPage
	if err = message.UnmarshalPayload(data, &got); err != nil || !reflect.DeepEqual(p, got) {
		t.Fatal("native round trip", err)
	}
}

func TestHistoryScale(t *testing.T) {
	const count = 100000
	rows := sample(t, count)
	start := time.Now()
	idx := buildIndex(t, rows)
	t.Logf("indexed %d milestones in %v", count, time.Since(start))
	if _, err := idx.Between("", "", 4096); err == nil {
		t.Fatal("unbounded legacy reply")
	}
	q := history.Query{}
	seen := 0
	for {
		page, err := idx.Page(q)
		if err != nil || page.Total != count || len(page.Entries) != 50 || page.Partial || len(page.Summary) > 150 {
			t.Fatal(err, page.Total, len(page.Entries))
		}
		if seen == 0 {
			checkWire(t, page)
			b, _ := json.Marshal(page)
			t.Logf("first page %d bytes, %d rows", len(b), len(page.Entries))
		}
		for _, row := range page.Entries {
			if row.Version != rows[count-1-seen].Version {
				t.Fatal("skipped or repeated record", row.Version, seen)
			}
			seen++
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	if seen != count {
		t.Fatal(seen)
	}
	for _, test := range []struct {
		q     history.Query
		total int
	}{
		{history.Query{From: "1.989.99", To: "1.999.99", Search: "v1.999.1", Limit: 8}, 11},
		{history.Query{View: "overview"}, 40},
		{history.Query{From: "1.989.99", To: "1.999.99", View: "overview"}, 40},
		{history.Query{From: "1.998.99", To: "1.999.0", View: "overview"}, 1},
		{history.Query{From: "1.999.99", View: "overview"}, 0},
		{history.Query{Search: "2.7"}, 0},
	} {
		p, err := idx.Page(test.q)
		if err != nil || p.Total != test.total {
			t.Fatal(test.q, err, p.Total)
		}
		checkWire(t, p)
	}
}

func TestHistoryImpactAndOverview(t *testing.T) {
	idx, err := archive.Load()
	if err != nil {
		t.Fatal(err)
	}
	q := history.Query{From: "v0.3.95-dev", To: "0.3.99", View: "overview"}
	p, err := idx.Page(q)
	if err != nil || p.Total != 1 || !strings.Contains(p.Entries[0].Summary, "outcome owners") || !strings.Contains(p.Entries[0].Summary, "Server updates") || strings.Contains(p.Entries[0].Summary, "Delegates") || p.Entries[0].Version != "0.3.99" {
		t.Fatal(p, err)
	}
	q = history.Query{From: "0.3.92", To: "0.3.99", View: "impact", Limit: 2}
	first, err := idx.Page(q)
	if err != nil || first.NextCursor == "" || first.Entries[0].Version != "0.3.99" {
		t.Fatal(first, err)
	}
	var versions []string
	for {
		page, err := idx.Page(q)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entries {
			if len(e.Migrations) == 0 {
				t.Fatal("no impact", e.Version)
			}
			versions = append(versions, e.Version)
			e.Migrations[0] = "mutated"
		}
		if page.NextCursor == "" {
			break
		}
		q.Cursor = page.NextCursor
	}
	if len(versions) != first.Total || first.Entries[0].Migrations[0] == "mutated" {
		t.Fatal(versions)
	}
	bundled, err := history.Open()
	if err != nil {
		t.Fatal(err)
	}
	local, err := bundled.Page(history.Query{})
	if err != nil || !local.Partial || local.Total != 50 || local.Latest != history.Latest() {
		t.Fatal(local, err)
	}
	if _, err := bundled.Page(history.Query{From: "0.1.0"}); err == nil {
		t.Fatal("claimed coverage outside bundle")
	}
	if _, err := bundled.Page(q); err == nil {
		t.Fatal("server cursor used with local source")
	}
}

func TestPageBudgetAndStaleCursors(t *testing.T) {
	rows := sample(t, 120)
	for i := range rows {
		rows[i].Summary = strings.Repeat("a", 12000)
	}
	idx := buildIndex(t, rows)
	p, err := idx.Page(history.Query{Limit: 100})
	if err != nil || p.NextCursor == "" || len(p.Entries) == 0 || len(p.Entries) >= 100 {
		t.Fatal(err, len(p.Entries))
	}
	checkWire(t, p)
	for _, q := range []history.Query{
		{Cursor: p.NextCursor, View: "overview"}, {Cursor: p.NextCursor, Search: "1."}, {Cursor: p.NextCursor, From: "1.0.1"}, {Cursor: p.NextCursor + "x"}, {Cursor: "h1.-1."},
		{Limit: 101}, {Limit: -1}, {View: "bogus"}, {Search: "1..2"}, {Search: "junk"}, {Search: "1.", View: "impact"}, {From: "1.0.11", To: "1.0.10"},
	} {
		if _, err := idx.Page(q); err == nil {
			t.Fatalf("invalid query %+v", q)
		}
	}
	next, err := idx.Page(history.Query{Cursor: p.NextCursor, Limit: 1})
	if err != nil || next.Entries[0].Version != rows[len(rows)-len(p.Entries)-1].Version {
		t.Fatal("bad continuation", err)
	}
	updated := append([]history.Entry(nil), rows...)
	updated[0].Summary = "correction"
	if _, err := buildIndex(t, updated).Page(history.Query{Cursor: p.NextCursor}); err == nil {
		t.Fatal("stale snapshot")
	}
	updated[0].Summary = strings.Repeat("x", 17000)
	if _, err := history.New(updated, history.Chapters(updated, nil), ""); err == nil {
		t.Fatal("oversize record")
	}
}

func BenchmarkHistoryPage(b *testing.B) {
	for _, n := range []int{1000, 100000} {
		rows := sample(b, n)
		idx := buildIndex(b, rows)
		for _, q := range []history.Query{{View: "releases"}, {View: "impact"}, {View: "overview"}, {Search: rows[n-1].Version, Limit: 8}} {
			name := q.View
			if name == "" {
				name = "prefix"
			}
			b.Run(fmt.Sprintf("%d/%s", n, name), func(b *testing.B) {
				b.ReportAllocs()
				for b.Loop() {
					p, err := idx.Page(q)
					if err != nil {
						b.Fatal(err)
					}
					if _, err := json.Marshal(p); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
