package migration

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func example() Candidate {
	return Candidate{
		Source: 1, Target: 3,
		Programs: []Program{
			{From: 2, To: 3, Edits: []Edit{{Op: "default", Key: "layout", Value: "compact"}}},
			{From: 1, To: 2, Edits: []Edit{{Op: "rename", Key: "old", To: "title"}}},
		},
		Fixture:  Record{"old": "report", "format": "plain"},
		Expected: Record{"title": "report", "format": "plain", "layout": "compact"},
	}
}

func validChange(from, to int, old, next Record) bool {
	switch from {
	case 1:
		return to == 2 && old["old"] == next["title"] && next["format"] == old["format"]
	case 2:
		return to == 3 && (next["layout"] == "compact" || next["layout"] == "wide") && next["title"] == old["title"]
	default:
		return false
	}
}

func TestCandidateIsDeterministicAndKeepsExamplesOutOfProgram(t *testing.T) {
	c := example()
	result, err := Evaluate(c)
	if err != nil || !result.DryRun || !maps.Equal(result.Output, c.Expected) || result.BeforeSHA256 == result.AfterSHA256 {
		t.Fatal(result, err)
	}
	if c.Programs[0].From != 2 || c.Fixture["old"] != "report" || result.Artifact.Programs[0].From != 1 {
		t.Fatal("candidate mutated or plan out of order")
	}
	slices.Reverse(c.Programs)
	c.Fixture["old"], c.Expected["title"] = "second", "second"
	replay, err := Evaluate(c)
	if err != nil || replay.Artifact.SHA256 != result.Artifact.SHA256 || replay.BeforeSHA256 == result.BeforeSHA256 {
		t.Fatal(replay, err)
	}
	c.Programs = nil
	auto, err := Evaluate(c)
	if err != nil || !maps.Equal(auto.Output, c.Expected) || len(auto.Artifact.Programs) != 1 || len(auto.Artifact.Programs[0].Edits) != 2 {
		t.Fatal(auto, err)
	}
	c.Programs = auto.Artifact.Programs
	explicit, err := Evaluate(c)
	if err != nil || explicit.Artifact.SHA256 != auto.Artifact.SHA256 {
		t.Fatal("inferred program cannot be reused", err)
	}
}

func TestCandidateRejectsAmbiguityLossUnboundedAndUntrustedEdits(t *testing.T) {
	tests := map[string]func(*Candidate){
		"ambiguous":           func(c *Candidate) { c.Programs = nil; c.Expected["copy"] = "report" },
		"data loss":           func(c *Candidate) { c.Programs = nil; delete(c.Expected, "title") },
		"replace":             func(c *Candidate) { c.Programs = nil; c.Expected["format"] = "other" },
		"mismatched expected": func(c *Candidate) { c.Expected["layout"] = "wide" },
		"unknown edit":        func(c *Candidate) { c.Programs[0].Edits[0].Op = "exec" },
		"traversal":           func(c *Candidate) { c.Programs[0].Edits[0].Key = "../file" },
		"collision":           func(c *Candidate) { c.Fixture["title"] = "present" },
		"missing input":       func(c *Candidate) { c.Fixture = nil },
		"branch":              func(c *Candidate) { c.Programs[0].From = 1 },
		"gap":                 func(c *Candidate) { c.Target = 4 },
		"cycle":               func(c *Candidate) { c.Programs[0].To = 1 },
		"too large":           func(c *Candidate) { c.Fixture["old"] = strings.Repeat("a", maxValue+1) },
		"too many":            func(c *Candidate) { c.Programs[0].Edits = make([]Edit, maxEdits+1) },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			c := example()
			change(&c)
			if result, err := Evaluate(c); err == nil || result.Output != nil || result.Artifact.SHA256 != "" {
				t.Fatal("unsafe example produced an artifact", err)
			}
		})
	}
}

func TestReleaseRegistryUsesItsOwnPinAndPostconditions(t *testing.T) {
	c := example()
	result, err := Evaluate(c)
	if err != nil {
		t.Fatal(err)
	}
	a := result.Artifact
	if _, err := Register(a, strings.Repeat("0", 64), validChange); err == nil {
		t.Fatal("foreign pin accepted")
	}
	if _, err := Register(a, a.SHA256, nil); err == nil {
		t.Fatal("missing postcondition accepted")
	}
	r, err := Register(a, a.SHA256, validChange)
	if err != nil {
		t.Fatal(err)
	}
	a.Programs[1].Edits[0].Value = "other"
	if _, err := Register(a, a.SHA256, validChange); err == nil {
		t.Fatal("tampered artifact accepted")
	}
	got, err := r.Convert(1, 3, c.Fixture)
	if err != nil || !maps.Equal(got, c.Expected) {
		t.Fatal(got, err)
	}
	current := Record{"title": "other", "layout": "wide"}
	if got, err := r.Convert(2, 3, current); err != nil || !maps.Equal(got, current) {
		t.Fatal("suffix lost existing default", got, err)
	}
	if got, err := r.Convert(1, 3, Record{"old": "ok", "layout": "unknown"}); err == nil || got != nil {
		t.Fatal("trusted postcondition bypass", got)
	}
	if _, err := r.Convert(1, 4, c.Fixture); err == nil {
		t.Fatal("missing migration accepted")
	}
}
