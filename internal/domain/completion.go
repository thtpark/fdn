package domain

import (
	"fmt"
	"slices"
	"strings"
)

const supportMessagePrefix = "message_support_"

func SupportMessageID(incident, recipient string) string {
	return supportMessagePrefix + Hash(incident+":"+recipient)
}

// IsSupportMessageID is a wake/routing hint only; the server verifies
// live project delegation, support escalation state, and recipient scope on creation/claim.
func IsSupportMessageID(id string) bool {
	suffix, ok := strings.CutPrefix(id, supportMessagePrefix)
	return ok && ValidHash(suffix)
}

func SupportMessageProject(body string) string {
	_, after, ok := strings.Cut(body, " in @")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(after, " ")
	if !strings.HasPrefix(id, "project_") || !ValidOperation(id) {
		return ""
	}
	return id
}

// Bind support escalation follow-up to the exact project epoch, server notice
// and delegate so each escalation episode deduplicates cleanly without sharing
// a task across distinct delegates.
func SupportEscalationKey(p Project, messageID, delegateID string) string {
	if p.Archived || p.ID == "" || p.ID == FoundationProjectID || p.ID == AdhocProjectID || !IsSupportMessageID(messageID) || delegateID == "" {
		return ""
	}
	return messageID + "." + Hash(fmt.Sprintf("%d/%s/%s", p.Epoch, p.ID, delegateID))
}

func (p Project) RouteFor(capability string) (SupportRoute, bool) {
	for _, r := range p.SupportRoutes {
		if strings.EqualFold(r.Capability, strings.TrimSpace(capability)) {
			return r, true
		}
	}
	return SupportRoute{}, false
}

// Without a configured pool the delegate chooses a qualified helper explicitly.
func (p Project) SupportsCapability(agentID, capability string) bool {
	r, ok := p.RouteFor(capability)
	return !ok || slices.Contains(r.AgentIDs, agentID)
}

// The zero value is collaborative, including tasks created by older peers.
const (
	CompletionCollaborative = "collaborative"
	CompletionFinishIt      = "finish-it"
	CompletionReviewOnly    = "review-only"
)

// MaxPageSupportSummaries bounds presentation size independently of task count.
// A single task always fits because it can have at most MaxTaskDependencies links.
const MaxPageSupportSummaries = 1024

// A route is a project decision, not a global role or a credential grant.
type SupportRoute struct {
	Capability string   `json:"capability"`
	AgentIDs   []string `json:"agent_ids"`
	Automatic  bool     `json:"automatic"`
}

type SupportRequest struct {
	Capability         string `json:"capability"`
	Outcome            string `json:"outcome"`
	AcceptanceCriteria string `json:"acceptance_criteria"`
}

func ValidateCapability(s string) error {
	if s != strings.TrimSpace(s) || strings.ContainsAny(s, "\r\n\t") {
		return Fail(Invalid, "capability must be a single, trimmed name")
	}
	return CheckText(s, "capability", 128, true)
}

func (r SupportRequest) Validate() error {
	if err := ValidateCapability(r.Capability); err != nil {
		return err
	}
	if err := CheckText(r.Outcome, "support outcome", 512, true); err != nil {
		return err
	}
	return CheckText(r.AcceptanceCriteria, "support acceptance criteria", 8192, true)
}

// SupportLink is persisted on the supporting task. Never accept it from a
// task-create payload. Association and identity are established atomically.
type SupportLink struct {
	TaskID           string `json:"task_id"`
	OwnerID          string `json:"owner_id"`
	Capability       string `json:"capability"`
	PriorityOverride bool   `json:"priority_override,omitempty"`
	Automatic        bool   `json:"automatic,omitempty"`
	Escalation       string `json:"escalation,omitempty"`
	Dismissed        bool   `json:"dismissed,omitempty"`
}

// SupportSummary keeps the parent's read projection bounded. The full result,
// evidence and approvals live on the independently versioned supporting task.
type SupportSummary struct {
	TaskID           string `json:"task_id"`
	Capability       string `json:"capability"`
	Outcome          string `json:"outcome"`
	AssigneeID       string `json:"assignee_id,omitempty"`
	Status           Status `json:"status"`
	Priority         int    `json:"priority"`
	PriorityOverride bool   `json:"priority_override,omitempty"`
	Escalation       string `json:"escalation,omitempty"`
	Evidence         string `json:"evidence,omitempty"`
}
