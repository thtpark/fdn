package foundation

import (
	"context"
	"database/sql"

	"github.com/thtpark/fdn/internal/domain"
)

// AcknowledgeProtocol records receipt, never approval, of a server-computed
// manifest. The ordinary operation log makes a lost reply replayable.
func (s *Store) AcknowledgeProtocol(ctx context.Context, actor string, ack domain.ProtocolAck) (string, error) {
	receipt, err := mutate(ctx, s, actor, "protocol.ack", ack.Command, ack, func(tx *sql.Tx, a domain.Agent) (domain.ProtocolAck, error) {
		if ack.ExpectedRevision != 0 || !domain.ValidHash(ack.Digest) {
			return domain.ProtocolAck{}, domain.Fail(domain.Invalid, "invalid protocol acknowledgement")
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", "protocol-receipt:"+a.ID, ack.Digest)
		return ack, err
	})
	return receipt.Digest, err
}
