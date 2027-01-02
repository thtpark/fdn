package work

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/config"
	"github.com/thtpark/fdn/internal/domain"
)

// Only these projections enter a model invocation. In particular, do not
// serialize the local executable or its arguments into the launch journal.
type readerChoice struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type readerResult struct {
	Name   string `json:"name"`
	Output string `json:"output"`
}

type savedReaderPlan struct {
	Scope string   `json:"scope"`
	Names []string `json:"names"`
}

func readerPlanKey(id string) string { return "responsibility-readers:" + id }

// Source changes invalidate selection. Report revisions, last check times,
// unrelated board activity and prior observations are not changes of scope.
func readerScope(r domain.Responsibility, p domain.Project, notes []domain.Note, grants []config.ResponsibilityTool) string {
	raw, _ := json.Marshal(grants)
	return responsibilitySignal(r, p, notes, "readers-v1/"+r.ID+"/"+domain.Hash(string(raw)))
}

func validReaderSelection(available, selection []string) bool {
	if domain.ValidateResponsibilityTools(selection) != nil {
		return false
	}
	for _, name := range selection {
		if !slices.Contains(available, name) {
			return false
		}
	}
	return true
}

// A single grant has no alternatives to choose between. For multiple grants,
// reuse the instruction-bound selection across polls and worker restarts.
// The cache never grants a capability, even when its scope matches.
func (e *Engine) readerPlan(ctx context.Context, r domain.Responsibility, scope string) ([]string, error) {
	if len(r.Tools) == 1 {
		return r.Tools, nil
	}
	var saved savedReaderPlan
	if _, err := e.State.Get(ctx, readerPlanKey(r.ID), &saved); err != nil {
		return nil, err
	}
	if saved.Scope != scope || !validReaderSelection(r.Tools, saved.Names) {
		return nil, nil
	}
	return saved.Names, nil
}

// Only an installed reader's failure may produce a blocked finding here.
// A revoked assignment, mode change, or transport error interrupts the check.
type readerFailure struct{ name string }

func (f readerFailure) Error() string {
	return "Reader " + f.name + " could not provide a complete observation. Check its access, runtime and output size."
}

func (e *Engine) readResponsibilityTools(ctx context.Context, r domain.Responsibility, project domain.Project, grants []config.ResponsibilityTool, plan []string, manual bool) ([]readerResult, error) {
	if r.OwnerID != e.Client.Credential.AgentID || !validReaderSelection(r.Tools, plan) {
		return nil, domain.Fail(domain.Denied, "reader selection does not match the assignment")
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	validate := func(ctx context.Context) error {
		if err := e.validateRunMode(ctx, manual); err != nil {
			return err
		}
		current, err := api.Call[domain.Responsibility](ctx, e.Client, http.MethodGet, api.Path("responsibilities", r.ID), nil)
		if err != nil {
			return err
		}
		if current.ID != r.ID || current.Revision != r.Revision || current.OwnerID != r.OwnerID || current.ProjectID != r.ProjectID ||
			current.Paused || current.NextCheckAt <= 0 || current.NextCheckAt > e.Now().Unix() {
			return domain.Fail(domain.Conflict, "responsibility changed before observation")
		}
		p, err := api.Call[domain.Project](ctx, e.Client, http.MethodGet, api.Path("projects", r.ProjectID), nil)
		if err != nil {
			return err
		}
		if p.ID != r.ProjectID || p.Archived || p.Epoch != project.Epoch {
			return domain.Fail(domain.Conflict, "responsibility project changed before observation")
		}
		return nil
	}
	if err := e.guardAuthority(ctx, cancel, &authoritySubscription{projectID: r.ProjectID}, validate); err != nil {
		return nil, err
	}
	checkLocal := func() error {
		c, err := e.currentConfig()
		if err != nil {
			return err
		}
		current, err := resolveResponsibilityTools(c, r)
		if err != nil || c.Mode != "ai" || !reflect.DeepEqual(current, grants) {
			return domain.Fail(domain.Denied, "responsibility reader permissions changed")
		}
		return context.Cause(ctx)
	}
	// A local operator can revoke a grant without a server update. Observe
	// both mode and the exact bindings while a reader is running.
	go func() {
		ticker := time.NewTicker(250 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := checkLocal(); err != nil {
					cancel(err)
					return
				}
			}
		}
	}()
	var results []readerResult
	// Keep canonical assignment order even if the model lists tools in a
	// different order. Never pass one reader's output to another reader.
	for _, tool := range grants {
		if !slices.Contains(plan, tool.Name) {
			continue
		}
		if err := checkLocal(); err != nil {
			return nil, err
		}
		out, err := runResponsibilityTool(ctx, tool)
		if cause := context.Cause(ctx); cause != nil {
			return nil, cause
		}
		if err != nil {
			return nil, readerFailure{name: tool.Name}
		}
		results = append(results, readerResult{Name: tool.Name, Output: out})
	}
	if err := validate(ctx); err != nil {
		return nil, err
	}
	if err := checkLocal(); err != nil {
		return nil, err
	}
	return results, nil
}
