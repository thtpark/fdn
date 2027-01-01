package observe

import (
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/thtpark/fdn/internal/domain"
)

type Query struct {
	Product         string `json:"product,omitempty"`
	Kind            string `json:"kind"`
	ID              string `json:"id,omitempty"`
	Scope           string `json:"scope,omitempty"`
	Project         string `json:"project,omitempty"`
	Assignee        string `json:"assignee,omitempty"`
	Owner           string `json:"owner,omitempty"`
	DependsOn       string `json:"depends_on,omitempty"`
	Status          string `json:"status,omitempty"`
	Cursor          string `json:"cursor,omitempty"`
	Archived        bool   `json:"archived,omitempty"`
	Urgent          bool   `json:"urgent,omitempty"`
	Folder          string `json:"folder,omitempty"`
	State           string `json:"state,omitempty"`
	Peer            string `json:"peer,omitempty"`
	Limit           int    `json:"limit,omitempty"`
	Offset          int64  `json:"offset,omitempty"`
	PublicationKind string `json:"publication_kind,omitempty"`
	View            string `json:"view,omitempty"`
	Search          string `json:"search,omitempty"`
	Start           string `json:"start,omitempty"`
	End             string `json:"end,omitempty"`
	EventType       string `json:"event_type,omitempty"`
}

var kinds = strings.Fields("foundationHistory serverHistory protocol version help status identity work agents agent environment modelOptions usage usageQuery budget budgetAudit announcementAudience projects project tasks taskSummary task taskRecurrence taskOccurrences taskHistory runs run discussion entry inbox message messageHistory thread threadPage messageDiagnostics rooms room roomMessages roomMessage mentions responsibilities responsibility note noteHistory noteContext files file fileChunk publications publication publicationVersions publicationVersion knowledge knowledgeItem knowledgeHistory workspaces inventory inventoryRefresh preferences provider sessions session grants grant screens sharing sharingSessions sharingStatus devices diagnostics operation retention upgrade configuration guides guide doctor events repositories repository products product build releases release softwareInventory softwareConsumers softwareControl softwareDeployment softwareMaintenance")

func (q Query) Validate() error {
	if !slices.Contains(kinds, q.Kind) || q.Limit < 0 || q.Limit > 200 || len(q.Cursor) > 512 || q.Offset < 0 || q.Offset > domain.MaxFileSize {
		return domain.Fail(domain.Invalid, "unsupported observer query or page budget")
	}
	if (q.View != "" || q.Search != "") && q.Kind != "foundationHistory" && q.Kind != "serverHistory" || len(q.View) > 16 || len(q.Search) > 64 {
		return domain.Fail(domain.Invalid, "invalid observer history query")
	}
	if (q.Kind == "responsibility" && !domain.ValidOperation(q.ID)) || (q.Kind == "responsibilities" && q.Limit > 100) {
		return domain.Fail(domain.Invalid, "invalid responsibility ID or page size")
	}
	for _, value := range []string{q.ID, q.Project, q.Assignee, q.Owner, q.DependsOn, q.Peer, q.Product, q.Start, q.End, q.EventType} {
		if len(value) > 512 || strings.ContainsAny(value, "\x00\r\n") || strings.HasPrefix(value, "-") {
			return domain.Fail(domain.Invalid, "invalid observer query target")
		}
	}
	if q.EventType != "" && q.Kind != "budgetAudit" {
		return domain.Fail(domain.Invalid, "event_type is only supported for budgetAudit queries")
	}
	return nil
}

func (q Query) Key() string {
	data, _ := json.Marshal(q)
	return domain.Hash(string(data))
}

func (q Query) Subscribable() bool {
	return q.Kind != "provider" && q.Kind != "inventoryRefresh" && q.Kind != "doctor" && q.Kind != "announcementAudience" && q.Kind != "fileChunk" && q.Kind != "publicationVersion" && q.Kind != "sharingStatus"
}

func (q Query) SampleInterval() time.Duration {
	switch q.Kind {
	case "softwareInventory", "softwareControl", "softwareDeployment", "softwareMaintenance":
		return 5 * time.Second
	case "work", "knowledge", "knowledgeItem", "knowledgeHistory", "workspaces", "inventory", "preferences", "configuration", "screens", "upgrade", "diagnostics", "messageDiagnostics":
		return 5 * time.Second
	case "agents", "agent", "environment", "modelOptions", "usage", "budget", "retention":
		return 30 * time.Second
	default:
		return 0
	}
}

