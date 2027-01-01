package work

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/local"
)

// Inbox pages are ordered by opaque ID, not age. Keep just one eligible
// candidate across both queues, including when a much older request is hidden
// behind the first page. Selection never acknowledges, unblocks or runs anything.
type overdueCandidate struct {
	before, at int64
	id         string
	source     Launch
}

func (e *Engine) considerOverdue(ctx context.Context, best *overdueCandidate, created int64, id string, source Launch) error {
	if created <= 0 || created >= best.before ||
		(best.id != "" && (created > best.at || (created == best.at && id >= best.id))) {
		return nil
	}
	if pending, err := e.conversationActionPending(ctx, source); pending || err != nil {
		return err
	}
	// Skip retained quarantines without consuming a turn. The regular scan
	// owns automatic recovery; text() always checks the exact fence again.
	source.Phase = "message"
	var block TextResponseBlock
	found, err := e.State.Get(ctx, "text-response:"+textActionHash(source), &block)
	if err != nil {
		return err
	}
	if found && (block.State == "blocked" || (block.State == "retry-wait" && block.RetryAt > e.Now().Unix())) {
		return nil
	}
	best.at, best.id, best.source = created, id, source
	return nil
}

func (e *Engine) overdueReply(ctx context.Context, c config.Worker, manual bool) (bool, error) {
	best := overdueCandidate{before: e.Now().Unix() - domain.HealthReplyWaitSeconds}
	if _, err := e.scanMessages(ctx, c, false, manual, &best); err != nil {
		return false, err
	}
	if _, err := e.scanRoomMessages(ctx, c, false, manual, &best); err != nil {
		return false, err
	}
	if best.id == "" {
		return false, nil
	}
	return e.replyToDelivery(ctx, c, best.source, manual)
}

// Every delivery, including an overdue one, goes through the same private
// context, authority, retained action, receipt, and provider admission path.
func (e *Engine) replyToDelivery(ctx context.Context, c config.Worker, source Launch, manual bool) (bool, error) {
	if pending, err := e.conversationActionPending(ctx, source); pending || err != nil {
		return false, err
	}
	launch, err := e.launch(ctx, "message", nil)
	if err != nil {
		return false, err
	}
	launch.Message, launch.Room, launch.RoomMessage, launch.RoomDelivery = source.Message, source.Room, source.RoomMessage, source.RoomDelivery
	if err := e.conversationContext(ctx, &launch); err != nil {
		return false, err
	}
	_, err = e.text(ctx, c, launch, manual)
	var fenced textResponseFenced
	if errors.As(err, &fenced) {
		return false, nil
	}
	return true, err
}

func (e *Engine) messages(ctx context.Context, c config.Worker, urgent, manual bool) (bool, error) {
	return e.scanMessages(ctx, c, urgent, manual, nil)
}

