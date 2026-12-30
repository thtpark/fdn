package message

import (
	"encoding/hex"
	"strings"
	"testing"

	"github.com/thtpark/fdn/internal/domain"
)

func TestRolloutPreservesV0390SessionContract(t *testing.T) {
	// Pin both the checked-in base file and the value actually sent in Hello.
	const v0390 = "bea0e586586807f70104b4ec3f574d25dde4e67c140c71d2e1b240f74274c8ff"
	if ProtocolVersion != 2 || domain.Hash(payloadContract) != v0390 || hex.EncodeToString(payloadHash[:]) != v0390 {
		t.Fatal("an existing v0.3.90 receiver would lose its S2 connection")
	}
	if !strings.Contains(rolloutContract, `import "internal/message/payload.proto";`) ||
		strings.Contains(rolloutContract, "message Go_UpgradeProposal {") {
		t.Fatal("rollout extension must import the exact base proposal schema")
	}
}

func TestUpgradePayloadContractsPreserveExactPresenceAndSource(t *testing.T) {
	release := domain.UpgradeRelease{Version: "0.3.4", Commit: strings.Repeat("a", 40), Platform: "linux-amd64",
		BundleURL:    "https://github.com/thtpark/fdn/releases/download/v0.3.4/fdn-0.3.4-linux-amd64.zip",
		BundleSHA256: strings.Repeat("b", 64), BundleBytes: 12345}
	challenge := domain.UpgradeChallenge{ID: "upgrade.fixture.0", Nonce: domain.NewToken(), Role: "agent",
		InstanceID: "instance_fixture", TargetID: "agent_fixture", Generation: 7,
		CurrentVersion: "0.3.3", CurrentCommit: strings.Repeat("c", 40), PolicySHA256: strings.Repeat("d", 64), ExpiresAt: 1800000900}
	proposal := domain.UpgradeProposal{Challenge: challenge, Release: release, BackupRecipient: "public-fixture", Reason: "Explicit maintenance"}
	permit := domain.UpgradePermit{Proposal: proposal, ActorID: "agent_founder", ActorGeneration: 3,
		IssuedAt: 1800000000, ExpiresAt: 1800000900, Signature: "public-signature-fixture"}
	lease := domain.UpgradeLease{PermitSHA256: strings.Repeat("e", 64), Nonce: domain.NewToken(),
		IssuedAt: 1800000000, ExpiresAt: 1800000030, Signature: "public-start-proof"}
	second := proposal
	second.Challenge.ID, second.Challenge.TargetID, second.Challenge.Nonce = "upgrade.fixture.1", "agent_next", domain.NewToken()
	result := &domain.UpgradeResult{ChallengeID: challenge.ID, PermitSHA256: domain.Hash(permit.Signature),
		Version: release.Version, Commit: release.Commit, BackupSHA256: strings.Repeat("f", 64), ResumeSafe: true}
	for _, value := range []any{
		release, challenge, proposal, permit,
		domain.UpgradeRolloutRequest{Command: domain.Command{OperationID: "upgrade.fixture.rollout"}, ID: "upgrade.fixture",
			Proposals: []domain.UpgradeProposal{proposal, second}, PreflightIDs: []string{"preflight_one", "preflight_two"}, WindowSeconds: 14400},
		domain.UpgradeRollout{ID: "upgrade.fixture", FounderID: permit.ActorID, State: "running",
			WindowSeconds: 14400, CreatedAt: permit.IssuedAt, ExpiresAt: permit.IssuedAt + 14400,
			Steps: []domain.UpgradeRolloutStep{
				{Proposal: proposal, State: "completed", ChallengeID: challenge.ID, MessageID: "message_one", PermitSHA256: result.PermitSHA256, Result: result},
				{Proposal: second, State: "queued", ChallengeID: "upgrade.fresh.1", MessageID: "message_two"},
			}},
		domain.UpgradeAuthorizationRequest{Command: domain.Command{OperationID: "upgrade.authorize.fixture"}, Proposal: proposal},
		domain.UpgradeContext{InstanceID: "instance_fixture", Version: "0.3.3", Commit: strings.Repeat("c", 40), Agents: []domain.Agent{}},
		domain.UpgradeNativeRequest{Action: "inspect", ID: "upgrade.fixture.0"},
		domain.UpgradeNativeRequest{Action: "prepare", ID: "upgrade.fixture.0", Permit: &permit},
		domain.UpgradeNativeReply{State: "planned", Challenge: &challenge},
		domain.UpgradeNativeReply{State: "operator-required", Code: "installing", Version: "0.3.4", Commit: release.Commit},
		domain.UpgradeNativeReply{State: "failed", Error: domain.AsFault(domain.Fail(domain.Denied, "revoked"))},
		domain.UpgradeLeaseRequest{PermitSHA256: lease.PermitSHA256, Nonce: lease.Nonce}, lease,
		domain.UpgradeNativeReply{State: "start-authorized", Lease: &lease},
	} {
		roundTrip(t, value)
	}
}