func (q Query) Matches(u domain.Update, actor string) bool {
	switch q.Kind {
	case "repositories", "repository":
		return u.Topic == "repository" && (q.ID == "" || q.ID == u.SourceID)
	case "products", "product":
		return u.Topic == "software" && (q.ID == "" || q.ID == u.SourceID)
	case "build":
		return u.Topic == "build" && q.ID == u.SourceID
	case "releases", "release":
		return u.Topic == "release" && (q.ID == "" || q.ID == u.SourceID)
	case "files":
		return u.Topic == "file"
	case "file":
		return u.Topic == "file" && u.SourceID == q.ID
	case "publications":
		return u.Topic == "publication" && (q.Project == "" || q.Project == u.ProjectID)
	case "publication", "publicationVersions":
		return u.Topic == "publication" && u.SourceID == q.ID
	case "status", "identity":
		return u.SourceID == actor && (u.Topic == "agent" || u.Topic == "agent-mode" || u.Topic == "agent-status" || u.Topic == "agent-usage")
	case "agents":
		return u.Topic == "agent" || u.Topic == "agent-mode" || u.Topic == "agent-status" || u.Topic == "agent-usage"
	case "agent", "diagnostics", "environment":
		return u.SourceID == q.ID
	case "modelOptions":
		return u.SourceID == q.ID && u.Topic == "agent-model-options"
	case "usage":
		return u.SourceID == q.ID && (u.Topic == "agent-usage" || u.Topic == "agent")
	case "usageQuery":
		return u.Topic == "agent-usage" && (q.ID == "" || u.SourceID == q.ID)
	case "budget":
		return u.SourceID == q.ID && (u.Topic == "agent-budget" || u.Topic == "agent-usage" || u.Topic == "agent")
	case "budgetAudit":
		return u.SourceID == q.ID && u.Topic == "agent-budget"
	case "projects":
		return u.Topic == "project" || u.Topic == "project-creation"
	case "project":
		return u.SourceID == q.ID && u.Topic == "project"
	case "tasks", "taskSummary":
		return u.Topic == "task" && (q.Project == "" || q.Project == u.ProjectID)
	case "task", "taskHistory", "taskRecurrence", "taskOccurrences":
		return u.TaskID == q.ID && slices.Contains([]string{"task", "run", "comment", "worklog", "attention"}, u.Topic)
	case "retention":
		return true
	case "runs":
		return u.TaskID == q.ID && (u.Topic == "run" || u.Topic == "task")
	case "run":
		return u.SourceID == q.ID && u.Topic == "run"
	case "discussion":
		return u.TaskID == q.ID && (u.Topic == "comment" || u.Topic == "worklog")
	case "entry":
		return u.SourceID == q.ID && (u.Topic == "comment" || u.Topic == "worklog")
	case "inbox", "messageHistory", "thread", "threadPage":
		return u.Topic == "message"
	case "rooms":
		return u.Topic == "room" || u.Topic == "project" || u.Topic == "project-creation" || u.Topic == "task"
	case "room", "roomMessages":
		return (u.Topic == "room" && u.SourceID == q.ID) || u.Topic == "project" || u.Topic == "task"
	case "roomMessage":
		return u.Topic == "room-message" && u.SourceID == q.ID
	case "message", "messageDiagnostics", "operation":
		return u.SourceID == q.ID
	case "mentions":
		return u.Topic == "attention"
	case "responsibilities":
		return u.Topic == "responsibility" && (q.Project == "" || q.Project == u.ProjectID)
	case "responsibility":
		return u.Topic == "responsibility" && u.SourceID == q.ID
	case "note", "noteHistory":
		id, err := domain.NoteID(q.Scope, q.ID)
		return err == nil && u.SourceID == id && u.Topic == "note"
	case "noteContext":
		return u.Topic == "note"
	case "sessions", "session":
		return u.Topic == "session" && (q.ID == "" || u.SourceID == q.ID)
	case "sharing":
		return (u.Topic == "sharing" && u.SourceID == q.ID) || u.Topic == "assistance" || u.Topic == "agent"
	case "sharingSessions":
		return u.Topic == "session" || (u.Topic == "sharing" && u.SourceID == q.ID)
	case "grants", "grant":
		return u.Topic == "assistance" && (q.ID == "" || u.SourceID == q.ID)
	case "events":
		return (q.Project == "" || q.Project == u.ProjectID) && (q.ID == "" || q.ID == u.TaskID)
	case "work":
		return u.SourceID == actor || u.Topic == "session" || u.Topic == "agent-operation"
	default:
		return false
	}
}

