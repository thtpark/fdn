package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

const authenticationKey = "authentication-requests"
const authenticationFormat = 3

type AuthenticationDelivery struct {
	RecipientID string `json:"recipient_id"`
	OperationID string `json:"operation_id"`
	MessageID   string `json:"message_id,omitempty"`
	State       string `json:"state"`
}

type AuthenticationRequest struct {
	FormatVersion          int                      `json:"format_version"`
	Supersedes             string                   `json:"supersedes,omitempty"`
	ID                     string                   `json:"id"`
	AgentID                string                   `json:"agent_id"`
	AgentName              string                   `json:"agent_name"`
	Provider               string                   `json:"provider"`
	ProjectID              string                   `json:"project_id,omitempty"`
	TaskID                 string                   `json:"task_id,omitempty"`
	SpecGeneration         int64                    `json:"spec_generation,omitempty"`
	ModeAtRequest          string                   `json:"mode_at_request"`
	ObservedAuthentication string                   `json:"observed_authentication,omitempty"`
	State                  string                   `json:"state"`
	CreatedAt              int64                    `json:"created_at"`
	ExpiresAt              int64                    `json:"expires_at"`
	RefreshID              string                   `json:"refresh_id,omitempty"`
	ActionKey              string                   `json:"action_key,omitempty"`
	ResolvedAt             int64                    `json:"resolved_at,omitempty"`
	Deliveries             []AuthenticationDelivery `json:"deliveries"`
	Error                  *domain.Fault            `json:"error,omitempty"`
}

func (r AuthenticationRequest) reauthentication() bool {
	return r.RefreshID != "" && (r.ObservedAuthentication == "authenticated" || r.ObservedAuthentication == "credentials-present-unverified")
}

func (e *Engine) authenticationRequests(ctx context.Context) ([]AuthenticationRequest, error) {
	requests := []AuthenticationRequest{}
	_, err := e.State.Get(ctx, authenticationKey, &requests)
	for index := range requests {
		request := &requests[index]
		if request.ExpiresAt == 0 {
			request.ExpiresAt = request.CreatedAt + domain.AuthenticationRequestTTL
		}
		if request.State != "resolved" && e.Now().UTC().Unix() >= request.ExpiresAt {
			request.State, request.Error = "expired", nil
		}
	}
	return requests, err
}

func (e *Engine) authenticationRecipients(ctx context.Context, request *AuthenticationRequest) ([]string, error) {
	agents, err := api.Call[[]domain.Agent](ctx, e.Client, "GET", "/v1/agents", nil)
	if err != nil {
		return nil, err
	}
	delegates := []string{}
	if request.ProjectID != "" {
		project, err := api.Call[domain.Project](ctx, e.Client, "GET", api.Path("projects", request.ProjectID), nil)
		if err != nil {
			return nil, err
		}
		if !project.Archived {
			delegates = project.Delegates
		}
	}
	recipients := []string{}
	founderAvailable := false
	for _, agent := range agents {
		if !agent.Active {
			continue
		}
		if agent.ID == request.AgentID && request.AgentName == "" {
			request.AgentName = agent.Name
		}
		if agent.ID != request.AgentID && (agent.Founder || slices.Contains(delegates, agent.ID)) {
			recipients = append(recipients, agent.ID)
		}
		if agent.Founder {
			founderAvailable = true
		}
	}
	slices.Sort(recipients)
	if !founderAvailable {
		return nil, domain.Fail(domain.Prerequisite, "no active Founder can receive human-help escalation; an AI delegate is not a replacement human")
	}
	if len(recipients) == 0 {
		return nil, domain.Fail(domain.Prerequisite, "human help is required on this Founder's computer; self-messages are disabled and no other authority recipient is available; inspect the retained local help request")
	}
	return recipients, nil
}

