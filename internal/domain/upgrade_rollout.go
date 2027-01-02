package domain

import "regexp"

func ValidUpgradePlatform(platform string) bool {
	return platform == "linux-amd64" || platform == "linux-arm64" || platform == "darwin-arm64"
}

var rolloutID = regexp.MustCompile(`^upgrade_[0-9a-f]{32}$`)

// ValidUpgradeRolloutID accepts only a generated plan ID, including on reads.
func ValidUpgradeRolloutID(id string) bool { return rolloutID.MatchString(id) }

// UpgradeRolloutRequest approves a sequence of source-bound upgrades. A window
// limits new admissions. It never changes a native permit or start lease.
type UpgradeRolloutRequest struct {
	Command
	ID            string            `json:"id"`
	Proposals     []UpgradeProposal `json:"proposals"`
	PreflightIDs  []string          `json:"preflight_ids"`
	WindowSeconds int64             `json:"window_seconds"`
}

type UpgradeRollout struct {
	ID            string               `json:"id"`
	FounderID     string               `json:"founder_id"`
	State         string               `json:"state"`
	Reason        string               `json:"reason,omitempty"`
	WindowSeconds int64                `json:"window_seconds"`
	CreatedAt     int64                `json:"created_at"`
	ExpiresAt     int64                `json:"expires_at"`
	Steps         []UpgradeRolloutStep `json:"steps"`
}

// Proposal is the immutable approved scope. ChallengeID identifies the actual
// native challenge, which is issued just in time for dependent targets.
type UpgradeRolloutStep struct {
	Proposal     UpgradeProposal `json:"proposal"`
	State        string          `json:"state"`
	Reason       string          `json:"reason,omitempty"`
	ChallengeID  string          `json:"challenge_id,omitempty"`
	MessageID    string          `json:"message_id,omitempty"`
	PermitSHA256 string          `json:"permit_sha256,omitempty"`
	Result       *UpgradeResult  `json:"result,omitempty"`
}
