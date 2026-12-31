package local

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"regexp"

	"github.com/thtpark/fdn/internal/database"
	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/migration"
)

// A release can register metadata converters alongside local schema changes.
// The destination package supplies the entire history, even when its installer
// predates the new format. SQL1 has no predecessor and needs no converters.
type metadataConversion struct {
	key      string
	artifact migration.Artifact
	example  *migration.Candidate
	pinned   string
	check    migration.Check
}

// SQL1 has no predecessor. Each future destination includes all supported
// steps, their independent checks and either the reviewed artifact or a
// release-owned example from which to generate the pinned program locally.
var releaseConversions = []metadataConversion{}

func (r metadataConversion) resolve() (migration.Artifact, error) {
	if r.example == nil {
		return r.artifact, nil
	}
	if r.artifact.Source != 0 || r.artifact.Target != 0 || r.artifact.Programs != nil || r.artifact.SHA256 != "" || r.example.Programs != nil {
		return migration.Artifact{}, domain.Fail(domain.Invalid, "choose one migration program or one approved example")
	}
	// Synthesize using synthetic data only, never a worker's stored values.
	rehearsal, err := migration.Evaluate(*r.example)
	if err != nil {
		return migration.Artifact{}, err
	}
	return rehearsal.Artifact, nil
}

// Only explicitly registered metadata records are addressable. Keys, bindings,
// receipts, journals, pending work and identity files never enter a program.
var metadataKey = regexp.MustCompile(`^metadata:[a-z][a-z0-9_-]{0,63}$`)

func workerDatabase(ctx context.Context, path string, schemas []string, history []metadataConversion) (*sql.DB, error) {
	registries := make(map[string]migration.Registry, len(history))
	for _, rule := range history {
		artifact, err := rule.resolve()
		if err != nil {
			return nil, err
		}
		_, exists := registries[rule.key]
		if !metadataKey.MatchString(rule.key) || exists || artifact.Target != len(schemas) {
			return nil, domain.Fail(domain.Invalid, "migration requires a unique metadata key and the destination state format")
		}
		registry, err := migration.Register(artifact, rule.pinned, rule.check)
		if err != nil {
			return nil, err
		}
		registries[rule.key] = registry
	}
	return database.OpenWithConversion(ctx, path, schemas, 1, func(ctx context.Context, tx *sql.Tx, source, target int) error {
		// Recheck inside the write transaction, even for an older installer.
		var blocked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM outbox)
			OR EXISTS (SELECT 1 FROM journals WHERE state NOT IN ('done','stale','abandoned','reply-rejected','text-failed'))
			OR EXISTS (SELECT 1 FROM sqlite_schema WHERE type='trigger' AND tbl_name='kv' COLLATE NOCASE)`).Scan(&blocked); err != nil {
			return err
		}
		if blocked {
			return domain.Fail(domain.Prerequisite, "resolve pending worker results or unexpected metadata triggers before migrating")
		}
		for _, rule := range history {
			var raw []byte
			err := tx.QueryRowContext(ctx, "SELECT value FROM kv WHERE key=?", rule.key).Scan(&raw)
			if err == sql.ErrNoRows {
				continue
			}
			if err != nil {
				return err
			}
			var record migration.Record
			if len(raw) > domain.MaxBody || json.Unmarshal(raw, &record) != nil {
				return domain.Fail(domain.Invalid, "invalid stored metadata record")
			}
			// Worker metadata is written as canonical JSON. Reject duplicate
			// keys, nulls and alternate encodings rather than lose data.
			if canonical, err := json.Marshal(record); err != nil || !bytes.Equal(raw, canonical) {
				return domain.Fail(domain.Invalid, "stored metadata has a noncanonical representation")
			}
			next, err := registries[rule.key].Convert(source, target, record)
			if err != nil {
				return err
			}
			updated, err := json.Marshal(next)
			if err != nil {
				return err
			}
			result, err := tx.ExecContext(ctx, "UPDATE kv SET value=? WHERE key=? AND value=?", updated, rule.key, raw)
			if err != nil {
				return err
			}
			if count, err := result.RowsAffected(); err != nil || count != 1 {
				return domain.Fail(domain.Conflict, "worker metadata changed during state migration")
			}
		}
		return nil
	})
}
