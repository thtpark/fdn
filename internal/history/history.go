// Package history provides bounded queries on immutable release records.
// History is informational. It never decides which software can be installed.
package history

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/history/ledger"
)

type Report = domain.VersionHistory
type Entry = domain.VersionEntry

//go:embed recent.json
var recent []byte

type Bundle struct {
	Entries  []Entry `json:"entries"`
	Chapters Levels  `json:"chapters"`
	Prior    string  `json:"prior,omitempty"`
}

var Open = sync.OnceValues(func() (*Index, error) {
	var b Bundle
	if err := json.Unmarshal(recent, &b); err != nil {
		return nil, err
	}
	return New(b.Entries, b.Chapters, b.Prior)
})

func Latest() string { return ledger.Latest }

// Between preserves the original ascending, complete v1 result. Only the
// paged operation is suitable for ranges that exceed the transport budget.
func Between(from, to string) (Report, error) {
	idx, err := Open()
	if err != nil {
		return Report{}, err
	}
	return idx.Between(from, to, 4096)
}

func (idx *Index) Between(from, to string, max int) (Report, error) {
	lo, hi, err := idx.bounds(from, to)
	if err != nil {
		return Report{}, err
	}
	if hi-lo > max {
		return Report{}, errors.New("range too large for history v1, narrow the range or use paged version history")
	}
	report := Report{From: normalize(from), To: idx.entries[hi-1].Version, Entries: make([]Entry, 0, hi-lo)}
	size := 0
	for i := lo; i < hi; i++ {
		size += idx.sizes[i]
		if size > 4<<20 {
			return Report{}, errors.New("history v1 byte limit exceeded, use paged version history")
		}
		report.Entries = append(report.Entries, clone(idx.entries[i]))
	}
	report.Summary = summarize(report)
	return report, nil
}

func normalize(s string) string { return strings.TrimSuffix(strings.TrimPrefix(s, "v"), "-dev") }
func clone(e Entry) Entry       { e.Migrations = slices.Clone(e.Migrations); return e }

func (idx *Index) bounds(from, to string) (int, int, error) {
	lo, hi := 0, len(idx.entries)
	if from != "" {
		v := normalize(from)
		if v == "" || v != idx.prior {
			i, ok := idx.byVersion[v]
			if !ok {
				return 0, 0, idx.unknown("starting")
			}
			lo = i + 1
		}
	}
	if to != "" {
		i, ok := idx.byVersion[normalize(to)]
		if !ok {
			return 0, 0, idx.unknown("ending")
		}
		hi = i + 1
	}
	if lo > hi {
		return 0, 0, errors.New("ending version precedes starting version")
	}
	return lo, hi, nil
}

func (idx *Index) unknown(bound string) error {
	if idx.prior != "" {
		return fmt.Errorf("unknown %s version in bundled history, use server history for earlier releases", bound)
	}
	return fmt.Errorf("unknown %s version in Foundation history", bound)
}

func summarize(report Report) string {
	if len(report.Entries) == 0 {
		return "No changes. Both versions are " + report.To + "."
	}
	var b strings.Builder
	if report.From == "" {
		fmt.Fprintf(&b, "Foundation changes through %s", report.To)
	} else {
		fmt.Fprintf(&b, "Foundation changes after %s through %s", report.From, report.To)
	}
	for _, entry := range report.Entries {
		fmt.Fprintf(&b, "\n\n%s (%s)\n%s", entry.Version, entry.Status, entry.Summary)
		for _, note := range entry.Migrations {
			fmt.Fprintf(&b, "\n- %s", note)
		}
	}
	return b.String()
}
