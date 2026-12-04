package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

// PostgresHeads uses a row lock to serialize changes to a session across workers.
// The first committed update binds the session ID to its owner.
type PostgresHeads struct {
	db *sql.DB
}

var _ Heads = (*PostgresHeads)(nil)

// NewPostgresHeads uses the host's existing database pool and Postgres driver.
func NewPostgresHeads(db *sql.DB) *PostgresHeads { return &PostgresHeads{db: db} }

// Setup installs the tables in the database connection's default schema.
// Run Setup as a migration before serving requests.
func (p *PostgresHeads) Setup(ctx context.Context) error {
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS agentfs_session_heads (
			session_id NUMERIC(20, 0) PRIMARY KEY,
			owner_id NUMERIC(20, 0) NOT NULL,
			head_id NUMERIC(20, 0) NOT NULL DEFAULT 0
		)`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS agentfs_session_receipts (
			session_id NUMERIC(20, 0) NOT NULL REFERENCES agentfs_session_heads(session_id),
			key_hash BYTEA NOT NULL,
			request_key BYTEA NOT NULL,
			digest BYTEA NOT NULL,
			result BYTEA,
			PRIMARY KEY (session_id, key_hash)
		)`); err != nil {
		return err
	}
	return tx.Commit()
}

// Apply holds the session row lock while fn runs and releases it on commit or
// rollback. Attachment writes inside fn use their own storage transaction.
// A failed commit can leave unreferenced attachments. Use a separate pool for
// attachment writes when using a bounded database pool, or limit concurrent
// Apply calls to leave room for attachment writes.
func (p *PostgresHeads) Apply(ctx context.Context, scope Scope, key, digest string, fn func(uint64) (uint64, []byte, error)) ([]byte, error) {
	tx, err := p.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	sessionID := strconv.FormatUint(scope.SessionID, 10)
	ownerID := strconv.FormatUint(scope.OwnerID, 10)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agentfs_session_heads (session_id, owner_id)
		VALUES ($1::numeric, $2::numeric)
		ON CONFLICT (session_id) DO NOTHING`, sessionID, ownerID); err != nil {
		return nil, err
	}

	var storedOwner, head string
	if err := tx.QueryRowContext(ctx, `
		SELECT owner_id::text, head_id::text FROM agentfs_session_heads
		WHERE session_id = $1::numeric FOR UPDATE`, sessionID).Scan(&storedOwner, &head); err != nil {
		return nil, err
	}
	if storedOwner != ownerID {
		return nil, ErrOwnerMismatch
	}

	keyBytes := []byte(key)
	keyHash := sha256.Sum256(keyBytes)
	digestBytes := []byte(digest)
	var storedKey, storedDigest, result []byte
	err = tx.QueryRowContext(ctx, `
		SELECT request_key, digest, result FROM agentfs_session_receipts
		WHERE session_id = $1::numeric AND key_hash = $2`, sessionID, keyHash[:]).Scan(
		&storedKey, &storedDigest, &result)
	switch {
	case err == nil:
		if !bytes.Equal(storedKey, keyBytes) || !bytes.Equal(storedDigest, digestBytes) {
			return nil, ErrKeyReuse
		}
		return result, nil
	case !errors.Is(err, sql.ErrNoRows):
		return nil, err
	}

	current, err := strconv.ParseUint(head, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("decode session head: %w", err)
	}
	next, result, err := fn(current)
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE agentfs_session_heads SET head_id = $2::numeric
		WHERE session_id = $1::numeric`, sessionID, strconv.FormatUint(next, 10)); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO agentfs_session_receipts (session_id, key_hash, request_key, digest, result)
		VALUES ($1::numeric, $2, $3, $4, $5)`, sessionID, keyHash[:], keyBytes, digestBytes, result); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return result, nil
}
