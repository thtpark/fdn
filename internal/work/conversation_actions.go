package work

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/provider"
)

type conversationAction struct {
	Version           int                         `json:"version"`
	ID                string                      `json:"id"`
	State             string                      `json:"state"`
	Source            Launch                      `json:"source"`
	Plan              provider.ConversationAction `json:"plan"`
	Read              bool                        `json:"read"`
	ResponseRequested *bool                       `json:"response_requested,omitempty"`
	AckMessageID      string                      `json:"ack_message_id,omitempty"`
	TaskID            string                      `json:"task_id,omitempty"`
	Report            *domain.ReportRequest       `json:"report,omitempty"`
	Result            *provider.Reply             `json:"result,omitempty"`
	ResumeFrom        string                      `json:"resume_from,omitempty"`
	SourceHandled     bool                        `json:"source_handled,omitempty"`
	ScopeInstructions string                      `json:"scope_instructions,omitempty"`
	ScopeGeneration   int64                       `json:"scope_generation,omitempty"`
	AnsweredRevision  int64                       `json:"answered_revision,omitempty"`
	AwaitingReply     bool                        `json:"awaiting_reply,omitempty"`
	OriginalSource    *Launch                     `json:"original_source,omitempty"`
}

func conversationActionID(launch Launch) string {
	source := ""
	if launch.RoomMessage != nil {
		rev := int64(1)
		if launch.RoomDelivery != nil && launch.RoomDelivery.Revision > 0 {
			rev = launch.RoomDelivery.Revision
		}
		source = fmt.Sprintf("room-message:%s:%d", launch.RoomMessage.ID, rev)
	} else if launch.Message != nil {
		source = fmt.Sprintf("message:%s:%d", launch.Message.ID, launch.Message.Revision)
	} else if launch.Attention != nil {
		source = fmt.Sprintf("comment:%s:%d", launch.Attention.EntryID, launch.Attention.Generation)
	}
	return "conversation." + domain.Hash(source)[:32]
}

func (e *Engine) conversationActionPending(ctx context.Context, launch Launch) (bool, error) {
	var action conversationAction
	found, err := e.State.Get(ctx, "conversation-action:"+conversationActionID(launch), &action)
	if err != nil {
		return false, err
	}
	if found && action.Version != 1 {
		return false, domain.Fail(domain.Prerequisite, "unsupported retained conversation action")
	}
	return found, nil
}

func formatActionAcknowledgement(summary string, estimatedMinutes int) string {
	body := strings.TrimSpace(summary)
	if body == "" || estimatedMinutes <= 0 {
		return body
	}
	lower := strings.ToLower(body)
	for _, token := range []string{"min", "sec", "hour", "hr", "~"} {
		if strings.Contains(lower, token) {
			return body
		}
	}
	if trimmed, hadPeriod := strings.CutSuffix(body, "."); hadPeriod {
		return fmt.Sprintf("%s (~%d min).", strings.TrimSpace(trimmed), estimatedMinutes)
	}
	return fmt.Sprintf("%s (~%d min)", body, estimatedMinutes)
}

func (e *Engine) acknowledgeRoomAction(ctx context.Context, operation string, source domain.RoomMessage, summary string, estimatedMinutes int) (string, error) {
	body := formatActionAcknowledgement(summary, estimatedMinutes)
	if body == "" {
		return "", nil
	}
	var retained proposal
	found, err := e.State.Get(ctx, "proposal:"+operation, &retained)
	if err != nil {
		return "", err
	}
	targetPath := api.Path("rooms", source.RoomID, "messages")
	noResponse := false
	request := domain.RoomMessageRequest{
		Command:         domain.Command{OperationID: operation},
		Body:            body,
		Origin:          "ai",
		ReplyToID:       source.ID,
		ResponseRequest: &noResponse,
	}
	if found {
		if retained.Method != "POST" || retained.Path != targetPath {
			return "", domain.Fail(domain.Conflict, "retained room acknowledgement belongs to another command")
		}
		if err := json.Unmarshal(retained.Body, &request); err != nil {
			return "", err
		}
		if request.OperationID != operation || request.ReplyToID != source.ID {
			return "", domain.Fail(domain.Conflict, "retained room acknowledgement belongs to another source")
		}
	}
	sent, err := commit[domain.RoomMessage](ctx, e, "POST", targetPath, request)
	if err != nil {
		return "", err
	}
	return sent.ID, nil
}

