package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/integrations"
	"github.com/thtpark/fdn/internal/provider"
)

// A responsibility is an observation under the existing work slot. It has no
// workspace, coding claim or mechanism to change the state of a linked task.
type responsibilityContext struct {
	domain.Responsibility
	IndividualInspections bool           `json:"individual_inspections,omitempty"`
	Signal                string         `json:"signal"`
	Observation           string         `json:"observation,omitempty"`
	ToolChoices           []readerChoice `json:"tool_choices,omitempty"`
	ToolResults           []readerResult `json:"tool_results,omitempty"`
	ObservedAt            int64          `json:"observed_at"`
}

// Select one oldest due check. The cooldown after a check gives other work a
// turn even with many due assignments. The daemon owns the only wake-up timer.
func (e *Engine) checkResponsibilities(ctx context.Context, c config.Worker, actor string, manual bool) (bool, error) {
	now := e.Now()
	if wake := e.nextResponsibilityAt.Load(); wake > now.Unix() {
		deferWorkUntil(ctx, time.Unix(wake, 0))
		return false, nil
	}
	for id, until := range e.responsibilityRetry {
		if !now.Before(until) {
			delete(e.responsibilityRetry, id)
		}
	}
	var due domain.Responsibility
	cursor := ""
	for {
		path := "/v1/responsibilities?" + url.Values{"owner": {actor}, "limit": {"100"}, "cursor": {cursor}}.Encode()
		page, err := api.Call[domain.Page[domain.Responsibility]](ctx, e.Client, http.MethodGet, path, nil)
		if err != nil {
			// A server without this optional endpoint must still run ordinary work.
			if !slices.Contains([]domain.Code{domain.NotFound, domain.Denied}, domain.AsFault(err).Code) {
				deferWorkUntil(ctx, now.Add(time.Minute))
				e.Log.Warn("cannot list responsibilities", "code", domain.AsFault(err).Code)
			}
			return false, nil
		}
		for _, item := range page.Items {
			if item.OwnerID != actor || item.Paused || item.NextCheckAt <= 0 {
				continue
			}
			if until, ok := e.responsibilityRetry[item.ID]; ok {
				deferWorkUntil(ctx, until)
				continue
			}
			if item.NextCheckAt > now.Unix() {
				deferWorkUntil(ctx, time.Unix(item.NextCheckAt, 0))
				continue
			}
			if due.ID == "" || item.NextCheckAt < due.NextCheckAt {
				due = item
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if due.ID == "" {
		return false, nil
	}
	err := e.evaluateResponsibility(ctx, c, due, manual)
	// A single failed assignment must not keep winning the oldest-due
	// selection. Exact provider retries retain their own shorter deadline.
	var fenced textResponseFenced
	if err != nil && !errors.As(err, &fenced) {
		if e.responsibilityRetry == nil {
			e.responsibilityRetry = make(map[string]time.Time)
		}
		e.responsibilityRetry[due.ID] = e.Now().Add(time.Minute)
	}
	next := e.Now().Add(5 * time.Second)
	e.nextResponsibilityAt.Store(next.Unix())
	deferWorkUntil(ctx, next)
	return true, err
}

// Ignore the server's presentation order and check history. An unchanged
// source can still need follow-up when its linked task changes state.
func responsibilitySignal(r domain.Responsibility, project domain.Project, notes []domain.Note, external string) string {
	tasks := slices.Clone(r.RecentTasks)
	if r.Trigger == "tools" {
		// A proposed draft or changes elsewhere on the board must not cause
		// the same external condition to open another round of work.
		tasks = nil
	}
	if observerFor(r.Trigger) != nil {
		tasks = slices.DeleteFunc(tasks, func(t domain.ResponsibilityTask) bool { return t.ID != r.LastTaskID })
	}
	slices.SortFunc(tasks, func(a, b domain.ResponsibilityTask) int { return strings.Compare(a.ID, b.ID) })
	versions := make([]int64, len(notes))
	for i, n := range notes {
		versions[i] = n.Revision
	}
	raw, _ := json.Marshal([]any{r.ProjectID, r.OwnerID, r.Title, r.Instructions, r.Trigger, r.Repository, r.IntervalMinutes, project.Epoch, versions, tasks, external})
	return domain.Hash(string(raw))
}

func (e *Engine) evaluateResponsibility(ctx context.Context, c config.Worker, listed domain.Responsibility, manual bool) error {
	r, err := api.Call[domain.Responsibility](ctx, e.Client, http.MethodGet, api.Path("responsibilities", listed.ID), nil)
	if err != nil {
		return err
	}
	if r.ID != listed.ID || r.Revision != listed.Revision || r.OwnerID != listed.OwnerID || r.ProjectID != listed.ProjectID || r.Paused ||
		r.NextCheckAt <= 0 || r.NextCheckAt > e.Now().Unix() {
		return nil
	}
	observe := observerFor(r.Trigger)
	if r.IntervalMinutes < 5 || r.IntervalMinutes > 10080 || (observe == nil && !slices.Contains([]string{"schedule", "project", "tools"}, r.Trigger)) {
		return domain.Fail(domain.Invalid, "unsupported responsibility schedule")
	}
	project, err := api.Call[domain.Project](ctx, e.Client, http.MethodGet, api.Path("projects", r.ProjectID), nil)
	if err != nil {
		return err
	}
	if project.ID != r.ProjectID || project.Archived {
		return domain.Fail(domain.Conflict, "responsibility project is unavailable")
	}
	// Deterministic checks never create a draft. A lost acknowledgement is
	// resolved by the next read of the revision and server-owned due time.
	record := func(signal, outcome, summary, taskID string) error {
		req := domain.ResponsibilityReport{
			Command:     domain.Command{OperationID: domain.NewID("check"), ExpectedRevision: r.Revision},
			Fingerprint: signal, Outcome: outcome, Summary: summary, TaskID: taskID,
		}
		_, err := api.Call[domain.Responsibility](ctx, e.Client, http.MethodPost, api.Path("responsibilities", r.ID, "report"), req)
		return err
	}
	var obs integrations.Observation
	if observe != nil {
		obs, err = observe(ctx, r.Repository)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			// Adapters return sanitized diagnostics, never private process output.
			return record("", "blocked", err.Error(), "")
		}
		if obs.EmptySummary != "" {
			return record(obs.Fingerprint, "clear", obs.EmptySummary, "")
		}
	}
	launch, err := e.launch(ctx, "responsibility", nil)
	if err != nil {
		return err
	}
	launch.Project = &project
	launch.Knowledge = nil // no private knowledge in a project-facing check
	if err := e.refreshNotes(ctx, &launch); err != nil {
		return err
	}
	var results []readerResult
	if r.Trigger == "tools" {
		grants, resolveErr := resolveResponsibilityTools(c, r)
		if resolveErr != nil {
			return record("", "blocked", "A requested reader is unavailable. Check the owner's local tool permissions and project bindings.", "")
		}
		scope := readerScope(r, project, launch.SharedNotes, grants)
		plan, err := e.readerPlan(ctx, r, scope)
		if err != nil {
			return err
		}
		if len(plan) == 0 {
			if scope == r.Fingerprint && r.LastOutcome == "blocked" {
				return record(scope, "blocked", r.LastSummary, "")
			}
			// Select readers in a separate journaled turn. A choice is local
			// state only; the check stays due until actual evidence is read.
			r.History, r.RecentTasks = nil, nil
			rc := &responsibilityContext{Responsibility: r, Signal: scope, ObservedAt: e.Now().Unix()}
			for _, grant := range grants {
				rc.ToolChoices = append(rc.ToolChoices, readerChoice{Name: grant.Name, Description: grant.Description})
			}
			launch.Responsibility = rc
			return e.reviewResponsibility(ctx, c, launch, manual, record)
		}
		results, err = e.readResponsibilityTools(ctx, r, project, grants, plan, manual)
		if err != nil {
			var failure readerFailure
			if !errors.As(err, &failure) {
				return err
			}
			return record("", "blocked", failure.Error(), "")
		}
		// Readers may take several seconds. Discard evidence if the
		// guidance used to choose them changed during collection.
		if err := e.refreshNotes(ctx, &launch); err != nil {
			return err
		}
		if readerScope(r, project, launch.SharedNotes, grants) != scope {
			return nil
		}
		obs, err = readerObservation(scope, grants, results)
		if err != nil {
			return record("", "blocked", err.Error(), "")
		}
		if obs.EmptySummary != "" {
			return record(obs.Fingerprint, "clear", obs.EmptySummary, "")
		}
	}
	signal := responsibilitySignal(r, project, launch.SharedNotes, obs.Fingerprint)
	individual := len(obs.Subjects) > 0 && slices.Contains(project.Delegates, r.OwnerID)
	if individual {
		items := observedItems{Context: signal, Subjects: obs.Subjects}
		signal = domain.ManagementSignal(items.proof())
		items.Signal = signal
		if err := e.State.Put(ctx, observationKey(r.ID), items); err != nil {
			return err
		}
	}
	if r.Trigger != "schedule" && signal == r.Fingerprint && r.LastOutcome != "" && !closedReaderFollowUp(r) {
		return record(signal, r.LastOutcome, r.LastSummary, r.LastTaskID)
	}
	r.History = nil // last outcome, summary and task already capture the prior decision
	launch.Responsibility = &responsibilityContext{Responsibility: r, Signal: signal, IndividualInspections: individual, Observation: obs.Text, ToolResults: results, ObservedAt: e.Now().Unix()}
	return e.reviewResponsibility(ctx, c, launch, manual, record)
}

// Reassess a closed follow-up once, even if its underlying condition did
// not change. Keep the fingerprint stable so the same draft cannot reopen.
func closedReaderFollowUp(r domain.Responsibility) bool {
	return r.Trigger == "tools" && r.LastTaskID != "" && slices.ContainsFunc(r.RecentTasks, func(t domain.ResponsibilityTask) bool {
		return t.ID == r.LastTaskID && t.Status.Terminal()
	})
}

func (e *Engine) reviewResponsibility(ctx context.Context, c config.Worker, launch Launch, manual bool, record func(string, string, string, string) error) error {
	journal, err := e.text(ctx, c, launch, manual)
	if err == nil || ctx.Err() != nil {
		return err
	}
	// Retain unsettled invocations and prepared decisions for normal controller
	// reconciliation. Never replace a possibly accepted report with a blocker.
	if journal.ID != "" && journal.State != "text-failed" && journal.State != "reply-rejected" {
		return err
	}
	// An exact retry-wait remains due and uses the existing bounded retry timer.
	var fence TextResponseBlock
	if _, readErr := e.State.Get(ctx, "text-response:"+textActionHash(launch), &fence); readErr != nil {
		return readErr
	}
	if fence.State == "retry-wait" {
		return err
	}
	return record("", "blocked", fmt.Sprintf("Could not evaluate this responsibility (%s). Check the agent's provider and work status.", domain.AsFault(err).Code), "")
}

func validateResponsibilityReply(launch Launch, reply provider.Reply) error {
	r := launch.Responsibility
	if r == nil || r.ID == "" || r.Revision <= 0 || r.OwnerID != launch.AgentID || r.Paused || launch.Project == nil ||
		r.ProjectID != launch.Project.ID || launch.Task != nil || !domain.ValidReaderSignal(r.Signal) {
		return domain.Fail(domain.Internal, "responsibility check lost its project, owner or source")
	}
	if reply.Preferences != nil || reply.Description != nil || reply.AcceptanceCriteria != nil || reply.SafeToRetry ||
		len(reply.Questions) != 0 || len(reply.AnswerIDs) != 0 || domain.CheckText(reply.Summary, "responsibility summary", 4096, true) != nil {
		return domain.Fail(domain.Provider, "a responsibility check may only report a concise finding and optional follow-up")
	}
	if len(r.ToolChoices) > 0 {
		if r.Trigger != "tools" || len(r.ToolResults) != 0 || reply.FollowUp != nil ||
			!(reply.Outcome == "blocked" && reply.ReadTools == nil ||
				reply.Outcome == "reviewed" && validReaderSelection(r.Tools, reply.ReadTools)) {
			return domain.Fail(domain.Provider, "choose only available readers or report a blocker before reviewing evidence")
		}
		return reply.Validate()
	}
	if reply.ReadTools != nil {
		return domain.Fail(domain.Provider, "reader selection requires an explicit responsibility tool list")
	}
	if r.Trigger == "tools" && len(r.ToolResults) == 0 {
		return domain.Fail(domain.Internal, "responsibility lost its observation")
	}
	if f := reply.FollowUp; f != nil {
		if err := reply.Validate(); err != nil {
			return err
		}
		if f.TaskID != "" && !slices.ContainsFunc(r.RecentTasks, func(t domain.ResponsibilityTask) bool {
			return t.ID == f.TaskID && (r.Trigger != "tools" || !t.Status.Terminal())
		}) {
			return domain.Fail(domain.Provider, "a responsibility may only reference a task in the supplied project snapshot")
		}
	}
	return nil
}

func (e *Engine) applyResponsibilityReply(ctx context.Context, journal string, launch Launch, reply provider.Reply) error {
	r := launch.Responsibility
	if reply.ReadTools != nil {
		// Reconciliation can replay this write but never starts a process.
		return e.State.Put(ctx, readerPlanKey(r.ID), savedReaderPlan{Scope: r.Signal, Names: reply.ReadTools})
	}
	req := domain.ResponsibilityReport{
		Command:     domain.Command{OperationID: journal + ".responsibility", ExpectedRevision: r.Revision},
		Fingerprint: r.Signal, Outcome: reply.Outcome, Summary: neutralMentions(reply.Summary),
	}
	if reply.Outcome == "reviewed" {
		req.Outcome = "attention"
		if f := reply.FollowUp; f != nil {
			req.TaskID = f.TaskID
			if d := f.Draft; d != nil {
				req.Draft = &domain.ResponsibilityDraft{Title: neutralMentions(d.Title), Description: neutralMentions(d.Description), AcceptanceCriteria: neutralMentions(d.AcceptanceCriteria)}
			}
		}
	}
	_, err := commit[domain.Responsibility](ctx, e, http.MethodPost, api.Path("responsibilities", r.ID, "report"), req)
	return err
}
