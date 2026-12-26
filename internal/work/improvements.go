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

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

func sortTasksByPriority(tasks []domain.Task) {
	slices.SortStableFunc(tasks, func(a, b domain.Task) int {
		if a.Priority != b.Priority {
			return b.Priority - a.Priority
		}
		if a.Importance != b.Importance {
			return b.Importance - a.Importance
		}
		if a.CreatedAt < b.CreatedAt {
			return -1
		}
		if a.CreatedAt > b.CreatedAt {
			return 1
		}
		return 0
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
	base := "/v1/tasks?project=" + url.QueryEscape(projectID) + "&status=" + url.QueryEscape(string(status)) + "&limit=200"
	var tasks []domain.Task
	for path := base; ; {
		page, err := api.Call[domain.Page[domain.Task]](ctx, e.Client, http.MethodGet, path, nil)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, page.Items...)
		if page.NextCursor == "" {
			break
		}
		path = base + "&cursor=" + url.QueryEscape(page.NextCursor)
	}
	sortTasksByPriority(tasks)
	return tasks, nil
}

func (e *Engine) delegateStep(ctx context.Context, c config.Worker, manual bool, me domain.Agent) (bool, string, error) {
	projects, err := api.Call[[]domain.Project](ctx, e.Client, http.MethodGet, "/v1/projects", nil)
	if err != nil {
		return false, "", err
	}
	for _, project := range projects {
		if project.Archived || project.ID == domain.AdhocProjectID || (!me.Founder && !slices.Contains(project.Delegates, me.ID)) {
			continue
		}
		internal, err := internalDeliveryProject(ctx, e.Client, project.ID)
		if err != nil {
			return false, "", err
		}
		if !internal {
			continue
		}
		drafts, err := e.delegateTasks(ctx, project.ID, domain.Draft)
		if err != nil {
			return false, "", err
		}
		for _, task := range drafts {
			if task.ArchivedAt != 0 || task.Repetitive || task.ActiveRun != nil || task.Waiting != nil ||
				strings.TrimSpace(task.Description) == "" || strings.TrimSpace(task.AcceptanceCriteria) == "" {
				continue
			}
			launch, err := e.launch(ctx, "task-triage", &task)
			if err != nil {
				return false, "", err
			}
			// A directed comment can predate a formal wait. Leave this task
			// alone and review other candidates without spending a model call.
			if domain.HasOpenQuestions(launch.Discussion) {
				continue
			}
			agents, err := api.Call[[]domain.Agent](ctx, e.Client, http.MethodGet, "/v1/agents", nil)
			if err != nil {
				return false, "", err
			}
			soleApprover := task.Policy.IndependentReadiness && me.Founder && len(project.Delegates) == 0
			for _, agent := range agents {
				if !agent.Active || agent.Banned || (soleApprover && agent.ID == me.ID) {
					continue
				}
				if len(launch.CandidateAgents) < 32 {
					launch.CandidateAgents = append(launch.CandidateAgents, agent)
				}
			}
			_, err = e.text(ctx, c, launch, manual)
			var fenced textResponseFenced
			if errors.As(err, &fenced) {
				continue
			}
			return true, task.ID, err
		}
		candidates, err := e.delegateTasks(ctx, project.ID, domain.Todo)
		if err != nil {
			return false, "", err
		}
		for _, task := range candidates {
			if task.AssigneeID == me.ID || task.AssigneeID == "" || task.ArchivedAt != 0 || task.Repetitive ||
				task.Readiness != nil || task.ActiveRun != nil || task.Waiting != nil ||
				strings.TrimSpace(task.Description) == "" || strings.TrimSpace(task.AcceptanceCriteria) == "" ||
				!domain.EligibleApprover(me, project, task, false) {
				continue
			}
			key := fmt.Sprintf("%d:%d:%d", task.SpecGeneration, task.DiscussionGeneration, project.Epoch)
			var previous string
			_, err := e.State.Get(ctx, "task-readiness:"+task.ID, &previous)
			if err != nil {
				return false, "", err
			}
			if previous == key {
				continue
			}
			launch, err := e.launch(ctx, "task-readiness", &task)
			if err != nil {
				return false, "", err
			}
			if domain.HasOpenQuestions(launch.Discussion) {
				continue
			}
			_, err = e.text(ctx, c, launch, manual)
			var fenced textResponseFenced
			if errors.As(err, &fenced) {
				continue
			}
			return true, task.ID, err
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
		triage.Decision == "defer" && triage.Priority == 0 && triage.Importance == 0 && triage.AssigneeID == "" && triage.Source == nil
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
	if len(reply.Questions) != 0 {
		if err := validateDelegateQuestion(launch, reply); err != nil {
			return err
		}
		_, err := e.changePrepared(ctx, *launch.Task, journal.ID+".direction", "ask-founder", reply.Questions[0].Body, func(r *domain.TaskChange) {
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
		var err error
		if (choice.Priority != 0 && choice.Priority != task.Priority) || (choice.Importance != 0 && choice.Importance != task.Importance) {
			priority := choice.Priority
			importance := choice.Importance
			task, err = e.changePrepared(ctx, task, journal.ID+".triage-priority", "edit", reply.Summary, func(r *domain.TaskChange) {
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
				task, err = e.changePrepared(ctx, task, journal.ID+".triage-source", "source", reply.Summary, func(r *domain.TaskChange) {
					r.Source = choice.Source
				})
				if err != nil {
					return err
				}
			}
			if task.AssigneeID != choice.AssigneeID {
				task, err = e.changePrepared(ctx, task, journal.ID+".triage-assign", "assign", reply.Summary, func(r *domain.TaskChange) {
					r.AgentID = choice.AssigneeID
				})
				if err != nil {
					return err
				}
			}
			if _, err = e.changePrepared(ctx, task, journal.ID+".triage-status", "status", reply.Summary, func(r *domain.TaskChange) {
				r.Status = domain.Todo
			}); err != nil {
				return err
			}
		case "defer":
			if _, err := commit[domain.Entry](ctx, e, http.MethodPost, api.Path("tasks", task.ID, "entries"), domain.EntryRequest{
				Command: domain.Command{OperationID: journal.ID + ".triage-comment"}, Kind: "comment", Body: reply.Summary,
			}); err != nil {
				return err
			}
			task, err = api.Call[domain.Task](ctx, e.Client, http.MethodGet, api.Path("tasks", task.ID), nil)
			if err != nil {
				return err
			}
			if _, err = e.changePrepared(ctx, task, journal.ID+".triage-status", "status", reply.Summary, func(r *domain.TaskChange) {
				r.Status = domain.Backlogged
			}); err != nil {
				return err
			}
		case "decline":
			if _, err := commit[domain.Entry](ctx, e, http.MethodPost, api.Path("tasks", task.ID, "entries"), domain.EntryRequest{
				Command: domain.Command{OperationID: journal.ID + ".triage-comment"}, Kind: "comment", Body: reply.Summary,
			}); err != nil {
				return err
			}
			task, err = api.Call[domain.Task](ctx, e.Client, http.MethodGet, api.Path("tasks", task.ID), nil)
			if err != nil {
				return err
			}
			if _, err = e.changePrepared(ctx, task, journal.ID+".triage-status", "status", reply.Summary, func(r *domain.TaskChange) {
				r.Status = domain.WontDo
			}); err != nil {
				return err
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
			if _, err := e.changePrepared(ctx, *launch.Task, journal.ID+".readiness", "approve", reply.Summary, func(r *domain.TaskChange) {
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
		key := fmt.Sprintf("%d:%d:%d", launch.Task.SpecGeneration, discussion, launch.Project.Epoch)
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