func (e *Engine) queueConversationAction(ctx context.Context, journal *local.Journal, launch Launch, reply provider.Reply) error {
	if reply.Action == nil {
		return domain.Fail(domain.Internal, "conversation action plan is missing")
	}
	if err := e.validateConversationSource(ctx, launch); err != nil {
		return err
	}
	id := conversationActionID(launch)
	plan := *reply.Action
	var retained conversationAction
	found, err := e.State.Get(ctx, "conversation-action:"+id, &retained)
	if err != nil {
		return err
	}
	if found {
		if plan.TaskID == "" && retained.Plan.TaskID != "" {
			plan.TaskID = retained.Plan.TaskID
		}
		if retained.Version != 1 || retained.ID != id || retained.Plan != plan {
			return domain.Fail(domain.Conflict, "retained conversation action cannot be replaced by another plan")
		}
	} else {
		retained = conversationAction{Version: 1, ID: id, State: "queued", Source: launch, Plan: plan, Read: reply.MessageRead, ResponseRequested: reply.ResponseRequested}
		if err := e.resolveConversationContinuation(ctx, &retained); err != nil {
			if domain.AsFault(err).Code == domain.Provider && journal.State == "reply-prepared" {
				return e.rejectTextResponse(ctx, journal, launch, err)
			}
			return err
		}
		if retained.Plan.TaskID != "" {
			task := e.continuationTask(&retained)
			if task == nil {
				const reason = "a continuation must name the current stopped owned Adhoc task from its actual thread"
				if journal.State == "reply-prepared" && reply.Action.TaskID != "" {
					return e.rejectTextResponse(ctx, journal, launch, domain.Fail(domain.Provider, reason))
				}
				return domain.Fail(domain.Prerequisite, reason)
			}
			if err := e.bindConversationContinuation(ctx, &retained, task); err != nil {
				return err
			}
		}
	}
	// Validate the action before publishing any preference from this reply.
	if err := e.applyPreferredModel(ctx, journal, reply.Preferences); err != nil {
		return err
	}
	if journal.State == "reply-prepared" {
		journal.State = "applying"
		if err := e.State.SaveJournal(ctx, *journal); err != nil {
			return err
		}
	}
	if launch.RoomMessage != nil && retained.AckMessageID == "" {
		ackID, err := e.acknowledgeRoomAction(ctx, id+".ack", *launch.RoomMessage, reply.Summary, retained.Plan.EstimatedMinutes)
		if err != nil {
			return err
		}
		retained.AckMessageID = ackID
	}
	if !found || retained.AckMessageID != "" {
		if err := e.State.Put(ctx, "conversation-action:"+id, retained); err != nil {
			return err
		}
	}
	return e.done(ctx, journal)
}

