package local

import (
	"database/sql"
	"maps"
	"path/filepath"
	"testing"

	"github.com/thtpark/fdn/internal/migration"
)

// These two future formats are fixtures only. No extra schema or surrogate
// rewrite is required for a real SQL1 -> SQL1 upgrade.
func jumpFixture(t *testing.T) ([]string, metadataConversion) {
	t.Helper()
	candidate := migration.Candidate{
		Source: 1, Target: 3,
		Programs: []migration.Program{
			{From: 1, To: 2, Edits: []migration.Edit{{Op: "rename", Key: "old", To: "title"}}},
			{From: 2, To: 3, Edits: []migration.Edit{{Op: "default", Key: "layout", Value: "compact"}}},
		},
		Fixture: migration.Record{"old": "example"}, Expected: migration.Record{"title": "example", "layout": "compact"},
	}
	result, err := migration.Evaluate(candidate)
	if err != nil {
		t.Fatal(err)
	}
	return []string{schema, "CREATE TABLE v2(id TEXT PRIMARY KEY);", "CREATE TABLE v3(id TEXT PRIMARY KEY);"}, metadataConversion{
		key: "metadata:display", artifact: result.Artifact, pinned: result.Artifact.SHA256,
		check: func(from, to int, before, after migration.Record) bool {
			switch from {
			case 1:
				return to == 2 && before["old"] == after["title"]
			case 2:
				return to == 3 && before["title"] == after["title"] && after["layout"] == "compact"
			default:
				return false
			}
		},
	}
}

func TestDirectLocalFormatJumpAndReplay(t *testing.T) {
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "state")
	path := filepath.Join(root, "local.sqlite")
	s, err := Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	schemas, rule := jumpFixture(t)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(s.BindIdentity(ctx, "agent_fixture"))
	must(s.Put(ctx, rule.key, migration.Record{"old": "actual"}))
	must(s.Put(ctx, "last-report", "verified"))
	must(s.Put(ctx, "file-receipt:operation", "preserved"))
	must(s.Put(ctx, "session-fence", "unchanged"))
	must(s.SaveJournal(ctx, Journal{ID: "kept", State: "done", TaskID: "task1"}))
	must(s.Close())
	for range 2 {
		db, err := workerDatabase(ctx, path, schemas, []metadataConversion{rule})
		must(err)
		var format int
		must(db.QueryRow("PRAGMA user_version").Scan(&format))
		if format != 3 {
			t.Fatal("did not reach target", format)
		}
		var id string
		must(db.QueryRow("SELECT value FROM kv WHERE key='identity'").Scan(&id))
		if id != "agent_fixture" {
			t.Fatal("changed identity")
		}
		s = &State{db: db, Root: root}
		var record migration.Record
		ok, err := s.Get(ctx, rule.key, &record)
		if err != nil || !ok || !maps.Equal(record, migration.Record{"title": "actual", "layout": "compact"}) {
			t.Fatal("bad result", record, err)
		}
		for k, want := range map[string]string{"last-report": "verified", "file-receipt:operation": "preserved", "session-fence": "unchanged"} {
			var got string
			if ok, err := s.Get(ctx, k, &got); err != nil || !ok || got != want {
				t.Fatal(k, got, err)
			}
		}
		if js, err := s.Journals(ctx, false); err != nil || len(js) != 1 || js[0].ID != "kept" || js[0].State != "done" {
			t.Fatal(js, err)
		}
		must(s.Close())
	}
	if db, err := Open(ctx, root); err == nil {
		db.Close()
		t.Fatal("older binary opened a migrated database")
	}
}

