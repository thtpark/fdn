package api

import (
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/evolution"
	"github.com/thtpark/fdn/internal/history"
	"github.com/thtpark/fdn/internal/history/ledger"
	"github.com/thtpark/fdn/internal/message"
)

// Names are selected by logical operation, independently of the digest used
// by clients predating discovery. Unknown suffixes are never registered.
func capabilityBase(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 && domain.ValidHash(name[i+1:]) {
		return name[:i]
	}
	return name
}

// Project future additive fields out of frozen v1 replies. New operations
// register a different profile when their meaning or required input changes.
var versionOneLimits = message.FieldLimits{
	"Go_Project": 10, "Go_GrantRequest": 5, "Go_Task": 57, "Go_TaskChange": 36, "Go_TaskRequest": 23, "Go_TaskCoordination": 4,
	"Go_ProviderCatalogBinding": 3, "Go_ProviderModelCatalog": 8, "Go_Responsibility": 19, "Go_ResponsibilityRequest": 13,
	"Go_UpgradeRollout": 8, "Go_UpgradeRolloutStep": 7, "Go_UpgradeRolloutRequest": 6,
	"Go_ReportOutcome": 4, "Go_Settlement": 6, "Go_HistoryPage": 10, "Go_VersionHistory": 4, "Go_VersionEntry": 4,
}

var responsibilityV2Limits = message.FieldLimits{
	"Go_Responsibility": 20, "Go_ResponsibilityRequest": 14,
	"Go_ResponsibilityHandoff": 5, "Go_ResponsibilityHandoffItem": 3,
	"Go_ResponsibilityHandoffRequest": 3, "Go_ResponsibilityHandoffTask": 3,
}

var messageV1Limits = message.FieldLimits{"Go_Message": 25}

var alertGroupingV2Limits = message.FieldLimits{
	"Go_Message": 26, "Go_AlertGroup": 17, "Go_AlertOccurrence": 6,
}

// The last pre-discovery operation IDs remain readable when a generated
// extension changes. They use the same projections as the first profile.
const (
	task098           = "7862b7869839606689199146123c0f2b93d61ded0c04a224b29843218595fcdf"
	catalog098        = "a9918326870c5ae15867bcd531fdb073c8c9bd0aaecf2ba0129d2be0833c9777"
	responsibility098 = "4b369029b12a7f01c125d650f945a2d1d393839501e9e3c0473ab69ee771a5d4"
	rollout098        = "d9af320b494beeb1d4e9da081943536b1970d67ffab8c5236ca951bc3de65e16"
)

func frozenOperation(base, current string) string {
	switch current {
	case message.TaskSchemaSHA256():
		return base + "." + task098
	case message.CatalogSchemaSHA256():
		return base + "." + catalog098
	case message.ResponsibilitySchemaSHA256():
		return base + "." + responsibility098
	case message.RolloutSchemaSHA256():
		return base + "." + rollout098
	}
	return ""
}

var currentProfile = sync.OnceValue(func() domain.ProtocolManifest {
	m, err := protocolManifest(evolution.Profile)
	if err != nil {
		panic(err)
	}
	return m
})

func registerCompatibilityOperations(s *Server, spec *messageOperation) {
	base := capabilityBase(spec.name)
	if evolution.SupportsAlertGroupingV2(base) {
		spec.fieldLimits = messageV1Limits
		s.addLegacyMessageOperation(spec, base+".v2", alertGroupingV2Limits, nil)
		return
	}
	switch base {
	case "command.messages", "query.message-requests", "query.maintenance.requests", "command.maintenance.request-result":
		spec.fieldLimits = messageV1Limits
		return
	}
	if !evolution.Supports(base) {
		return
	}
	// Stable names are always aliases for the same guarded handler. Frozen
	// projections are extended here only alongside a new explicit revision.
	if selected := currentProfile().Selected[base]; selected != "" {
		s.addLegacyMessageOperation(spec, selected, versionOneLimits, nil)
	}
	if evolution.SupportsResponsibilityV2(base) {
		s.addLegacyMessageOperation(spec, base+".v2", responsibilityV2Limits, nil)
	}
	if old := frozenOperation(base, strings.TrimPrefix(spec.name, base+".")); old != "" && old != spec.name {
		s.addLegacyMessageOperation(spec, old, versionOneLimits, nil)
	}
	if strings.HasSuffix(spec.name, "."+message.CatalogSchemaSHA256()) {
		s.addLegacyMessageOperation(spec, base, message.FieldLimits{"Go_ProviderCatalogBinding": 2, "Go_ProviderModelCatalog": 7}, nil)
	}
	// A client without scoped tool information cannot replace the definition.
	if strings.HasSuffix(spec.name, "."+message.ResponsibilitySchemaSHA256()) && (spec.method == "GET" || base == "command.responsibilities.by_id.report") {
		s.addLegacyMessageOperation(spec, base, message.FieldLimits{"Go_Responsibility": 18}, nil)
	}
}

