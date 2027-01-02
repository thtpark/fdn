package cli

import (
	"encoding/json"
	"flag"

	"github.com/thtpark/fdn/internal/domain"
)

// Decode named input before computing the proposal hash. A P1 retry must
// match a prior numeric rank 4 proposal, including after an interrupted write.
func (a *app) taskInput(args []string, target any) (bool, error) {
	fs := flag.NewFlagSet("task input", flag.ContinueOnError)
	path := fs.String("input", "", "JSON file or -")
	labels := fs.Bool("priority-labels", false, "show P1 (highest) through P4")
	if err := parse(fs, args); err != nil {
		return false, err
	}
	if *path == "" {
		return false, domain.Fail(domain.Invalid, "--input FILE or - is required")
	}
	switch req := target.(type) {
	case *domain.TaskRequest:
		var input struct {
			domain.TaskRequest
			Priority domain.PriorityRank `json:"priority"`
		}
		if err := inputFile(*path, a.in, &input); err != nil {
			return false, err
		}
		*req = input.TaskRequest
		req.Priority = int(input.Priority)
	case *domain.TaskChange:
		var input struct {
			domain.TaskChange
			Priority *domain.PriorityRank `json:"priority"`
		}
		if err := inputFile(*path, a.in, &input); err != nil {
			return false, err
		}
		*req = input.TaskChange
		if input.Priority != nil {
			rank := int(*input.Priority)
			req.Priority = &rank
		}
	default:
		return false, domain.Fail(domain.Internal, "unsupported task input")
	}
	return *labels, nil
}

// Only an explicit CLI presentation option can change a result's shape.
// Never rewrite stored receipts, historical snapshots or unrecognized fields.
type labeledTask struct {
	domain.Task
	Priority any `json:"priority"`
}

func withPriorityLabel(task domain.Task) labeledTask {
	if label := domain.PriorityRank(task.Priority).Label(); label != "" {
		return labeledTask{Task: task, Priority: label}
	}
	return labeledTask{Task: task, Priority: task.Priority}
}

func taskResult(raw json.RawMessage, labels bool, err error) (any, error) {
	if err != nil || !labels {
		return raw, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	var rank int
	if err := json.Unmarshal(fields["priority"], &rank); err != nil || !domain.PriorityRank(rank).Valid() {
		// A result from a newer peer must stay readable, even if it introduces
		// a new rank. Do not mislabel it or turn an accepted write into a failure.
		return raw, nil
	}
	fields["priority"], err = json.Marshal(domain.PriorityRank(rank).Label())
	return fields, err
}
