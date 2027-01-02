package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

type preparation struct {
	Stage               string `json:"stage"`
	ContentHash         string `json:"content_hash"`
	LastReview          string `json:"last_review"`
	SignoffSpec         int64  `json:"signoff_spec"`
	SignoffEpoch        int64  `json:"signoff_epoch"`
	SignoffNotifiedAll  bool   `json:"signoff_notified_all,omitempty"`
	SignoffUnknownUntil int64  `json:"signoff_unknown_until,omitempty"`
}

func contentHash(task domain.Task) string {
	data, _ := json.Marshal(struct {
		Title, Description, Criteria, Assignee, Provider, Model string
		Policy                                                  domain.ApprovalPolicy
		Retry                                                   domain.RetryPolicy
		InputFiles                                              []domain.FileReference
		PublicationPins                                         []domain.PublicationPin
		Recurrence                                              *domain.RecurrenceRule
		SkipVerification                                        bool                     `json:",omitempty"`
		Coordination                                            *domain.TaskCoordination `json:",omitempty"`
		DependencyRevision                                      int64                    `json:",omitempty"`
	}{task.Title, task.Description, task.AcceptanceCriteria, task.AssigneeID, task.Provider, task.Model, task.Policy, task.RetryPolicy, task.InputFiles, task.PublicationPins, task.Recurrence, task.SkipsVerification(), task.Coordination, task.DependencyRevision})
	return domain.Hash(string(data) + improvementContent(task))
}

func reviewKey(task domain.Task, phase string) string {
	return fmt.Sprintf("%s:%s:%d", phase, contentHash(task), task.DiscussionGeneration)
}

func (e *Engine) prepare(ctx context.Context, c config.Worker, task domain.Task, manual bool) (bool, error) {
	return e.prepareTask(ctx, c, task, manual, true)
}

func (e *Engine) prepareTask(ctx context.Context, c config.Worker, task domain.Task, manual, allowExecute bool) (bool, error) {
	if err := dependencyHold(task); err != nil {
		return false, err
	}
	launch, err := e.launch(ctx, "scope", &task)
	if err != nil {
		return false, err
	}
	if err := e.phaseHealth(ctx, "preparing", &launch, "", 120, false); err != nil {
		return false, err
	}
	project := *launch.Project
	if project.Archived {
		return false, domain.Fail(domain.Prerequisite, "project is archived")
	}
	if task.ManagementKey != "" {
		if task.Status == domain.Paused && task.Waiting == nil {
			return false, domain.Fail(domain.Prerequisite, "inspection was explicitly paused")
		}
		if acted, err := e.staleInspection(ctx, task, project); acted || err != nil {
			return acted, err
		}
		if task.Readiness == nil {
			return false, domain.Fail(domain.Prerequisite, "management readiness was withdrawn")
		}
	}
	// A comment may already need a reply even if the assignee has not yet
	// filed a wait. Skip preparation and leave attention processing available.
	// A wait on one task belongs in the scan's blocker list. Publishing it
	// immediately would report an agent-wide outage while we scan other work.
	if domain.HasOpenQuestions(launch.Discussion) {
		return false, domain.Fail(domain.Prerequisite, "awaiting a reply in the task discussion")
	}
	ready := task.Readiness != nil && task.Readiness.SpecGeneration == task.SpecGeneration && task.Readiness.ProjectEpoch == project.Epoch
	if task.Waiting != nil {
		switch task.Waiting.Kind {
		case "clarification":
			if !hasAnswers(task, launch.Discussion) {
				return false, domain.Fail(domain.Prerequisite, "awaiting replies from the requested respondents")
			}
		case "retry":
			if task.NextAttemptAt > e.Now().Unix() {
				deferWorkUntil(ctx, time.Unix(task.NextAttemptAt, 0))
				return false, domain.Fail(domain.Prerequisite, "retry backoff has not elapsed")
			}
			if task.UnsafeRetry && (task.RetryApproval == nil || task.RetryApproval.SpecGeneration != task.SpecGeneration || task.RetryApproval.ProjectEpoch != project.Epoch || task.RetryApproval.RunID != task.LastRunID || task.RetryApproval.Attempt != task.Attempts+1) {
				if err := e.waitingActivity(ctx, "retry"); err != nil {
					return false, err
				}
				cause := domain.Fail(domain.Prerequisite, "exact unsafe-retry approval is required")
				return false, e.permissionBlocked(ctx, c, launch, "retry-approval", cause)
			}
			if task.Failures >= task.RetryPolicy.MaxRetries+1 {
				return false, domain.Fail(domain.Prerequisite, "approved failure retry budget is exhausted")
			}
		default:
			return false, domain.Fail(domain.Prerequisite, "recorded waiting condition is unresolved")
		}
	}
	if ready || task.Waiting != nil {
		if ready && allowExecute {
			task, _, err = e.workspace(ctx, c, task)
			if err != nil {
				return false, err
			}
			launch.Task = &task
		}
		if task.Clarity == nil || task.Clarity.SpecGeneration != task.SpecGeneration || task.Clarity.DiscussionGeneration != task.DiscussionGeneration || task.Clarity.ProjectEpoch != project.Epoch || task.Waiting != nil {
			launch.Phase = "preflight"
			_, err := e.text(ctx, c, launch, manual)
			return true, err
		}
		if ready {
			if !allowExecute {
				return false, nil
			}
			return true, e.execute(ctx, c, task, launch, manual)
		}
	}
	var prep preparation
	_, err = e.State.Get(ctx, "preparation:"+task.ID, &prep)
	if err != nil {
		return false, err
	}
	if prep.Stage == "" || prep.ContentHash != contentHash(task) {
		prep = preparation{Stage: "scope", ContentHash: contentHash(task)}
	}
	if prep.Stage == "signoff" {
		if allowExecute {
			task, _, err = e.workspace(ctx, c, task)
			if err != nil {
				return false, err
			}
		}
		changed, err := e.requestSignoff(ctx, task, project, &prep)
		if err != nil {
			return false, err
		}
		if changed {
			return true, e.State.Put(ctx, "preparation:"+task.ID, prep)
		}
		return false, domain.Fail(domain.Prerequisite, "current specification awaits authorized readiness sign-off")
	}
	if prep.LastReview == reviewKey(task, prep.Stage) {
		return false, domain.Fail(domain.Prerequisite, "preparation is waiting for meaningful new discussion")
	}
	launch.Phase = prep.Stage
	_, err = e.text(ctx, c, launch, manual)
	return true, err
}