func TestDirectLocalFormatJumpRollsBackOnFailure(t *testing.T) {
	for _, tc := range []string{"unauthorized key", "wrong digest", "no postcondition", "bad second record", "broken DDL", "pending journal", "pending report", "unexpected trigger", "duplicate field", "gap"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			root := filepath.Join(t.TempDir(), "worker")
			s, err := Open(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			schemas, rule := jumpFixture(t)
			if err := s.Put(ctx, rule.key, migration.Record{"old": "first"}); err != nil {
				t.Fatal(err)
			}
			second := rule
			second.key = "metadata:other"
			if err := s.Put(ctx, second.key, migration.Record{"old": "second"}); err != nil {
				t.Fatal(err)
			}
			switch tc {
			case "unauthorized key":
				second.key = "identity"
			case "wrong digest":
				second.pinned = ""
			case "no postcondition":
				second.check = nil
			case "bad second record":
				second.check = func(int, int, migration.Record, migration.Record) bool { return false }
			case "broken DDL":
				schemas[2] = "CREATE TABLE v2(id TEXT PRIMARY KEY);"
			case "pending journal":
				err = s.SaveJournal(ctx, Journal{ID: "pending", State: "invoking"})
			case "pending report":
				_, err = s.db.Exec("INSERT INTO outbox VALUES('op','POST','tasks',x'01',1)")
			case "unexpected trigger":
				_, err = s.db.Exec("CREATE TRIGGER side_effect AFTER UPDATE ON kv BEGIN DELETE FROM journals; END")
			case "duplicate field":
				_, err = s.db.Exec("UPDATE kv SET value=? WHERE key=?", []byte(`{"old":"one","old":"two"}`), second.key)
			case "gap":
				second.artifact.Programs = second.artifact.Programs[1:]
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			if db, err := workerDatabase(ctx, filepath.Join(root, "local.sqlite"), schemas, []metadataConversion{rule, second}); err == nil {
				db.Close()
				t.Fatal("invalid migration committed")
			}
			s, err = Open(ctx, root)
			if err != nil {
				t.Fatal("SQL1 rollback failed", err)
			}
			defer s.Close()
			var kept migration.Record
			if ok, err := s.Get(ctx, rule.key, &kept); err != nil || !ok || !maps.Equal(kept, migration.Record{"old": "first"}) {
				t.Fatal("partial data conversion", kept, err)
			}
			var name string
			if err := s.db.QueryRow("SELECT name FROM sqlite_schema WHERE name='v2'").Scan(&name); err != sql.ErrNoRows {
				t.Fatal("partial schema conversion", name, err)
			}
			if tc == "pending report" {
				if items, err := s.Outbox(ctx); err != nil || len(items) != 1 || items[0].OperationID != "op" {
					t.Fatal("lost pending result", err)
				}
			}
			if tc == "pending journal" {
				if items, err := s.Journals(ctx, true); err != nil || len(items) != 1 || items[0].ID != "pending" {
					t.Fatal("lost pending invocation", err)
				}
			}
		})
	}
}

func TestDirectLocalGeneratedConverter(t *testing.T) {
	ctx := t.Context()
	root := filepath.Join(t.TempDir(), "worker")
	path := filepath.Join(root, "local.sqlite")
	s, err := Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	key := "metadata:language"
	if err := s.Put(ctx, key, migration.Record{"lang": "ko"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	example := migration.Candidate{Source: 1, Target: 2, Fixture: migration.Record{"lang": "sample"}, Expected: migration.Record{"locale": "sample"}}
	result, err := migration.Evaluate(example)
	if err != nil {
		t.Fatal(err)
	}
	rule := metadataConversion{key: key, example: &example, pinned: "wrong", check: func(from, to int, before, after migration.Record) bool {
		return from == 1 && to == 2 && after["locale"] == before["lang"] && len(after) == 1
	}}
	schemas := []string{schema, "CREATE TABLE v2(id TEXT PRIMARY KEY);"}
	if db, err := workerDatabase(ctx, path, schemas, []metadataConversion{rule}); err == nil {
		db.Close()
		t.Fatal("unapproved converter accepted")
	}
	rule.pinned = result.Artifact.SHA256
	db, err := workerDatabase(ctx, path, schemas, []metadataConversion{rule})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	current := &State{db: db, Root: root}
	var got migration.Record
	if ok, err := current.Get(ctx, key, &got); err != nil || !ok || !maps.Equal(got, migration.Record{"locale": "ko"}) {
		t.Fatal(got, err)
	}
}
