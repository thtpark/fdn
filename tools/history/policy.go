package main

import (
	"errors"
	"fmt"
	"strings"

	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/releasepolicy"
)

// This repository owns its version layout and review rules. The generic
// agent and hosted release code do not assume any particular product name.
func checkCandidate(read releasepolicy.Reader, version string, release bool) (releasepolicy.Record, error) {
	var empty releasepolicy.Record
	p, err := releasepolicy.Read(read)
	if err != nil {
		return empty, err
	}
	product, err := p.Select("foundation")
	if err != nil {
		return empty, err
	}
	if product.VersionFile != "VERSION" || product.HistoryFile != "internal/history/archive/releases.jsonl" || !product.RequireCompatibility || product.ClientCompatibility == nil || product.Reliability == nil {
		return empty, errors.New("Foundation policy must cover VERSION, the full journal, protocol compatibility, client assessments and reliability contracts")
	}
	roles := map[string]bool{}
	for _, req := range product.Requirements {
		roles[req.Role] = true
	}
	if !roles["author"] || !roles["reviewer"] {
		return empty, errors.New("specify Foundation author and reviewer duties")
	}
	return product.Validate(read, version, !release)
}

// Include checked client outcomes in the public notes. Only validated IDs and
// states are rendered as markup. The referenced source file retains the full
// evidence, including explicit follow-up for every gap.
func clientNotes(a *releasepolicy.ClientAssessment) string {
	var b strings.Builder
	b.WriteString("\n## Client compatibility\n\n")
	for _, change := range a.Changes {
		var clients []string
		for _, row := range change.Clients {
			clients = append(clients, fmt.Sprintf("`%s` %s", row.Client, row.Status))
		}
		fmt.Fprintf(&b, "- `%s` — %s\n", change.ID, strings.Join(clients, ", "))
	}
	fmt.Fprintf(&b, "\nSee `%s` in the source for evidence, scope exclusions and next steps for open gaps.\n", a.Source)
	return b.String()
}

func checkNotices(r releasepolicy.Record, successors map[string]string) error {
	manifest, err := evolution.Negotiate(evolution.Profile, r.Version, successors)
	if err != nil {
		return err
	}
	notes := strings.Join(r.Migrations, "\n")
	for _, notice := range manifest.Notices {
		warning := notice.DeprecatedIn == r.Version
		retired := notice.RemovedIn == r.Version
		if !warning && !retired {
			continue
		}
		if warning && r.Compatibility != "deprecating" && r.Compatibility != "mixed" || retired && r.Compatibility != "breaking" && r.Compatibility != "mixed" {
			return fmt.Errorf("compatibility assessment omits the change to %s", notice.Operation)
		}
		if !strings.Contains(notes, notice.Operation) || !strings.Contains(notes, notice.Replacement) {
			return fmt.Errorf("include %s and its replacement %s in migration guidance", notice.Operation, notice.Replacement)
		}
	}
	return nil
}