func (e *Engine) validateRoomConversationSource(ctx context.Context, launch Launch) error {
	if launch.RoomMessage == nil {
		return domain.Fail(domain.Internal, "room conversation action has no room message source")
	}
	cursor := ""
	for {
		path := "/v1/room-deliveries?limit=200"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		page, err := api.Call[domain.Page[domain.RoomDelivery]](ctx, e.Client, "GET", path, nil)
		if err != nil {
			return err
		}
		for _, d := range page.Items {
			if d.Message.ID == launch.RoomMessage.ID {
				expectedRev := int64(1)
				if launch.RoomDelivery != nil && launch.RoomDelivery.Revision > 0 {
					expectedRev = launch.RoomDelivery.Revision
				}
				if d.State != "pending" || !d.ResponseRequest || d.Revision != expectedRev {
					return domain.Fail(domain.Conflict, "source room message delivery state changed")
				}
				return nil
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			return domain.Fail(domain.Conflict, "source room message delivery is no longer pending")
		}
	}
}

func (e *Engine) validateConversationSource(ctx context.Context, launch Launch) error {
	if launch.RoomMessage != nil {
		return e.validateRoomConversationSource(ctx, launch)
	}
	actor := e.Client.Credential.AgentID
	if source := launch.Message; source != nil {
		current, err := api.Call[domain.Message](ctx, e.Client, "GET", api.Path("messages", source.ID), nil)
		if err != nil {
			return err
		}
		if current.Kind != "direct" || current.RecipientID != actor || current.State != "pending" ||
			current.Revision != source.Revision || !current.ResponseRequest {
			return domain.Fail(domain.Conflict, "source message disposition or recipient changed")
		}
		if current.Announcement != nil {
			authorized, err := api.Call[map[string]bool](ctx, e.Client, "GET", api.Path("messages", current.ID, "announcement-authority"), nil)
			if err != nil {
				return err
			}
			if !authorized["authorized"] {
				return domain.Fail(domain.Denied, "announcement authority is no longer current")
			}
		}
		return nil
	}
	if item := launch.Attention; item != nil {
		_, task, err := e.currentAttention(ctx, *item)
		if err != nil {
			return err
		}
		if requiresTaskExecution(&task) || requiresTaskExecution(launch.Task) {
			return domain.Fail(domain.Conflict, "use the coordinated task for this comment's work")
		}
		project, err := api.Call[domain.Project](ctx, e.Client, "GET", api.Path("projects", task.ProjectID), nil)
		if err != nil {
			return err
		}
		if task.ArchivedAt != 0 || project.Archived {
			return domain.Fail(domain.Conflict, "source task or project was archived; its action cannot execute")
		}
		return nil
	}
	return domain.Fail(domain.Internal, "conversation action has no exact message/comment source")
}

func (e *Engine) continueConversationActions(ctx context.Context, c config.Worker, manual bool) (bool, error) {
	values, err := e.State.PendingConversationActions(ctx)
	if err != nil {
		return false, err
	}
	for _, raw := range values {
		var action conversationAction
		if err := json.Unmarshal(raw, &action); err != nil {
			return false, err
		}
		if action.Version != 1 || action.ID != conversationActionID(action.Source) {
			return false, domain.Fail(domain.Prerequisite, "unsupported retained conversation action identity")
		}
		var receipt proposal
		receiptPrepared, err := e.State.Get(ctx, "proposal:"+action.ID+".receipt", &receipt)
		if err != nil {
			return false, err
		}
		if err := e.validateActionSource(ctx, action); err != nil && !(action.State == "reporting" && receiptPrepared) {
			if slices.Contains([]domain.Code{domain.Conflict, domain.NotFound, domain.Denied}, domain.AsFault(err).Code) {
				if action.TaskID != "" && action.Plan.TaskID == "" && action.ResumeFrom == "" {
					task, readErr := api.Call[domain.Task](ctx, e.Client, "GET", api.Path("tasks", action.TaskID), nil)
					if readErr != nil {
						return false, errors.Join(err, readErr)
					}
					if task.ActiveRun == nil && (task.Status == domain.Todo || task.Status == domain.Paused) {
						if _, stopErr := e.changePrepared(ctx, task, action.ID+".source-stale", "status", "source conversation changed; do not execute or retry its old action",
							func(q *domain.TaskChange) { q.Status = domain.CancelledStatus }); stopErr != nil {
							return false, errors.Join(err, stopErr)
						}
					}
				}
				action.State = "stale"
				if saveErr := e.State.Put(ctx, "conversation-action:"+action.ID, action); saveErr != nil {
					return false, errors.Join(err, saveErr)
				}
				e.Log.Warn("conversation action source changed; retained work is not being retried", "action", action.ID, "code", domain.AsFault(err).Code)
				continue
			}
			return false, err
		}
		if action.State == "reporting" {
			return true, e.deliverConversationAction(ctx, &action)
		}
		if action.State != "queued" && action.State != "working" {
			return false, domain.Fail(domain.Prerequisite, "unknown retained conversation action state")
		}
		task, err := e.prepareConversationTask(ctx, c, &action, manual)
		if err != nil {
			if action.State == "reporting" {
				return true, errors.Join(err, e.deliverConversationAction(ctx, &action))
			}
			if slices.Contains([]domain.Code{domain.Prerequisite, domain.Conflict, domain.NotFound, domain.Denied}, domain.AsFault(err).Code) {
				continue
			}
			return true, err
		}
		launch, err := e.launch(ctx, domain.ExecutionRun, &task)
		if err != nil {
			return true, err
		}
		launch.Message, launch.Attention = action.Source.Message, action.Source.Attention
		launch.Room, launch.RoomMessage, launch.RoomDelivery = action.Source.Room, action.Source.RoomMessage, action.Source.RoomDelivery
		launch.RoomHistory, launch.RoomHistoryCursor, launch.RoomMembers = action.Source.RoomHistory, action.Source.RoomHistoryCursor, action.Source.RoomMembers
		launch.Thread, launch.ThreadCursor = action.Source.Thread, action.Source.ThreadCursor
		launch.ContextIncomplete, launch.Requester = action.Source.ContextIncomplete, action.Source.Requester
		launch.ReferencedTasks = slices.Clone(action.Source.ReferencedTasks)
		launch.ReferencedProjects = slices.Clone(action.Source.ReferencedProjects)
		if action.Source.Task != nil {
			launch.ReferencedTasks = append(launch.ReferencedTasks, *action.Source.Task)
		}
		if action.Source.Project != nil {
			launch.ReferencedProjects = append(launch.ReferencedProjects, *action.Source.Project)
		}
		launch.ConversationID, launch.ActionInstructions = action.ID, conversationInstructions(action)
		launch.ActionKey = requestedAction(ctx, action.Source)
		taskDiscussion := launch.Discussion
		launch.Discussion = action.Source.Discussion
		if err := e.refreshActionContext(ctx, &launch, action.Source); err != nil {
			return true, err
		}
		if action.AnsweredRevision != 0 {
			// The source thread predates the reviewed answers on the action task.
			launch.Discussion = taskDiscussion
		}
		action.State = "working"
		if err := e.State.Put(ctx, "conversation-action:"+action.ID, action); err != nil {
			return true, err
		}
		runErr := e.execute(ctx, c, task, launch, manual)
		var reported conversationAction
		if _, err := e.State.Get(ctx, "conversation-action:"+action.ID, &reported); err != nil {
			return true, errors.Join(runErr, err)
		}
		if reported.State == "reporting" {
			runErr = errors.Join(runErr, e.deliverConversationAction(ctx, &reported))
		}
		return true, runErr
	}
	return false, nil
}

func (e *Engine) prepareConversationTask(ctx context.Context, c config.Worker, action *conversationAction, manual bool) (domain.Task, error) {
	if action.Plan.TaskID != "" || action.ResumeFrom != "" {
		return e.prepareConversationContinuation(ctx, c, action, manual)
	}
	request := domain.TaskRequest{
		Command: domain.Command{OperationID: action.ID + ".task"}, ProjectID: domain.AdhocProjectID,
		Title: action.Plan.Title, Description: action.Plan.Description, AcceptanceCriteria: action.Plan.AcceptanceCriteria,
	}
	if request.Title == "" && request.Description == "" && request.AcceptanceCriteria == "" {
		// Preserve the exact proposal of actions queued before public task metadata.
		request.Title = "Adhoc conversation action"
		request.Description = "Perform the authorized standalone action in the retained message/comment context. Private request text, workspace paths and raw evidence remain in the private controller journal."
		request.AcceptanceCriteria = "Retrieve relevant context and matching skills, perform only authorized work, verify actual effects, and report results or blockers to the source conversation. This record grants no other project's authority or spending permission."
	}
	task, err := commit[domain.Task](ctx, e, "POST", "/v1/tasks", request)
	if err != nil {
		return task, err
	}
	if action.TaskID != "" && action.TaskID != task.ID {
		return task, domain.Fail(domain.Conflict, "conversation action task identity changed")
	}
	action.TaskID = task.ID
	if err := e.State.Put(ctx, "conversation-action:"+action.ID, action); err != nil {
		return task, err
	}
	if err := e.State.Put(ctx, "conversation-task:"+task.ID, action.ID); err != nil {
		return task, err
	}
	current, err := api.Call[domain.Task](ctx, e.Client, "GET", api.Path("tasks", task.ID), nil)
	if err != nil {
		return current, err
	}
	if current.ProjectID != domain.AdhocProjectID || current.CreatedBy != e.Client.Credential.AgentID ||
		current.AssigneeID != e.Client.Credential.AgentID || current.ActiveRun != nil || current.LastRunID != "" ||
		current.Status != domain.Todo || current.ArchivedAt != 0 {
		return current, domain.Fail(domain.Prerequisite, "Adhoc action already ran, stopped or changed; no automatic execution retry is authorized")
	}
	task = current
	ref := action.Plan.WorkspaceRef
	if ref == "" && action.Source.Task != nil && action.Source.Task.AssigneeID == e.Client.Credential.AgentID {
		ref = action.Source.Task.WorkspaceRef
	}
	var binding local.Binding
	if ref != "" {
		binding, err = e.State.Workspace(ctx, ref)
	} else {
		binding, err = e.projectWorkspace(ctx, c, domain.AdhocProjectID)
	}
	if err != nil {
		return task, e.permissionBlocked(ctx, c, action.Source, "workspace", err)
	}
	if task.WorkspaceRef == "" {
		task, err = e.changePrepared(ctx, task, action.ID+".workspace", "workspace", "use the existing granted local workspace for this Adhoc action",
			func(q *domain.TaskChange) { q.WorkspaceRef = binding.Ref })
		if err != nil {
			return task, err
		}
	}
	if task.WorkspaceRef != binding.Ref || task.SpecGeneration != 2 {
		return task, domain.Fail(domain.Conflict, "Adhoc task specification/workspace changed after its exact action was prepared")
	}
	if task.Readiness == nil {
		task, err = e.changePrepared(ctx, task, action.ID+".readiness", "approve", "standing Adhoc policy permits only this creator's own authorized action",
			func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })
		if err != nil {
			return task, err
		}
	}
	if task.Clarity == nil {
		task, err = e.changePrepared(ctx, task, action.ID+".clarity", "clarity", "reviewed the exact retained source, action plan and current permission boundaries",
			func(q *domain.TaskChange) { q.SpecGeneration = task.SpecGeneration })
	}
	return task, err
}