func hasAnswers(task domain.Task, entries []domain.Entry) bool {
	return len(clarificationReview(task, entries).MissingQuestionIDs) == 0
}

type clarificationContext struct {
	Required           bool                `json:"required"`
	AnswersByQuestion  map[string][]string `json:"answers_by_question"`
	MissingQuestionIDs []string            `json:"missing_question_ids"`
}

func clarificationReview(task domain.Task, entries []domain.Entry) clarificationContext {
	review := clarificationContext{AnswersByQuestion: map[string][]string{}, MissingQuestionIDs: []string{}}
	if task.Waiting == nil || task.Waiting.Kind != "clarification" {
		return review
	}
	review.Required = true
	questions := make(map[string]domain.Entry, len(task.Waiting.QuestionIDs))
	for _, questionID := range task.Waiting.QuestionIDs {
		review.AnswersByQuestion[questionID] = []string{}
	}
	for _, entry := range entries {
		if _, waiting := review.AnswersByQuestion[entry.ID]; waiting && entry.TaskID == task.ID {
			questions[entry.ID] = entry
		}
	}
	// RequestedIDs is the union across questions. A reply from someone
	// addressed only on another question cannot settle this one.
	for _, reply := range entries {
		if q, ok := questions[reply.ParentID]; ok && domain.AnswersQuestion(q, reply) && slices.Contains(task.Waiting.RequestedIDs, reply.AuthorID) {
			review.AnswersByQuestion[q.ID] = append(review.AnswersByQuestion[q.ID], reply.ID)
		}
	}
	for _, questionID := range task.Waiting.QuestionIDs {
		if len(review.AnswersByQuestion[questionID]) == 0 {
			review.MissingQuestionIDs = append(review.MissingQuestionIDs, questionID)
		}
	}
	return review
}

func (launch Launch) isPreparation() bool {
	return launch.Task != nil && slices.Contains([]string{"scope", "acceptance", "preflight"}, launch.Phase)
}

