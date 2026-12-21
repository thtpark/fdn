package work

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/provider"
)

var conversationTaskID = regexp.MustCompile(`\btask_[0-9a-f]{32}\b`)
var conversationFileID = regexp.MustCompile(`\bfile_[0-9a-f]{32}\b`)

func (e *Engine) conversationContext(ctx context.Context, launch *Launch) error {
	body, author := "", ""
	if source := launch.Message; source != nil {
		body, author = source.Body, source.SenderID
		if source.Announcement != nil {
			authorized, err := api.Call[map[string]bool](ctx, e.Client, "GET", api.Path("messages", source.ID, "announcement-authority"), nil)
			if err != nil {
				return err
			}
			if !authorized["authorized"] {
				return domain.Fail(domain.Denied, "announcement authority is no longer current")
			}
			if source.Announcement.ProjectID != "" {
				project, err := api.Call[domain.Project](ctx, e.Client, "GET", api.Path("projects", source.Announcement.ProjectID), nil)
				if err != nil {
					return err
				}
				launch.ReferencedProjects = append(launch.ReferencedProjects, project)
			}
		}
		page, err := api.Call[domain.Page[domain.Message]](ctx, e.Client, "GET", api.Path("messages", source.ID, "thread-page")+"?limit=20", nil)
		if err != nil {
			return err
		}
		root := *source
		if source.ThreadID != "" && source.ThreadID != source.ID {
			root, err = api.Call[domain.Message](ctx, e.Client, "GET", api.Path("messages", source.ThreadID), nil)
			if err != nil {
				return err
			}
		}
		launch.Thread, launch.ThreadCursor = []domain.Message{root}, page.NextCursor
		size, err := messageContextSize(root)
		if err != nil {
			return err
		}
		seen := map[string]bool{root.ID: true}
		if source.ID != root.ID {
			launch.Thread = append(launch.Thread, *source)
			sourceSize, err := messageContextSize(*source)
			if err != nil {
				return err
			}
			seen[source.ID], size = true, size+sourceSize
		}
		parent := source.ReplyToID
		if parent != "" && !seen[parent] {
			var ancestor domain.Message
			cached := false
			for _, message := range page.Items {
				if message.ID == parent {
					ancestor, cached = message, true
					break
				}
			}
			if !cached {
				ancestor, err = api.Call[domain.Message](ctx, e.Client, "GET", api.Path("messages", parent), nil)
				if err != nil {
					return err
				}
			}
			ancestorSize, err := messageContextSize(ancestor)
			if err != nil {
				return err
			}
			seen[ancestor.ID], size = true, size+ancestorSize
			launch.Thread = append(launch.Thread, ancestor)
		}
		for _, message := range page.Items {
			if seen[message.ID] {
				continue
			}
			messageSize, err := messageContextSize(message)
			if err != nil {
				return err
			}
			if size+messageSize > 128<<10 {
				launch.ContextIncomplete = true
				continue
			}
			seen[message.ID], size = true, size+messageSize
			launch.Thread = append(launch.Thread, message)
		}
		launch.ContextIncomplete = launch.ContextIncomplete || page.NextCursor != ""
		slices.SortStableFunc(launch.Thread, func(a, b domain.Message) int {
			if a.CreatedAt < b.CreatedAt {
				return -1
			}
			if a.CreatedAt > b.CreatedAt {
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
	}
	if source := launch.RoomMessage; source != nil {
		body, author = source.Body, source.SenderID
		room, err := api.Call[domain.MessageRoom](ctx, e.Client, "GET", api.Path("rooms", source.RoomID), nil)
		if err != nil {
			return err
		}
		launch.Room = &room
		launch.ScopedRoomReferences = true
		if room.ProjectID != "" {
			project, err := api.Call[domain.Project](ctx, e.Client, "GET", api.Path("projects", room.ProjectID), nil)
			if err != nil {
				return err
			}
			if !slices.ContainsFunc(launch.ReferencedProjects, func(value domain.Project) bool { return value.ID == project.ID }) {
				launch.ReferencedProjects = append(launch.ReferencedProjects, project)
			}
		}
		agents, err := api.Call[[]domain.Agent](ctx, e.Client, "GET", "/v1/agents", nil)
		if err != nil {
			return err
		}
		members := make([]domain.Agent, 0, len(room.MemberIDs))
		for _, agent := range agents {
			if slices.Contains(room.MemberIDs, agent.ID) {
				members = append(members, agent)
			}
		}
		launch.RoomMembers = members
		page, err := api.Call[domain.Page[domain.RoomMessage]](ctx, e.Client, "GET", api.Path("rooms", room.ID, "messages")+"?limit=30", nil)
		if err != nil {
			return err
		}
		history := []domain.RoomMessage{*source}
		size, err := roomMessageContextSize(*source)
		if err != nil {
			return err
		}
		seen := map[string]bool{source.ID: true}
		if source.ReplyToID != "" && !seen[source.ReplyToID] {
			var quoted domain.RoomMessage
			cached := false
			for _, item := range page.Items {
				if item.ID == source.ReplyToID {
					quoted, cached = item, true
					break
				}
			}
			if !cached {
				quoted, err = api.Call[domain.RoomMessage](ctx, e.Client, "GET", api.Path("room-messages", source.ReplyToID), nil)
				if err != nil {
					return err
				}
			}
			qSize, err := roomMessageContextSize(quoted)
			if err != nil {
				return err
			}
			seen[quoted.ID], size = true, size+qSize
			history = append(history, quoted)
		}
		for _, item := range page.Items {
			if seen[item.ID] {
				continue
			}
			mSize, err := roomMessageContextSize(item)
			if err != nil {
				return err
			}
			if size+mSize > 128<<10 {
				launch.ContextIncomplete = true
				continue
			}
			seen[item.ID], size = true, size+mSize
			history = append(history, item)
		}
		launch.ContextIncomplete = launch.ContextIncomplete || page.NextCursor != ""
		slices.SortStableFunc(history, func(a, b domain.RoomMessage) int {
			if a.CreatedAt < b.CreatedAt {
				return -1
			}
			if a.CreatedAt > b.CreatedAt {
				return 1
			}
			return strings.Compare(a.ID, b.ID)
		})
		launch.RoomHistory, launch.RoomHistoryCursor = history, page.NextCursor
	}
	if item := launch.Attention; item != nil {
		source, err := api.Call[domain.Entry](ctx, e.Client, "GET", api.Path("entries", item.EntryID), nil)
		if err != nil {
			return err
		}
		if launch.Task == nil || item.TaskID != launch.Task.ID || source.ID != item.EntryID || source.TaskID != item.TaskID ||
			source.Generation != item.Generation || !domain.RelevantComment(source, *launch.Task, launch.AgentID) {
			return domain.Fail(domain.Conflict, "comment no longer targets this assignee or mentioned actor")
		}
		body, author = source.Body, source.AuthorID
		// Pin the exact source and its closest ancestors before spending the
		// remaining budget on other entries. A paged listing may omit them or
		// contain an older generation. Keep one copy of each record.
		history := slices.Clone(launch.Discussion)
		launch.Discussion = []domain.Entry{source}
		seen := map[string]bool{source.ID: true}
		parent := source.ParentID
		size, err := entryContextSize(source)
		if err != nil {
			return err
		}
		for depth := 0; parent != ""; depth++ {
			if depth == 8 {
				launch.ContextIncomplete = true
				break
			}
			entry, err := api.Call[domain.Entry](ctx, e.Client, "GET", api.Path("entries", parent), nil)
			if err != nil {
				return err
			}
			if entry.ID != parent || seen[entry.ID] || entry.TaskID != source.TaskID {
				return domain.Fail(domain.Conflict, "comment ancestor belongs to another task")
			}
			entrySize, err := entryContextSize(entry)
			if err != nil {
				return err
			}
			if size+entrySize > 128<<10 {
				launch.ContextIncomplete = true
				break
			}
			size += entrySize
			seen[entry.ID] = true
			launch.Discussion = append(launch.Discussion, entry)
			parent = entry.ParentID
		}
		slices.SortStableFunc(history, func(a, b domain.Entry) int {
			return cmp.Compare(b.CreatedAt, a.CreatedAt)
		})
		for _, entry := range history {
			if seen[entry.ID] {
				continue
			}
			n, err := entryContextSize(entry)
			if err != nil {
				return err
			}
			if size+n > 128<<10 {
				launch.ContextIncomplete = true
				continue
			}
			size += n
			seen[entry.ID] = true
			launch.Discussion = append(launch.Discussion, entry)
		}
	}
	if author != "" {
		requester, err := api.Call[domain.Agent](ctx, e.Client, "GET", api.Path("agents", author), nil)
		if err != nil {
			return err
		}
		launch.Requester = &requester
	}
	for _, id := range conversationReferences(launch, body) {
		if (launch.Task != nil && launch.Task.ID == id) || slices.ContainsFunc(launch.ReferencedTasks, func(task domain.Task) bool { return task.ID == id }) {
			continue
		}
		if len(launch.ReferencedTasks) == 4 {
			launch.ContextIncomplete = true
			break
		}
		task, err := api.Call[domain.Task](ctx, e.Client, "GET", api.Path("tasks", id), nil)
		if err != nil {
			return err
		}
		project, err := api.Call[domain.Project](ctx, e.Client, "GET", api.Path("projects", task.ProjectID), nil)
		if err != nil {
			return err
		}
		launch.ReferencedTasks = append(launch.ReferencedTasks, task)
		if !slices.ContainsFunc(launch.ReferencedProjects, func(value domain.Project) bool { return value.ID == project.ID }) {
			launch.ReferencedProjects = append(launch.ReferencedProjects, project)
		}
	}
	return nil
}

// Keep the transcript chronological for the model. Spend the limited task
// lookups on the request and its quoted parent first, then on recent history.
func conversationReferences(launch *Launch, body string) []string {
	bodies := []string{body, ""}
	add := func(id, text, current, parent string) {
		switch id {
		case current:
			return
		case parent:
			bodies[1] = text
		default:
			bodies = append(bodies, text)
		}
	}
	if source := launch.RoomMessage; source != nil {
		for _, item := range slices.Backward(launch.RoomHistory) {
			add(item.ID, item.Body, source.ID, source.ReplyToID)
		}
	} else if source := launch.Message; source != nil {
		for _, item := range slices.Backward(launch.Thread) {
			add(item.ID, item.Body, source.ID, source.ReplyToID)
		}
	}
	return conversationTaskID.FindAllString(strings.Join(bodies, "\n"), -1)
}

func conversationParts(reply provider.Reply) ([]string, error) {
	parts := slices.Clone(reply.Messages)
	if len(parts) == 0 {
		parts = []string{reply.Summary}
	}
	if len(parts) > provider.MaxReplyMessages {
		return nil, domain.Fail(domain.Provider, "conversation reply exceeds its multi-message budget")
	}
	last := len(parts) - 1
	if len(reply.Evidence) != 0 {
		parts[last] += "\n\nChecks:\n- " + strings.Join(reply.Evidence, "\n- ")
	}
	for _, question := range reply.Questions {
		parts[last] += "\n\n" + question.Body
	}
	total := 0
	for _, part := range parts {
		if err := domain.CheckText(part, "conversation result", 32768, true); err != nil {
			return nil, err
		}
		total += len(part)
	}
	if total > 32768 {
		return nil, domain.Fail(domain.Provider, "conversation summary and references exceed the 32768-byte reply budget")
	}
	return parts, nil
}

func conversationBody(reply provider.Reply) (string, error) {
	parts, err := conversationParts(reply)
	if err != nil {
		return "", err
	}
	body := strings.Join(parts, "\n\n")
	if err := domain.CheckText(body, "conversation result", 32768, true); err != nil {
		return "", err
	}
	return body, nil
}

func conversationPartOperation(operation string, index int) string {
	if index == 0 {
		return operation
	}
	return fmt.Sprintf("%s.%d", operation, index+1)
}

func (e *Engine) sendConversationReply(ctx context.Context, operation string, source domain.Message, reply provider.Reply) error {
	parts, err := conversationParts(reply)
	if err != nil {
		return err
	}
	for i, body := range parts {
		opID := conversationPartOperation(operation, i)
		var retained proposal
		found, err := e.State.Get(ctx, "proposal:"+opID, &retained)
		if err != nil {
			return err
		}
		request := domain.MessageRequest{
			Command: domain.Command{OperationID: opID}, RecipientID: source.SenderID,
			Origin: "ai", Kind: "direct", ReplyToID: source.ID,
			ResponseRequest: i == len(parts)-1 && reply.RequestsResponse(),
		}
		if found {
			if retained.Method != "POST" || retained.Path != "/v1/messages" {
				return domain.Fail(domain.Conflict, "retained conversation operation belongs to another command")
			}
			if err := json.Unmarshal(retained.Body, &request); err != nil {
				return err
			}
			if request.OperationID != opID || request.RecipientID != source.SenderID || request.ReplyToID != source.ID {
				return domain.Fail(domain.Conflict, "retained reply belongs to another source or recipient")
			}
		} else {
			request.Body = body
		}
		if _, err = commit[domain.Message](ctx, e, "POST", "/v1/messages", request); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) sendRoomConversationReply(ctx context.Context, operation string, source domain.RoomMessage, reply provider.Reply, extraFileIDs ...string) error {
	parts, err := conversationParts(reply)
	if err != nil {
		return err
	}
	targetPath := api.Path("rooms", source.RoomID, "messages")
	actor := e.Client.Credential.AgentID
	isDirect := source.RoomKind == domain.RoomKindDirect
	if source.RoomKind == "" && source.RoomID != "" {
		if room, roomErr := api.Call[domain.MessageRoom](ctx, e.Client, "GET", api.Path("rooms", source.RoomID), nil); roomErr == nil {
			isDirect = room.Kind == domain.RoomKindDirect
		}
	}
	attachedAcrossParts := map[string]bool{}
	for i, body := range parts {
		opID := conversationPartOperation(operation, i)
		var retained proposal
		found, err := e.State.Get(ctx, "proposal:"+opID, &retained)
		if err != nil {
			return err
		}
		replyToID := ""
		if i == 0 {
			replyToID = source.ID
		}
		respReq := i == len(parts)-1 && reply.RequestsResponse()
		request := domain.RoomMessageRequest{
			Command:         domain.Command{OperationID: opID},
			Origin:          "ai",
			ReplyToID:       replyToID,
			ResponseRequest: &respReq,
		}
		if found {
			if retained.Method != "POST" || retained.Path != targetPath {
				return domain.Fail(domain.Conflict, "retained room conversation operation belongs to another command")
			}
			if err := json.Unmarshal(retained.Body, &request); err != nil {
				return err
			}
			if request.OperationID != opID || request.ReplyToID != replyToID {
				return domain.Fail(domain.Conflict, "retained room reply belongs to another source")
			}
			for _, id := range request.AttachmentIDs {
				attachedAcrossParts[id] = true
			}
		} else {
			request.Body = body
			candidates := conversationFileID.FindAllString(request.Body, -1)
			if i == len(parts)-1 {
				for _, id := range extraFileIDs {
					if !attachedAcrossParts[id] {
						candidates = append(candidates, id)
					}
				}
			}
			var attachments []string
			for _, id := range candidates {
				if slices.Contains(attachments, id) || len(attachments) >= domain.MaxAttachments {
					continue
				}
				file, fileErr := api.Call[domain.SharedFile](ctx, e.Client, "GET", api.Path("files", id), nil)
				if fileErr != nil || file.State != "ready" || file.RegistryID != "" {
					continue
				}
				allowedDirectTransfer := isDirect && file.OwnerID == actor && source.SenderID != "" && source.SenderID != actor && file.TransferTo == source.SenderID
				if (file.OwnerID == actor || file.TeamReadable) && (file.TransferTo == "" || allowedDirectTransfer) {
					attachments = append(attachments, id)
					attachedAcrossParts[id] = true
				}
			}
			if len(attachments) != 0 {
				request.AttachmentIDs = attachments
			}
		}
		if _, err = commit[domain.RoomMessage](ctx, e, "POST", targetPath, request); err != nil {
			return err
		}
	}
	return nil
}