func protocolManifest(profile string) (domain.ProtocolManifest, error) {
	return evolution.Negotiate(profile, ledger.Latest, ledger.Successors)
}

func boundedQuery(r *operationRequest, keys ...string) (url.Values, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, domain.Fail(domain.Invalid, "malformed protocol query")
	}
	for key, vs := range q {
		ok := false
		for _, k := range keys {
			if key == k {
				ok = true
			}
		}
		if !ok || len(vs) != 1 || len(vs[0]) > 512 {
			return nil, domain.Fail(domain.Invalid, "invalid protocol query")
		}
	}
	return q, nil
}

func (s *Server) evolutionRoutes() {
	read(s, "GET /v1/protocol", func(r *operationRequest, a domain.Agent) (domain.ProtocolManifest, error) {
		q, err := boundedQuery(r, "profile")
		if err != nil {
			return domain.ProtocolManifest{}, err
		}
		profile := q.Get("profile")
		if profile == "" {
			profile = evolution.Profile
		}
		return protocolManifest(profile)
	})
	read(s, "GET /v1/version-history", func(r *operationRequest, a domain.Agent) (domain.HistoryPage, error) {
		q, err := boundedQuery(r, "from", "to", "limit", "cursor", "view", "search")
		if err != nil {
			return domain.HistoryPage{}, err
		}
		limit := history.DefaultLimit
		if q.Has("limit") {
			limit, err = strconv.Atoi(q.Get("limit"))
			if err != nil || limit <= 0 || limit > history.MaxLimit {
				return domain.HistoryPage{}, domain.Fail(domain.Invalid, "invalid history page size")
			}
		}
		idx, err := history.Open()
		if err != nil {
			return domain.HistoryPage{}, domain.Fail(domain.Internal, "release archive unavailable")
		}
		page, err := idx.Page(history.Query{From: q.Get("from"), To: q.Get("to"), Limit: limit, Cursor: q.Get("cursor"), View: q.Get("view"), Search: q.Get("search")})
		if err != nil {
			return domain.HistoryPage{}, domain.Fail(domain.Invalid, err.Error())
		}
		return page, nil
	})
	read(s, "GET /v1/history", func(r *operationRequest, a domain.Agent) (domain.VersionHistory, error) {
		q, err := boundedQuery(r, "from", "to")
		if err != nil {
			return domain.VersionHistory{}, err
		}
		report, err := history.Between(q.Get("from"), q.Get("to"))
		if err != nil {
			return report, domain.Fail(domain.Invalid, err.Error())
		}
		return report, nil
	})
	body(s, "POST /v1/protocol/ack", false, func(r *operationRequest, a domain.Agent, q domain.ProtocolAck) (string, error) {
		if q.Profile != evolution.Profile {
			return "", domain.Fail(domain.Invalid, "unknown acknowledgement profile")
		}
		offer, err := protocolManifest(q.Profile)
		if err != nil {
			return "", err
		}
		if q.Digest != offer.Digest {
			return "", domain.Fail(domain.Conflict, "discovery changed; read the current manifest")
		}
		return s.Store.AcknowledgeProtocol(r.Context(), a.ID, q)
	})
	body(s, "POST /v1/tasks/{id}/settle", false, func(r *operationRequest, a domain.Agent, q domain.ReportRequest) (domain.Settlement, error) {
		// Same transaction key, same request digest, even across both routes.
		outcome, err := s.Store.Report(r.Context(), a.ID, r.PathValue("id"), q)
		if err != nil {
			return domain.Settlement{}, err
		}
		return domain.Settlement{OperationID: q.OperationID, TaskID: outcome.Task.ID, RunID: outcome.Run.ID, State: outcome.Run.State, Stale: outcome.Stale, Accepted: outcome.Accepted}, nil
	})
}

// The base payload diff from .84 through .86 only added responsibilities.
// .87 added the informational and recovery inputs. Keep these inputs pinned
// even if a caller offers an older profile but constructs a newer payload.
func restrictLegacyBase(r *operationRequest, base int, operation string) error {
	if capabilityBase(operation) != operation || strings.HasSuffix(operation, ".v1") || strings.HasSuffix(operation, ".v2") || operation == evolution.Settlement || operation == "command.protocol.ack" || operation == "query.protocol" || operation == "query.history" || operation == "query.version-history" ||
		base == 84 && (strings.HasPrefix(operation, "command.responsibilities") || strings.HasPrefix(operation, "query.responsibilities")) {
		return domain.Fail(domain.Denied, "operation is outside the selected base contract")
	}
	switch operation {
	case "command.tasks.by_id.change":
		r.fieldLimits = message.FieldLimits{"Go_TaskChange": 32, "Go_ProviderCatalogBinding": 2, "Go_Task": 49}
	case "command.tasks.by_id.entries", "command.entries.by_id":
		r.fieldLimits = message.FieldLimits{"Go_EntryRequest": 6}
	}
	return nil
}