func validatePreparationReply(launch Launch, reply provider.Reply) error {
	if !launch.isPreparation() {
		return nil
	}
	if reply.Outcome != "clear" {
		if len(reply.Questions) == 0 {
			return domain.Fail(domain.Provider, "blocked preparation must identify actionable questions")
		}
		return nil
	}
	if len(reply.Questions) != 0 {
		return domain.Fail(domain.Provider, "clear preparation cannot also publish blocking questions")
	}
	review := clarificationReview(*launch.Task, launch.Discussion)
	if !review.Required {
		if len(reply.AnswerIDs) != 0 {
			return domain.Fail(domain.Provider, "preparation has no current clarification requiring answer references")
		}
		return nil
	}
	if len(review.MissingQuestionIDs) != 0 {
		return domain.Fail(domain.Provider, "clear preparation omitted an unanswered current clarification")
	}
	remaining := map[string]bool{}
	for question := range review.AnswersByQuestion {
		remaining[question] = true
	}
	for _, id := range reply.AnswerIDs {
		found := false
		for question, answers := range review.AnswersByQuestion {
			if slices.Contains(answers, id) {
				delete(remaining, question)
				found = true
				break
			}
		}
		if !found {
			return domain.Fail(domain.Provider, "preparation answer must be an actual current reply from a requested respondent")
		}
	}
	if len(remaining) != 0 {
		return domain.Fail(domain.Provider, "clear preparation must reference a current answer to every blocking question")
	}
	return nil
}

