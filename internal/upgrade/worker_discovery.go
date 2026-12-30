package upgrade

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
	"github.com/thtpark/fdn/internal/process"
	"github.com/thtpark/fdn/internal/secure"
)

// A normal message action is handled by the runner, not the native receiver.
func HasUpgradeRequest(messages []domain.Message) bool {
	for _, m := range messages {
		if m.Request != nil && m.Request.Action.Kind == "upgrade" {
			return true
		}
	}
	return false
}

// EncodeWorkerPoll is local IPC only. The two slots use the existing strict
// protobuf contracts, without extending older servers' mailbox schema.
func EncodeWorkerPoll(inbox domain.MessageWorkerReply, offer domain.UpgradeRelease) ([]byte, error) {
	body, err := message.MarshalPayload(inbox)
	if err != nil {
		return nil, err
	}
	release, err := message.MarshalPayload(offer)
	if err != nil {
		return nil, err
	}
	return message.MarshalPayload([][]byte{body, release})
}

// ValidateWorkerClaim limits the proxy to its authenticated worker, fixed
// platform and repository. The server owns the approval, key and release.
func ValidateWorkerClaim(req domain.UpgradeAuthorizationRequest, target string) error {
	c, release := req.Proposal.Challenge, req.Proposal.Release
	id, single := strings.CutSuffix(c.ID, ".0")
	if target == "" || c.TargetID != target || c.Role != "agent" || !single || !domain.ValidUpgradeRolloutID(id) ||
		c.InstanceID == "" || len(c.Nonce) != 43 || !domain.ValidHash(c.PolicySHA256) ||
		c.Generation <= 0 || c.ExpiresAt <= 0 || !sourceCommit.MatchString(c.CurrentCommit) ||
		req.Command != (domain.Command{OperationID: c.ID + ".claim"}) ||
		req.MaintenanceID != "" || req.Proposal.BackupRecipient != "" || req.Proposal.Reason != "" ||
		release.Platform != runtime.GOOS+"-"+runtime.GOARCH {
		return domain.Fail(domain.Denied, "upgrade claim requires the authenticated worker's own native challenge and exact release")
	}
	if err := ValidateRelease(release); err != nil {
		return err
	}
	if order, err := CompareVersion(c.CurrentVersion, release.Version); err != nil || order >= 0 {
		return domain.Fail(domain.Conflict, "only a newer stable release may be claimed")
	}
	return nil
}

func (n *Native) workerProxy(ctx context.Context, action string, input []byte) ([]byte, error) {
	output := process.NewBuffer(domain.MaxBody)
	err := n.commandInput(ctx, filepath.Join(n.Policy.BinaryDir, "agent-cli"),
		[]string{"--config", n.Policy.ConfigFile, "message-worker", action}, true, output, bytes.NewReader(input))
	if err != nil {
		return nil, err
	}
	return output.Bytes()
}

// WorkerStep is enabled only in the independently supervised worker. No
// discovery or claim runs from the status, inspect or one-shot entry points.
func (n *Native) WorkerStep(ctx context.Context) (bool, error) {
	return n.workerStep(ctx, domain.Version, domain.Commit)
}

func (n *Native) workerStep(ctx context.Context, version, commit string) (bool, error) {
	if n.Policy.Role != "agent" || !sourceCommit.MatchString(commit) || !stableVersion.MatchString(version) {
		return n.ControlStep(ctx)
	}
	for _, name := range []string{"message-inflight.json", "preflight-inflight.json", "restart-inflight.json"} {
		if _, err := os.Lstat(filepath.Join(n.Policy.StateDir, name)); !os.IsNotExist(err) {
			return n.ControlStep(ctx)
		}
	}
	check, cancel := context.WithTimeout(ctx, 20*time.Second)
	raw, err := n.workerProxy(check, "poll", nil)
	cancel()
	if err != nil || len(raw) == 0 {
		// An older CLI during a partial package switch must still be able
		// to deliver ordinary requests and retained evidence.
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return n.ControlStep(ctx)
	}
	var parts [][]byte
	if err := message.UnmarshalPayload(raw, &parts); err != nil || len(parts) != 2 {
		return false, domain.Fail(domain.Invalid, "malformed native worker poll")
	}
	var inbox domain.MessageWorkerReply
	if err := message.UnmarshalPayload(parts[0], &inbox); err != nil {
		return false, err
	}
	if inbox.Error != nil {
		return false, inbox.Error
	}
	if len(inbox.Preflights) != 0 {
		return n.preflightStep(ctx, n.retireAfterActivation, &inbox)
	}
	if HasUpgradeRequest(inbox.Messages) {
		return n.messageStep(ctx, &inbox)
	}
	var offer domain.UpgradeRelease
	if err := message.UnmarshalPayload(parts[1], &offer); err != nil {
		return false, err
	}
	if offer == (domain.UpgradeRelease{}) || offer == n.claimedRelease {
		return false, nil
	}
	if err := ValidateRelease(offer); err != nil {
		return false, err
	}
	if order, err := CompareVersion(version, offer.Version); err != nil || order >= 0 || offer.Platform != runtime.GOOS+"-"+runtime.GOARCH {
		return false, err
	}
	claimed, err := n.claimOffer(ctx, version, commit, offer)
	if !claimed || err != nil {
		return false, err
	}
	// The POST response itself is never an installation command. Consume
	// the private request through the regular durable decision/lease path.
	_, err = n.MessageStep(ctx)
	return true, err
}

