package api

import (
	"strings"

	"github.com/thtpark/fdn/internal/message"
)

// Only these two earlier task contracts shipped on the frozen S2 base.
// Field numbers are the final IDs in payload.proto and the 0.3.95–96
// task_policy.proto respectively. ProviderCatalogBinding is nested in TaskChange.
const taskPolicy095 = "8f003006ca9accecf61793204d486d1ef1975d2edf466458aa1ae10b6ced68f6"

var baseTaskLimits = message.FieldLimits{
	"Go_ProjectChange": 6, "Go_ReportRequest": 14, "Go_Task": 49, "Go_TaskRequest": 18, "Go_TaskChange": 34,
	"Go_ProviderCatalogBinding": 2, "Go_GrantRequest": 4, "Go_Project": 9,
}

var policy095Limits = message.FieldLimits{
	"Go_ProjectChange": 6, "Go_ReportRequest": 14, "Go_Task": 52, "Go_TaskRequest": 22, "Go_TaskChange": 35,
	"Go_ProviderCatalogBinding": 2, "Go_GrantRequest": 5, "Go_Project": 10,
}

func registerLegacyTaskOperations(s *Server, spec *messageOperation) {
	base, ok := strings.CutSuffix(spec.name, "."+message.TaskSchemaSHA256())
	if !ok {
		return
	}
	queries := map[string]bool{}
	switch base {
	case "query.tasks":
		queries = map[string]bool{
			"project": true, "assignee": true, "status": true,
			"include_archived": true, "limit": true, "cursor": true,
		}
	case "query.tasks.by_id", "command.tasks", "command.tasks.by_id.change", "command.tasks.by_id.report",
		"query.ownership", "query.projects", "query.projects.by_id", "command.projects",
		"command.projects.by_id.change", "command.projects.by_id.delegates", "command.project-creation-grants":
	default:
		return
	}
	s.addLegacyMessageOperation(spec, base, baseTaskLimits, queries)
	s.addLegacyMessageOperation(spec, base+"."+taskPolicy095, policy095Limits, queries)
}

// Inbound aliases reuse the current handler, including all actor, revision
// and operation ID checks. Each has its own counter and never registers
// further aliases. A legacy query can only narrow the current argument set.
func (s *Server) addLegacyMessageOperation(spec *messageOperation, name string, limits message.FieldLimits, queries map[string]bool) {
	if queries == nil {
		queries = spec.queryAllowed
	}
	for key := range queries {
		if !spec.queryAllowed[key] {
			panic("unsupported legacy query argument: " + key)
		}
	}
	s.storeMessageOperation(&messageOperation{
		name: name, method: spec.method, pattern: spec.pattern, inboundOnly: true,
		encode: spec.encode, resultJSON: spec.resultJSON, fromJSON: spec.fromJSON,
		inputType: spec.inputType, handle: spec.handle, fieldLimits: limits, queryAllowed: queries,
	})
}
