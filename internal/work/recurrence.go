package work

import (
	"context"
	"net/http"
	"slices"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

const pendingRecurrenceProposalKey = "pending-recurrence-proposal"

type pendingRecurrenceProposal struct {
	Pending  bool                         `json:"pending"`
	ParentID string                       `json:"parent_id"`
	Request  domain.TaskOccurrenceRequest `json:"request"`
}

func recurrenceFaultCode(blockedCode string) domain.Code {
	switch blockedCode {
	case "file-grant-withdrawn", "inheritance-withdrawn":
		return domain.Denied
	default:
		return domain.Prerequisite
	}
}

func parentAlreadyPrepared(task domain.Task, actorID string) bool {
	return task.Waiting == nil &&
		task.Readiness != nil &&
		task.Readiness.SpecGeneration == task.SpecGeneration &&
		task.Clarity != nil &&
		task.Clarity.ActorID == actorID &&
		task.Clarity.SpecGeneration == task.SpecGeneration &&
		task.Clarity.DiscussionGeneration == task.DiscussionGeneration &&
		task.Clarity.ProjectEpoch == task.Readiness.ProjectEpoch
}

func (e *Engine) reconcileRecurrenceProposal(ctx context.Context) (bool, string, error) {
	var pending pendingRecurrenceProposal
	found, err := e.State.Get(ctx, pendingRecurrenceProposalKey, &pending)
	if err != nil || !found || !pending.Pending {
		return false, "", err
	}
	c, err := e.currentConfig()
	if err != nil {
		return false, "", err
	}
	if c.Mode != "ai" {
		return false, "", nil
	}
	occ, err := api.Call[domain.TaskOccurrence](ctx, e.Client, http.MethodPost, api.Path("tasks", pending.ParentID, "occurrences"), pending.Request)
	if err != nil {
		code := domain.AsFault(err).Code
		if slices.Contains([]domain.Code{domain.Conflict, domain.Prerequisite, domain.Denied, domain.NotFound, domain.Invalid}, code) {
			pending.Pending = false
			if putErr := e.State.Put(ctx, pendingRecurrenceProposalKey, pending); putErr != nil {
				return false, "", putErr
			}
			if code == domain.Conflict {
				// Another proposal or earlier commit superseded this period; re-evaluate cleanly.
				return true, "", nil
			}
		}
		return false, "", err
	}
	pending.Pending = false
	if err := e.State.Put(ctx, pendingRecurrenceProposalKey, pending); err != nil {
		return false, "", err
	}
	return true, occ.ChildTaskID, nil
}

func (e *Engine) proposeOccurrence(ctx context.Context, parentID string, req domain.TaskOccurrenceRequest) (domain.TaskOccurrence, error) {
	var existing pendingRecurrenceProposal
	found, err := e.State.Get(ctx, pendingRecurrenceProposalKey, &existing)
	if err != nil {
		return domain.TaskOccurrence{}, err
	}
	if found && existing.Pending && existing.ParentID == parentID &&
		existing.Request.PeriodKey == req.PeriodKey &&
		existing.Request.SpecGeneration == req.SpecGeneration &&
		existing.Request.ScheduleRevision == req.ScheduleRevision &&
		existing.Request.ProjectEpoch == req.ProjectEpoch {
		req = existing.Request
	} else {
		if req.OperationID == "" {
			req.OperationID = domain.NewID("op")
		}
		proposal := pendingRecurrenceProposal{Pending: true, ParentID: parentID, Request: req}
		if err := e.State.Put(ctx, pendingRecurrenceProposalKey, proposal); err != nil {
			return domain.TaskOccurrence{}, err
		}
	}

	occ, err := api.Call[domain.TaskOccurrence](ctx, e.Client, http.MethodPost, api.Path("tasks", parentID, "occurrences"), req)
	if err != nil {
		code := domain.AsFault(err).Code
		if slices.Contains([]domain.Code{domain.Conflict, domain.Prerequisite, domain.Denied, domain.NotFound, domain.Invalid}, code) {
			_ = e.State.Put(ctx, pendingRecurrenceProposalKey, pendingRecurrenceProposal{Pending: false, ParentID: parentID, Request: req})
		}
		return domain.TaskOccurrence{}, err
	}
	if err := e.State.Put(ctx, pendingRecurrenceProposalKey, pendingRecurrenceProposal{Pending: false, ParentID: parentID, Request: req}); err != nil {
		return occ, err
	}
	return occ, nil
}

// evaluateRecurringParents runs only when the worker is idle in ai mode after all
// executable tasks, verifications, delegate reviews, mentions, and messages have
// yielded no immediate action.
func (e *Engine) evaluateRecurringParents(ctx context.Context, tasks []domain.Task) (bool, string, []Blocker, error) {
	var blockers []Blocker
	nowUnix := e.Now().UTC().Unix()
	lastBusy := e.lastBusyAt.Load()

	for _, task := range tasks {
		if !task.Repetitive || task.Recurrence == nil || task.ArchivedAt != 0 {
			continue
		}
		if task.Recurrence.Paused || task.Status != domain.Todo {
			continue
		}
		recStatus, err := api.Call[domain.RecurrenceStatus](ctx, e.Client, http.MethodGet, api.Path("tasks", task.ID, "recurrence"), nil)
		if err != nil {
			code := domain.AsFault(err).Code
			if slices.Contains([]domain.Code{domain.Prerequisite, domain.Conflict, domain.NotFound, domain.Denied}, code) {
				blockers = append(blockers, Blocker{TaskID: task.ID, Code: code, Reason: domain.AsFault(err).Message})
				continue
			}
			return false, "", blockers, err
		}
		if !recStatus.Eligible {
			if recStatus.BlockedCode != "schedule-ended" {
				blockers = append(blockers, Blocker{
					TaskID: task.ID,
					Code:   recurrenceFaultCode(recStatus.BlockedCode),
					Reason: recStatus.BlockedReason,
				})
			}
			continue
		}
		if recStatus.DuePeriod == nil {
			if recStatus.NextDueAt > 0 {
				deferWorkUntil(ctx, time.Unix(recStatus.NextDueAt, 0))
			}
			continue
		}

		var busyDeferred int64
		if lastBusy > recStatus.DuePeriod.DueAt {
			busyDeferred = max(0, min(nowUnix-recStatus.DuePeriod.DueAt, lastBusy-recStatus.DuePeriod.DueAt))
		}
		occ, err := e.proposeOccurrence(ctx, task.ID, domain.TaskOccurrenceRequest{
			PeriodKey:        recStatus.DuePeriod.PeriodKey,
			SpecGeneration:   recStatus.SpecGeneration,
			ScheduleRevision: recStatus.ScheduleRevision,
			ProjectEpoch:     recStatus.ProjectEpoch,
			BusyDeferredSec:  busyDeferred,
		})
		if err != nil {
			code := domain.AsFault(err).Code
			if code == domain.Conflict {
				// Period was already generated or template changed concurrently; wake once to resync.
				deferWorkUntil(ctx, e.Now())
				continue
			}
			if slices.Contains([]domain.Code{domain.Prerequisite, domain.NotFound, domain.Denied}, code) {
				blockers = append(blockers, Blocker{TaskID: task.ID, Code: code, Reason: domain.AsFault(err).Message})
				continue
			}
			return false, "", blockers, err
		}
		return true, occ.ChildTaskID, blockers, nil
	}
	return false, "", blockers, nil
}
