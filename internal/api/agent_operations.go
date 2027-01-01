package api

import (
	"net/url"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/upgrade"
)

func (s *Server) agentOperationRoutes() {
	s.operationRecoveryRoutes()
	body(s, "POST /v1/agents/{id}/restart", false, func(r *operationRequest, a domain.Agent, req domain.AgentRestartRequest) (domain.AgentOperation, error) {
		if r.URL.RawQuery != "" {
			return domain.AgentOperation{}, domain.Fail(domain.Invalid, "native agent restart accepts no query overrides")
		}
		return s.Store.RequestAgentRestart(r.Context(), a.ID, r.PathValue("id"), req, func(permit domain.AgentRestartPermit) (string, error) {
			return upgrade.SignRestartPermit(permit, s.identity.key)
		})
	})
	body(s, "POST /v1/agents/{id}/reset", false, func(r *operationRequest, a domain.Agent, req domain.AgentResetRequest) (domain.AgentOperation, error) {
		if r.URL.RawQuery != "" {
			return domain.AgentOperation{}, domain.Fail(domain.Invalid, "agent reset does not accept query parameters")
		}
		return s.Store.RequestAgentReset(r.Context(), a.ID, r.PathValue("id"), req)
	})
	body(s, "POST /v1/agents/{id}/diagnostics", false, func(r *operationRequest, a domain.Agent, req domain.DiagnosticRefreshRequest) (domain.AgentOperation, error) {
		if r.URL.RawQuery != "" {
			return domain.AgentOperation{}, domain.Fail(domain.Invalid, "agent operation requests do not accept query parameters")
		}
		return s.Store.RequestDiagnosticRefresh(r.Context(), a.ID, r.PathValue("id"), req)
	})
	body(s, "POST /v1/agents/{id}/repairs", false, func(r *operationRequest, a domain.Agent, req domain.SessionRecoveryRequest) (domain.AgentOperation, error) {
		if r.URL.RawQuery != "" {
			return domain.AgentOperation{}, domain.Fail(domain.Invalid, "agent operation requests do not accept query parameters")
		}
		return s.Store.RequestSessionRecovery(r.Context(), a.ID, r.PathValue("id"), req)
	})
	body(s, "POST /v1/agents/{id}/local-models", false, func(r *operationRequest, a domain.Agent, req domain.LocalModelInitRequest) (domain.AgentOperation, error) {
		if r.URL.RawQuery != "" {
			return domain.AgentOperation{}, domain.Fail(domain.Invalid, "agent operation requests do not accept query parameters")
		}
		return s.Store.RequestLocalModelInit(r.Context(), a.ID, r.PathValue("id"), req)
	})
	read(s, "GET /v1/agent-operations", func(r *operationRequest, a domain.Agent) (domain.Page[domain.AgentOperation], error) {
		if err := agentOperationRead(r, true); err != nil {
			return domain.Page[domain.AgentOperation]{}, err
		}
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.AgentOperation]{}, err
		}
		return s.Store.ListAgentOperations(r.Context(), a.ID, r.URL.Query().Get("cursor"), limit)
	})
	read(s, "GET /v1/agent-operations/{id}", func(r *operationRequest, a domain.Agent) (domain.AgentOperation, error) {
		if err := agentOperationRead(r, false); err != nil {
			return domain.AgentOperation{}, err
		}
		return s.Store.GetAgentOperation(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/agent-operations/{id}/result", false, func(r *operationRequest, a domain.Agent, req domain.AgentOperationReport) (domain.AgentOperation, error) {
		if r.URL.RawQuery != "" {
			return domain.AgentOperation{}, domain.Fail(domain.Invalid, "agent operation results do not accept query parameters")
		}
		return s.Store.ReportAgentOperation(r.Context(), a.ID, r.PathValue("id"), req)
	})
}

func agentOperationRead(r *operationRequest, pagination bool) error {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return domain.Fail(domain.Invalid, "agent operation reads do not accept a body")
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return domain.Fail(domain.Invalid, "agent operation query is malformed")
	}
	for key, values := range query {
		if !pagination || (key != "cursor" && key != "limit") || len(values) != 1 || values[0] == "" {
			return domain.Fail(domain.Invalid, "agent operation reads accept only one nonempty cursor and limit")
		}
	}
	return nil
}