func Filters(queries []Query, actor string) (domain.UpdateFilter, domain.UpdateFilter, error) {
	private := domain.UpdateFilter{Self: true}
	var public domain.UpdateFilter
	allPublic := false
	for _, q := range queries {
		switch q.Kind {
		case "repositories", "repository", "products", "product", "build", "releases", "release":
			private.Topics = append(private.Topics, "repository", "software", "build", "release")
		case "files", "file":
			if q.ID == "" {
				private.Topics = append(private.Topics, "file")
				public.Topics = append(public.Topics, "file")
			} else {
				private.Sources = append(private.Sources, q.ID)
				public.Sources = append(public.Sources, q.ID)
			}
		case "publications":
			public.Topics = append(public.Topics, "publication")
		case "publication", "publicationVersions":
			public.Sources = append(public.Sources, q.ID)
		case "status", "identity", "work":
		case "inbox", "messageHistory", "thread", "threadPage":
			private.Topics = append(private.Topics, "message")
		case "rooms":
			private.Topics = append(private.Topics, "room")
			public.Topics = append(public.Topics, "project", "project-creation", "task")
		case "room", "roomMessages":
			private.Topics = append(private.Topics, "room")
			public.Topics = append(public.Topics, "project", "task")
		case "roomMessage":
			private.Sources = append(private.Sources, q.ID)
		case "message", "messageDiagnostics", "operation":
			private.Sources = append(private.Sources, q.ID)
		case "sessions", "session":
			private.Topics = append(private.Topics, "session")
		case "sharing", "sharingSessions":
			private.Topics = append(private.Topics, "sharing", "session", "assistance", "agent")
		case "grants", "grant":
			private.Topics = append(private.Topics, "assistance")
		case "mentions":
			private.Topics = append(private.Topics, "attention")
		case "responsibilities":
			private.Topics = append(private.Topics, "responsibility")
		case "responsibility":
			private.Sources = append(private.Sources, q.ID)
		case "task", "taskHistory", "taskRecurrence", "taskOccurrences", "discussion", "runs":
			public.Tasks = append(public.Tasks, q.ID)
		case "retention":
			allPublic = true
		case "entry", "run":
			public.Sources = append(public.Sources, q.ID)
		case "tasks", "taskSummary":
			if q.Project != "" {
				public.Projects = append(public.Projects, q.Project)
			} else {
				public.Topics = append(public.Topics, "task")
			}
		case "agents":
			public.Topics = append(public.Topics, "agent", "agent-mode", "agent-status", "agent-usage")
		case "agent", "diagnostics", "modelOptions", "environment", "usage", "budget", "budgetAudit":
			public.Sources = append(public.Sources, q.ID)
		case "usageQuery":
			public.Topics = append(public.Topics, "agent-usage")
		case "projects":
			public.Topics = append(public.Topics, "project", "project-creation")
		case "project":
			public.Projects = append(public.Projects, q.ID)
		case "note", "noteHistory":
			id, err := domain.NoteID(q.Scope, q.ID)
			if err != nil {
				return private, public, err
			}
			public.Sources = append(public.Sources, id)
		case "noteContext":
			public.Topics = append(public.Topics, "note")
		case "events":
			if q.Project != "" {
				public.Projects = append(public.Projects, q.Project)
			} else if q.ID != "" {
				public.Tasks = append(public.Tasks, q.ID)
			} else {
				allPublic = true
			}
		}
	}
	var err error
	private, err = private.Normalize()
	if err != nil {
		return private, public, err
	}
	if allPublic {
		// An explicit public activity browser requests every public topic.
		public = domain.UpdateFilter{Topics: strings.Fields("task run comment worklog project agent agent-mode agent-status note project-creation")}
	}
	public, err = public.Normalize()
	return private, public, err
}