func (e *Engine) applyText(ctx context.Context, j *local.Journal, launch Launch, reply provider.Reply) (err error) {
	reply.OmitInvalidPreference()
	if err := validateTextPhase(launch, reply); err != nil {
		if domain.AsFault(err).Code == domain.Provider {
			return e.rejectTextResponse(ctx, j, launch, err)
		}
		return err
	}
	defer func() {
		if err == nil {
			err = e.resolveTextRetry(ctx, launch)
			if err == nil && j.State == "done" {
				e.tryPreferredModel(ctx, j, reply.Preferences)
			}
		}
	}()
	if j.State == "reply-prepared" {
		// Previously saved replies may predate the current envelope.
		// Conversation continuations have a separate reconciliation path.
		if len(j.Reply) != 0 && reply.Action == nil {
			if err := reply.Validate(); err != nil {
				return e.rejectTextResponse(ctx, j, launch, err)
			}
		}
		if err := validatePreparationReply(launch, reply); err != nil {
			return e.rejectTextResponse(ctx, j, launch, err)
		}
		if handled, err := e.preflightAcceptance(ctx, j, launch, reply); handled || err != nil {
			return err
		}
	}
	if err := e.phaseHealth(ctx, "applying", &launch, j.ID, 30, true); err != nil {
		return err
	}
	defer func() {
		// A phase-specific check may discover an invalid target only
		// after reading current state. Use the same bounded correction
		// path only if no write could have escaped.
		if err != nil && domain.AsFault(err).Code == domain.Provider && unappliedText(*j, launch) {
			err = e.rejectTextResponse(ctx, j, launch, err)
			return
		}
		if err != nil && slices.Contains([]domain.Code{domain.Conflict, domain.Denied, domain.NotFound, domain.Invalid}, domain.AsFault(err).Code) {
			// Never silently retire a partially delivered batch. In particular
			// the next scan must not regenerate earlier successful effects.
			if _, received, checkErr := e.State.JournalProgress(ctx, j.ID); checkErr != nil || received > 0 {
				err = errors.Join(err, checkErr)
				return
			}
			j.State, j.Problem = "stale", "prepared text decision could not apply to the current context; evidence retained"
			err = errors.Join(err, e.State.SaveJournal(ctx, *j))
		}
	}()
	if reply.Decision != "" {
		return domain.Fail(domain.Provider, "text-only responses cannot make verification decisions")
	}
	if reply.Action != nil {
		return e.queueConversationAction(ctx, j, launch, reply)
	}
	switch launch.Phase {
	case "task-triage", "task-readiness":
		return e.applyDelegateText(ctx, j, launch, reply)
	case "onboarding":
		if reply.Outcome != "reviewed" || len(reply.Questions) != 0 {
			return domain.Fail(domain.Provider, "onboarding requires a complete bounded capability review")
		}
		inventory, err := e.State.Inventory(ctx)
		if err != nil {
			return err
		}
		if inventory.Hash() != launch.InventoryHash {
			j.State = "stale"
			return e.State.SaveJournal(ctx, *j)
		}
		if err := e.State.Put(ctx, "initial-review", launch.InventoryHash); err != nil {
			return err
		}
	case "scope", "acceptance", "preflight":
		if launch.Task == nil {
			return domain.Fail(domain.Internal, "task review omitted its bound context")
		}
		if !slices.Contains([]string{"clear", "blocked", "paused"}, reply.Outcome) {
			return domain.Fail(domain.Provider, "task review returned an execution outcome")
		}
		// A prerequisite may be withdrawn and accepted again without
		// changing the specification or discussion. Check every refreshed
		// snapshot, including replays, before adopting its newer revision.
		readReviewedTask := func() (domain.Task, error) {
			current, err := api.Call[domain.Task](ctx, e.Client, http.MethodGet, api.Path("tasks", launch.Task.ID), nil)
			if err == nil && current.DependencyRevision != launch.Task.DependencyRevision {
				return domain.Task{}, domain.Fail(domain.Conflict, "prerequisites changed during task review")
			}
			return current, err
		}
		current, err := readReviewedTask()
		if err != nil {
			return err
		}
		plan, err := e.planQuestions(ctx, current, reply.Questions)
		if err != nil {
			return err
		}
		if j.State == "reply-prepared" {
			if current.SpecGeneration != launch.Task.SpecGeneration || current.DiscussionGeneration != launch.Task.DiscussionGeneration {
				return domain.Fail(domain.Conflict, "task changed during semantic review")
			}
			j.State = "applying"
			if err := e.State.SaveJournal(ctx, *j); err != nil {
				return err
			}
		}
		task := *launch.Task
		edited := false
		preserveReworkReadiness := launch.Phase == "preflight" && task.Result != nil && task.Waiting == nil &&
			launch.Project != nil && task.Readiness != nil && task.Readiness.SpecGeneration == task.SpecGeneration &&
			task.Readiness.ProjectEpoch == launch.Project.Epoch
		if !preserveReworkReadiness && ((reply.Description != nil && *reply.Description != task.Description) || (reply.AcceptanceCriteria != nil && *reply.AcceptanceCriteria != task.AcceptanceCriteria)) {
			task, err = e.changePrepared(ctx, task, j.ID+".edit", "edit", "incorporated reviewed clarification into the current task specification", func(r *domain.TaskChange) {
				r.Description = reply.Description
				r.AcceptanceCriteria = reply.AcceptanceCriteria
			})
			if err != nil {
				return err
			}
			edited = true
		}
		if len(reply.Questions) != 0 {
			waiting, err := e.commitQuestions(ctx, j, task, plan)
			if err != nil {
				return err
			}
			task, err = readReviewedTask()
			if err != nil {
				return err
			}
			expectedSpec := launch.Task.SpecGeneration
			if edited {
				expectedSpec++
			}
			if task.SpecGeneration != expectedSpec {
				return domain.Fail(domain.Conflict, "task specification changed before recording questions")
			}
			task, err = e.changePrepared(ctx, task, j.ID+".waiting", "waiting", reply.Summary, func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration; r.Waiting = waiting })
			if err != nil {
				return err
			}
		} else {
			if reply.Outcome != "clear" {
				return domain.Fail(domain.Provider, "blocked review must publish actionable questions")
			}
			task, err = readReviewedTask()
			if err != nil {
				return err
			}
			expectedSpec := launch.Task.SpecGeneration
			if edited {
				expectedSpec++
			}
			if task.SpecGeneration != expectedSpec || task.DiscussionGeneration != launch.Task.DiscussionGeneration {
				return domain.Fail(domain.Conflict, "reviewed specification/discussion is no longer current")
			}
			if launch.Phase == "preflight" || task.Waiting != nil {
				task, err = e.changePrepared(ctx, task, j.ID+".clarity", "clarity", reply.Summary, func(r *domain.TaskChange) { r.SpecGeneration = task.SpecGeneration; r.AnswerIDs = reply.AnswerIDs })
				if err != nil {
					return err
				}
				if err := e.acknowledgeReviewFeedback(ctx, j, launch, task); err != nil {
					return err
				}
			}
		}
		var prep preparation
		_, err = e.State.Get(ctx, "preparation:"+task.ID, &prep)
		if err != nil {
			return err
		}
		prep.ContentHash = contentHash(task)
		prep.LastReview = reviewKey(task, launch.Phase)
		if len(reply.Questions) != 0 {
			if prep.Stage == "" {
				prep.Stage = "scope"
			}
		} else if launch.Phase == "scope" {
			prep.Stage = "acceptance"
		} else if launch.Phase == "acceptance" {
			prep.Stage = "signoff"
		} else if prep.Stage == "" {
			prep.Stage = "scope"
		}
		if err := e.State.Put(ctx, "preparation:"+task.ID, prep); err != nil {
			return err
		}
		if _, err := commit[domain.Entry](ctx, e, "POST", api.Path("tasks", task.ID, "entries"), domain.EntryRequest{Command: domain.Command{OperationID: j.ID + ".worklog"}, Kind: "worklog", Body: "Preparation/review: " + reply.Summary}); err != nil {
			return err
		}
	case "request":
		if launch.Message == nil || launch.Message.Request == nil || reply.Outcome != "responded" {
			return domain.Fail(domain.Provider, "request decision omitted its exact supplied request")
		}
		source, err := api.Call[domain.Message](ctx, e.Client, "GET", api.Path("messages", launch.Message.ID), nil)
		if err != nil {
			return err
		}
		if reply.MessageRead {
			if _, err := commit[domain.Message](ctx, e, "POST", api.Path("messages", source.ID, "read"),
				domain.MessageReadRequest{Command: domain.Command{OperationID: j.ID + ".read"}}); err != nil {
				return err
			}
		}
		state := "declined"
		switch reply.RequestDecision {
		case "accept":
			if launch.Task == nil || launch.Task.AssigneeID != e.Client.Credential.AgentID ||
				launch.Task.Status != domain.Todo || launch.Project == nil || launch.Task.Readiness == nil ||
				launch.Task.Readiness.SpecGeneration != launch.Task.SpecGeneration || launch.Task.Readiness.ProjectEpoch != launch.Project.Epoch {
				return domain.Fail(domain.Provider, "accepting operational execution requires an existing current approved assigned task")
			}
			state = "accepted"
		case "defer":
			state = "deferred"
		case "decline":
		case "answer":
			if source.Request.Action.TaskID != "" {
				return domain.Fail(domain.Provider, "a tool-disabled answer cannot fulfill a linked execution request")
			}
			state = "accepted"
		default:
			return domain.Fail(domain.Provider, "request review has no supported decision")
		}
		decided, err := commit[domain.Message](ctx, e, "POST", api.Path("messages", source.ID, "request"),
			domain.MessageActionReport{Command: domain.Command{OperationID: j.ID + ".decision", ExpectedRevision: source.Revision}, State: state, Reason: neutralMentions(reply.Summary)})
		if err != nil {
			if state == "accepted" && reply.RequestDecision == "accept" && reply.Preferences == nil &&
				unappliedText(*j, launch) && domain.AsFault(err).Code == domain.Prerequisite {
				// Confirm a rejected acceptance is still queued before
				// isolating it. A lost or ambiguous receipt stays fenced.
				current, checkErr := api.Call[domain.Message](ctx, e.Client, "GET", api.Path("messages", source.ID), nil)
				if checkErr == nil && current.ID == source.ID && current.Revision == source.Revision &&
					current.RecipientID == e.Client.Credential.AgentID && current.Request != nil && current.Request.State == "queued" &&
					current.Request.Action.TaskID == launch.Task.ID {
					if effects, inspectErr := e.State.HasJournalWrites(ctx, j.ID, j.ID+".decision"); inspectErr != nil || effects {
						return errors.Join(err, inspectErr)
					}
					return e.waitForPrerequisite(ctx, j, launch)
				}
			}
			return err
		}
		if reply.RequestDecision == "answer" {
			if _, err := commit[domain.Message](ctx, e, "POST", api.Path("messages", source.ID, "request"),
				domain.MessageActionReport{Command: domain.Command{OperationID: j.ID + ".answered", ExpectedRevision: decided.Revision}, State: "completed", Reason: neutralMentions(reply.Summary)}); err != nil {
				return err
			}
		}
	case "message":
		if launch.RoomMessage != nil {
			if reply.Outcome != "responded" || len(reply.Questions) != 0 {
				return domain.Fail(domain.Provider, "room message reply must be a tool-disabled text response")
			}
			if err := e.validateRoomConversationSource(ctx, launch); err != nil {
				var previous proposal
				found, stateErr := e.State.Get(ctx, "proposal:"+j.ID+".receipt", &previous)
				if stateErr != nil {
					return stateErr
				}
				if found && len(previous.Result) != 0 {
					return e.done(ctx, j)
				}
				return err
			}
			if reply.MessageRead {
				if _, err := commit[domain.RoomMessage](ctx, e, "POST", api.Path("room-messages", launch.RoomMessage.ID, "read"),
					domain.MessageReadRequest{Command: domain.Command{OperationID: j.ID + ".read"}}); err != nil {
					return errors.Join(domain.Fail(domain.Prerequisite, "explicit room message read acknowledgement remains pending; reconcile the exact receipt without another model call"), err)
				}
			}
			if err := e.sendRoomConversationReply(ctx, j.ID+".reply", *launch.RoomMessage, reply); err != nil {
				return err
			}
			rev := int64(1)
			if launch.RoomDelivery != nil && launch.RoomDelivery.Revision > 0 {
				rev = launch.RoomDelivery.Revision
			}
			if _, err := commit[domain.RoomDelivery](ctx, e, "POST", api.Path("room-deliveries", launch.RoomMessage.ID, "receipt"),
				domain.RoomDeliveryReceipt{Command: domain.Command{OperationID: j.ID + ".receipt", ExpectedRevision: rev}, State: "handled"}); err != nil {
				return err
			}
			break
		}
		if launch.Message == nil || launch.Message.Kind != "direct" || reply.Outcome != "responded" || len(reply.Questions) != 0 {
			return domain.Fail(domain.Provider, "message reply must be a tool-disabled text response")
		}
		source, err := api.Call[domain.Message](ctx, e.Client, "GET", api.Path("messages", launch.Message.ID), nil)
		if err != nil {
			return err
		}
		if source.State != "pending" {
			var previous proposal
			found, err := e.State.Get(ctx, "proposal:"+j.ID+".receipt", &previous)
			if err != nil {
				return err
			}
			if found && len(previous.Result) != 0 {
				return e.done(ctx, j)
			}
			return domain.Fail(domain.Conflict, "message disposition changed during response")
		}
		if reply.MessageRead {
			if _, err := commit[domain.Message](ctx, e, "POST", api.Path("messages", source.ID, "read"), domain.MessageReadRequest{Command: domain.Command{OperationID: j.ID + ".read"}}); err != nil {
				return errors.Join(domain.Fail(domain.Prerequisite, "explicit message read acknowledgement remains pending; reconcile the exact receipt without another model call"), err)
			}
		}
		if err := e.sendConversationReply(ctx, j.ID+".reply", source, reply); err != nil {
			return err
		}
		if _, err := commit[domain.Message](ctx, e, "POST", api.Path("messages", source.ID, "receipt"), domain.MessageReceipt{Command: domain.Command{OperationID: j.ID + ".receipt", ExpectedRevision: source.Revision}, State: "handled"}); err != nil {
			return err
		}
	case "attention":
		if launch.Attention == nil || launch.Task == nil || reply.Outcome != "responded" || len(reply.Questions) != 0 {
			return domain.Fail(domain.Provider, "attention reply must be scoped text")
		}
		// Listing a bounded discussion again can never find a source beyond
		// the cutoff. Resolve its exact current generation and assignment.
		source, _, err := e.currentAttention(ctx, *launch.Attention)
		if err != nil {
			return err
		}
		if source.TaskID != launch.Task.ID {
			return domain.Fail(domain.Conflict, "attention reply changed tasks")
		}
		body, err := conversationBody(reply)
		if err != nil {
			return err
		}
		if _, err := commit[domain.Entry](ctx, e, "POST", api.Path("tasks", source.TaskID, "entries"), domain.EntryRequest{Command: domain.Command{OperationID: j.ID + ".reply"}, Kind: "comment", ParentID: source.ID, Body: body}); err != nil {
			return err
		}
		if _, err := commit[domain.Attention](ctx, e, "POST", api.Path("attention", source.ID), domain.AttentionRequest{Command: domain.Command{OperationID: j.ID + ".receipt"}, Generation: source.Generation, State: "handled"}); err != nil {
			return err
		}
	case "responsibility":
		if err := e.applyResponsibilityReply(ctx, j.ID, launch, reply); err != nil {
			return err
		}
	case "research":
		if launch.Task == nil || reply.Outcome != "researched" {
			return domain.Fail(domain.Provider, "idle research cannot execute tasks")
		}
		if len(reply.Questions) != 0 {
			if _, err := e.publishQuestions(ctx, j, *launch.Task, reply.Questions); err != nil {
				return err
			}
		}
		if err := e.State.Put(ctx, "last-research", e.Now().UTC().Unix()); err != nil {
			return err
		}
	default:
		return domain.Fail(domain.Internal, "unknown text launch phase")
	}
	return e.done(ctx, j)
}

