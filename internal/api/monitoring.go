package api

import (
	"net/url"

	"github.com/thtpark/fdn/internal/domain"
)

func monitoringRead(r *operationRequest, audience bool) error {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return domain.Fail(domain.Invalid, "monitoring reads do not accept a body")
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return domain.Fail(domain.Invalid, "monitoring query is malformed")
	}
	for key, values := range query {
		if !audience || (key != "scope" && key != "project") || len(values) != 1 {
			return domain.Fail(domain.Invalid, "monitoring query contains unsupported or repeated selectors")
		}
	}
	return nil
}

func usageQueryRead(r *operationRequest) error {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return domain.Fail(domain.Invalid, "usage queries do not accept a body")
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return domain.Fail(domain.Invalid, "usage query is malformed")
	}
	for key, values := range query {
		if (key != "start" && key != "end" && key != "agent" && key != "cursor" && key != "limit") || len(values) != 1 {
			return domain.Fail(domain.Invalid, "usage query contains unsupported or repeated selectors")
		}
	}
	return nil
}

func budgetAuditQueryRead(r *operationRequest) error {
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		return domain.Fail(domain.Invalid, "budget audit queries do not accept a body")
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return domain.Fail(domain.Invalid, "budget audit query is malformed")
	}
	for key, values := range query {
		if (key != "event_type" && key != "cursor" && key != "limit") || len(values) != 1 {
			return domain.Fail(domain.Invalid, "budget audit query contains unsupported or repeated selectors")
		}
	}
	return nil
}
