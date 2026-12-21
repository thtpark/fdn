package work

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

func attachmentContextSize(files []domain.FileReference) (int, error) {
	if len(files) == 0 {
		return 0, nil
	}
	data, err := json.Marshal(files)
	return len(data), err
}

func messageContextSize(message domain.Message) (int, error) {
	size, err := attachmentContextSize(message.Attachments)
	if err != nil {
		return 0, err
	}
	if message.FileDownload != nil {
		data, err := json.Marshal(message.FileDownload)
		if err != nil {
			return 0, err
		}
		size += len(data)
	}
	return len(message.Body) + size, nil
}

func entryContextSize(entry domain.Entry) (int, error) {
	size, err := attachmentContextSize(entry.Attachments)
	return len(entry.Body) + size, err
}

func roomMessageContextSize(message domain.RoomMessage) (int, error) {
	size, err := attachmentContextSize(message.Attachments)
	if err != nil {
		return 0, err
	}
	return len(message.Body) + size, nil
}

// repeatedChecks is scoped to one task launch. References replace only
// byte-identical evidence bullets in the assignee's reply copies. The server,
// history and receipts always retain the full original bodies.
type repeatedChecks map[string]string

func (seen repeatedChecks) compact(entry *domain.Entry, assignee string) int {
	if entry.Kind != "comment" || entry.ParentID == "" || entry.ID == "" || assignee == "" ||
		entry.AuthorID != assignee || entry.Review != nil || len(entry.Mentions) != 0 || len(entry.Attachments) != 0 {
		return 0
	}
	const separator = "\n\nChecks:\n"
	summary, evidence, ok := strings.Cut(entry.Body, separator)
	if !ok {
		return 0
	}
	lines := strings.Split(evidence, "\n")
	saved := 0
	for i, line := range lines {
		if len(line) < 128 || !strings.HasPrefix(line, "- ") {
			continue
		}
		if ref, found := seen[line]; found {
			if len(ref) < len(line) {
				lines[i] = ref
				saved += len(line) - len(ref)
			}
			continue
		}
		seen[strings.Clone(line)] = fmt.Sprintf("- Same check as %s, evidence line %d.", entry.ID, i+1)
	}
	if saved > 0 {
		entry.Body = summary + separator + strings.Join(lines, "\n")
	}
	return saved
}