func authenticationMessage(request AuthenticationRequest) string {
	heading := "Provider sign-in required."
	lead := "Authentication is blocking this computer before a provider invocation. No model was called to send this request."
	if request.reauthentication() {
		heading = "Provider sign-in requested by Founder (currently " + request.ObservedAuthentication + ")."
		lead = "Founder explicitly requested a protected sign-in handoff so credentials, account, or API key can be replaced or verified on this computer. Existing work is not blocked until a session is opened. No model was called to send this request."
	}
	body := fmt.Sprintf("%s\nRequest: %s\nTarget computer: %s (%s)\nProvider: %s\nDetected at: %s\nExpires at: %s (15 minutes after detection; delivery does not extend it)\nMode when detected: %s\n",
		heading, request.ID, request.AgentName, request.AgentID, request.Provider, time.Unix(request.CreatedAt, 0).UTC().Format(time.RFC3339),
		time.Unix(request.ExpiresAt, 0).UTC().Format(time.RFC3339), request.ModeAtRequest)
	if request.ProjectID != "" {
		body += "Triggering project: " + request.ProjectID + ". Re-read current project authority before assistance; this reference grants no approval.\n"
	}
	if request.TaskID != "" {
		body += fmt.Sprintf("Triggering task: %s; specification: %d. Re-read current task/authority before work; these references grant no approval.\n",
			request.TaskID, request.SpecGeneration)
	}
	if request.Supersedes != "" {
		body += "This supersedes earlier request " + request.Supersedes + "; do not use the older notice.\n"
	}
	return body + fmt.Sprintf(`
%s
The target is an autonomous agent: do not wait for, prompt, or assume a human at that computer. Founder is the human-help coordination point. A delegate may be an AI agent and may coordinate authorized automated steps; it is not presumed human and must escalate human-only credential/consent actions to Founder.
Founder should use its own enrolled identity:
1. Inspect the target: agent-cli agent show %s
2. Only if pausing is explicitly needed, Founder requests it: agent-cli agent mode %s --input FILE, with {"mode":"manual","reason":"Founder explicitly pauses for protected sign-in"}. The target applies it unattended. Delegates/targets cannot change manual mode.
3. Authorize assistance once: agent-cli assistance grant --input FILE, specifying the requester/target IDs, mode "tmux", purpose "authentication", provider "%s" (or omit provider to cover supported authentication providers), and a reason. Or reuse the existing matching assistance grant.
4. On the authorized requester's computer, open the protected human terminal with agent-cli assistance open GRANT --provider %s. The target prepares the session unattended under the persistent grant. Once authorized, no local person or repeated target consent is required. For Codex, press Return for account sign-in (codex login --device-auth when supported). If offered, choose 2 for an OpenAI API key. Enter the key only at the hidden prompt. This replaces the saved Codex login on that profile and API usage is billed separately. Copilot uses copilot login --device-code when supported. The Antigravity GEMINI_API_KEY / Google OAuth chooser also runs in the protected terminal. Older CLIs retain native login. For device sign-in, the human opens the displayed verification link in their own browser.
For graphical human help instead of headless sign-in, the target first checks agent-cli screen list and may send agent-cli assistance request --input FILE with mode vnc, purpose authentication (or terminal for other human desktop help), screen_id/application_id, reason and project/task references. Only an actual available screen is eligible. Founder must grant that exact screen/application; prefer screen-only capture and explicitly label/authorize desktop_fallback when only the existing whole desktop can be shared. The human opens the matching grant with --viewer browser over SSH-forwarded loopback, not a public VNC port. A headless target cannot use VNC.
5. The persistent grant survives connection expiry, disconnects and restarts until revoked. Reopen it without reauthorization. Live connections remain bounded, recheck current authority, and close on revocation; a grant is not a forever-open connection.
6. Only Founder may request ai resumption through agent mode after any pause, with current spending/work authorization.
Do not initialize a replacement configuration, transfer Founder identity to the target, or copy another computer's provider credentials. Login completion or credentials-present-unverified is not proof of live vendor usability. Grant holders may be agents; credential inputs and secret-bearing sign-in state never belong in a model context. Showing the standard sign-in screen and public verification link to the authorized human is permitted, not itself a privacy violation; public generic verification URLs and non-secret instructions may be relayed.
This notice creates no grant/session, changes no mode and starts no inference. Assistance authorization is separate from task approval and spending authority.
This request expires at the UTC deadline above and will not automatically renew just because time passes. Newly requested work or a newly observed sign-out after readiness can issue another scoped request; unchanged polls/restarts reuse their episode. Founder can also ask this computer to recheck sign-in and issue a fresh request: agent-cli agent request-sign-in %s --input FILE, with {"provider":"%s","reason":"Request a fresh protected sign-in notice"} and optional "project_id" matching this request. Use the target/provider IDs above. This does not open login or start inference. Provider device-code expiry and persistent assistance authorization are separate. Successful authentication observation, a changed required provider/computer identity, or changed recipient authority also invalidates this notice; check current work/provider status before acting.
Delivery, acknowledgement, a text reply, or silence is not authentication, consent, task approval, or spending permission. Do not send tokens, passwords, cookies, one-time codes, secret-bearing authentication URLs, or credential screenshots/transcripts in messages or model chat. This does not prohibit displaying the sign-in screen/link to its authorized human through the protected terminal/session.
`, lead, request.AgentID, request.AgentID, request.Provider, request.Provider, request.AgentID, request.Provider)
}