type questionPlan struct {
	waiting *domain.Waiting
	bodies  []string
}

// Plan the entire batch before committing an edit or publishing the first
// question. A later invalid respondent must not strand earlier writes.
func (e *Engine) planQuestions(ctx context.Context, task domain.Task, questions []provider.Question) (*questionPlan, error) {
	if len(questions) == 0 {
		return nil, nil
	}
	project, err := api.Call[domain.Project](ctx, e.Client, "GET", api.Path("projects", task.ProjectID), nil)
	if err != nil {
		return nil, err
	}
	agents, err := api.Call[[]domain.Agent](ctx, e.Client, "GET", "/v1/agents", nil)
	if err != nil {
		return nil, err
	}
	waiting := &domain.Waiting{Kind: "clarification", Reason: "clarify the published blocking questions", RequestedIDs: []string{}, QuestionIDs: []string{}}
	plan := &questionPlan{waiting: waiting}
	active := make(map[string]bool, len(agents))
	names := make(map[string]int, len(agents))
	for _, agent := range agents {
		if agent.Active {
			active[agent.ID] = true
			names[strings.ToLower(agent.Name)]++
		}
	}
	for _, question := range questions {
		for _, token := range domain.MentionTokens(question.Body) {
			if domain.MentionID(token) {
				if active[token] {
					continue
				}
			} else if names[strings.ToLower(token)] == 1 {
				continue
			}
			return nil, domain.Fail(domain.Provider, "question includes an unknown or ambiguous mention")
		}
		respondents := slices.Clone(question.RespondentIDs)
		if len(respondents) == 0 {
			for _, agent := range agents {
				if agent.Active && agent.Founder {
					respondents = append(respondents, agent.ID)
					break
				}
			}
			if len(respondents) == 0 {
				respondents = append(respondents, project.Delegates...)
			}
		}
		body := question.Body
		for _, id := range respondents {
			if id == e.Client.Credential.AgentID {
				return nil, domain.Fail(domain.Provider, "worker must ask an identified responsible actor rather than itself")
			}
			if !active[id] {
				return nil, domain.Fail(domain.Provider, "question named an unknown or revoked respondent")
			}
			if !strings.Contains(body, "@{"+id+"}") {
				body += " @{" + id + "}"
			}
			if !slices.Contains(waiting.RequestedIDs, id) {
				waiting.RequestedIDs = append(waiting.RequestedIDs, id)
			}
		}
		if len(respondents) == 0 {
			return nil, domain.Fail(domain.Prerequisite, "no active respondent can route this clarification")
		}
		if len(waiting.RequestedIDs) > 32 || domain.CheckText(body, "question", 65536, true) != nil {
			return nil, domain.Fail(domain.Provider, "question batch exceeds the clarification contract")
		}
		plan.bodies = append(plan.bodies, body)
	}
	return plan, nil
}

