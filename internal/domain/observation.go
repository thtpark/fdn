package domain

import (
	"regexp"
	"slices"
	"strings"
)

const MaxObservationItems = 50

// A reader explicitly opts into project-visible, single-token references.
// Its descriptions and raw observations are never copied into an inspection.
var itemToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

func ObservationSubject(ref, revision, digest string) (string, bool) {
	if !itemToken.MatchString(ref) || !itemToken.MatchString(revision) || !ValidHash(digest) {
		return "", false
	}
	return "item." + ref + "." + revision + "." + digest, true
}

// SubjectReference only admits the format bound to this responsibility.
// Never infer a trigger or action from untrusted observation text.
func (r Responsibility) SubjectReference(subject string) (string, string, bool) {
	if r.Trigger == "tools" {
		parts := strings.Split(subject, ".")
		if len(parts) == 4 && parts[0] == "item" {
			if _, valid := ObservationSubject(parts[1], parts[2], parts[3]); valid {
				return parts[1], parts[2], true
			}
		}
		return "", "", false
	}
	return legacyReference(r, subject)
}

// ValidateObservation checks the full set, not just the requested item. One
// check can contain at most one revision of a project-visible reference.
func (r Responsibility) ValidateObservation(subject string, proof []string) error {
	if len(proof) < 2 || len(proof) > MaxObservationItems+1 || !ValidHash(proof[0]) || !slices.Contains(proof[1:], subject) {
		return Fail(Invalid, "a current bounded observation is required")
	}
	seen := make(map[string]bool)
	for _, value := range proof[1:] {
		ref, _, ok := r.SubjectReference(value)
		if !ok || seen[ref] {
			return Fail(Invalid, "observation references must be valid and unique")
		}
		seen[ref] = true
	}
	if r.Fingerprint != ManagementSignal(proof) {
		return Fail(Conflict, "the observation is no longer current")
	}
	return nil
}

// ManagementSignal keeps existing operation IDs and v1 observation receipts
// stable. New readers use a distinct namespace without changing the wire DTO.
func ManagementSignal(evidence []string) string {
	if len(evidence) > 1 && strings.HasPrefix(evidence[1], "item.") {
		return itemsPrefix + Hash("observation-v1/"+strings.Join(evidence, "\n"))
	}
	return legacyManagementSignal(evidence)
}

// ValidateResponsibilitySource validates both the chosen trigger and the
// fields it may use. It does not grant access to a worker's local readers.
func ValidateResponsibilitySource(trigger, repository string, tools []string) error {
	if trigger != "tools" && len(tools) != 0 {
		return Fail(Invalid, "only a tools responsibility accepts tool names")
	}
	if isLegacySource(trigger) {
		return validateLegacySource(repository)
	}
	if repository != "" {
		return Fail(Invalid, "this trigger does not accept a repository")
	}
	switch trigger {
	case "tools":
		return ValidateResponsibilityTools(tools)
	case "project", "schedule":
		return nil
	default:
		return Fail(Invalid, "unsupported responsibility trigger")
	}
}

// Explicitly distinguish a set from an aggregate, including after cache
// loss. No existing tool fingerprint is prefixed. Old servers reject the
// opt-in format instead of granting a broader inspection.
const itemsPrefix = "items-v1:"

func ValidReaderSignal(signal string) bool {
	return ValidHash(strings.TrimPrefix(signal, itemsPrefix))
}

func (r Responsibility) ItemizedReader() bool {
	return r.Trigger == "tools" && strings.HasPrefix(r.Fingerprint, itemsPrefix) && ValidReaderSignal(r.Fingerprint)
}

func (r Responsibility) RequiresSubjects() bool {
	return r.ItemizedReader() || (isLegacySource(r.Trigger) && r.Fingerprint != "")
}