func (e *Engine) scanMessages(ctx context.Context, c config.Worker, urgent, manual bool, best *overdueCandidate) (bool, error) {
	cursor := ""
	for {
		path := "/v1/messages?limit=200"
		if urgent {
			path += "&urgent=true"
		}
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		page, err := api.Call[domain.Page[domain.Message]](ctx, e.Client, "GET", path, nil)
		if err != nil {
			return false, err
		}
		for _, message := range page.Items {
			if message.Request != nil {
				if best != nil {
					continue
				}
				if handled, err := e.reconcileMessageAction(ctx, message); handled || err != nil {
					return handled, err
				}
				if message.Request.Action.Kind != "work" || message.Request.State != "queued" {
					continue
				}
				var task *domain.Task
				if message.Request.Action.TaskID != "" {
					value, err := api.Call[domain.Task](ctx, e.Client, "GET", api.Path("tasks", message.Request.Action.TaskID), nil)
					if err != nil {
						return false, err
					}
					task = &value
					if handled, err := e.deferInvalidRequest(ctx, message, value); handled || err != nil {
						return handled, err
					}
				}
				launch, err := e.launch(ctx, "request", task)
				if err != nil {
					return false, err
				}
				launch.Message = &message
				if message.ReplyToID != "" {
					parent, err := api.Call[domain.Message](ctx, e.Client, "GET", api.Path("messages", message.ReplyToID), nil)
					if err != nil {
						return false, err
					}
					launch.RequestParent = &parent
				}
				_, err = e.text(ctx, c, launch, manual)
				var fenced textResponseFenced
				if errors.As(err, &fenced) {
					continue
				}
				return true, err
			}
			if message.Kind != "direct" || !message.ResponseRequest {
				continue
			}
			source := Launch{Message: &message}
			if best != nil {
				if !message.Urgent && message.State == "pending" {
					if err := e.considerOverdue(ctx, best, message.CreatedAt, message.ID, source); err != nil {
						return false, err
					}
				}
				continue
			}
			if acted, err := e.replyToDelivery(ctx, c, source, manual); acted || err != nil {
				return acted, err
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			return false, nil
		}
	}
}

func (e *Engine) acknowledgeProcessingMessage(ctx context.Context, message domain.Message) error {
	if message.RecipientID != e.Client.Credential.AgentID ||
		message.Kind == "agent-operation" || message.AgentOperation != nil {
		return domain.Fail(domain.Internal, "message processing requires its exact recipient-owned ordinary source")
	}
	read, err := commit[domain.Message](ctx, e, "POST", api.Path("messages", message.ID, "read"),
		domain.MessageReadRequest{Command: domain.Command{OperationID: "message." + domain.Hash(message.ID)[:32] + ".read"}})
	if err != nil {
		return errors.Join(domain.Fail(domain.Prerequisite, "message read acknowledgement must settle before processing; retain the exact proposal"), err)
	}
	if read.ID != message.ID || read.RecipientID != message.RecipientID || read.ReadAt <= 0 {
		return domain.Fail(domain.Internal, "message read acknowledgement did not confirm the exact recipient source and server timestamp; evidence retained")
	}
	return nil
}

func (e *Engine) roomMessages(ctx context.Context, c config.Worker, urgent, manual bool) (bool, error) {
	return e.scanRoomMessages(ctx, c, urgent, manual, nil)
}

func (e *Engine) scanRoomMessages(ctx context.Context, c config.Worker, urgent, manual bool, best *overdueCandidate) (bool, error) {
	cursor := ""
	for {
		path := "/v1/room-deliveries?limit=200"
		if urgent {
			path += "&urgent=true"
		}
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		page, err := api.Call[domain.Page[domain.RoomDelivery]](ctx, e.Client, "GET", path, nil)
		if err != nil {
			return false, err
		}
		for _, delivery := range page.Items {
			if delivery.State != "pending" || !delivery.ResponseRequest {
				continue
			}
			source := Launch{Room: &delivery.Room, RoomMessage: &delivery.Message, RoomDelivery: &delivery}
			if best != nil {
				if !delivery.Urgent {
					if err := e.considerOverdue(ctx, best, delivery.Message.CreatedAt, delivery.Message.ID, source); err != nil {
						return false, err
					}
				}
				continue
			}
			if acted, err := e.replyToDelivery(ctx, c, source, manual); acted || err != nil {
				return acted, err
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			return false, nil
		}
	}
}

func (e *Engine) acknowledgeProcessingRoomMessage(ctx context.Context, message domain.RoomMessage) error {
	actor := e.Client.Credential.AgentID
	if message.SenderID == actor {
		return domain.Fail(domain.Internal, "room message processing requires a non-self recipient")
	}
	read, err := commit[domain.RoomMessage](ctx, e, "POST", api.Path("room-messages", message.ID, "read"),
		domain.MessageReadRequest{Command: domain.Command{OperationID: "room-message." + domain.Hash(message.ID + ":" + actor)[:32] + ".read"}})
	if err != nil {
		return errors.Join(domain.Fail(domain.Prerequisite, "room message read acknowledgement must settle before processing; retain the exact proposal"), err)
	}
	if read.ID != message.ID || !slices.ContainsFunc(read.ReadBy, func(r domain.RoomReadReceipt) bool { return r.AgentID == actor && r.ReadAt > 0 }) {
		return domain.Fail(domain.Internal, "room message read acknowledgement did not confirm the exact recipient receipt; evidence retained")
	}
	return nil
}

// A direction question is for the human Founder. Keep it visible in the
// inbox, including when the Founder's own AI worker is enabled.
func pendingDirection(task domain.Task, entryID string) bool {
	w := task.Waiting
	return w != nil && w.Kind == "direction" && slices.Contains(w.QuestionIDs, entryID)
}

// A Founder mention can be an ordinary update. Reserve only questions for
// the human, including structured clarifications without a question mark.
func founderQuestion(me domain.Agent, task domain.Task, entry domain.Entry) bool {
	if !me.Founder || !slices.Contains(entry.Mentions, me.ID) {
		return false
	}
	w := task.Waiting
	return entry.IsDiscussionQuestion() || (w != nil && w.Kind == "clarification" &&
		slices.Contains(w.QuestionIDs, entry.ID) && slices.Contains(w.RequestedIDs, me.ID))
}

func (e *Engine) currentAttention(ctx context.Context, item domain.Attention) (domain.Entry, domain.Task, error) {
	entry, err := api.Call[domain.Entry](ctx, e.Client, "GET", api.Path("entries", item.EntryID), nil)
	if err != nil {
		return domain.Entry{}, domain.Task{}, err
	}
	task, err := api.Call[domain.Task](ctx, e.Client, "GET", api.Path("tasks", item.TaskID), nil)
	if err != nil {
		return domain.Entry{}, domain.Task{}, err
	}
	if entry.ID != item.EntryID || entry.TaskID != item.TaskID || task.ID != item.TaskID ||
		entry.Generation != item.Generation || !domain.RelevantComment(entry, task, e.Client.Credential.AgentID) {
		return domain.Entry{}, domain.Task{}, domain.Fail(domain.Conflict, "source comment generation, assignment or mention changed")
	}
	return entry, task, nil
}

func (e *Engine) attention(ctx context.Context, c config.Worker, manual bool) (bool, error) {
	cursor := ""
	retired := false
	for {
		path := "/v1/attention?limit=200"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		page, err := api.Call[domain.Page[domain.Attention]](ctx, e.Client, "GET", path, nil)
		if err != nil {
			return false, err
		}
		for _, item := range page.Items {
			task, err := api.Call[domain.Task](ctx, e.Client, "GET", api.Path("tasks", item.TaskID), nil)
			if err != nil {
				return false, err
			}
			if pendingDirection(task, item.EntryID) {
				continue
			}
			if task.Status.Terminal() || task.ArchivedAt != 0 {
				entry, err := api.Call[domain.Entry](ctx, e.Client, "GET", api.Path("entries", item.EntryID), nil)
				if err != nil {
					return false, err
				}
				if entry.TaskID != task.ID || entry.Generation != item.Generation {
					return false, domain.Fail(domain.Conflict, "terminal-task attention changed before disposition")
				}
				if !slices.Contains(entry.Mentions, e.Client.Credential.AgentID) {
					operation := "attention.obsolete." + domain.Hash(fmt.Sprintf("%s:%d:%d", item.EntryID, item.Generation, task.Revision))[:32]
					_, err := commit[domain.Attention](ctx, e, "POST", api.Path("attention", item.EntryID),
						domain.AttentionRequest{Command: domain.Command{OperationID: operation, ExpectedRevision: task.Revision},
							Generation: item.Generation, State: "deferred"})
					if err != nil {
						return false, err
					}
					retired = true
					continue
				}
			}
			launch, err := e.launch(ctx, "attention", &task)
			if err != nil {
				return false, err
			}
			launch.Attention = &item
			pending, err := e.conversationActionPending(ctx, launch)
			if err != nil {
				return false, err
			}
			if pending {
				continue
			}
			if err := e.conversationContext(ctx, &launch); err != nil {
				return false, err
			}
			// conversationContext pins the exact attention entry first even
			// when the paged discussion was too large to include it.
			if founderQuestion(*launch.ExecutorAgent, task, launch.Discussion[0]) {
				continue
			}
			_, err = e.text(ctx, c, launch, manual)
			var fenced textResponseFenced
			if errors.As(err, &fenced) {
				continue
			}
			return true, err
		}
		cursor = page.NextCursor
		if cursor == "" {
			return retired, nil
		}
	}
}

func (e *Engine) acknowledgeReviewFeedback(ctx context.Context, j *local.Journal, launch Launch, task domain.Task) error {
	if task.Result == nil {
		return nil
	}
	acknowledge := func(entry domain.Entry) error {
		_, err := commit[domain.Attention](ctx, e, "POST", api.Path("attention", entry.ID), domain.AttentionRequest{Command: domain.Command{OperationID: j.ID + ".feedback." + entry.ID}, Generation: entry.Generation, State: "handled"})
		return err
	}
	pending := map[string]domain.Entry{}
	for _, entry := range launch.Discussion {
		if entry.Review == nil || (entry.Review.Decision != "rework" && entry.Review.Decision != "feedback") || entry.Review.ResultGeneration != task.ResultGeneration || entry.Review.SpecGeneration != task.Result.SpecGeneration || !domain.RelevantComment(entry, task, e.Client.Credential.AgentID) {
			continue
		}
		var previous proposal
		found, err := e.State.Get(ctx, "proposal:"+j.ID+".feedback."+entry.ID, &previous)
		if err != nil {
			return err
		}
		if found {
			if err := acknowledge(entry); err != nil {
				return err
			}
		} else {
			pending[entry.ID] = entry
		}
	}
	cursor := ""
	for len(pending) != 0 {
		path := "/v1/attention?limit=200"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		page, err := api.Call[domain.Page[domain.Attention]](ctx, e.Client, "GET", path, nil)
		if err != nil {
			return err
		}
		for _, attention := range page.Items {
			if entry, found := pending[attention.EntryID]; found {
				if attention.Generation != entry.Generation {
					return domain.Fail(domain.Conflict, "review feedback changed after clarity")
				}
				if err := acknowledge(entry); err != nil {
					return err
				}
				delete(pending, entry.ID)
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
	}
	return nil
}

func (e *Engine) research(ctx context.Context, c config.Worker, tasks []domain.Task, manual bool) (bool, error) {
	if !slices.ContainsFunc(tasks, func(task domain.Task) bool {
		return task.Status == domain.Backlogged && !task.Repetitive && len(task.PendingDependencies) == 0
	}) {
		return false, nil
	}
	var last int64
	found, err := e.State.Get(ctx, "last-research", &last)
	if err != nil {
		return false, err
	}
	if found && e.Now().Sub(time.Unix(last, 0)) < time.Duration(c.ResearchIntervalHours)*time.Hour {
		deferWorkUntil(ctx, time.Unix(last, 0).Add(time.Duration(c.ResearchIntervalHours)*time.Hour))
		return false, nil
	}
	for _, task := range tasks {
		if task.Status != domain.Backlogged || task.Repetitive || len(task.PendingDependencies) != 0 {
			continue
		}
		launch, err := e.launch(ctx, "research", &task)
		if err != nil {
			return false, err
		}
		_, err = e.text(ctx, c, launch, manual)
		var fenced textResponseFenced
		if errors.As(err, &fenced) {
			continue
		}
		return true, err
	}
	return false, nil
}

func neutralMentions(value string) string { return strings.ReplaceAll(value, "@{", "@(") }
