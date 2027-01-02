package work

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/local"
)

// Discovery is advisory for scheduling. Failed notices never suppress an
// outstanding receipt, take a work slot, start inference, or grant authority.
func (e *Engine) observeProtocol(ctx context.Context) []domain.ProtocolNotice {
	if !e.Client.IsMessageClient() {
		return nil
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	manifest, err := e.Client.Discover(check)
	if err != nil || manifest.Bootstrap == 0 {
		return nil
	}
	var prior string
	if _, err = e.State.Get(check, "protocol-receipt", &prior); err != nil || prior == manifest.Digest {
		return manifest.Notices
	}
	if err = e.State.Put(check, "protocol-manifest", manifest); err != nil {
		return manifest.Notices
	}
	for _, n := range manifest.Notices {
		e.Log.Warn("Foundation operation lifecycle changed", "operation", n.Operation, "status", n.Status, "removed_in", n.RemovedIn, "replacement", n.Replacement, "migration", n.Migration)
	}
	ack := domain.ProtocolAck{Command: domain.Command{OperationID: "protocol." + domain.Hash(e.Client.Credential.AgentID+":"+manifest.Digest)}, Profile: manifest.Profile, Digest: manifest.Digest}
	digest, err := api.Call[string](check, e.Client, "POST", "/v1/protocol/ack", ack)
	if err == nil && digest == manifest.Digest {
		err = e.State.Put(check, "protocol-receipt", digest)
	}
	if err != nil {
		e.Log.Warn("Foundation protocol receipt pending", "code", domain.AsFault(err).Code)
	}
	return manifest.Notices
}

// The outbox remains immutable. Select the route before submitting the exact
// report and never try a second mutation on transport or authorization errors.
func (e *Engine) settle(ctx context.Context, item local.Outbox) (ReportReceipt, error) {
	var empty ReportReceipt
	var body domain.ReportRequest
	if err := json.Unmarshal(item.Body, &body); err != nil || body.OperationID != item.OperationID || body.RunID == "" || item.Method != "POST" || !strings.HasSuffix(item.Path, "/report") {
		return empty, domain.Fail(domain.Invalid, "retained report identity mismatch")
	}
	if e.Client.IsMessageClient() {
		manifest, err := e.Client.Discover(ctx)
		if err != nil {
			return empty, err
		}
		if manifest.Selected[evolution.Settlement] != "" {
			path := strings.TrimSuffix(item.Path, "/report") + "/settle"
			out, err := api.Call[domain.Settlement](ctx, e.Client, "POST", path, item.Body)
			if err != nil {
				return empty, err
			}
			if out.OperationID != item.OperationID || out.RunID != body.RunID || out.TaskID == "" || item.Path != api.Path("tasks", out.TaskID, "report") || out.Accepted == out.Stale || out.State == "" {
				return empty, domain.Fail(domain.Conflict, "settlement does not match the retained report")
			}
			return ReportReceipt{TaskID: out.TaskID, RunID: out.RunID, State: out.State, Accepted: out.Accepted, Stale: out.Stale}, nil
		}
	}
	var out domain.ReportOutcome
	if err := e.Client.Request(ctx, item.Method, item.Path, item.Body, &out); err != nil {
		return empty, err
	}
	if out.Run.ID != body.RunID || out.Task.ID == "" || item.Path != api.Path("tasks", out.Task.ID, "report") || out.Accepted == out.Stale || out.Run.State == "" {
		return empty, domain.Fail(domain.Conflict, "legacy settlement does not match the retained report")
	}
	return ReportReceipt{TaskID: out.Task.ID, RunID: out.Run.ID, State: out.Run.State, Accepted: out.Accepted, Stale: out.Stale}, nil
}
