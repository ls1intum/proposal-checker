package db

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// ISOTime marshals like JavaScript Date.toISOString(): UTC, milliseconds, "Z".
type ISOTime time.Time

// MarshalJSON implements json.Marshaler.
func (t ISOTime) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Time(t).UTC().Format("2006-01-02T15:04:05.000Z") + `"`), nil
}

// String returns the ISO form.
func (t ISOTime) String() string { return time.Time(t).UTC().Format("2006-01-02T15:04:05.000Z") }

// isoPtr converts a nullable time.
func isoPtr(t *time.Time) *ISOTime {
	if t == nil {
		return nil
	}
	v := ISOTime(*t)
	return &v
}

// UserRow is a row of the users directory.
type UserRow struct {
	ID        string  `json:"id"`
	Email     string  `json:"email"`
	Name      string  `json:"name"`
	Role      string  `json:"role"`
	CreatedAt ISOTime `json:"createdAt"`
	UpdatedAt ISOTime `json:"updatedAt"`
}

var (
	upsertedMu    sync.Mutex
	upsertedUsers = map[string]bool{}
	erasedMu      sync.Mutex
	erasedUserIDs = map[string]bool{}
)

// MarkErased prevents re-creating a user record for the lifetime of the process.
func MarkErased(id string) {
	erasedMu.Lock()
	erasedUserIDs[id] = true
	erasedMu.Unlock()
}

// IsErased reports whether the user was erased in this process.
func IsErased(id string) bool {
	erasedMu.Lock()
	defer erasedMu.Unlock()
	return erasedUserIDs[id]
}

// UpsertUser syncs a logged-in user into the users table. When the email
// already belongs to another id (Keycloak sub changed), that user's reviews and
// audit entries move to the new id first.
func (d *DB) UpsertUser(ctx context.Context, id, email, name, role string) error {
	if id == "" || IsErased(id) {
		return nil
	}
	key := id + ":" + role
	upsertedMu.Lock()
	done := upsertedUsers[key]
	upsertedMu.Unlock()
	if done {
		return nil
	}
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var oldIDs []string
	if email != "" {
		rows, err := tx.Query(ctx, `SELECT id FROM users WHERE email = $1 AND id != $2`, email, id)
		if err != nil {
			return err
		}
		oldIDs, err = rowsTo(rows, func(r pgx.Rows) (string, error) { var s string; return s, r.Scan(&s) })
		if err != nil {
			return err
		}
	}
	// An account erasure holds the person lock until it commits and marks the
	// id first: checked again under the lock, an upsert that started before the
	// erasure cannot re-create the deleted user.
	if err := lockPeople(ctx, tx, append([]string{id}, oldIDs...)...); err != nil {
		return err
	}
	if IsErased(id) {
		return nil
	}
	for _, oldID := range oldIDs {
		if IsErased(oldID) {
			continue
		}
		for _, q := range []string{
			`UPDATE reviews SET user_id = $1 WHERE user_id = $2`,
			`UPDATE reviews SET student_id = $1 WHERE student_id = $2`,
			`UPDATE reviews SET supervisor_id = $1 WHERE supervisor_id = $2`,
			`UPDATE review_audit_log SET user_id = $1 WHERE user_id = $2`,
		} {
			if _, err := tx.Exec(ctx, q, id, oldID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, oldID); err != nil {
			return err
		}
		slog.Info("migrated user identity", "old_id", oldID, "new_id", id)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO users (id, email, name, role, updated_at)
		VALUES ($1, $2, $3, $4, NOW())
		ON CONFLICT (id) DO UPDATE SET email = EXCLUDED.email, name = EXCLUDED.name, role = EXCLUDED.role, updated_at = NOW()`,
		id, email, name, role); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	upsertedMu.Lock()
	upsertedUsers[key] = true
	upsertedMu.Unlock()
	return nil
}

func scanUser(r pgx.Row) (UserRow, error) {
	var u UserRow
	var c, up time.Time
	err := r.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &c, &up)
	u.CreatedAt, u.UpdatedAt = ISOTime(c), ISOTime(up)
	return u, err
}

const userCols = `id, email, name, role, created_at, updated_at`

// GetUserByID returns a user or ErrNotFound.
func (d *DB) GetUserByID(ctx context.Context, id string) (*UserRow, error) {
	if id == "" {
		return nil, ErrNotFound
	}
	u, err := scanUser(d.Pool.QueryRow(ctx, `SELECT `+userCols+` FROM users WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// GetAdminCount counts admins (last-admin guard).
func (d *DB) GetAdminCount(ctx context.Context) (int, error) {
	var n int
	err := d.Pool.QueryRow(ctx, `SELECT COUNT(*)::int FROM users WHERE role = 'admin'`).Scan(&n)
	return n, err
}

// GetUsersByRole lists users with one role.
func (d *DB) GetUsersByRole(ctx context.Context, role string) ([]UserRow, error) {
	rows, err := d.Pool.Query(ctx, `SELECT `+userCols+` FROM users WHERE role = $1 ORDER BY name, email`, role)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (UserRow, error) { return scanUser(r) })
}

// GetAllUsers lists every user.
func (d *DB) GetAllUsers(ctx context.Context) ([]UserRow, error) {
	rows, err := d.Pool.Query(ctx, `SELECT `+userCols+` FROM users ORDER BY role, name, email`)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (UserRow, error) { return scanUser(r) })
}

// SearchUsers finds users by name or email (max 20).
func (d *DB) SearchUsers(ctx context.Context, query, role string, roles []string) ([]UserRow, error) {
	params := []any{"%" + query + "%"}
	filter := ""
	if len(roles) > 0 {
		filter = "AND role = ANY($2::text[])"
		params = append(params, roles)
	} else if role != "" {
		filter = "AND role = $2"
		params = append(params, role)
	}
	rows, err := d.Pool.Query(ctx, `SELECT `+userCols+` FROM users WHERE (name ILIKE $1 OR email ILIKE $1) `+filter+` ORDER BY name, email LIMIT 20`, params...)
	if err != nil {
		return nil, err
	}
	return rowsTo(rows, func(r pgx.Rows) (UserRow, error) { return scanUser(r) })
}