func (e *Engine) retainConversationReport(ctx context.Context, journal *local.Journal) error {
	if len(journal.Context) == 0 {
		return nil
	}
	var launch Launch
	if err := json.Unmarshal(journal.Context, &launch); err != nil {
		return err
	}
	if launch.ConversationID == "" {
		return nil
	}
	if journal.Kind == domain.RecoveryRun {
		if launch.Task != nil && launch.Task.ProjectID == domain.AdhocProjectID {
			var reply provider.Reply
			if len(journal.Reply) != 0 {
				if err := json.Unmarshal(journal.Reply, &reply); err != nil {
					return err
				}
			}
			if reply.PublicReport != nil && reply.Outcome == journal.Report.Outcome {
				journal.Report.Summary, journal.Report.Evidence = reply.PublicReport.Summary, reply.PublicReport.Evidence
			} else {
				journal.Report.Summary = "Reconciliation " + journal.Report.Outcome + " (private journal retained)"
				journal.Report.Evidence = []string{"Exact interrupted execution and native reconciliation journal retained; this is not execution completion."}
			}
		}
		return nil
	}
	var action conversationAction
	found, err := e.State.Get(ctx, "conversation-action:"+launch.ConversationID, &action)
	if err != nil {
		return err
	}
	if !found || action.Version != 1 || action.TaskID != journal.TaskID || journal.Report == nil {
		return domain.Fail(domain.Prerequisite, "conversation action's exact task/report record is unavailable")
	}
	result := provider.Reply{Outcome: journal.Report.Outcome, Summary: journal.Report.Summary, Evidence: journal.Report.Evidence}
	if len(journal.Reply) != 0 {
		if err := json.Unmarshal(journal.Reply, &result); err != nil {
			return err
		}
		if result.ResponseRequested == nil {
			result.ResponseRequested = action.ResponseRequested
		}
	}
	public := result.PublicReport
	if result.Outcome != journal.Report.Outcome {
		public = nil
		result.Messages = nil
	}
	result.Outcome = journal.Report.Outcome
	prefix := "Action " + result.Outcome + ": "
	if result.Outcome != "completed" {
		if !strings.HasPrefix(result.Summary, prefix) {
			result.Summary = prefix + result.Summary
		}
		if len(result.Messages) != 0 && !strings.HasPrefix(result.Messages[0], prefix) {
			result.Messages[0] = prefix + result.Messages[0]
		}
	}
	action.Result, action.Report, action.State = &result, journal.Report, "reporting"
	action.AnsweredRevision = 0
	action.AwaitingReply = len(result.Questions) != 0
	if err := e.State.Put(ctx, "conversation-action:"+action.ID, action); err != nil {
		return err
	}
	if public != nil {
		journal.Report.Summary, journal.Report.Evidence = public.Summary, public.Evidence
	} else {
		journal.Report.Summary = "Action " + journal.Report.Outcome + " (details in private conversation)"
		journal.Report.Evidence = []string{"Exact controller journal and source-generation references retained; independent verification remains separate."}
	}
	return nil
}

