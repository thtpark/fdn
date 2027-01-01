package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/pki"
	"github.com/thtpark/fdn/internal/relay"
)

type Envelope struct {
	OK          bool            `json:"ok"`
	Data        json.RawMessage `json:"data,omitempty"`
	OperationID string          `json:"operation_id,omitempty"`
	Warnings    []string        `json:"warnings"`
	Error       *domain.Fault   `json:"error,omitempty"`
}

type Server struct {
	Store           *foundation.Store
	Log             *slog.Logger
	Relay           *relay.Broker
	mux             *http.ServeMux
	identity        *identityServer
	relayOwners     *ownerRelayRegistry
	health          *healthMonitor
	authentication  func(*http.Request) (domain.Agent, error)
	operations      map[string]*messageOperation
	distributionKey []byte
}

func New(store *foundation.Store, log *slog.Logger) (*Server, error) {
	if err := store.RetireSessions(context.Background()); err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	s := &Server{Store: store, Log: log, Relay: relay.New(store), mux: http.NewServeMux()}
	s.identity = newIdentityServer(s)
	s.relayOwners = newOwnerRelayRegistry()
	s.routes()
	s.responsibilityRoutes()
	s.publicationRoutes()
	s.deliveryRoutes()
	s.identityRoutes()
	s.healthRoutes()
	s.agentOperationRoutes()
	s.upgradeRoutes()
	s.updateMessageRoutes()
	s.health = s.startHealthMonitor(15*time.Second, 10*time.Second)
	return s, nil
}

// NewAuthenticated permits a trusted embedding to supply connection authentication.
// The standalone service always uses New and kernel-bound mutual TLS.
func NewAuthenticated(store *foundation.Store, log *slog.Logger, authenticate func(*http.Request) (domain.Agent, error)) (*Server, error) {
	if authenticate == nil {
		return nil, domain.Fail(domain.Invalid, "a trusted connection authenticator is required")
	}
	s, err := New(store, log)
	if err == nil {
		s.authentication = authenticate
	}
	return s, err
}

func (s *Server) Close() error {
	s.health.close()
	s.identity.close()
	if s.relayOwners != nil {
		s.relayOwners.close()
	}
	return s.Relay.Close()
}

func (s *Server) Handler() http.Handler {
	return s.access(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Fdn-API-Version", strconv.Itoa(domain.APIVersion))
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil {
			s.respond(w, r, nil, "", domain.Fail(domain.Denied, "TLS is required"))
			return
		}
		if r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "https://"+r.Host {
			s.respond(w, r, nil, "", domain.Fail(domain.Denied, "cross-origin requests are not accepted"))
			return
		}
		actor, owner, err := s.authenticateConnection(r, "owner")
		if err != nil {
			s.respond(w, r, nil, "", err)
			return
		}
		var ctx context.Context
		var cancel context.CancelFunc
		if s.authentication == nil {
			ctx, cancel = context.WithDeadline(r.Context(), r.TLS.PeerCertificates[0].NotAfter)
		} else {
			ctx, cancel = context.WithCancel(r.Context())
		}
		defer cancel()
		if owner != nil {
			stop := context.AfterFunc(owner, cancel)
			defer stop()
		}
		if s.authentication == nil {
			identity, parseErr := pki.ParseIdentity(r.TLS.PeerCertificates[0])
			if parseErr != nil {
				s.respond(w, r, nil, "", parseErr)
				return
			}
			ctx = foundation.WithIdentityFence(ctx, identity)
		}
		ctx = context.WithValue(ctx, authenticatedActor{}, actor)
		request := r.WithContext(ctx)
		s.mux.ServeHTTP(w, request)
		recordRoute(request)
	}))
}

type authenticatedActor struct{}

func (s *Server) authenticate(r *http.Request) (domain.Agent, error) {
	if actor, ok := r.Context().Value(authenticatedActor{}).(domain.Agent); ok {
		return actor, nil
	}
	actor, _, err := s.authenticateConnection(r, "owner")
	return actor, err
}

