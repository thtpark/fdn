package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/thtpark/fdn/internal/domain"
)

func (s *State) Journal(ctx context.Context, id string) (Journal, error) {
	var journal Journal
	if !domain.ValidOperation(id) {
		return journal, domain.Fail(domain.Invalid, "exact invocation reference required")
	}
	var data []byte
	if err := s.db.QueryRowContext(ctx, "SELECT data FROM journals WHERE id=?", id).Scan(&data); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return journal, domain.Fail(domain.NotFound, "invocation not found")
		}
		return journal, err
	}
	err := json.Unmarshal(data, &journal)
	return journal, err
}

// The response fence must survive together with its retained journal; neither a
// restart nor a lost recovery response may silently authorize another model call.
func (s *State) SaveTextResponse(ctx context.Context, journal Journal, actionHash string, block any) error {
	return s.saveTextResponse(ctx, journal, actionHash, block, nil)
}

// CommitReviewedText makes the exact work fence transition inseparable from
// the durable control receipt. No fresh review is granted by redelivery.
func (s *State) CommitReviewedText(ctx context.Context, journal Journal, block any, receipt AgentOperationReceipt) error {
	if journal.State != "abandoned" || receipt.Version != domain.AgentOperationVersion || !domain.ValidOperation(receipt.OperationID) || !domain.ValidHash(receipt.RequestHash) ||
		receipt.DeliveryState != "pending" || receipt.Report.State != "recovered" || receipt.Report.Result == nil || receipt.Report.Result.Code != "review-authorized" {
		return domain.Fail(domain.Invalid, "a retained authorization receipt is required")
	}
	return s.saveTextResponse(ctx, journal, journal.TextActionHash, block, &receipt)
}

func (s *State) saveTextResponse(ctx context.Context, journal Journal, actionHash string, block any, receipt *AgentOperationReceipt) error {
	if !domain.ValidOperation(journal.ID) || !domain.ValidHash(actionHash) || journal.TextActionHash != actionHash ||
		(journal.State != "reply-rejected" && journal.State != "text-failed" && journal.State != "abandoned") || domain.CodingRun(journal.Kind) || journal.RunID != "" || journal.Claim != nil || journal.Report != nil {
		return domain.Fail(domain.Invalid, "text response requires an exact non-execution journal and action fence")
	}
	journalData, err := json.Marshal(journal)
	if err != nil {
		return err
	}
	blockData, err := json.Marshal(block)
	if err != nil {
		return err
	}
	var scope struct {
		Subject string `json:"subject,omitempty"`
	}
	if err := json.Unmarshal(blockData, &scope); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if receipt != nil {
		data, err := json.Marshal(receipt)
		if err != nil {
			return err
		}
		prefix := "proposal:" + journal.ID
		result, err := tx.ExecContext(ctx, `INSERT INTO kv(key,value) SELECT ?,?
          WHERE EXISTS (SELECT 1 FROM journals WHERE id=? AND state='reply-rejected' AND json_extract(data,'$.text_action_hash')=?)
          AND EXISTS (SELECT 1 FROM kv WHERE key=? AND json_extract(value,'$.journal_id')=? AND json_extract(value,'$.state')='blocked')
          AND NOT EXISTS(SELECT 1 FROM kv WHERE (key >= ? AND key < ?) OR key=?)`,
			AgentOperationResultKey(receipt.OperationID), data, journal.ID, actionHash, "text-response:"+actionHash, journal.ID, prefix+".", prefix+"/", "preferred-model-catalog:"+journal.ID)
		if err != nil {
			return err
		}
		if n, err := result.RowsAffected(); err != nil || n != 1 {
			return errors.Join(err, domain.Fail(domain.Conflict, "the retained decision or its write evidence changed"))
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO kv(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", "text-response:"+actionHash, blockData); err != nil {
		return err
	}
	if journal.State != "abandoned" && domain.ValidHash(scope.Subject) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO kv(key,value) VALUES(?,json_quote(?))
			ON CONFLICT(key) DO UPDATE SET value=excluded.value`, "text-subject:"+scope.Subject, actionHash); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO journals(id,data,state,created_at) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET data=excluded.data,state=excluded.state`, journal.ID, journalData, journal.State, journal.CreatedAt); err != nil {
		return err
	}
	return tx.Commit()
}

// Every write proposal is persisted before submission. Even a proposal
// with no recorded result may have committed while its receipt was lost.
// The caller may exclude one exact operation only after the server has
// confirmed its rejection. Other writes still hold the original slot.
func (s *State) HasJournalWrites(ctx context.Context, id, rejected string) (bool, error) {
	if !domain.ValidOperation(id) || (rejected != "" && (!domain.ValidOperation(rejected) || !strings.HasPrefix(rejected, id+"."))) {
		return false, domain.Fail(domain.Invalid, "missing invocation identity")
	}
	var found bool
	// All operation suffixes start with a dot. This range is an indexed
	// prefix lookup without wildcard substitution in the invocation ID.
	prefix := "proposal:" + id
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM kv
		WHERE (key >= ? AND key < ? AND key<>?) OR key=?)`, prefix+".", prefix+"/", "proposal:"+rejected, "preferred-model-catalog:"+id).Scan(&found)
	return found, err
}

func (s *State) TextResponseValues(ctx context.Context) ([]json.RawMessage, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT b.value FROM kv b
		LEFT JOIN kv marker ON marker.key='text-subject:'||json_extract(b.value,'$.subject')
		WHERE b.key>='text-response:' AND b.key<'text-response;'
		AND json_extract(b.value,'$.state') IN ('blocked','retry-wait')
		AND (marker.key IS NULL OR json_extract(marker.value,'$')=json_extract(b.value,'$.action_hash'))
		ORDER BY json_extract(b.value, '$.created_at') DESC, b.key LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []json.RawMessage{}
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		items = append(items, json.RawMessage(data))
	}
	return items, rows.Err()
}