func (e *Engine) publishQuestions(ctx context.Context, j *local.Journal, task domain.Task, questions []provider.Question) (*domain.Waiting, error) {
	plan, err := e.planQuestions(ctx, task, questions)
	if err != nil || plan == nil {
		return nil, err
	}
	return e.commitQuestions(ctx, j, task, plan)
}

func (e *Engine) commitQuestions(ctx context.Context, j *local.Journal, task domain.Task, plan *questionPlan) (*domain.Waiting, error) {
	waiting := plan.waiting
	for i, body := range plan.bodies {
		entry, err := commit[domain.Entry](ctx, e, "POST", api.Path("tasks", task.ID, "entries"), domain.EntryRequest{Command: domain.Command{OperationID: fmt.Sprintf("%s.question%d", j.ID, i)}, Kind: "comment", Body: body})
		if err != nil {
			return nil, err
		}
		waiting.QuestionIDs = append(waiting.QuestionIDs, entry.ID)
	}
	return waiting, nil
}

// A delegate can pause without changing the task or project. Only cache the
// route once all eligible recipients have a notice. Recipient-specific
// operation IDs deduplicate rechecks, including after a worker restart.
func (e *Engine) requestSignoff(ctx context.Context, task domain.Task, project domain.Project, prep *preparation) (bool, error) {
	current := prep.SignoffSpec == task.SpecGeneration && prep.SignoffEpoch == project.Epoch
	if current && prep.SignoffNotifiedAll {
		return false, nil
	}
	agents, err := api.Call[[]domain.Agent](ctx, e.Client, "GET", "/v1/agents", nil)
	if err != nil {
		return false, err
	}
	now := e.Now().Unix()
	recheckAt := now + domain.HealthReportSeconds + 1
	if !current {
		prep.SignoffUnknownUntil = 0
	}
	var recipients, delegates []string
	hasFounder, delegatesOnly := false, false
	for _, agent := range agents {
		// A direct message cannot go back to its sender. Approval itself
		// remains subject to the server's current policy and authority checks.
		if agent.ID == e.Client.Credential.AgentID || !domain.EligibleApprover(agent, project, task, false) {
			continue
		}
		recipients = append(recipients, agent.ID)
		if agent.Founder {
			hasFounder = true
		} else if agent.ID != task.AssigneeID && agent.Mode == "ai" {
			if agent.Status == nil {
				// Allow a newly started delegate one observation window. Do
				// not extend that grace when the worker wakes or restarts.
				if !current {
					prep.SignoffUnknownUntil = recheckAt
				}
				if now >= prep.SignoffUnknownUntil {
					continue
				}
				recheckAt = min(recheckAt, prep.SignoffUnknownUntil)
			} else if agent.Status.Stale || agent.Status.State == "paused" {
				continue
			}
			delegates = append(delegates, agent.ID)
		}
	}
	// Only suppress a routine Founder notification where delegateStep can
	// review the task. A service notice alone cannot trigger an AI approval.
	if hasFounder && len(delegates) > 0 && len(task.Policy.RequiredActors) == 0 &&
		project.ID != domain.AdhocProjectID && task.Status == domain.Todo && delegateReviewable(task) &&
		task.AssigneeID != "" && !currentReadiness(task, project) {
		recipients = delegates
		delegatesOnly = true
	}
	if len(recipients) == 0 {
		return false, domain.Fail(domain.Prerequisite, "no current project authority satisfies the named/independent readiness policy")
	}
	for _, recipient := range recipients {
		key := fmt.Sprintf("%s:%d:%d:%s", task.ID, task.SpecGeneration, project.Epoch, recipient)
		body := fmt.Sprintf("Task @%s in @%s (specification %d, epoch %d) passed scope and acceptance review and is ready for approval. Run `agent-cli task show %s` to inspect, then approve with `agent-cli task change %s --input FILE` (`kind=approve`). No timed expiry; changes to spec, assignment, workspace, policy, or project authority invalidate this request.", task.ID, task.ProjectID, task.SpecGeneration, project.Epoch, task.ID, task.ID)
		if _, err := commit[domain.Message](ctx, e, "POST", "/v1/messages", domain.MessageRequest{Command: domain.Command{OperationID: "signoff_" + domain.Hash(key)}, RecipientID: recipient, Body: body, Origin: "service", Kind: "direct"}); err != nil {
			return false, err
		}
	}
	if delegatesOnly {
		// Health can expire without an update event. Recheck from the
		// worker's existing deadline without invoking a provider.
		deferWorkUntil(ctx, time.Unix(recheckAt, 0))
		if current {
			return false, nil
		}
	}
	prep.SignoffSpec, prep.SignoffEpoch = task.SpecGeneration, project.Epoch
	prep.SignoffNotifiedAll = !delegatesOnly
	return true, nil
}