func (e *Engine) deliverConversationAction(ctx context.Context, action *conversationAction) error {
	if action.Report == nil || action.Result == nil {
		return domain.Fail(domain.Prerequisite, "conversation action has no retained actual result/report")
	}
	runs, err := api.Call[[]domain.Run](ctx, e.Client, "GET", api.Path("tasks", action.TaskID, "runs"), nil)
	if err != nil {
		return err
	}
	var run *domain.Run
	for index := range runs {
		if runs[index].ID == action.Report.RunID {
			run = &runs[index]
			break
		}
	}
	if run == nil || run.State == "running" {
		return domain.Fail(domain.Prerequisite, "actual Adhoc execution report is still awaiting acknowledgement")
	}
	if run.State != action.Report.Outcome {
		return domain.Fail(domain.Conflict, "Adhoc execution outcome changed; retained result was not replaced")
	}
	result := *action.Result
	result.Evidence = append(slices.Clone(result.Evidence), "Task: @"+action.TaskID, "Run: @"+run.ID)
	source := action.Source
	operation := conversationOperation(*action)
	if source.RoomMessage != nil {
		if action.Read && !action.SourceHandled {
			if _, err := commit[domain.RoomMessage](ctx, e, "POST", api.Path("room-messages", source.RoomMessage.ID, "read"),
				domain.MessageReadRequest{Command: domain.Command{OperationID: operation + ".read"}}); err != nil {
				return err
			}
		}
		var extraFiles []string
		if run.State == "completed" && run.StartedAt > 0 && source.RoomMessage.SenderID != "" &&
			(source.RoomMessage.RoomKind == domain.RoomKindDirect || (source.Room != nil && source.Room.Kind == domain.RoomKindDirect)) {
			if page, fileErr := api.Call[domain.Page[domain.SharedFile]](ctx, e.Client, "GET", "/v1/files?limit=200", nil); fileErr == nil {
				actor := e.Client.Credential.AgentID
				for _, file := range page.Items {
					if file.State == "ready" && file.RegistryID == "" && file.OwnerID == actor &&
						file.TransferTo == source.RoomMessage.SenderID && file.CreatedAt >= run.StartedAt {
						extraFiles = append(extraFiles, file.ID)
					}
				}
			}
		}
		if err := e.sendRoomConversationReply(ctx, operation+".reply", *source.RoomMessage, result, extraFiles...); err != nil {
			return err
		}
		if !action.SourceHandled {
			rev := int64(1)
			if source.RoomDelivery != nil && source.RoomDelivery.Revision > 0 {
				rev = source.RoomDelivery.Revision
			}
			if _, err := commit[domain.RoomDelivery](ctx, e, "POST", api.Path("room-deliveries", source.RoomMessage.ID, "receipt"),
				domain.RoomDeliveryReceipt{Command: domain.Command{OperationID: operation + ".receipt", ExpectedRevision: rev}, State: "handled"}); err != nil {
				return err
			}
		}
		action.SourceHandled = true
	} else if source.Message != nil {
		if action.Read && !action.SourceHandled {
			if _, err := commit[domain.Message](ctx, e, "POST", api.Path("messages", source.Message.ID, "read"),
				domain.MessageReadRequest{Command: domain.Command{OperationID: operation + ".read"}}); err != nil {
				return err
			}
		}
		if err := e.sendConversationReply(ctx, operation+".reply", *source.Message, result); err != nil {
			return err
		}
		if !action.SourceHandled {
			if _, err := commit[domain.Message](ctx, e, "POST", api.Path("messages", source.Message.ID, "receipt"),
				domain.MessageReceipt{Command: domain.Command{OperationID: operation + ".receipt", ExpectedRevision: source.Message.Revision}, State: "handled"}); err != nil {
				return err
			}
		}
		action.SourceHandled = true
	} else if source.Attention != nil {
		body, err := conversationBody(result)
		if err != nil {
			return err
		}
		if _, err := commit[domain.Entry](ctx, e, "POST", api.Path("tasks", source.Attention.TaskID, "entries"),
			domain.EntryRequest{Command: domain.Command{OperationID: operation + ".reply"}, Kind: "comment", ParentID: source.Attention.EntryID, Body: body}); err != nil {
			return err
		}
		if _, err := commit[domain.Attention](ctx, e, "POST", api.Path("attention", source.Attention.EntryID),
			domain.AttentionRequest{Command: domain.Command{OperationID: operation + ".receipt"}, Generation: source.Attention.Generation, State: "handled"}); err != nil {
			return err
		}
	} else {
		return domain.Fail(domain.Internal, "conversation result has no source recipient")
	}
	action.State = "done"
	return e.State.Put(ctx, "conversation-action:"+action.ID, action)
}

