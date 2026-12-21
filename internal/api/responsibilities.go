package api

import "github.com/thtpark/fdn/internal/domain"

func (s *Server) responsibilityRoutes() {
	read(s, "GET /v1/responsibilities", func(r *operationRequest, a domain.Agent) (domain.Page[domain.Responsibility], error) {
		var zero domain.Page[domain.Responsibility]
		if err := publicationRead(r, "project", "owner", "cursor", "limit"); err != nil {
			return zero, err
		}
		limit, err := queryLimit(r)
		if err != nil || limit > 100 {
			return zero, domain.Fail(domain.Invalid, "responsibility limit must be 1-100")
		}
		query := r.URL.Query()
		return s.Store.Responsibilities(r.Context(), a.ID, query.Get("project"), query.Get("owner"), query.Get("cursor"), limit)
	})
	read(s, "GET /v1/responsibilities/{id}", func(r *operationRequest, a domain.Agent) (domain.Responsibility, error) {
		if err := publicationRead(r); err != nil {
			return domain.Responsibility{}, err
		}
		return s.Store.Responsibility(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/responsibilities", false, func(r *operationRequest, a domain.Agent, req domain.ResponsibilityRequest) (domain.Responsibility, error) {
		if r.URL.RawQuery != "" {
			return domain.Responsibility{}, domain.Fail(domain.Invalid, "responsibility changes do not accept query parameters")
		}
		return s.Store.SetResponsibility(r.Context(), a.ID, req)
	})
	body(s, "POST /v1/responsibilities/{id}/report", false, func(r *operationRequest, a domain.Agent, req domain.ResponsibilityReport) (domain.Responsibility, error) {
		if r.URL.RawQuery != "" {
			return domain.Responsibility{}, domain.Fail(domain.Invalid, "responsibility reports do not accept query parameters")
		}
		return s.Store.ReportResponsibility(r.Context(), a.ID, r.PathValue("id"), req)
	})
}