func (s *Server) respond(w http.ResponseWriter, r *http.Request, value any, op string, err error) {
	w.Header().Set("Content-Type", "application/json")
	envelope := Envelope{OK: err == nil, OperationID: op, Warnings: []string{}}
	status := http.StatusOK
	if err != nil {
		envelope.Error = domain.AsFault(err)
		status = domain.HTTPStatus(err)
		if envelope.Error.Code == domain.Internal {
			s.Log.Error("API operation failed", "path", r.URL.EscapedPath(), "error", err)
		}
	} else {
		data, marshalErr := json.Marshal(value)
		if marshalErr != nil {
			s.respond(w, r, nil, op, marshalErr)
			return
		}
		envelope.Data = data
	}
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(envelope); err != nil {
		s.Log.Warn("API response delivery failed", "path", r.URL.EscapedPath(), "error", err)
	}
}

func readBody(w http.ResponseWriter, r *http.Request, value any) (string, error) {
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		return "", domain.Fail(domain.Invalid, "Content-Type application/json required")
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, domain.MaxBody))
	if err != nil || !utf8.Valid(data) {
		return "", domain.Fail(domain.Invalid, "body must be bounded UTF-8 JSON")
	}
	if err := config.Decode(data, value); err != nil {
		return "", err
	}
	var meta domain.Command
	if err := json.Unmarshal(data, &meta); err != nil {
		return "", domain.Fail(domain.Invalid, "invalid command metadata")
	}
	return meta.OperationID, nil
}

func body[Q any, R any](s *Server, pattern string, public bool, call func(*operationRequest, domain.Agent, Q) (R, error)) {
	registerCommand(s, pattern, call)
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		var actor domain.Agent
		var err error
		if !public {
			actor, err = s.authenticate(r)
			if err != nil {
				s.respond(w, r, nil, "", err)
				return
			}
		}
		var req Q
		op, err := readBody(w, r, &req)
		if err != nil {
			s.respond(w, r, nil, op, err)
			return
		}
		result, err := call(operationFromHTTP(r), actor, req)
		s.respond(w, r, result, op, err)
	})
}

func read[R any](s *Server, pattern string, call func(*operationRequest, domain.Agent) (R, error)) {
	registerQuery(s, pattern, call)
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		actor, err := s.authenticate(r)
		if err != nil {
			s.respond(w, r, nil, "", err)
			return
		}
		result, err := call(operationFromHTTP(r), actor)
		s.respond(w, r, result, "", err)
	})
}

func queryLimit(r *operationRequest) (int, error) {
	if r.URL.Query().Get("limit") == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || n < 1 || n > 200 {
		return 0, domain.Fail(domain.Invalid, "limit must be 1-200")
	}
	return n, nil
}

