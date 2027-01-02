// Package githubwatch keeps the original watch contract readable across upgrades.
// Only the optional worker reader depends on the external client.
package githubwatch

import (
	"regexp"
	"strings"
)

const Trigger = "github"
const EvidencePrefix = "github-check-v1/"

var (
	repository = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]{1,100}$`)
	subject    = regexp.MustCompile(`^([1-9][0-9]{0,9})\.([0-9a-f]{40}|[0-9a-f]{64})\.[0-9a-f]{64}$`)
)

func ValidRepository(name string) bool {
	return repository.MatchString(name) && !strings.HasSuffix(name, "/.") && !strings.HasSuffix(name, "/..")
}

// Reference decodes only identifiers. No external prose enters task instructions.
func Reference(name, value string) (string, string, bool) {
	parts := subject.FindStringSubmatch(value)
	if !ValidRepository(name) || parts == nil {
		return "", "", false
	}
	return name + "#" + parts[1], parts[2], true
}
