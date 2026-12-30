package cli

import (
	"context"
	"io"
	"runtime"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/message"
	"github.com/thtpark/fdn/internal/upgrade"
)

// The separately supervised receiver runs this helper under the enrolled
// account. Share one authenticated identity connection across the idle polls.
// Always deliver a pending preflight or native request ahead of discovery.
func (a *app) pollMaintenance(ctx context.Context, r *resources) error {
	var inbox domain.MessageWorkerReply
	var release domain.UpgradeRelease
	var err error
	inbox.Preflights, err = api.Call[[]domain.UpgradePreflight](ctx, r.client, "GET", "/v1/upgrades/preflight-requests", nil)
	if err == nil && len(inbox.Preflights) == 0 {
		inbox.Messages, err = api.Call[[]domain.Message](ctx, r.client, "GET", "/v1/message-requests", nil)
	}
	if err == nil && len(inbox.Preflights) == 0 && !upgrade.HasUpgradeRequest(inbox.Messages) && r.autonomousWorker {
		check, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		release, err = api.Call[domain.UpgradeRelease](check, r.client, "GET",
			api.Path("upgrades", "current", runtime.GOOS+"-"+runtime.GOARCH), nil)
	}
	if err != nil {
		inbox.Error = domain.AsFault(err)
	}
	data, err := upgrade.EncodeWorkerPoll(inbox, release)
	if err != nil {
		return err
	}
	_, err = a.out.Write(data)
	return err
}

func (a *app) claimMaintenance(ctx context.Context, r *resources) error {
	if !r.autonomousWorker {
		return domain.Fail(domain.Denied, "only an active AI worker can claim its own upgrade")
	}
	raw, err := io.ReadAll(io.LimitReader(a.in, domain.MaxBody+1))
	if err != nil {
		return err
	}
	if len(raw) > domain.MaxBody {
		return domain.Fail(domain.Invalid, "worker upgrade claim exceeds its size bound")
	}
	var request domain.UpgradeAuthorizationRequest
	if err := message.UnmarshalPayload(raw, &request); err != nil {
		return err
	}
	if err := upgrade.ValidateWorkerClaim(request, r.client.Credential.AgentID); err != nil {
		return err
	}
	permit, err := api.Call[domain.UpgradePermit](ctx, r.client, "POST", "/v1/upgrades/claim", request)
	if err != nil {
		return err
	}
	data, err := message.MarshalPayload(permit)
	if err != nil {
		return err
	}
	_, err = a.out.Write(data)
	return err
}