func (e *Engine) guardConversationAction(ctx context.Context, cancel context.CancelCauseFunc, launch Launch, execution *executionAuthority) error {
	if launch.ConversationID == "" {
		return nil
	}
	var action conversationAction
	found, err := e.State.Get(ctx, "conversation-action:"+launch.ConversationID, &action)
	if err != nil {
		return err
	}
	if !found {
		return domain.Fail(domain.Prerequisite, "conversation action source is unavailable")
	}
	sources := []Launch{action.Source}
	if action.OriginalSource != nil {
		sources = append(sources, *action.OriginalSource)
	}
	for _, source := range sources {
		subscription := &authoritySubscription{execution: execution}
		if source.RoomMessage != nil {
			subscription.roomID = source.RoomMessage.RoomID
			subscription.messageID = source.RoomMessage.ID
			if source.Room != nil && source.Room.ProjectID != "" {
				subscription.projectID = source.Room.ProjectID
			}
		}
		if source.Message != nil {
			subscription.messageID = source.Message.ID
			if source.Message.Announcement != nil {
				subscription.projectID = source.Message.Announcement.ProjectID
			}
		}
		if source.Task != nil {
			subscription.taskID, subscription.projectID = source.Task.ID, source.Task.ProjectID
		}
		if err := e.guardAuthority(ctx, cancel, subscription, func(ctx context.Context) error {
			if err := e.validateActionSource(ctx, action); err != nil {
				return fmt.Errorf("conversation action admission changed: %w", err)
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}
