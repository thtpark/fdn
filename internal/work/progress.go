package work

import (
	"context"
	"fmt"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

const (
	defaultProgressNotifyAfter     = 3 * time.Minute
	defaultProgressRepeatInterval  = 5 * time.Minute
	maxAutomaticProgressMilestones = 3
)

func formatElapsedDuration(d time.Duration) string {
	if d >= time.Hour {
		hours := int(d / time.Hour)
		minutes := int((d % time.Hour).Round(time.Minute) / time.Minute)
		if minutes == 60 {
			hours++
			minutes = 0
		}
		if minutes > 0 {
			return fmt.Sprintf("%dh %dm", hours, minutes)
		}
		return fmt.Sprintf("%dh", hours)
	}
	if d >= time.Minute {
		minutes := max(1, int(d.Round(time.Minute)/time.Minute))
		return fmt.Sprintf("%dm", minutes)
	}
	seconds := max(1, int(d.Round(time.Second)/time.Second))
	return fmt.Sprintf("%ds", seconds)
}

func (e *Engine) hasRecentAgentRoomUpdate(ctx context.Context, roomID, actor string, sinceUnix int64, ignored map[string]bool) bool {
	page, err := api.Call[domain.Page[domain.RoomMessage]](ctx, e.Client, "GET", api.Path("rooms", roomID, "messages")+"?limit=10", nil)
	if err != nil {
		return false
	}
	for _, msg := range page.Items {
		if msg.SenderID == actor && !ignored[msg.ID] && msg.CreatedAt >= sinceUnix {
			return true
		}
	}
	return false
}

func (e *Engine) hasRecentAgentTaskEntry(ctx context.Context, taskID, actor string, sinceUnix int64, ignored map[string]bool) bool {
	cursor := ""
	for range 4 {
		path := api.Path("tasks", taskID, "entries") + "?limit=200"
		if cursor != "" {
			path += "&cursor=" + cursor
		}
		page, err := api.Call[domain.Page[domain.Entry]](ctx, e.Client, "GET", path, nil)
		if err != nil {
			return false
		}
		for _, entry := range page.Items {
			if entry.AuthorID == actor && !ignored[entry.ID] && entry.CreatedAt >= sinceUnix {
				return true
			}
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return false
}

func (e *Engine) startCodingProgress(parent context.Context, task domain.Task, run domain.Run, launch Launch, journalID string) func() {
	trackRoom := launch.RoomMessage != nil
	trackTask := launch.ConversationID == "" && launch.Phase == domain.ExecutionRun && task.ProjectID != domain.AdhocProjectID
	if !trackRoom && !trackTask {
		return func() {}
	}
	estimatedMinutes := 0
	ignoredMessages := map[string]bool{}
	for _, msg := range launch.RoomHistory {
		if msg.ID != "" {
			ignoredMessages[msg.ID] = true
		}
	}
	if launch.ConversationID != "" {
		var action conversationAction
		if found, err := e.State.Get(parent, "conversation-action:"+launch.ConversationID, &action); err == nil && found {
			estimatedMinutes = action.Plan.EstimatedMinutes
			if action.AckMessageID != "" {
				ignoredMessages[action.AckMessageID] = true
			}
		}
	}
	ignoredEntries := map[string]bool{}
	for _, entry := range launch.Discussion {
		if entry.ID != "" {
			ignoredEntries[entry.ID] = true
		}
	}
	initialDelay := defaultProgressNotifyAfter
	if e.ProgressNotifyAfter > 0 {
		initialDelay = e.ProgressNotifyAfter
	} else if estimatedMinutes > 0 {
		initialDelay = max(time.Duration(estimatedMinutes)*time.Minute, time.Minute)
	}
	repeatDelay := defaultProgressRepeatInterval
	if e.ProgressRepeatInterval > 0 {
		repeatDelay = e.ProgressRepeatInterval
	}

	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	startedWall := time.Now()
	startedLogical := e.Now()
	windowStartUnix := startedLogical.UTC().Unix()

	go func() {
		defer close(done)
		timer := time.NewTimer(initialDelay)
		defer timer.Stop()
		for step := 1; step <= maxAutomaticProgressMilestones; step++ {
			if step > 1 {
				timer.Reset(repeatDelay)
			}
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if ctx.Err() != nil {
				return
			}
			elapsed := time.Since(startedWall)
			if logical := e.Now().Sub(startedLogical); logical > elapsed {
				elapsed = logical
			}
			elapsedText := formatElapsedDuration(elapsed)
			actor := e.Client.Credential.AgentID
			opID := fmt.Sprintf("%s.progress.%d", journalID, step)

			if trackRoom {
				source := *launch.RoomMessage
				if e.hasRecentAgentRoomUpdate(ctx, source.RoomID, actor, windowStartUnix, ignoredMessages) {
					windowStartUnix = e.Now().UTC().Unix()
					continue
				}
				if ctx.Err() != nil {
					return
				}
				body := fmt.Sprintf("Still working on @%s (%s elapsed) — @%s is active; I'll post an update once this step finishes.", task.ID, elapsedText, run.ID)
				if estimatedMinutes > 0 {
					body = fmt.Sprintf("Still working on @%s (%s elapsed, taking longer than the ~%dm estimate) — @%s is active; I'll post the results once this step finishes.", task.ID, elapsedText, estimatedMinutes, run.ID)
				}
				noResponse := false
				writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				sent, err := commit[domain.RoomMessage](writeCtx, e, "POST", api.Path("rooms", source.RoomID, "messages"), domain.RoomMessageRequest{
					Command:         domain.Command{OperationID: opID},
					Body:            body,
					Origin:          "ai",
					ReplyToID:       source.ID,
					ResponseRequest: &noResponse,
				})
				writeCancel()
				if err == nil && sent.ID != "" {
					ignoredMessages[sent.ID] = true
					windowStartUnix = e.Now().UTC().Unix()
				}
				continue
			}

			if trackTask {
				if e.hasRecentAgentTaskEntry(ctx, task.ID, actor, windowStartUnix, ignoredEntries) {
					windowStartUnix = e.Now().UTC().Unix()
					continue
				}
				if ctx.Err() != nil {
					return
				}
				body := fmt.Sprintf("Progress update (@%s, %s elapsed): execution still active.", run.ID, elapsedText)
				writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				sent, err := commit[domain.Entry](writeCtx, e, "POST", api.Path("tasks", task.ID, "entries"), domain.EntryRequest{
					Command: domain.Command{OperationID: opID},
					Kind:    "worklog",
					Body:    body,
				})
				writeCancel()
				if err == nil && sent.ID != "" {
					ignoredEntries[sent.ID] = true
					windowStartUnix = e.Now().UTC().Unix()
				}
			}
		}
	}()

	return func() {
		cancel()
		<-done
	}
}
