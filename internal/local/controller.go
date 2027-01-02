package local

import (
	"context"
	"github.com/thtpark/fdn/internal/domain"
)

// JournalProgress returns only counts. Proposal rows are append-only for the
// life of a journal and gain a result when the exact receipt is recorded.
func (s *State) JournalProgress(ctx context.Context, id string) (proposed, received int, err error) {
	if !domain.ValidOperation(id) {
		return 0, 0, domain.Fail(domain.Invalid, "invalid journal identity")
	}
	prefix := "proposal:" + id
	err = s.db.QueryRowContext(ctx, `SELECT count(*),count(json_extract(value,'$.result')) FROM kv WHERE key>=? AND key<?`, prefix+".", prefix+"/").Scan(&proposed, &received)
	return
}