func (n *Native) claimOffer(parent context.Context, version, commit string, offer domain.UpgradeRelease) (bool, error) {
	ctx, cancel := context.WithTimeout(parent, 20*time.Second)
	defer cancel()
	if n.Policy.EnableInternalSoftware {
		internal, err := secure.Acquire(filepath.Join(n.Policy.StateDir, "internal-updater.lock"))
		if err != nil {
			return false, err
		}
		defer internal.Close()
	}
	work, err := n.lockApplication()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer work.Close()
	if _, ready, err := n.observeWorker(ctx, observeForClaim); err != nil || !ready {
		return false, err
	}

	// Keep the same operation across a lost claim response. A subsequent
	// poll always drains any queued request before considering this again.
	req := n.workerClaim
	c := req.Proposal.Challenge
	reuse := req.Proposal.Release == offer && c.ExpiresAt > n.Now().Unix()+30
	if reuse {
		dir := filepath.Join(n.Policy.StateDir, c.ID)
		var saved domain.UpgradeChallenge
		if err := config.Read(filepath.Join(dir, "challenge.json"), &saved); err != nil || saved != c {
			return false, domain.Fail(domain.Conflict, "pending worker challenge changed before reconnect")
		}
		if _, err := os.Lstat(filepath.Join(dir, "job.json")); !os.IsNotExist(err) {
			return false, domain.Fail(domain.Conflict, "existing upgrade evidence prevents reclaiming this operation")
		}
		if generation, err := n.target(ctx); err != nil || generation != c.Generation {
			if err == nil {
				n.workerClaim = domain.UpgradeAuthorizationRequest{}
			}
			return false, err
		}
		if v, hash, err := n.installed(ctx); err != nil || v != version || hash != commit {
			return false, err
		}
	} else {
		id := domain.NewID("upgrade") + ".0"
		planned, err := n.Handle(ctx, domain.UpgradeNativeRequest{Action: "challenge", ID: id})
		if err != nil {
			return false, err
		}
		if planned.State != "planned" || planned.Challenge == nil || planned.Challenge.ID != id {
			return false, domain.Fail(domain.Conflict, "native worker did not issue the requested challenge")
		}
		c = *planned.Challenge
		req = domain.UpgradeAuthorizationRequest{Command: domain.Command{OperationID: id + ".claim"},
			Proposal: domain.UpgradeProposal{Challenge: c, Release: offer}}
	}
	if c.CurrentVersion != version || c.CurrentCommit != commit || c.InstanceID != n.Policy.InstanceID ||
		c.PolicySHA256 != n.policyHash() || c.ExpiresAt <= n.Now().Unix()+30 {
		return false, domain.Fail(domain.Conflict, "native worker changed during release discovery")
	}
	if err := ValidateWorkerClaim(req, n.Policy.TargetID); err != nil {
		return false, err
	}
	input, err := message.MarshalPayload(req)
	if err != nil {
		return false, err
	}
	n.workerClaim = req
	if !reuse {
		n.challengeUntil = max(n.challengeUntil, n.Now().Unix()+30)
	}
	raw, err := n.workerProxy(ctx, "claim", input)
	if err != nil {
		return false, err
	}
	var permit domain.UpgradePermit
	if err := message.UnmarshalPayload(raw, &permit); err != nil {
		return false, err
	}
	if permit.Proposal.Challenge != c || permit.Proposal.Release != offer || permit.ActorID == c.TargetID {
		return false, domain.Fail(domain.Denied, "worker claim returned a different upgrade permit")
	}
	ca, err := secure.ReadPublic(n.Policy.CAFile, domain.MaxBody)
	if err != nil {
		return false, err
	}
	if err := VerifyPermit(permit, ca, n.Now()); err != nil {
		return false, err
	}
	n.claimedRelease = offer
	n.workerClaim = domain.UpgradeAuthorizationRequest{}
	return true, nil
}
