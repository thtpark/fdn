// Package history presents Foundation's local version history. It neither
// contacts a release service nor determines which artifacts can be installed.
package history

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

type Report = domain.VersionHistory
type Entry = domain.VersionEntry

// Latest returns the newest recorded milestone, including an unreleased one.
func Latest() string { return catalog[len(catalog)-1].Version }

// Between returns changes in (from, to]. Empty bounds mean the beginning of
// the history and the latest milestone. An exact catalog match after removing
// the tag or development wrapper rejects unknown versions, including gaps.
func Between(from, to string) (Report, error) {
	start := 0
	if from != "" {
		i := index(from)
		if i < 0 {
			return Report{}, errors.New("unknown starting version in Foundation history")
		}
		from, start = catalog[i].Version, i+1
	}
	if to == "" {
		to = Latest()
	}
	end := index(to)
	if end < 0 {
		return Report{}, errors.New("unknown ending version in Foundation history")
	}
	if start > end+1 {
		return Report{}, errors.New("ending version precedes starting version")
	}
	report := Report{From: from, To: catalog[end].Version, Entries: make([]Entry, 0, end+1-start)}
	for _, entry := range catalog[start : end+1] {
		entry.Migrations = slices.Clone(entry.Migrations)
		report.Entries = append(report.Entries, entry)
	}
	report.Summary = summarize(report)
	return report, nil
}

func index(version string) int {
	version = strings.TrimSuffix(strings.TrimPrefix(version, "v"), "-dev")
	return slices.IndexFunc(catalog, func(e Entry) bool { return e.Version == version })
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
