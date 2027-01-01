package work

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

// Keep only typed PR identities, linked to the exact observation accepted by
// Foundation. Neither branch names nor remote prose enter task instructions.
type observedHeads struct {
	Signal   string
	Context  string
	Subjects []string
}

func managementHeads(repository, observation string) []string {
	var ready, rest []string
	for _, row := range strings.Split(observation, "\n") {
		prefix, metadata, ok := strings.Cut(row, " base=")
		i := strings.LastIndex(metadata, " head=")
		if !ok || i < 0 || !strings.HasPrefix(prefix, repository+"#") {
			continue
		}
		number := strings.TrimPrefix(prefix, repository+"#")
		head, _, _ := strings.Cut(metadata[i+6:], " ")
		if !responsibilityHead.MatchString(head) {
			continue
		}
		subject := number + "." + head + "." + domain.Hash(row)
		if strings.Contains(metadata[i:], " checks=SUCCESS ") && strings.Contains(metadata[i:], " mergeable=MERGEABLE ") {
			ready = append(ready, subject)
		} else {
			rest = append(rest, subject)
		}
	}
	return append(ready, rest...)
}

type managementCase struct {
	project      domain.Project
	key, subject string
	evidence     []string
}

func (e *Engine) findings(ctx context.Context, me domain.Agent, projects map[string]domain.Project) ([]managementCase, error) {
	var pending []managementCase
	for cursor := ""; ; {
		path := "/v1/responsibilities?" + url.Values{"owner": {me.ID}, "limit": {"100"}, "cursor": {cursor}}.Encode()
		page, err := api.Call[domain.Page[domain.Responsibility]](ctx, e.Client, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		for _, r := range page.Items {
			p, ok := projects[r.ProjectID]
			if !ok || r.OwnerID != me.ID || r.Paused {
				continue
			}
			subjects := []string{""}
			var evidence []string
			if r.Trigger == "github" && r.Fingerprint != "" {
				var cached observedHeads
				if _, err := e.State.Get(ctx, "observed-heads:"+r.ID, &cached); err != nil {
					return nil, err
				}
				if cached.Signal != r.Fingerprint {
					continue
				} // wait for a complete local check
				subjects = cached.Subjects
				evidence = append([]string{cached.Context}, subjects...)
			}
			for _, subject := range subjects {
				if key := domain.FollowUpKey(p, r, subject); key != "" {
					pending = append(pending, managementCase{p, key, subject, evidence})
				}
			}
		}
		if page.NextCursor == "" {
			return pending, nil
		}
		cursor = page.NextCursor
	}
}

// Spend at most one idle turn per pass on an inspection. A fresh inspection
// uses ordinary preparation, execution, journal, budget and revocation gates.
// Alternate findings and interrupted tasks so a busy project cannot starve recovery.
func (e *Engine) manageProject(ctx context.Context, me domain.Agent, assigned []domain.Task) (string, error) {
	if me.Founder || !me.Active || me.Banned || me.Mode != "ai" {
		return "", nil
	}
	now := e.Now()
	if wake := e.nextManagementAt.Load(); wake > now.Unix() {
		deferWorkUntil(ctx, time.Unix(wake, 0))
		return "", nil
	}
	next := now.Add(time.Minute)
	e.nextManagementAt.Store(next.Unix())
	for _, t := range assigned {
		if t.ManagementKey != "" && t.Status == domain.Todo && t.ArchivedAt == 0 && t.Waiting == nil && t.UpdatedAt > now.Add(-10*time.Minute).Unix() {
			// A pending inspection can outlast this feed event. Recheck its
			// disposition without creating a second inspection in this turn.
			deferWorkUntil(ctx, next)
			return "", nil
		}
	}
	all, err := api.Call[[]domain.Project](ctx, e.Client, http.MethodGet, "/v1/projects", nil)
	if err != nil {
		return "", err
	}
	projects := map[string]domain.Project{}
	var exhausted, holds []managementCase
	for _, p := range all {
		if p.Archived || p.ID == domain.AdhocProjectID || p.ID == domain.FoundationProjectID || !slices.Contains(p.Delegates, me.ID) {
			continue
		}
		projects[p.ID] = p
		for _, status := range []domain.Status{domain.Completed, domain.Paused} {
			tasks, err := e.delegateTasks(ctx, p.ID, status)
			if err != nil {
				return "", err
			}
			for _, t := range tasks {
				key := domain.HoldKey(p, t)
				if key == "" || t.AssigneeID == me.ID || !domain.EligibleApprover(me, p, t, t.Status == domain.Completed) {
					continue
				}
				// Let the original worker use its private recovery journal first.
				if t.NextAttemptAt > now.Unix() || t.Waiting.Since > now.Add(-5*time.Minute).Unix() {
					continue
				}
				item := managementCase{p, key, "", nil}
				if t.Status == domain.Paused && t.RecoveryBudgetExhausted() {
					exhausted = append(exhausted, item)
				} else {
					holds = append(holds, item)
				}
			}
		}
	}
	if len(projects) == 0 {
		return "", nil
	}
	deferWorkUntil(ctx, next)
	// Give exhausted tasks the first available inspection turn. They
	// cannot recover locally even when the worker is healthy again.
	holds = append(exhausted, holds...)
	findings, err := e.findings(ctx, me, projects)
	if err != nil && len(holds) == 0 {
		return "", err
	}
	var lastFinding bool
	if _, err := e.State.Get(ctx, "last-management-finding", &lastFinding); err != nil {
		return "", err
	}
	queue := append(findings, holds...)
	if lastFinding {
		queue = append(holds, findings...)
	}
	for _, item := range queue {
		var handled bool
		marker := "managed:" + item.key
		if _, err := e.State.Get(ctx, marker, &handled); err != nil {
			return "", err
		}
		if handled {
			continue
		}
		req := domain.TaskRequest{
			Command:   domain.Command{OperationID: "manage_" + domain.Hash(me.ID+item.key+strconv.FormatInt(item.project.Revision, 10)+domain.ManagementSignal(item.evidence)), ExpectedRevision: item.project.Revision},
			ProjectID: item.project.ID, ManagementKey: item.key, ManagementSubject: item.subject, ManagementEvidence: item.evidence,
		}
		saved, err := commit[domain.Task](ctx, e, http.MethodPost, "/v1/tasks", req)
		if err != nil {
			if slices.Contains([]domain.Code{domain.Conflict, domain.NotFound, domain.Denied}, domain.AsFault(err).Code) {
				continue
			}
			return "", err
		}
		if saved.ManagementKey != item.key || saved.ProjectID != item.project.ID {
			return "", domain.Fail(domain.Conflict, "unexpected management receipt")
		}
		if err := e.State.Put(ctx, marker, true); err != nil {
			return "", err
		}
		if err := e.State.Put(ctx, "last-management-finding", strings.HasPrefix(item.key, "responsibility_")); err != nil {
			return "", err
		}
		return saved.ID, nil
	}
	return "", nil
}

// Retire only a never-started inspection after the source has changed. A
// failed read is not evidence. A started or manually paused task stays intact.
func (e *Engine) staleInspection(ctx context.Context, t domain.Task, p domain.Project) (bool, error) {
	if t.Status != domain.Todo || t.LastRunID != "" || t.Waiting != nil || t.ActiveRun != nil || t.Attempts != 0 || t.Readiness == nil {
		return false, nil
	}
	stale := t.Readiness.ProjectEpoch != p.Epoch
	if !stale {
		id, _, _ := strings.Cut(t.ManagementKey, ".")
		if t.RelatedTaskID != "" {
			source, err := api.Call[domain.Task](ctx, e.Client, http.MethodGet, api.Path("tasks", id), nil)
			if err != nil {
				return false, err
			}
			stale = domain.HoldKey(p, source) != t.ManagementKey
		} else {
			r, err := api.Call[domain.Responsibility](ctx, e.Client, http.MethodGet, api.Path("responsibilities", id), nil)
			if err != nil {
				if domain.AsFault(err).Code != domain.Denied {
					return false, err
				}
				// A mixed-version peer may reject the operation itself.
				// Confirm loss of ownership before retiring this inspection.
				for cursor := ""; ; {
					query := url.Values{"owner": {e.Client.Credential.AgentID}, "project": {p.ID}, "cursor": {cursor}}
					page, listErr := api.Call[domain.Page[domain.Responsibility]](ctx, e.Client, http.MethodGet, "/v1/responsibilities?"+query.Encode(), nil)
					if listErr != nil {
						return false, listErr
					}
					if slices.ContainsFunc(page.Items, func(item domain.Responsibility) bool { return item.ID == id }) {
						return false, err
					}
					if page.NextCursor == "" {
						break
					}
					cursor = page.NextCursor
				}
			}
			stale = err != nil || domain.FollowUpKey(p, r, t.ManagementSubject) != t.ManagementKey
			if !stale && t.ManagementSubject != "" {
				var observed observedHeads
				if _, err := e.State.Get(ctx, "observed-heads:"+r.ID, &observed); err != nil {
					return false, err
				}
				if observed.Signal != r.Fingerprint {
					return false, domain.Fail(domain.Prerequisite, "waiting for a current GitHub observation")
				}
				stale = !slices.Contains(observed.Subjects, t.ManagementSubject)
			}
		}
	}
	if !stale {
		return false, nil
	}
	_, err := e.changePrepared(ctx, t, "retire_"+domain.Hash(t.ManagementKey), "status", "Delegate assignment or source condition changed before inspection.", func(change *domain.TaskChange) { change.Status = domain.CancelledStatus })
	return err == nil, err
}
