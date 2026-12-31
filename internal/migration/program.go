// Package migration compiles and rehearses bounded metadata conversions.
// A program cannot choose a store, issue SQL, read a file or launch a process.
// Only a registry built into a release can supply production data or checks.
package migration

import (
	"cmp"
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"unicode/utf8"

	"github.com/thtpark/fdn/internal/domain"
)

type Record map[string]string

type Edit struct {
	Op    string `json:"op"`
	Key   string `json:"key"`
	To    string `json:"to,omitempty"`
	Value string `json:"value,omitempty"`
}

type Program struct {
	From  int    `json:"from"`
	To    int    `json:"to"`
	Edits []Edit `json:"edits"`
}

type Candidate struct {
	Source   int       `json:"source"`
	Target   int       `json:"target"`
	Programs []Program `json:"programs,omitempty"`
	Fixture  Record    `json:"fixture"`
	Expected Record    `json:"expected"`
}

// Artifact is portable between machines. Its digest identifies the canonical
// program, excluding both the example data and the digest field itself.
// It proves neither authorship nor approval.
type Artifact struct {
	Source   int       `json:"source"`
	Target   int       `json:"target"`
	Programs []Program `json:"programs"`
	SHA256   string    `json:"sha256,omitempty"`
}

type Result struct {
	DryRun       bool     `json:"dry_run"`
	Artifact     Artifact `json:"artifact"`
	Output       Record   `json:"output"`
	BeforeSHA256 string   `json:"before_sha256"`
	AfterSHA256  string   `json:"after_sha256"`
}

const (
	maxFields = 64
	maxValue  = 1024
	maxSteps  = 64
	maxEdits  = 256
)

var name = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)

func valid(r Record) bool {
	if r == nil || len(r) > maxFields {
		return false
	}
	for k, v := range r {
		if !name.MatchString(k) || len(v) > maxValue || !utf8.ValidString(v) {
			return false
		}
	}
	return true
}

func digest(v any) string {
	data, _ := json.Marshal(v) // Validated primitives only. Map keys sort by name.
	return domain.Hash(string(data))
}

// build accepts exactly one forward path. Program order is canonicalized.
// Edits retain their original order because they can depend on one another.
func build(source, target int, programs []Program) (Artifact, error) {
	if source < 1 || target <= source || target > 1<<31-1 || len(programs) == 0 || len(programs) > maxSteps {
		return Artifact{}, domain.Fail(domain.Invalid, "conversion requires a bounded forward path between positive state formats")
	}
	programs = slices.Clone(programs)
	slices.SortFunc(programs, func(a, b Program) int { return cmp.Compare(a.From, b.From) })
	at, budget := source, maxEdits
	for i, step := range programs {
		if step.From != at || step.To <= at || step.To > target || len(step.Edits) == 0 || len(step.Edits) > budget {
			return Artifact{}, domain.Fail(domain.Invalid, "conversion path is ambiguous, incomplete or exceeds its edit budget")
		}
		budget -= len(step.Edits)
		for _, e := range step.Edits {
			if !name.MatchString(e.Key) || !((e.Op == "rename" && name.MatchString(e.To) && e.To != e.Key && e.Value == "") ||
				(e.Op == "default" && e.To == "" && len(e.Value) <= maxValue && utf8.ValidString(e.Value))) {
				return Artifact{}, domain.Fail(domain.Invalid, "only bounded field renames and missing-field defaults are permitted")
			}
		}
		programs[i].Edits = slices.Clone(step.Edits)
		at = step.To
	}
	if at != target {
		return Artifact{}, domain.Fail(domain.Prerequisite, "no complete migration path to the requested state format")
	}
	a := Artifact{Source: source, Target: target, Programs: programs}
	a.SHA256 = digest(a)
	return a, nil
}

// infer creates a deterministic candidate only for lossless, unambiguous
// examples. Never guess between two potential destinations for the same value.
func infer(c Candidate) ([]Program, error) {
	remaining := maps.Clone(c.Expected)
	var edits []Edit
	for _, key := range slices.Sorted(maps.Keys(c.Fixture)) {
		if v, ok := remaining[key]; ok {
			if v != c.Fixture[key] {
				return nil, domain.Fail(domain.Invalid, "a migration cannot replace an existing value")
			}
			delete(remaining, key)
			continue
		}
		var to string
		for dest, value := range remaining {
			if _, exists := c.Fixture[dest]; !exists && value == c.Fixture[key] {
				if to != "" {
					return nil, domain.Fail(domain.Invalid, "ambiguous rename requires an explicit program")
				}
				to = dest
			}
		}
		if to == "" {
			return nil, domain.Fail(domain.Invalid, "a migration cannot discard a field")
		}
		edits = append(edits, Edit{Op: "rename", Key: key, To: to})
		delete(remaining, to)
	}
	for _, key := range slices.Sorted(maps.Keys(remaining)) {
		edits = append(edits, Edit{Op: "default", Key: key, Value: remaining[key]})
	}
	return []Program{{From: c.Source, To: c.Target, Edits: edits}}, nil
}

func convert(step Program, before Record) (Record, error) {
	after := maps.Clone(before)
	for _, e := range step.Edits {
		value, exists := after[e.Key]
		switch e.Op {
		case "rename":
			if _, occupied := after[e.To]; occupied || !exists {
				return nil, domain.Fail(domain.Conflict, "migration requires an existing source and an unused destination")
			}
			after[e.To] = value
			delete(after, e.Key)
		case "default":
			if !exists {
				if len(after) == maxFields {
					return nil, domain.Fail(domain.Invalid, "converted record exceeds its field budget")
				}
				after[e.Key] = e.Value
			}
		}
	}
	return after, nil
}

// Evaluate operates on caller-provided examples only. The expected example
// cannot act as a production validator.
func Evaluate(c Candidate) (Result, error) {
	if !valid(c.Fixture) || !valid(c.Expected) {
		return Result{}, domain.Fail(domain.Invalid, "migration requires bounded fixture and expected string records")
	}
	if c.Programs == nil {
		programs, err := infer(c)
		if err != nil {
			return Result{}, err
		}
		c.Programs = programs
	}
	a, err := build(c.Source, c.Target, c.Programs)
	if err != nil {
		return Result{}, err
	}
	output := c.Fixture
	for _, step := range a.Programs {
		output, err = convert(step, output)
		if err != nil {
			return Result{}, err
		}
	}
	if !maps.Equal(output, c.Expected) {
		return Result{}, domain.Fail(domain.Conflict, "migration dry-run output differs from the expected record")
	}
	return Result{DryRun: true, Artifact: a, Output: output, BeforeSHA256: digest(c.Fixture), AfterSHA256: digest(output)}, nil
}

// ValidateArtifact checks a proposed converter's canonical path and digest.
// An untrusted proposal with a correct digest is still only a candidate.
func ValidateArtifact(a Artifact) (Artifact, error) {
	plan, err := build(a.Source, a.Target, a.Programs)
	if err != nil {
		return Artifact{}, err
	}
	if a.SHA256 != plan.SHA256 {
		return Artifact{}, domain.Fail(domain.Conflict, "converter artifact digest does not match its program")
	}
	return plan, nil
}
