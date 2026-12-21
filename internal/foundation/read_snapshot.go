package foundation

import (
	"context"
	"database/sql"
	"database/sql/driver"
)

// database.Open uses immediate write transactions. Explicit deferred BEGIN on a
// leased connection gives readers one WAL snapshot without taking the writer lock.
type readSnapshot struct {
	*sql.Conn
}

func (s *Store) readSnapshot(ctx context.Context) (*readSnapshot, error) {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return nil, err
	}
	if _, err := conn.ExecContext(ctx, "BEGIN"); err != nil {
		discardSnapshotConn(conn)
		return nil, err
	}
	return &readSnapshot{Conn: conn}, nil
}

func (r *readSnapshot) Close() error {
	if _, err := r.Conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		discardSnapshotConn(r.Conn)
		return err
	}
	return r.Conn.Close()
}

// Cancellation can race a successful BEGIN. database/sql cannot see our
// explicit transaction, so Close alone could pool a still-open transaction.
// Raw with ErrBadConn releases the lease and discards the underlying connection.
func discardSnapshotConn(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}