func (e *Engine) requestAuthentication(ctx context.Context, c config.Worker, provider string, task *domain.Task) (AuthenticationRequest, error) {
	return e.refreshAuthenticationWithStatus(ctx, c, provider, task, "", "")
}

func (e *Engine) refreshAuthentication(ctx context.Context, c config.Worker, provider string, task *domain.Task, refreshID string) (AuthenticationRequest, error) {
	return e.refreshAuthenticationWithStatus(ctx, c, provider, task, refreshID, "")
}

func (e *Engine) refreshAuthenticationWithStatus(ctx context.Context, c config.Worker, provider string, task *domain.Task, refreshID, observedAuth string) (AuthenticationRequest, error) {
	e.authMu.Lock()
	defer e.authMu.Unlock()
	requests, err := e.authenticationRequests(ctx)
	if err != nil {
		return AuthenticationRequest{}, err
	}
	projectID := ""
	if task != nil {
		projectID = task.ProjectID
	}
	actionKey, _ := ctx.Value(requestedActionContext{}).(string)
	index := slices.IndexFunc(requests, func(request AuthenticationRequest) bool {
		return request.Provider == provider && request.ProjectID == projectID && request.ActionKey == actionKey
	})
	request := AuthenticationRequest{}
	if index >= 0 {
		request = requests[index]
	}
	if request.ID == "" || (refreshID == "" && (request.State == "resolved" || request.reauthentication())) || (refreshID != "" && request.RefreshID != refreshID) {
		supersedes := request.ID
		now := e.Now().UTC().Unix()
		request = AuthenticationRequest{FormatVersion: authenticationFormat, Supersedes: supersedes, ID: domain.NewID("auth_request"), AgentID: e.Client.Credential.AgentID, Provider: provider,
			ProjectID: projectID, ModeAtRequest: c.Mode, ObservedAuthentication: observedAuth, State: "delivery-pending", CreatedAt: now, ExpiresAt: now + domain.AuthenticationRequestTTL,
			RefreshID: refreshID, ActionKey: actionKey, Deliveries: []AuthenticationDelivery{}}
		if task != nil {
			request.TaskID, request.SpecGeneration = task.ID, task.SpecGeneration
		}
		if index < 0 {
			index = len(requests)
			requests = append(requests, request)
		}
	}
	save := func() error {
		requests[index] = request
		return e.State.Put(ctx, authenticationKey, requests)
	}
	failed := func(cause error) (AuthenticationRequest, error) {
		request.State = "delivery-pending"
		fault := domain.AsFault(cause)
		request.Error = &domain.Fault{Code: fault.Code, Retryable: fault.Retryable,
			Message: fmt.Sprintf("provider sign-in request %s delivery remains pending: %s", request.ID, fault.Message)}
		saveErr := save()
		if saveErr == nil {
			signalUpdate(e.controlWake)
		}
		return request, errors.Join(request.Error, cause, saveErr)
	}
	if err := save(); err != nil {
		return request, err
	}
	if request.State == "expired" || request.State == "resolved" {
		return request, nil
	}
	recipients, err := e.authenticationRecipients(ctx, &request)
	if err != nil {
		return failed(err)
	}
	for index := range request.Deliveries {
		delivery := &request.Deliveries[index]
		if !slices.Contains(recipients, delivery.RecipientID) {
			delivery.State = "no-longer-authorized"
		} else if delivery.State == "no-longer-authorized" {
			delivery.State = "pending"
			if delivery.MessageID != "" {
				delivery.State = "delivered"
			}
		}
	}
	for _, recipient := range recipients {
		if !slices.ContainsFunc(request.Deliveries, func(delivery AuthenticationDelivery) bool { return delivery.RecipientID == recipient }) {
			request.Deliveries = append(request.Deliveries, AuthenticationDelivery{RecipientID: recipient,
				OperationID: request.ID + "." + domain.Hash(recipient), State: "pending"})
		}
	}
	if slices.ContainsFunc(request.Deliveries, func(delivery AuthenticationDelivery) bool { return delivery.State == "pending" }) {
		request.State = "delivery-pending"
	}
	if err := save(); err != nil {
		return request, err
	}
	for index := range request.Deliveries {
		delivery := &request.Deliveries[index]
		if delivery.State != "pending" {
			continue
		}
		if e.Now().UTC().Unix() >= request.ExpiresAt {
			request.State, request.Error = "expired", nil
			return request, save()
		}
		input := domain.MessageRequest{Command: domain.Command{OperationID: delivery.OperationID}, RecipientID: delivery.RecipientID,
			Body: authenticationMessage(request), Origin: "service", Kind: "authentication", ExpiresAt: request.ExpiresAt,
			Help: &domain.AssistanceHelpRequest{Mode: "tmux", Purpose: "authentication", Provider: request.Provider,
				ProjectID: request.ProjectID, TaskID: request.TaskID, Reason: "Explicit human provider sign-in assistance"}}
		var prepared proposal
		if found, err := e.State.Get(ctx, "proposal:"+delivery.OperationID, &prepared); err != nil {
			return request, err
		} else if found {
			input = domain.MessageRequest{}
			if err := json.Unmarshal(prepared.Body, &input); err != nil {
				return request, err
			}
			if input.OperationID != delivery.OperationID || input.RecipientID != delivery.RecipientID || input.Kind != "authentication" {
				return request, domain.Fail(domain.Conflict, "prepared sign-in delivery does not match this request")
			}
		}
		message, err := commit[domain.Message](ctx, e, "POST", "/v1/messages", input)
		if err != nil {
			return failed(err)
		}
		delivery.MessageID, delivery.State = message.ID, "delivered"
		if err := save(); err != nil {
			return request, err
		}
	}
	request.State, request.Error = "requested", nil
	return request, save()
}

func (e *Engine) resolveAuthentication(ctx context.Context, provider string) error {
	e.authMu.Lock()
	defer e.authMu.Unlock()
	requests, err := e.authenticationRequests(ctx)
	if err != nil {
		return err
	}
	changed := false
	for index := range requests {
		if requests[index].Provider == provider && requests[index].State != "resolved" && !requests[index].reauthentication() {
			requests[index].State, requests[index].Error = "resolved", nil
			requests[index].ResolvedAt = e.Now().UTC().Unix()
			changed = true
		}
	}
	if !changed {
		return nil
	}
	return e.State.Put(ctx, authenticationKey, requests)
}
