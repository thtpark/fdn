package domain

import (
	"fmt"
	"strings"
)

// A management key identifies a condition, not a request to retry the source.
// Do not use task revision or UpdatedAt: worklogs must not reopen an incident.
func HoldKey(p Project, t Task) string {
	if t.ProjectID != p.ID || t.Repetitive || t.ManagementKey != "" || t.ArchivedAt != 0 || t.ActiveRun != nil || t.Waiting == nil || t.Waiting.Since <= 0 || t.LastRunID == "" || len(t.Waiting.QuestionIDs) > 0 || len(t.Waiting.RequestedIDs) > 0 {
		return ""
	}
	w := t.Waiting
	if !(t.Status == Completed && w.Kind == "verification" && t.Result != nil && t.Result.SpecGeneration == t.SpecGeneration || t.Status == Paused && w.Kind == "retry" && t.UnsafeRetry && t.RetryApproval == nil) {
		return ""
	}
	return t.ID + "." + Hash(fmt.Sprintf("%d/%d/%d/%s/%s/%s/%d", p.Epoch, t.SpecGeneration, t.ResultGeneration, t.LastRunID, t.RecoveryRunID, w.Kind, w.Since))
}

// A GitHub head is reviewed individually even when multiple findings share a repository.
// One unchanged exception is investigated once. Repeated periodic reports have
// different check times and revisions, which are deliberately excluded.
func FollowUpKey(p Project, r Responsibility, subject string) string {
	if r.ProjectID != p.ID || r.Paused || r.LastCheckedAt == 0 || r.LastOutcome != "attention" && r.LastOutcome != "blocked" {
		return ""
	}
	if subject == "" && r.LastTaskID != "" {
		return ""
	}
	evidence := r.LastOutcome + "/" + r.LastTaskID
	if r.Trigger == "tools" {
		// A blocked observer may have no fingerprint. Bind its inspection to
		// the original tool set even when another set fails the same way.
		if subject != "" {
			return ""
		}
		evidence += "/" + strings.Join(r.Tools, ",")
	}
	if subject != "" {
		evidence = subject
	} else {
		evidence += "/" + r.Fingerprint
	}
	return r.ID + "." + Hash(fmt.Sprintf("%d/%s/%s/%s/%s/%s", p.Epoch, r.OwnerID, r.Trigger, r.Repository, r.Instructions, evidence))
}

// A GitHub check commits to the ordered, bounded list of observed revisions.
// The server can check membership without storing repository metadata or logs.
func ManagementSignal(evidence []string) string {
	return Hash("github-check-v1/" + strings.Join(evidence, "\n"))
}

// Bind stalled-worker coverage to the exact project epoch, server notice and
// delegate so each coverage stage deduplicates cleanly without sharing a task
// across distinct delegates.
func SupervisionKey(p Project, messageID, delegateID string) string {
	if p.Archived || p.ID == "" || p.ID == FoundationProjectID || p.ID == AdhocProjectID || !IsSupervisionMessageID(messageID) || delegateID == "" {
		return ""
	}
	return messageID + "." + Hash(fmt.Sprintf("%d/%s/%s", p.Epoch, p.ID, delegateID))
}
