package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// AppSession is a server-side login session.
type AppSession struct {
	IDHash          string
	UserID          string
	UserName        string
	UserEmail       string
	Role            *string
	IDTokenEnc      []byte
	RefreshTokenEnc []byte
	AccessExpiresAt time.Time
	ExpiresAt       time.Time
}

// CreateAppSession stores a new session.
func (d *DB) CreateAppSession(ctx context.Context, s AppSession) error {
	_, err := d.Pool.Exec(ctx, `INSERT INTO app_sessions
		(id_hash, user_id, user_name, user_email, role, id_token_enc, refresh_token_enc, access_expires_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		s.IDHash, s.UserID, s.UserName, s.UserEmail, s.Role, s.IDTokenEnc, s.RefreshTokenEnc, s.AccessExpiresAt, s.ExpiresAt)
	return err
}

// GetAppSession loads a session that has not expired.
func (d *DB) GetAppSession(ctx context.Context, idHash string) (*AppSession, error) {
	var s AppSession
	err := d.Pool.QueryRow(ctx, `SELECT id_hash, user_id, user_name, user_email, role, id_token_enc, refresh_token_enc,
		access_expires_at, expires_at FROM app_sessions WHERE id_hash = $1 AND expires_at > NOW()`, idHash).
		Scan(&s.IDHash, &s.UserID, &s.UserName, &s.UserEmail, &s.Role, &s.IDTokenEnc, &s.RefreshTokenEnc, &s.AccessExpiresAt, &s.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// UpdateAppSessionTokens stores refreshed tokens and the recomputed role.
func (d *DB) UpdateAppSessionTokens(ctx context.Context, idHash string, role *string, idTokenEnc, refreshTokenEnc []byte, accessExpiresAt time.Time) error {
	_, err := d.Pool.Exec(ctx, `UPDATE app_sessions SET role = $2, id_token_enc = COALESCE($3, id_token_enc),
		refresh_token_enc = COALESCE($4, refresh_token_enc), access_expires_at = $5 WHERE id_hash = $1`,
		idHash, role, idTokenEnc, refreshTokenEnc, accessExpiresAt)
	return err
}

// DeleteAppSession removes a session (logout or failed refresh).
func (d *DB) DeleteAppSession(ctx context.Context, idHash string) error {
	_, err := d.Pool.Exec(ctx, `DELETE FROM app_sessions WHERE id_hash = $1`, idHash)
	return err
}

// DeleteAppSessionsForUser removes every session of a user (account erasure).
func (d *DB) DeleteAppSessionsForUser(ctx context.Context, userID string) error {
	_, err := d.Pool.Exec(ctx, `DELETE FROM app_sessions WHERE user_id = $1`, userID)
	return err
}

// DeleteExpiredAppSessions removes expired sessions.
func (d *DB) DeleteExpiredAppSessions(ctx context.Context) (int64, error) {
	tag, err := d.Pool.Exec(ctx, `DELETE FROM app_sessions WHERE expires_at <= NOW()`)
	return tag.RowsAffected(), err
}
