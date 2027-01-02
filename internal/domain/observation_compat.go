package domain

import (
	"strings"

	"github.com/thtpark/fdn/internal/integrations/githubwatch"
)

// Isolate the original on-wire trigger and fingerprint namespace so saved
// watches, older clients and pre-upgrade inspection keys remain usable.
func isLegacySource(trigger string) bool { return trigger == githubwatch.Trigger }

func validateLegacySource(repository string) error {
	if !githubwatch.ValidRepository(repository) {
		return Fail(Invalid, "GitHub requires a bounded owner/repository name")
	}
	return nil
}

func legacyReference(r Responsibility, subject string) (string, string, bool) {
	if !isLegacySource(r.Trigger) {
		return "", "", false
	}
	return githubwatch.Reference(r.Repository, subject)
}

func legacyManagementSignal(evidence []string) string {
	return Hash(githubwatch.EvidencePrefix + strings.Join(evidence, "\n"))
}
