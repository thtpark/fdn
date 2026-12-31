package cli

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/thtpark/fdn/internal/api"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/filestore"
	"github.com/thtpark/fdn/internal/foundation"
	"github.com/thtpark/fdn/internal/local"
	"github.com/thtpark/fdn/internal/migration"
	"github.com/thtpark/fdn/internal/testidentity"
)

func TestMigrationSharedCandidateRehearsal(t *testing.T) {
	ctx := t.Context()
	store, err := foundation.OpenWithFiles(ctx, filepath.Join(t.TempDir(), "private", "foundation.sqlite"), foundation.FileStoreOptions{Permissions: filestore.PermissionFunc(func(context.Context, string, []uint32) error { return nil })})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	owner, err := testidentity.Register(ctx, store, "", "Founder", 4100)
	if err != nil {
		t.Fatal(err)
	}
	first, err := testidentity.Register(ctx, store, owner.ID, "First", 4101)
	if err != nil {
		t.Fatal(err)
	}
	second, err := testidentity.Register(ctx, store, owner.ID, "Second", 4102)
	if err != nil {
		t.Fatal(err)
	}
	server, err := api.NewAuthenticated(store, nil, func(r *http.Request) (domain.Agent, error) { return testidentity.Authenticate(store, r) })
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	var group sync.WaitGroup
	defer group.Wait()
	open := func(agent domain.Agent) *resources {
		state, err := local.Open(ctx, filepath.Join(t.TempDir(), "state"))
		if err != nil {
			t.Fatal(err)
		}
		client := api.NewMessageClient("fixture://registry", func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			group.Go(func() { defer b.Close(); _ = server.ServeTrustedMessages(ctx, b, agent.ID) })
			return a, nil
		})
		client.Credential.AgentID = agent.ID
		return &resources{client: client, state: state}
	}
	author := open(first)
	defer author.close()
	reviewer := open(second)
	defer reviewer.close()
	example := func(value string) *strings.Reader {
		return strings.NewReader(`{"source":1,"target":4,"fixture":{"language":"` + value + `"},"expected":{"locale":"` + value + `"}}`)
	}
	a := app{in: example("ko"), operation: domain.NewID("op")}
	if _, err := a.migrationRegistry(ctx, author, []string{"publish", "--input", "-"}); err != nil {
		t.Fatal(err)
	}
	out, err := a.migrationRegistry(ctx, reviewer, []string{"list"})
	if err != nil {
		t.Fatal(err)
	}
	refs := out.(domain.Page[converterReference])
	if len(refs.Items) != 1 || refs.Items[0].Author != first.ID {
		t.Fatal(refs)
	}
	a.in = example("en")
	out, err = a.migrationRegistry(ctx, reviewer, []string{"reuse", refs.Items[0].VersionID, "--input", "-"})
	if err != nil {
		t.Fatal(err)
	}
	reused := out.(migration.Result)
	if !reused.DryRun || reused.Output["locale"] != "en" || reused.Artifact.SHA256 != refs.Items[0].SHA256 {
		t.Fatal("independent rehearsal failed")
	}
	raw, _ := json.Marshal(reused.Artifact)
	if strings.Contains(string(raw), `"ko"`) {
		t.Fatal("fixture leaked into candidate")
	}
}
