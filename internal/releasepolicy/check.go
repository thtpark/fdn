package releasepolicy

import (
	"bytes"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// Record is the final JSON line of the product's history. A prepared
// candidate is eligible for review. Only the publisher can confirm delivery.
type Record struct {
	Version       string   `json:"version"`
	Status        string   `json:"status"`
	Summary       string   `json:"summary"`
	Migrations    []string `json:"migrations,omitempty"`
	Compatibility string   `json:"compatibility,omitempty"`
	Rationale     string   `json:"rationale,omitempty"`
	// This evidence is bound to the version beside the immutable journal.
	// Never accept it from a history row or change the history wire format.
	ClientCompatibility *ClientAssessment      `json:"-"`
	Reliability         *ReliabilityAssessment `json:"-"`
}

func (p Product) Check(read Reader, expectedVersion string) (Record, error) {
	return p.Validate(read, expectedVersion, false)
}

// Validate checks the exact version and evidence. Development CI can
// separately allow the one pending record while work is in progress.
func (p Product) Validate(read Reader, expectedVersion string, allowPending bool) (Record, error) {
	var r Record
	raw, err := read(p.VersionFile, 256)
	if err != nil {
		return r, fmt.Errorf("read release version: %w", err)
	}
	version := strings.TrimSpace(string(raw))
	if !slug.MatchString(version) || expectedVersion != "" && version != expectedVersion {
		return r, errors.New("release version is invalid or differs from the reviewed build")
	}
	journal, err := read(p.HistoryFile, 64<<20)
	if err != nil {
		return r, fmt.Errorf("read release history: %w", err)
	}
	journal = bytes.TrimRight(journal, "\r\n")
	last := journal[bytes.LastIndexByte(journal, '\n')+1:]
	if len(last) > 16<<10 || decode(last, &r) != nil || r.Version != version {
		return r, errors.New("the final history record must be valid and match the release version")
	}
	if r.Status != "prepared" && !(allowPending && r.Status == "unreleased") {
		return r, errors.New("release history must be prepared for this version before publication")
	}
	if !meaningful(r.Summary) || p.RequireCompatibility && !meaningful(r.Rationale) {
		return r, errors.New("describe what changed and why in the release history")
	}
	switch r.Compatibility {
	case "":
		if p.RequireCompatibility {
			return r, errors.New("declare compatibility as compatible, deprecating, breaking or mixed")
		}
	case "compatible":
	case "deprecating", "breaking", "mixed":
		if len(r.Migrations) == 0 {
			return r, errors.New("deprecating and breaking changes require migration instructions")
		}
	default:
		return r, errors.New("unsupported compatibility assessment")
	}
	if len(r.Migrations) > 32 {
		return r, errors.New("too many migration notes")
	}
	for _, note := range r.Migrations {
		if !meaningful(note) {
			return r, errors.New("migration guidance cannot be blank or a placeholder")
		}
	}
	if scope := p.ClientCompatibility; scope != nil {
		r.ClientCompatibility, err = scope.assess(read, p.ID, version)
		if err != nil {
			return r, err
		}
	}
	if scope := p.Reliability; scope != nil {
		r.Reliability, err = scope.assess(read, r.ClientCompatibility)
		if err != nil {
			return r, err
		}
	}
	return r, nil
}

func meaningful(text string) bool {
	s := strings.TrimSpace(text)
	if !utf8.ValidString(s) || len(s) < 8 || strings.ContainsAny(s, "\r\n\x00") {
		return false
	}
	switch strings.ToLower(strings.Trim(s, " .-:")) {
	case "todo", "tbd", "pending", "placeholder", "to be determined", "coming soon":
		return false
	}
	return true
}