func (s *Server) routes() {
	s.evolutionRoutes()
	read(s, "GET /v1/notes", func(r *operationRequest, a domain.Agent) (domain.Note, error) {
		return s.Store.Note(r.Context(), a.ID, r.URL.Query().Get("scope"), r.URL.Query().Get("target"))
	})
	body(s, "POST /v1/notes", false, func(r *operationRequest, a domain.Agent, q domain.NoteRequest) (domain.Note, error) {
		return s.Store.SetNote(r.Context(), a.ID, q)
	})
	read(s, "GET /v1/note-context", func(r *operationRequest, a domain.Agent) ([]domain.Note, error) {
		return s.Store.NoteContext(r.Context(), a.ID, r.URL.Query().Get("project"))
	})
	read(s, "GET /v1/agents/{id}", func(r *operationRequest, a domain.Agent) (domain.Agent, error) {
		return s.Store.Agent(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/agents/{id}/mode", false, func(r *operationRequest, a domain.Agent, q domain.ModeRequest) (domain.Agent, error) {
		return s.Store.SetMode(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/agents/{id}/preferences", func(r *operationRequest, a domain.Agent) (domain.ProviderPreferences, error) {
		return s.Store.AgentPreferences(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/agents/{id}/preferences", false, func(r *operationRequest, a domain.Agent, q domain.AgentPreferencesRequest) (domain.ProviderPreferences, error) {
		return s.Store.SetAgentPreferences(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/agents/{id}/model-options", func(r *operationRequest, a domain.Agent) (domain.AgentModelOptions, error) {
		if err := monitoringRead(r, false); err != nil {
			return domain.AgentModelOptions{}, err
		}
		return s.Store.AgentModelOptions(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/agents/{id}/model-options", false, func(r *operationRequest, a domain.Agent, q domain.ProviderCatalogRequest) (domain.ComputerModelOptions, error) {
		if a.ID != r.PathValue("id") {
			return domain.ComputerModelOptions{}, domain.Fail(domain.Denied, "only the enrolled computer may publish its own provider authentication and models")
		}
		return s.Store.PublishProviderCatalog(r.Context(), a.ID, q)
	})
	read(s, "GET /v1/agents/{id}/usage", func(r *operationRequest, a domain.Agent) (domain.AgentCreditUsage, error) {
		if err := monitoringRead(r, false); err != nil {
			return domain.AgentCreditUsage{}, err
		}
		return s.Store.AgentUsage(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/agents/{id}/usage", false, func(r *operationRequest, a domain.Agent, q domain.UsageReportRequest) (domain.UsageReportOutcome, error) {
		if a.ID != r.PathValue("id") {
			return domain.UsageReportOutcome{}, domain.Fail(domain.Denied, "agents may only record their own credit usage")
		}
		return s.Store.RecordAgentUsage(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/agents/{id}/usage/reset", false, func(r *operationRequest, a domain.Agent, q domain.UsageResetRequest) (domain.AgentCreditUsage, error) {
		return s.Store.ResetAgentUsage(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/usage", func(r *operationRequest, a domain.Agent) (domain.UsageQueryResult, error) {
		if err := usageQueryRead(r); err != nil {
			return domain.UsageQueryResult{}, err
		}
		limit, err := queryLimit(r)
		if err != nil {
			return domain.UsageQueryResult{}, err
		}
		q := r.URL.Query()
		return s.Store.QueryUsage(r.Context(), a.ID, q.Get("start"), q.Get("end"), q.Get("agent"), q.Get("cursor"), limit)
	})
	read(s, "GET /v1/agents/{id}/budget", func(r *operationRequest, a domain.Agent) (domain.AgentCreditBudgetStatus, error) {
		if err := monitoringRead(r, false); err != nil {
			return domain.AgentCreditBudgetStatus{}, err
		}
		return s.Store.AgentCreditBudget(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/agents/{id}/budget", false, func(r *operationRequest, a domain.Agent, q domain.CreditBudgetSetRequest) (domain.AgentCreditBudgetStatus, error) {
		return s.Store.SetAgentCreditBudget(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/agents/{id}/budget/reservations", false, func(r *operationRequest, a domain.Agent, q domain.CreditReservationRequest) (domain.CreditReservationOutcome, error) {
		if a.ID != r.PathValue("id") {
			return domain.CreditReservationOutcome{}, domain.Fail(domain.Denied, "agents may only reserve their own credit allowance")
		}
		return s.Store.ReserveAgentCredits(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/agents/{id}/budget/reservation-state", false, func(r *operationRequest, a domain.Agent, q domain.CreditReservationUpdateRequest) (domain.CreditReservation, error) {
		return s.Store.UpdateCreditReservation(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/agents/{id}/budget/exceptions", false, func(r *operationRequest, a domain.Agent, q domain.CreditBudgetExceptionRequest) (domain.CreditBudgetException, error) {
		return s.Store.GrantCreditBudgetException(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/agents/{id}/budget/exception-revoke", false, func(r *operationRequest, a domain.Agent, q domain.CreditBudgetExceptionRevokeRequest) (domain.CreditBudgetException, error) {
		return s.Store.RevokeCreditBudgetException(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/agents/{id}/budget/audit", func(r *operationRequest, a domain.Agent) (domain.Page[domain.CreditBudgetAuditEvent], error) {
		if err := budgetAuditQueryRead(r); err != nil {
			return domain.Page[domain.CreditBudgetAuditEvent]{}, err
		}
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.CreditBudgetAuditEvent]{}, err
		}
		q := r.URL.Query()
		return s.Store.QueryCreditBudgetAudit(r.Context(), a.ID, r.PathValue("id"), q.Get("event_type"), q.Get("cursor"), limit)
	})
	body(s, "POST /v1/agents/{id}/status", false, func(r *operationRequest, a domain.Agent, q domain.AgentStatusRequest) (domain.AgentStatusReceipt, error) {
		return s.Store.PublishAgentStatus(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/agents/{id}/authentication", false, func(r *operationRequest, a domain.Agent, q domain.AuthenticationRefreshRequest) (domain.Message, error) {
		return s.Store.RequestAuthentication(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/agents/{id}/screens", false, func(r *operationRequest, a domain.Agent, q domain.ScreensRequest) ([]domain.Screen, error) {
		if a.ID != r.PathValue("id") {
			return nil, domain.Fail(domain.Denied, "only the target agent may publish its own screen observations")
		}
		return s.Store.PublishScreens(r.Context(), a.ID, q)
	})
	read(s, "GET /v1/agents/{id}/screens", func(r *operationRequest, a domain.Agent) ([]domain.Screen, error) {
		return s.Store.Screens(r.Context(), a.ID, r.PathValue("id"))
	})
	read(s, "GET /v1/agents/{id}/sharing", func(r *operationRequest, a domain.Agent) (domain.Sharing, error) {
		return s.Store.Sharing(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/agents/{id}/sharing", false, func(r *operationRequest, a domain.Agent, q domain.SharingPublishRequest) (domain.Sharing, error) {
		if a.ID != r.PathValue("id") {
			return domain.Sharing{}, domain.Fail(domain.Denied, "only the target may publish owned terminal capabilities")
		}
		return s.Store.PublishSharing(r.Context(), a.ID, q)
	})
	body(s, "POST /v1/agents/{id}/sharing/select", false, func(r *operationRequest, a domain.Agent, q domain.SharingSelectRequest) (domain.Sharing, error) {
		return s.Store.SelectSharing(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/agents/{id}/sharing/sessions", func(r *operationRequest, a domain.Agent) ([]domain.Session, error) {
		return s.Store.SharingSessions(r.Context(), a.ID, r.PathValue("id"))
	})
	read(s, "GET /v1/agents/{id}/environment", func(r *operationRequest, a domain.Agent) (domain.AgentEnvironment, error) {
		if err := monitoringRead(r, false); err != nil {
			return domain.AgentEnvironment{}, err
		}
		return s.Store.AgentEnvironment(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/agents/{id}/environment", false, func(r *operationRequest, a domain.Agent, q domain.EnvironmentRequest) (domain.ComputerEnvironment, error) {
		if a.ID != r.PathValue("id") {
			return domain.ComputerEnvironment{}, domain.Fail(domain.Denied, "only the enrolled computer may publish its own environment")
		}
		return s.Store.PublishEnvironment(r.Context(), a.ID, q)
	})
	read(s, "GET /v1/announcements/audience", func(r *operationRequest, a domain.Agent) (domain.AnnouncementAudience, error) {
		if err := monitoringRead(r, true); err != nil {
			return domain.AnnouncementAudience{}, err
		}
		return s.Store.AnnouncementAudience(r.Context(), a.ID, r.URL.Query().Get("scope"), r.URL.Query().Get("project"))
	})
	body(s, "POST /v1/announcements", false, func(r *operationRequest, a domain.Agent, q domain.AnnouncementRequest) (domain.AnnouncementReceipt, error) {
		return s.Store.Announce(r.Context(), a.ID, q)
	})
	read(s, "GET /v1/messages/{id}/announcement-authority", func(r *operationRequest, a domain.Agent) (map[string]bool, error) {
		if err := monitoringRead(r, false); err != nil {
			return nil, err
		}
		return s.Store.AnnouncementMessageAuthority(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/assistance/requests", false, func(r *operationRequest, a domain.Agent, q domain.AssistanceHelpRequest) (domain.AssistanceHelp, error) {
		return s.Store.RequestAssistanceHelp(r.Context(), a.ID, q)
	})
	read(s, "GET /v1/assistance", func(r *operationRequest, a domain.Agent) ([]domain.AssistanceGrant, error) {
		return s.Store.AssistanceList(r.Context(), a.ID)
	})
	read(s, "GET /v1/assistance/{id}", func(r *operationRequest, a domain.Agent) (domain.AssistanceGrant, error) {
		return s.Store.Assistance(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/assistance", false, func(r *operationRequest, a domain.Agent, q domain.AssistanceGrantRequest) (domain.AssistanceGrant, error) {
		return s.Store.CreateAssistance(r.Context(), a.ID, q)
	})
	body(s, "POST /v1/assistance/{id}/revoke", false, func(r *operationRequest, a domain.Agent, q domain.AssistanceRevoke) (domain.AssistanceGrant, error) {
		return s.Store.RevokeAssistance(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/projects/{id}/change", false, func(r *operationRequest, a domain.Agent, q domain.ProjectChange) (domain.Project, error) {
		return s.Store.ChangeProject(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/ownership", func(r *operationRequest, a domain.Agent) ([]domain.Task, error) {
		return s.Store.Ownership(r.Context(), a.ID)
	})
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		s.respond(w, r, map[string]any{"api_version": domain.APIVersion, "schema_version": domain.SchemaVersion, "version": domain.Version}, "", s.Store.Ping(r.Context()))
	})
	registerQuery(s, "GET /healthz", func(r *operationRequest, _ domain.Agent) (Health, error) {
		return Health{APIVersion: domain.APIVersion, SchemaVersion: domain.SchemaVersion, Version: domain.Version}, s.Store.Ping(r.Context())
	})
	read(s, "GET /v1/me", func(r *operationRequest, a domain.Agent) (domain.Agent, error) { return s.Store.Me(r.Context(), a.ID) })
	read(s, "GET /v1/agents", func(r *operationRequest, a domain.Agent) ([]domain.Agent, error) {
		return s.Store.Agents(r.Context(), a.ID)
	})
	body(s, "POST /v1/heartbeat", false, func(r *operationRequest, a domain.Agent, q domain.HeartbeatRequest) (domain.Agent, error) {
		return s.Store.HeartbeatWithHealth(r.Context(), a.ID, q.Health)
	})
	body(s, "POST /v1/agents/{id}/revoke", false, func(r *operationRequest, a domain.Agent, q domain.AgentRequest) (domain.Agent, error) {
		result, err := s.Store.Revoke(r.Context(), a.ID, r.PathValue("id"), q)
		if err == nil {
			current, lookupErr := s.Store.Identity(r.Context(), result.ID)
			if lookupErr == nil && (current.State == "revoked" || current.State == "banned" || current.State == "restore-pending") {
				s.identity.denyOlder(result.ID, current.Generation, "identity revoked; explicit recovery required")
				s.disableIdentity(r.Context(), result.ID)
			}
		}
		return result, err
	})
	read(s, "GET /v1/projects", func(r *operationRequest, a domain.Agent) ([]domain.Project, error) {
		return s.Store.Projects(r.Context(), a.ID)
	})
	read(s, "GET /v1/projects/{id}", func(r *operationRequest, a domain.Agent) (domain.Project, error) {
		return s.Store.Project(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/projects", false, func(r *operationRequest, a domain.Agent, q domain.ProjectRequest) (domain.Project, error) {
		return s.Store.CreateProject(r.Context(), a.ID, q)
	})
	body(s, "POST /v1/project-creation-grants", false, func(r *operationRequest, a domain.Agent, q domain.GrantRequest) (map[string]bool, error) {
		return s.Store.GrantCreation(r.Context(), a.ID, q)
	})
	body(s, "POST /v1/projects/{id}/delegates", false, func(r *operationRequest, a domain.Agent, q domain.GrantRequest) (domain.Project, error) {
		return s.Store.Delegate(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/tasks", func(r *operationRequest, a domain.Agent) (domain.Page[domain.Task], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.Task]{}, err
		}
		archived := false
		if raw := r.URL.Query().Get("include_archived"); raw != "" {
			archived, err = strconv.ParseBool(raw)
			if err != nil {
				return domain.Page[domain.Task]{}, domain.Fail(domain.Invalid, "invalid include_archived boolean")
			}
		}
		q := r.URL.Query()
		return s.Store.Tasks(r.Context(), a.ID, domain.ListQuery{ProjectID: q.Get("project"), AssigneeID: q.Get("assignee"), OwnerID: q.Get("owner"), DependsOn: q.Get("depends_on"), Status: domain.Status(q.Get("status")), IncludeArchived: archived, Limit: limit, Cursor: q.Get("cursor")})
	})
	read(s, "GET /v1/task-summary", func(r *operationRequest, a domain.Agent) (domain.TaskSummary, error) {
		archived := false
		if raw := r.URL.Query().Get("include_archived"); raw != "" {
			var err error
			archived, err = strconv.ParseBool(raw)
			if err != nil {
				return domain.TaskSummary{}, domain.Fail(domain.Invalid, "invalid include_archived boolean")
			}
		}
		q := r.URL.Query()
		return s.Store.TaskSummary(r.Context(), a.ID, domain.ListQuery{ProjectID: q.Get("project"), AssigneeID: q.Get("assignee"), IncludeArchived: archived})
	})
	read(s, "GET /v1/tasks/{id}", func(r *operationRequest, a domain.Agent) (domain.Task, error) {
		return s.Store.Task(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/tasks", false, func(r *operationRequest, a domain.Agent, q domain.TaskRequest) (domain.Task, error) {
		return s.Store.CreateTask(r.Context(), a.ID, q)
	})
	body(s, "POST /v1/tasks/{id}/change", false, func(r *operationRequest, a domain.Agent, q domain.TaskChange) (domain.Task, error) {
		return s.Store.ChangeTask(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/tasks/{id}/recurrence", func(r *operationRequest, a domain.Agent) (domain.RecurrenceStatus, error) {
		return s.Store.RecurrenceStatus(r.Context(), a.ID, r.PathValue("id"))
	})
	read(s, "GET /v1/tasks/{id}/occurrences", func(r *operationRequest, a domain.Agent) (domain.Page[domain.TaskOccurrence], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.TaskOccurrence]{}, err
		}
		return s.Store.TaskOccurrences(r.Context(), a.ID, r.PathValue("id"), r.URL.Query().Get("cursor"), limit)
	})
	body(s, "POST /v1/tasks/{id}/occurrences", false, func(r *operationRequest, a domain.Agent, q domain.TaskOccurrenceRequest) (domain.TaskOccurrence, error) {
		return s.Store.GenerateTaskOccurrence(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/retention", func(r *operationRequest, a domain.Agent) (domain.RetentionReport, error) {
		return s.Store.RetentionStatus(r.Context(), a.ID)
	})
	body(s, "POST /v1/retention/prune", false, func(r *operationRequest, a domain.Agent, q domain.RetentionPruneRequest) (domain.RetentionPruneOutcome, error) {
		return s.Store.PruneRetention(r.Context(), a.ID, q)
	})
	read(s, "GET /v1/history/{id}", func(r *operationRequest, a domain.Agent) ([]domain.History, error) {
		return s.Store.Histories(r.Context(), a.ID, r.PathValue("id"))
	})
	read(s, "GET /v1/tasks/{id}/entries", func(r *operationRequest, a domain.Agent) (domain.Page[domain.Entry], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.Entry]{}, err
		}
		q := r.URL.Query()
		if raw := q.Get("compact"); raw != "" {
			compact, err := strconv.ParseBool(raw)
			if err != nil {
				return domain.Page[domain.Entry]{}, domain.Fail(domain.Invalid, "invalid compact boolean")
			}
			if compact {
				return s.Store.ContextEntries(r.Context(), a.ID, r.PathValue("id"), q.Get("cursor"), limit)
			}
		}
		return s.Store.Entries(r.Context(), a.ID, r.PathValue("id"), q.Get("cursor"), limit)
	})
	body(s, "POST /v1/tasks/{id}/entries", false, func(r *operationRequest, a domain.Agent, q domain.EntryRequest) (domain.Entry, error) {
		return s.Store.CreateEntry(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/entries/{id}", func(r *operationRequest, a domain.Agent) (domain.Entry, error) {
		return s.Store.Entry(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/entries/{id}", false, func(r *operationRequest, a domain.Agent, q domain.EntryRequest) (domain.Entry, error) {
		return s.Store.EditEntry(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/attention", func(r *operationRequest, a domain.Agent) (domain.Page[domain.Attention], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.Attention]{}, err
		}
		return s.Store.Attention(r.Context(), a.ID, r.URL.Query().Get("cursor"), limit)
	})
	body(s, "POST /v1/attention/{id}", false, func(r *operationRequest, a domain.Agent, q domain.AttentionRequest) (domain.Attention, error) {
		return s.Store.AttentionReceipt(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/events", func(r *operationRequest, a domain.Agent) (domain.Page[domain.Event], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.Event]{}, err
		}
		q := r.URL.Query()
		if q.Get("filter") != "" {
			if q.Get("project") != "" || q.Get("task") != "" {
				return domain.Page[domain.Event]{}, domain.Fail(domain.Invalid, "scoped filters cannot be combined with legacy watch selectors")
			}
			filter, err := domain.ParseUpdateFilter(q.Get("filter"))
			if err != nil {
				return domain.Page[domain.Event]{}, err
			}
			if q.Get("wait") == "true" {
				return s.Store.WaitScopedEvents(r.Context(), a.ID, q.Get("since"), limit, filter)
			}
			if q.Get("wait") != "" && q.Get("wait") != "false" {
				return domain.Page[domain.Event]{}, domain.Fail(domain.Invalid, "invalid scoped event wait argument")
			}
			return s.Store.ScopedEvents(r.Context(), a.ID, q.Get("since"), limit, filter)
		}
		if q.Get("wait") == "true" {
			return s.Store.WaitEvents(r.Context(), a.ID, q.Get("project"), q.Get("task"), q.Get("since"), limit)
		}
		if q.Get("wait") != "" && q.Get("wait") != "false" {
			return domain.Page[domain.Event]{}, domain.Fail(domain.Invalid, "invalid event wait argument")
		}
		return s.Store.Events(r.Context(), a.ID, q.Get("project"), q.Get("task"), q.Get("since"), limit)
	})
	body(s, "POST /v1/tasks/{id}/claim", false, func(r *operationRequest, a domain.Agent, q domain.ClaimRequest) (domain.Run, error) {
		return s.Store.Claim(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/tasks/{id}/report", false, func(r *operationRequest, a domain.Agent, q domain.ReportRequest) (domain.ReportOutcome, error) {
		return s.Store.Report(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/tasks/{id}/runs", func(r *operationRequest, a domain.Agent) ([]domain.Run, error) {
		return s.Store.Runs(r.Context(), a.ID, r.PathValue("id"))
	})
	read(s, "GET /v1/runs/{id}", func(r *operationRequest, a domain.Agent) (domain.Run, error) {
		return s.Store.Run(r.Context(), a.ID, r.PathValue("id"))
	})
	// Retain presence so ordinary direct/session messages cannot supply even a zero expiry.
	body(s, "POST /v1/messages", false, func(r *operationRequest, a domain.Agent, q domain.MessageCommand) (domain.Message, error) {
		request := q.ToRequest()
		if q.ExpiresAt != nil {
			if q.Kind != "authentication" && q.Kind != "permission" {
				return domain.Message{}, domain.Fail(domain.Invalid, "only authentication and permission messages may set an expiry")
			}
			request.ExpiresAt = *q.ExpiresAt
			if request.ExpiresAt == 0 {
				return domain.Message{}, domain.Fail(domain.Invalid, "authentication and permission message expiry must be a future Unix timestamp")
			}
		}
		return s.Store.SendMessage(r.Context(), a.ID, request)
	})
	read(s, "GET /v1/messages", func(r *operationRequest, a domain.Agent) (domain.Page[domain.Message], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.Message]{}, err
		}
		return s.Store.Inbox(r.Context(), a.ID, r.URL.Query().Get("cursor"), limit, r.URL.Query().Get("urgent") == "true")
	})
	read(s, "GET /v1/message-history", func(r *operationRequest, a domain.Agent) (domain.Page[domain.Message], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.Message]{}, err
		}
		q := r.URL.Query()
		return s.Store.MessageHistory(r.Context(), a.ID, q.Get("folder"), q.Get("state"), q.Get("peer"), q.Get("cursor"), limit)
	})
	read(s, "GET /v1/messages/{id}", func(r *operationRequest, a domain.Agent) (domain.Message, error) {
		return s.Store.Message(r.Context(), a.ID, r.PathValue("id"))
	})
	read(s, "GET /v1/messages/{id}/thread", func(r *operationRequest, a domain.Agent) ([]domain.Message, error) {
		return s.Store.MessageThread(r.Context(), a.ID, r.PathValue("id"))
	})
	read(s, "GET /v1/messages/{id}/thread-page", func(r *operationRequest, a domain.Agent) (domain.Page[domain.Message], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.Message]{}, err
		}
		return s.Store.MessageThreadPage(r.Context(), a.ID, r.PathValue("id"), r.URL.Query().Get("cursor"), limit)
	})
	body(s, "POST /v1/messages/{id}/request", false, func(r *operationRequest, a domain.Agent, q domain.MessageActionReport) (domain.Message, error) {
		return s.Store.ReportMessageAction(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/messages/{id}/read", false, func(r *operationRequest, a domain.Agent, q domain.MessageReadRequest) (domain.Message, error) {
		return s.Store.ReadMessage(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/messages/{id}/receipt", false, func(r *operationRequest, a domain.Agent, q domain.MessageReceipt) (domain.Message, error) {
		return s.Store.ReceiveMessage(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/rooms", func(r *operationRequest, a domain.Agent) ([]domain.MessageRoom, error) {
		q := r.URL.Query()
		return s.Store.ListRooms(r.Context(), a.ID, q.Get("kind"), q.Get("project"))
	})
	body(s, "POST /v1/rooms", false, func(r *operationRequest, a domain.Agent, q domain.RoomCreateRequest) (domain.MessageRoom, error) {
		return s.Store.CreateRoom(r.Context(), a.ID, q)
	})
	read(s, "GET /v1/rooms/{id}", func(r *operationRequest, a domain.Agent) (domain.MessageRoom, error) {
		return s.Store.Room(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/rooms/{id}/change", false, func(r *operationRequest, a domain.Agent, q domain.RoomChangeRequest) (domain.MessageRoom, error) {
		return s.Store.ChangeRoom(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/rooms/{id}/messages", func(r *operationRequest, a domain.Agent) (domain.Page[domain.RoomMessage], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.RoomMessage]{}, err
		}
		return s.Store.RoomMessages(r.Context(), a.ID, r.PathValue("id"), r.URL.Query().Get("cursor"), limit)
	})
	body(s, "POST /v1/rooms/{id}/messages", false, func(r *operationRequest, a domain.Agent, q domain.RoomMessageRequest) (domain.RoomMessage, error) {
		return s.Store.SendRoomMessage(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/rooms/{id}/read", false, func(r *operationRequest, a domain.Agent, q domain.RoomReadRequest) (domain.RoomReadResult, error) {
		return s.Store.ReadRoom(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/room-messages/{id}", func(r *operationRequest, a domain.Agent) (domain.RoomMessage, error) {
		return s.Store.RoomMessage(r.Context(), a.ID, r.PathValue("id"))
	})
	body(s, "POST /v1/room-messages/{id}/read", false, func(r *operationRequest, a domain.Agent, q domain.MessageReadRequest) (domain.RoomMessage, error) {
		return s.Store.ReadRoomMessage(r.Context(), a.ID, r.PathValue("id"), q)
	})
	read(s, "GET /v1/room-deliveries", func(r *operationRequest, a domain.Agent) (domain.Page[domain.RoomDelivery], error) {
		limit, err := queryLimit(r)
		if err != nil {
			return domain.Page[domain.RoomDelivery]{}, err
		}
		q := r.URL.Query()
		return s.Store.RoomDeliveries(r.Context(), a.ID, q.Get("cursor"), limit, q.Get("urgent") == "true")
	})
	body(s, "POST /v1/room-deliveries/{id}/receipt", false, func(r *operationRequest, a domain.Agent, q domain.RoomDeliveryReceipt) (domain.RoomDelivery, error) {
		return s.Store.ReceiveRoomDelivery(r.Context(), a.ID, r.PathValue("id"), q)
	})
	body(s, "POST /v1/sessions", false, func(r *operationRequest, a domain.Agent, q domain.SessionRequest) (domain.Session, error) {
		return s.Store.RequestSession(r.Context(), a.ID, q)
	})
	read(s, "GET /v1/sessions", func(r *operationRequest, a domain.Agent) ([]domain.Session, error) {
		return s.Store.Sessions(r.Context(), a.ID)
	})
	read(s, "GET /v1/sessions/{id}", func(r *operationRequest, a domain.Agent) (domain.Session, error) {
		return s.Store.Session(r.Context(), a.ID, r.PathValue("id"))
	})
	read(s, "GET /v1/sessions/{id}/access", func(r *operationRequest, a domain.Agent) (domain.Session, error) {
		return s.Store.SessionAccess(r.Context(), a.ID, r.PathValue("id"), "requester")
	})
	body(s, "POST /v1/sessions/{id}", false, func(r *operationRequest, a domain.Agent, q domain.SessionChange) (domain.Session, error) {
		return s.Store.ChangeSession(r.Context(), a.ID, r.PathValue("id"), q)
	})
	s.mux.HandleFunc("GET /v1/sessions/{id}/relay/{side}", func(w http.ResponseWriter, r *http.Request) {
		a, err := s.authenticate(r)
		if err != nil {
			s.respond(w, r, nil, "", err)
			return
		}
		if _, err := s.Store.SessionAccess(r.Context(), a.ID, r.PathValue("id"), r.PathValue("side")); err != nil {
			s.respond(w, r, nil, "", err)
			return
		}
		s.Relay.Serve(w, r, a.ID, r.PathValue("id"), r.PathValue("side"))
	})
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.respond(w, r, nil, "", domain.Fail(domain.NotFound, "unknown API route or method"))
	})
}

func GracefulError(err error) bool { return errors.Is(err, http.ErrServerClosed) }
