// Built inside each archived release by scripts/test-historical-clients.sh.
// All connection setup, operation selection, codecs and response decoding use
// that release. FD 3 is the only transport. No keys or real services are used.
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"reflect"
	"slices"
	"time"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
)

func main() {
	if len(os.Args) != 5 || os.Args[1] != domain.Version {
		log.Fatal("unexpected historical probe version or arguments")
	}
	actor, project, id := os.Args[2], os.Args[3], os.Args[4]
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	file := os.NewFile(3, "fixture")
	defer file.Close()
	dialed := false
	client := api.NewMessageClient("fixture://foundation", func(context.Context) (net.Conn, error) {
		if dialed {
			return nil, fmt.Errorf("unexpected redial")
		}
		dialed = true
		return net.FileConn(file)
	})
	client.Credential.AgentID = actor
	defer client.Close()
	me, err := api.Call[domain.Agent](ctx, client, "GET", "/v1/me", nil)
	if err != nil || me.ID != actor {
		log.Fatal("profile: ", err)
	}
	projects, err := api.Call[[]domain.Project](ctx, client, "GET", "/v1/projects", nil)
	if err != nil || !slices.ContainsFunc(projects, func(p domain.Project) bool { return p.ID == project }) {
		log.Fatal("projects: ", err)
	}
	page, err := api.Call[domain.Page[domain.Task]](ctx, client, "GET", "/v1/tasks?project="+project, nil)
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != id {
		log.Fatal("tasks: ", err)
	}
	task, err := api.Call[domain.Task](ctx, client, "GET", api.Path("tasks", id), nil)
	if err != nil || task.Revision != page.Items[0].Revision || task.AssigneeID != actor {
		log.Fatal("task detail: ", err)
	}

	token := domain.NewToken()
	claim := domain.ClaimRequest{
		Command:        domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision - 1},
		SpecGeneration: task.SpecGeneration, TokenHash: domain.Hash(token), Provider: "codex",
	}
	if _, err := api.Call[domain.Run](ctx, client, "POST", api.Path("tasks", id, "claim"), claim); err == nil || domain.AsFault(err).Code != domain.Conflict {
		log.Fatal("stale revision: ", err)
	}
	claim.Command = domain.Command{OperationID: domain.NewID("op"), ExpectedRevision: task.Revision}
	run, err := api.Call[domain.Run](ctx, client, "POST", api.Path("tasks", id, "claim"), claim)
	if err != nil || run.ID == "" {
		log.Fatal("claim: ", err)
	}
	report := domain.ReportRequest{
		Command: domain.Command{OperationID: domain.NewID("op")}, RunID: run.ID, Token: domain.NewToken(),
		SpecGeneration: run.SpecGeneration, Outcome: "completed", Summary: "Delivered", Evidence: []string{"fixture receipt"},
	}
	send := func() (domain.ReportOutcome, error) {
		return api.Call[domain.ReportOutcome](ctx, client, "POST", api.Path("tasks", id, "report"), report)
	}
	if _, err := send(); err == nil || domain.AsFault(err).Code != domain.Denied {
		log.Fatal("invalid token: ", err)
	}
	report.OperationID, report.Token = domain.NewID("op"), token
	out, err := send()
	if err != nil || !out.Accepted || out.Stale || out.Run.ID != run.ID || out.Task.ID != id || out.Task.ResultGeneration != 1 {
		log.Fatal("report: ", err)
	}
	if replay, err := send(); err != nil || !reflect.DeepEqual(out, replay) {
		log.Fatal("report replay: ", err)
	}
	report.Summary = "Changed"
	if _, err := send(); err == nil || domain.AsFault(err).Code != domain.Conflict {
		log.Fatal("modified replay: ", err)
	}
}
