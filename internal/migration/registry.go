package migration

import (
	"maps"

	"github.com/thtpark/fdn/internal/domain"
)

// Check is a release-owned postcondition, independent of any candidate example.
// A checker sees snapshots only and cannot edit the migrated record.
type Check func(from, to int, before, after Record) bool

// Registry is the cumulative conversion history of one metadata record type.
// Construct it from the reviewed program, pinned digest and checks compiled
// into the destination release, never from a worker request.
type Registry struct {
	artifact Artifact
	check    Check
}

func Register(a Artifact, pinned string, check Check) (Registry, error) {
	plan, err := build(a.Source, a.Target, a.Programs)
	if err != nil {
		return Registry{}, err
	}
	if check == nil || plan.SHA256 != pinned || a.SHA256 != pinned {
		return Registry{}, domain.Fail(domain.Denied, "migration requires the release-pinned artifact and independent checks")
	}
	return Registry{artifact: plan, check: check}, nil
}

// Convert selects the exact portion of the approved path between two formats.
// A worker can start at any registered boundary. Missing transitions halt the
// entire conversion, including when only the last step is missing.
func (r Registry) Convert(source, target int, input Record) (Record, error) {
	if r.check == nil || !valid(input) || source < r.artifact.Source || source >= target || target > r.artifact.Target {
		return nil, domain.Fail(domain.Prerequisite, "migration requires registered format boundaries and a valid metadata record")
	}
	at, output := source, input
	for _, step := range r.artifact.Programs {
		if step.From != at || step.To > target {
			continue
		}
		next, err := convert(step, output)
		if err != nil {
			return nil, err
		}
		if !r.check(step.From, step.To, maps.Clone(output), maps.Clone(next)) {
			return nil, domain.Fail(domain.Conflict, "converted record failed a release postcondition")
		}
		at, output = step.To, next
		if at == target {
			return output, nil
		}
	}
	return nil, domain.Fail(domain.Prerequisite, "no registered conversion path between these state formats")
}
