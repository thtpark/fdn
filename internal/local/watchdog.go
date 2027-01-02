package local

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"

	"github.com/thtpark/fdn/internal/domain"
	"github.com/thtpark/fdn/internal/secure"
)

// InspectIdleWorker is a read-only probe of an already enrolled runner. Opening
// state for supervision must never initialize or migrate a worker database. The
// caller holds the local work and mode locks through its admission decision.
func InspectIdleWorker(ctx context.Context, root, agentID string, keys []string) (WorkSnapshot, error) {
	path := filepath.Join(root, "local.sqlite")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || secure.CheckOwner(info) != nil {
		return WorkSnapshot{}, domain.Fail(domain.Denied, "local worker state unavailable")
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return WorkSnapshot{}, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 1 {
		return WorkSnapshot{}, domain.Fail(domain.Prerequisite, "unsupported worker state")
	}
	var identity string
	if err := db.QueryRowContext(ctx, "SELECT value FROM kv WHERE key='identity'").Scan(&identity); err != nil || identity != agentID || identity == "" {
		return WorkSnapshot{}, domain.Fail(domain.Denied, "worker identity unavailable")
	}
	return (&State{db: db, Root: root}).WorkSnapshot(ctx, keys)
}
