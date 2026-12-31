// Package archive is linked only by fdn-service and the release tooling.
// Keep the full append-only journal out of worker, CLI and mobile binaries.
package archive

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/thtpark/fdn/internal/history"
)

//go:embed releases.jsonl
var records []byte

//go:embed chapters.json
var chapters []byte

// Records reads the source milestones in publication order. The ledger
// preserves unpublished source milestones, including known version gaps.
func Records() ([]history.Entry, error) {
	var entries []history.Entry
	for line := range bytes.Lines(records) {
		var entry struct {
			history.Entry
			Compatibility string `json:"compatibility,omitempty"`
			Rationale     string `json:"rationale,omitempty"`
		}
		d := json.NewDecoder(bytes.NewReader(line))
		d.DisallowUnknownFields()
		if err := d.Decode(&entry); err != nil || !json.Valid(line) {
			return nil, fmt.Errorf("invalid history record at line %d", len(entries)+1)
		}
		if entry.Rationale != "" {
			entry.Summary += " " + entry.Rationale
		}
		entries = append(entries, entry.Entry)
	}
	return entries, nil
}

// Load indexes the complete archive once, only on a history read.
var Load = sync.OnceValues(func() (*history.Index, error) {
	entries, err := Records()
	if err != nil {
		return nil, err
	}
	var groups history.Levels
	if err = json.Unmarshal(chapters, &groups); err != nil {
		return nil, err
	}
	return history.New(entries, groups, "")
})
