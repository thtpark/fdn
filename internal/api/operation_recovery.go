package api

import (
	"context"
	"net/url"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
)

// The old heartbeat and diagnostic schemas remain frozen. Ask about the
// extension separately and never try a mutation to discover support.
func (c *Client) RecoverySupported(ctx context.Context) (bool, error) {
	m, err := Call[domain.ProtocolManifest](ctx, c, "GET", "/v1/protocol?profile="+url.QueryEscape(evolution.RecoveryOffer), nil)
	if err != nil {
		if domain.AsFault(err).Code == domain.Denied {
			return false, nil
		}
		return false, err
	}
	if err := evolution.Validate(m, evolution.RecoveryOffer); err != nil {
		return false, err
	}
	return len(m.Unsupported) == 0, nil
}

func (s *Server) operationRecoveryRoutes() {
	read(s, "GET /v1/agents/{id}/recovery", func(r *operationRequest, a domain.Agent) (domain.OperationRecoverySnapshot, error) {
		if err := agentOperationRead(r, false); err != nil {
			return domain.OperationRecoverySnapshot{}, err
		}
		return s.Store.OperationRecovery(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/agents/{id}/recovery", false, func(r *operationRequest, a domain.Agent, in domain.OperationRecoveryReport) (domain.OperationRecheckReceipt, error) {
		if r.URL.RawQuery != "" {
			return domain.OperationRecheckReceipt{}, domain.Fail(domain.Invalid, "recovery observations do not accept query parameters")
		}
		return s.Store.ReportOperationRecovery(r.Context(), a.ID, r.PathValue("id"), in)
	})
	body(s, "POST /v1/agents/{id}/recheck", false, func(r *operationRequest, a domain.Agent, in domain.OperationRecheck) (domain.OperationRecheckReceipt, error) {
		if r.URL.RawQuery != "" {
			return domain.OperationRecheckReceipt{}, domain.Fail(domain.Invalid, "rechecks do not accept query parameters")
		}
		return s.Store.RequestOperationRecheck(r.Context(), a.ID, r.PathValue("id"), in)
	})
}
