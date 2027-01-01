package work

import (
	"cmp"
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
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

// Compare user-facing priority levels across execution, delegated reviews
// and verification. Importance retains its original higher-first ordering.
func compareTaskPriority(a, b domain.Task) int {
	return cmp.Or(
		cmp.Compare(domain.PriorityRank(a.Priority).Level(), domain.PriorityRank(b.Priority).Level()),
		cmp.Compare(b.Importance, a.Importance),
	)
}

func sortTasksByPriority(tasks []domain.Task) {
	slices.SortStableFunc(tasks, func(a, b domain.Task) int {
		return cmp.Or(compareTaskPriority(a, b), cmp.Compare(a.CreatedAt, b.CreatedAt))
	})
}

func internalDeliveryProject(ctx context.Context, client *api.Client, projectID string) (bool, error) {
	if projectID == domain.FoundationProjectID {
		return true, nil
	}
	products, err := api.Call[domain.Page[domain.SoftwareProduct]](ctx, client, http.MethodGet,
		"/v1/software-products?project="+url.QueryEscape(projectID)+"&limit=1", nil)
	if err != nil {
		return false, err
	}
	if len(products.Items) != 0 {
		return true, nil
	}
	repos, err := api.Call[domain.Page[domain.HostedRepository]](ctx, client, http.MethodGet,
		"/v1/repositories?project="+url.QueryEscape(projectID)+"&limit=1", nil)
	if err != nil {
		return false, err
	}
	return len(repos.Items) != 0, nil
}

// The server pages by ID. Collect every page before choosing by priority.
// Otherwise earlier waiting tasks can permanently hide later reviews.
func (e *Engine) delegateTasks(ctx context.Context, projectID string, status domain.Status) ([]domain.Task, error) {
	var tasks []domain.Task
	err := e.scanDelegateTasks(ctx, projectID, status, func(page []domain.Task) {
		tasks = append(tasks, page...)
	})
	if err != nil {
		return nil, err
	}
	sortTasksByPriority(tasks)
	return tasks, nil
}

// Workload-only scans consume a page at a time without retaining task bodies.
func (e *Engine) scanDelegateTasks(ctx context.Context, projectID string, status domain.Status, visit func([]domain.Task)) error {
	base := "/v1/tasks?project=" + url.QueryEscape(projectID) + "&status=" + url.QueryEscape(string(status)) + "&limit=200"
	for path := base; ; {
		page, err := api.Call[domain.Page[domain.Task]](ctx, e.Client, http.MethodGet, path, nil)
		if err != nil {
			return err
		}
		visit(page.Items)
		if page.NextCursor == "" {
			return nil
		}
		path = base + "&cursor=" + url.QueryEscape(page.NextCursor)
	}
}

// A recurring template can be prepared and approved, but only its scheduled
// children execute. A marker, paused schedule or restored template stays inert.
func reviewableTemplate(t domain.Task) bool {
	return !t.Repetitive || (t.Recurrence != nil && !t.Recurrence.Paused && !t.Recurrence.ReconcileRequired)
}

func currentReadiness(t domain.Task, project domain.Project) bool {
	return t.Readiness != nil && t.Readiness.SpecGeneration == t.SpecGeneration && t.Readiness.ProjectEpoch == project.Epoch
}

// A prerequisite can reopen and be accepted again between checks, even
// within the same second. Only dependency transitions invalidate an existing
// review marker here, not ordinary worklogs or manual approval withdrawals.
func delegateReadinessKey(t domain.Task, discussion, epoch int64) string {
	key := fmt.Sprintf("%d:%d:%d", t.SpecGeneration, discussion, epoch)
	if t.DependencyRevision != 0 {
		key += fmt.Sprintf(":%d", t.DependencyRevision)
	}
	return key
}

func delegateReviewable(t domain.Task) bool {
	if t.SupportFor != nil && (t.SupportFor.Dismissed || t.AssigneeID != "" && t.SupportFor.Escalation != "") {
		return false
	}
	return len(t.PendingDependencies) == 0 && t.ManagementKey == "" && t.ArchivedAt == 0 && t.ActiveRun == nil && t.Waiting == nil && !t.UnsafeRetry &&
		t.RetryApproval == nil && reviewableTemplate(t) &&
		strings.TrimSpace(t.Description) != "" && strings.TrimSpace(t.AcceptanceCriteria) != ""
}

type delegateLoad struct {
	queued               int
	latest               int64
	running              bool
	dependencyWaits      int
	other                int
	paused               int
	awaitingVerification int
}

func (l delegateLoad) canPull(status *domain.AgentTextStatus) bool {
	// An older approved To Do can be held by local preflight. If the worker
	// still reports idle after a full observation window, let it pull one
	// unrelated item. A new approval immediately closes this window again.
	return !l.running && status != nil && !status.Stale && status.State == "idle" &&
		(l.queued == 0 || status.ObservedAt > l.latest+domain.HealthReportSeconds)
}

// Honor existing assignments. For new work, prefer independent engineers over
// project leads, and workers without a queue over those already occupied.
func triageWorkers(roster []domain.Agent, me domain.Agent, project domain.Project, task domain.Task, load map[string]delegateLoad) []domain.Agent {
	var workers []domain.Agent
	for _, a := range roster {
		if !a.Active || a.Banned || a.ID == me.ID || a.Founder || a.Mode != "ai" ||
			!eligibleSupporter(project, task, a.ID) ||
			(task.AssigneeID != "" && task.AssigneeID != a.ID) ||
			(a.Status != nil && (a.Status.Stale || a.Status.State == "paused" || a.Status.State == "blocked")) {
			continue
		}
		if task.Status == domain.Backlogged && !load[a.ID].canPull(a.Status) {
			continue
		}
		workers = append(workers, a)
	}
	slices.SortStableFunc(workers, func(a, b domain.Agent) int {
		if x, y := load[a.ID].canPull(a.Status), load[b.ID].canPull(b.Status); x != y {
			if x {
				return -1
			}
			return 1
		}
		if x, y := load[a.ID].queued, load[b.ID].queued; x != y {
			return x - y
		}
		if x, y := slices.Contains(project.Delegates, a.ID), slices.Contains(project.Delegates, b.ID); x != y {
			if x {
				return 1
			}
			return -1
		}
		return 0
	})
	return workers[:min(32, len(workers))]
}

type backlogDeferral struct {
	Revision  int64
	Epoch     int64
	RevisitAt int64
}

func (e *Engine) reviewDelegateTask(ctx context.Context, c config.Worker, manual bool, p domain.Project, t domain.Task, candidates []domain.Agent, board delegateBoard) (bool, error) {
	phase := "task-readiness"
	if len(candidates) > 0 {
		phase = "task-triage"
	}
	launch, err := e.launch(ctx, phase, &t)
	if err != nil {
		// A single oversized discussion or unavailable pin must not block
		// independent reviews. Surface identity and transport errors as usual.
		code := domain.AsFault(err).Code
		if launch.Project != nil && slices.Contains([]domain.Code{domain.Prerequisite, domain.NotFound, domain.Denied, domain.Conflict}, code) {
			e.Log.Warn("delegate review context unavailable", "task", t.ID, "code", code)
			return false, nil
		}
		return false, err
	}
	if launch.Project.Epoch != p.Epoch || domain.HasOpenQuestions(launch.Discussion) {
		return false, nil
	}
	launch.CandidateAgents, launch.DelegateReviewVersion = candidates, 1
	board.populate(&launch)
	_, err = e.text(ctx, c, launch, manual)
	var fenced textResponseFenced
	if errors.As(err, &fenced) {
		return false, nil
	}
	return true, err
}

// One model decision per turn. Review existing commitments before drawing
// from the backlog. A held source never prevents scanning the remaining ones.
func (e *Engine) delegateStep(ctx context.Context, c config.Worker, manual bool, me domain.Agent) (bool, string, error) {
	projects, err := api.Call[[]domain.Project](ctx, e.Client, http.MethodGet, "/v1/projects", nil)
	if err != nil {
		return false, "", err
	}
	var managed []domain.Project
	for _, p := range projects {
		if p.Archived || p.ID == domain.AdhocProjectID {
			continue
		}
		if me.Founder {
			// Keep the existing Founder workflow limited to internal delivery.
			internal, err := internalDeliveryProject(ctx, e.Client, p.ID)
			if err != nil {
				return false, "", err
			}
			if !internal {
				continue
			}
		} else if !me.Active || me.Banned || me.Mode != "ai" || !slices.Contains(p.Delegates, me.ID) {
			continue
		}
		managed = append(managed, p)
	}
	var roster []domain.Agent
	board := delegateBoard{load: make(map[string]delegateLoad), recent: make(map[string][]dependencyCandidate)}
	var unassigned, readiness []domain.Task
	// Support requested during execution is a current commitment even if
	// the helper still needs triage. Use the parent projections to avoid
	// polling every project's draft lane ahead of ordinary readiness.
	priorityDrafts := make(map[string][]domain.Task)
	byID := make(map[string]domain.Project)
	for _, p := range managed {
		byID[p.ID] = p
		todos, err := e.delegateTasks(ctx, p.ID, domain.Todo)
		if err != nil {
			return false, "", err
		}
		board.observe(p, todos, domain.Todo)
		for _, t := range todos {
			if !me.Founder && slices.ContainsFunc(t.SupportRequests, func(r domain.SupportSummary) bool { return r.Status == domain.Draft }) {
				priorityDrafts[p.ID] = nil
			}
			if t.ProjectID != p.ID || t.Status != domain.Todo || !delegateReviewable(t) {
				continue
			}
			if t.AssigneeID == "" {
				if !me.Founder && t.LastRunID == "" && t.Result == nil && t.Readiness == nil {
					unassigned = append(unassigned, t)
				}
				continue
			}
			if currentReadiness(t, p) {
				continue
			}
			if t.AssigneeID == me.ID || !domain.EligibleApprover(me, p, t, false) {
				continue
			}
			// An explicitly named requester may be reviewing the initial
			// specification with the assignee. Give that signoff one health
			// window before starting another provider review. The first
			// observation caps the wait even if progress updates keep coming.
			if !me.Founder && !t.Repetitive && t.Readiness == nil && t.LastRunID == "" &&
				t.Policy.IndependentReadiness && t.CreatedBy != t.AssigneeID && t.CreatedBy != me.ID &&
				slices.Contains(t.Policy.RequiredActors, t.CreatedBy) {
				marker := fmt.Sprintf("initial-signoff:%s:%d", t.ID, t.SpecGeneration)
				var until int64
				found, err := e.State.Get(ctx, marker, &until)
				if err != nil {
					return false, "", err
				}
				now := e.Now().Unix()
				if !found {
					until = min(now, t.UpdatedAt) + domain.HealthReportSeconds
					if until > now {
						if err := e.State.Put(ctx, marker, until); err != nil {
							return false, "", err
						}
					}
				}
				if now < until {
					deferWorkUntil(ctx, time.Unix(until, 0))
					continue
				}
			}
			key := delegateReadinessKey(t, t.DiscussionGeneration, p.Epoch)
			var previous string
			if _, err := e.State.Get(ctx, "task-readiness:"+t.ID, &previous); err != nil {
				return false, "", err
			}
			if previous == key {
				continue
			}
			readiness = append(readiness, t)
		}
	}
	for _, project := range managed {
		if _, needed := priorityDrafts[project.ID]; !needed {
			continue
		}
		drafts, err := e.delegateTasks(ctx, project.ID, domain.Draft)
		if err != nil {
			return false, "", err
		}
		board.observe(project, drafts, domain.Draft)
		for _, t := range drafts {
			if t.SupportFor == nil {
				priorityDrafts[project.ID] = append(priorityDrafts[project.ID], t)
			} else if t.ProjectID == project.ID && t.Status == domain.Draft && delegateReviewable(t) &&
				t.Result == nil && t.LastRunID == "" && t.AssigneeID != me.ID {
				unassigned = append(unassigned, t)
			}
		}
	}
	for _, status := range []domain.Status{domain.Todo, domain.Draft, domain.Backlogged} {
		if me.Founder && status == domain.Backlogged {
			continue
		}
		var queue []domain.Task
		if status == domain.Todo {
			queue = append(readiness, unassigned...)
		} else {
			for _, p := range managed {
				batch, fetched := priorityDrafts[p.ID]
				if status != domain.Draft || !fetched {
					batch, err = e.delegateTasks(ctx, p.ID, status)
					if err != nil {
						return false, "", err
					}
					board.observe(p, batch, status)
				}
				for _, t := range batch {
					if t.ProjectID != p.ID || t.Status != status || !delegateReviewable(t) || t.Result != nil ||
						t.LastRunID != "" || t.AssigneeID == me.ID {
						continue
					}
					if status == domain.Backlogged {
						var d backlogDeferral
						if _, err := e.State.Get(ctx, "backlog-deferral:"+t.ID, &d); err != nil {
							return false, "", err
						}
						if d.Revision == t.Revision && d.Epoch == p.Epoch && d.RevisitAt > e.Now().Unix() {
							deferWorkUntil(ctx, time.Unix(d.RevisitAt, 0))
							continue
						}
					}
					queue = append(queue, t)
				}
			}
		}
		if len(queue) == 0 {
			continue
		}
		sortTasksByPriority(queue)
		for _, t := range queue {
			p := byID[t.ProjectID]
			if t.Status == domain.Todo && t.AssigneeID != "" {
				if acted, err := e.reviewDelegateTask(ctx, c, manual, p, t, nil, board); err != nil || acted {
					return acted, t.ID, err
				}
				continue
			}
			if roster == nil {
				roster, err = api.Call[[]domain.Agent](ctx, e.Client, http.MethodGet, "/v1/agents", nil)
				if err != nil {
					return false, "", err
				}
				// Only collect additional workload context if triage is needed.
				// Treat running work separately from pauses even when a public
				// heartbeat still reports the worker idle.
				for _, p := range managed {
					for _, lane := range []domain.Status{domain.Running, domain.Paused, domain.Completed} {
						err := e.scanDelegateTasks(ctx, p.ID, lane, func(page []domain.Task) {
							board.observe(p, page, lane)
						})
						if err != nil {
							return false, "", err
						}
					}
				}
			}
			candidates := triageWorkers(roster, me, p, t, board.load)
			if len(candidates) == 0 {
				// Worker status changes need not produce a task update.
				deferWorkUntil(ctx, e.Now().Add(time.Duration(domain.HealthReportSeconds+1)*time.Second))
				continue
			}
			if acted, err := e.reviewDelegateTask(ctx, c, manual, p, t, candidates, board); err != nil || acted {
				return acted, t.ID, err
			}
		}
	}
	return false, "", nil
}

func validateDelegateQuestion(launch Launch, reply provider.Reply) error {
	if len(reply.Questions) == 0 {
		return nil
	}
	triage := reply.Triage
	draft := launch.Phase == "task-triage" && reply.Outcome == "reviewed" && triage != nil &&
		triage.Decision == "defer" && len(triage.DependsOn) == 0 && triage.Priority == 0 && triage.Importance == 0 && triage.AssigneeID == "" && triage.Source == nil
	readiness := launch.Phase == "task-readiness" && triage == nil && (reply.Outcome == "blocked" || reply.Outcome == "paused")
	verification := launch.Phase == domain.VerificationRun && triage == nil && reply.Outcome == "paused" && reply.Decision == ""
	if (launch.ExecutorAgent != nil && launch.ExecutorAgent.Founder) || (launch.Task != nil && launch.AgentID != "" && launch.AgentID == launch.Task.AssigneeID) ||
		(!draft && !readiness && !verification) || reply.Action != nil || reply.Description != nil || reply.AcceptanceCriteria != nil ||
		len(reply.Questions) != 1 || len(reply.Questions[0].RespondentIDs) != 0 || strings.Contains(reply.Questions[0].Body, "@{") ||
		domain.CheckText(reply.Questions[0].Body, "question", 8192, true) != nil {
		return domain.Fail(domain.Provider, "Founder direction requires a single unaddressed question with deferred triage, blocked readiness or paused verification and no changes")
	}
	return nil
}

func (e *Engine) applyDelegateText(ctx context.Context, journal *local.Journal, launch Launch, reply provider.Reply) error {
	if launch.Task == nil || launch.Project == nil || reply.Decision != "" || reply.Action != nil {
		return domain.Fail(domain.Provider, "delegate task review omitted its bound task/project context")
	}
	change := func(task domain.Task, operation, kind, reason string, populate func(*domain.TaskChange)) (domain.Task, error) {
		return e.changePrepared(ctx, task, operation, kind, reason, func(r *domain.TaskChange) {
			populate(r)
			if launch.DelegateReviewVersion > 0 {
				r.ProjectEpoch = launch.Project.Epoch
			}
		})
	}
	if len(reply.Questions) != 0 {
		if err := validateDelegateQuestion(launch, reply); err != nil {
			return err
		}
		_, err := change(*launch.Task, journal.ID+".direction", "ask-founder", reply.Questions[0].Body, func(r *domain.TaskChange) {
			r.SpecGeneration = launch.Task.SpecGeneration
		})
		if err != nil {
			return err
		}
		return e.done(ctx, journal)
	}
	if launch.Phase == "task-triage" {
		if reply.Triage == nil || reply.Description != nil || reply.AcceptanceCriteria != nil {
			return domain.Fail(domain.Provider, "task triage requires its exact bounded triage choice, not execution or specification rewriting")
		}
		choice := reply.Triage
		task := *launch.Task
		if len(choice.DependsOn) > 0 {
			policy, err := launch.deferOn(choice.DependsOn)
			if err != nil {
				return err
			}
			// Register the wait in one revision-checked change. A task can
			// already be done by submit time, so never set a local deferral.
			if _, err = change(task, journal.ID+".triage-wait", "coordinate", reply.Summary, func(r *domain.TaskChange) { r.Coordination = policy }); err != nil {
				return err
			}
			return e.done(ctx, journal)
		}
		var err error
		priority := int(choice.Priority)
		if (priority != 0 && priority != task.Priority) || (choice.Importance != 0 && choice.Importance != task.Importance) {
			importance := choice.Importance
			task, err = change(task, journal.ID+".triage-priority", "edit", reply.Summary, func(r *domain.TaskChange) {
				if priority != 0 && priority != task.Priority {
					r.Priority = &priority
				}
				if importance != 0 && importance != task.Importance {
					r.Importance = &importance
				}
			})
			if err != nil {
				return err
			}
		}
		switch choice.Decision {
		case "accept":
			if choice.Source != nil {
				task, err = change(task, journal.ID+".triage-source", "source", reply.Summary, func(r *domain.TaskChange) {
					r.Source = choice.Source
				})
				if err != nil {
					return err
				}
			}
			if task.AssigneeID != choice.AssigneeID {
				task, err = change(task, journal.ID+".triage-assign", "assign", reply.Summary, func(r *domain.TaskChange) {
					r.AgentID = choice.AssigneeID
					if launch.DelegateReviewVersion > 0 {
						r.Provider, r.Model = task.Provider, task.Model
					}
				})
				if err != nil {
					return err
				}
			}
			if task.Status != domain.Todo {
				if _, err = change(task, journal.ID+".triage-status", "status", reply.Summary, func(r *domain.TaskChange) {
					r.Status = domain.Todo
				}); err != nil {
					return err
				}
			}
		case "defer", "decline":
			next := domain.Backlogged
			if choice.Decision == "decline" {
				next = domain.WontDo
			}
			if launch.DelegateReviewVersion == 0 {
				// Preserve the original comment and transition for retained proposals.
				if _, err := commit[domain.Entry](ctx, e, http.MethodPost, api.Path("tasks", task.ID, "entries"), domain.EntryRequest{
					Command: domain.Command{OperationID: journal.ID + ".triage-comment"}, Kind: "comment", Body: reply.Summary,
				}); err != nil {
					return err
				}
				task, err = api.Call[domain.Task](ctx, e.Client, http.MethodGet, api.Path("tasks", task.ID), nil)
				if err != nil {
					return err
				}
			}
			// The status history records the reason. Do not create new discussion
			// or refetch a newer task revision to apply an old decision.
			if task.Status != next {
				task, err = change(task, journal.ID+".triage-status", "status", reply.Summary, func(r *domain.TaskChange) {
					r.Status = next
				})
				if err != nil {
					return err
				}
			}
			if next == domain.Backlogged {
				// Revisit a deferred item on new evidence or at the normal idle
				// research cadence, even after a daemon restart.
				cfg, err := e.currentConfig()
				if err != nil {
					return err
				}
				due := time.Unix(journal.CreatedAt, 0).Add(time.Duration(cfg.ResearchIntervalHours) * time.Hour)
				d := backlogDeferral{Revision: task.Revision, Epoch: launch.Project.Epoch, RevisitAt: due.Unix()}
				if err := e.State.Put(ctx, "backlog-deferral:"+task.ID, d); err != nil {
					return err
				}
				deferWorkUntil(ctx, due)
			}
		default:
			return domain.Fail(domain.Provider, "task triage decision must be accept, defer or decline")
		}
	} else {
		if reply.Triage != nil || reply.Description != nil || reply.AcceptanceCriteria != nil {
			return domain.Fail(domain.Provider, "readiness is an exact independent task specification review")
		}
		discussion := launch.Task.DiscussionGeneration
		if reply.Outcome == "clear" {
			if _, err := change(*launch.Task, journal.ID+".readiness", "approve", reply.Summary, func(r *domain.TaskChange) {
				r.SpecGeneration = launch.Task.SpecGeneration
			}); err != nil {
				return err
			}
		} else {
			// A missing flag (including legacy journals) is ordinary feedback.
			// Only an explicitly informational update uses the reviewed revision.
			feedback := domain.EntryRequest{
				Command: domain.Command{OperationID: journal.ID + ".readiness-feedback"}, Kind: "comment", Body: reply.Summary,
			}
			if !reply.RequestsResponse() && len(reply.Questions) == 0 && launch.Task.Result == nil &&
				launch.ExecutorAgent != nil && !launch.ExecutorAgent.Founder &&
				!strings.ContainsAny(reply.Summary, "?？؟") && !strings.Contains(reply.Summary, "@{") {
				feedback.Informational = true
				feedback.ExpectedRevision = launch.Task.Revision
			}
			if _, err := commit[domain.Entry](ctx, e, http.MethodPost, api.Path("tasks", launch.Task.ID, "entries"), feedback); err != nil {
				return err
			}
			// A committed comment advances discussion exactly once. Count only
			// our own feedback from the original snapshot, including on replay.
			// Using a fresh task here could hide another author's racing reply.
			discussion++
		}
		key := delegateReadinessKey(*launch.Task, discussion, launch.Project.Epoch)
		if err := e.State.Put(ctx, "task-readiness:"+launch.Task.ID, key); err != nil {
			return err
		}
	}
	return e.done(ctx, journal)
}

func improvementContent(task domain.Task) string {
	if task.Source == nil && task.BuildID == "" {
		return ""
	}
	raw, _ := json.Marshal(struct {
		Source  *domain.TaskSource `json:"source"`
		BuildID string             `json:"build_id"`
	}{task.Source, task.BuildID})
	return string(raw)
}
