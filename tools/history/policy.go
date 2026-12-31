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
	if product.VersionFile != "VERSION" || product.HistoryFile != "internal/history/archive/releases.jsonl" || !product.RequireCompatibility {
		return empty, errors.New("Foundation policy must cover VERSION, the full journal and compatibility")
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
