package db

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// testDB creates a fresh database on TEST_DATABASE_URL, migrates it and drops
// it after the test. Tests are skipped when the variable is not set.
func testDB(t *testing.T) *DB {
	t.Helper()
	base := os.Getenv("TEST_DATABASE_URL")
	if base == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	name := "pc_test_" + uuid.NewString()[:8]
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(base)
	u.Path = "/" + name
	d, err := Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		d.Close()
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+name+" WITH (FORCE)")
		_ = admin.Close(context.Background())
	})
	if err := d.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return d
}

func meta(user string) ReviewMeta {
	return ReviewMeta{UserID: user, UserEmail: user + "@example.org", UserName: user, Provider: "logos-local", ReviewMode: "proposal"}
}

func status(t *testing.T, d *DB, id string) string {
	t.Helper()
	var s string
	if err := d.Pool.QueryRow(context.Background(), "SELECT status FROM reviews WHERE id = $1", id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestMigrateIsIdempotent(t *testing.T) {
	d := testDB(t)
	if err := d.Migrate(context.Background()); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	var n int
	if err := d.Pool.QueryRow(context.Background(), `SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name='reviews'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("reviews table missing: %v %d", err, n)
	}
}

func TestTerminalWriteGuard(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	id := uuid.NewString()
	if err := d.InsertReview(ctx, id, meta("u1"), nil, []string{"structure"}, nil); err != nil {
		t.Fatal(err)
	}
	// A result of another attempt (retry_count 1) must not finish attempt 0.
	if err := d.CompleteReview(ctx, id, map[string]any{"findings": []any{}}, meta("u1"), 1); !errors.Is(err, ErrNotCurrent) {
		t.Fatalf("stale write: got %v, want ErrNotCurrent", err)
	}
	if s := status(t, d, id); s != "running" {
		t.Fatalf("status after stale write = %s, want running", s)
	}
	if err := d.CompleteReview(ctx, id, map[string]any{"findings": []any{}}, meta("u1"), 0); err != nil {
		t.Fatal(err)
	}
	if s := status(t, d, id); s != "done" {
		t.Fatalf("status = %s, want done", s)
	}
	// A late failure (for example a cancelled run) must not overwrite the result.
	if err := d.FailReview(ctx, id, "late", meta("u1"), 0); !errors.Is(err, ErrNotCurrent) {
		t.Fatalf("late failure: got %v, want ErrNotCurrent", err)
	}
	if s := status(t, d, id); s != "done" {
		t.Fatalf("status after late failure = %s, want done", s)
	}
}

func TestVersionedReviews(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	parent := uuid.NewString()
	if err := d.InsertReview(ctx, parent, meta("u1"), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	child := uuid.NewString()
	if _, _, err := d.CreateVersionedReview(ctx, parent, child, meta("u1"), nil, nil, nil); !errors.Is(err, ErrParentNotDone) {
		t.Fatalf("versioning a running review: err = %v, want ErrParentNotDone", err)
	}
	if err := d.CompleteReview(ctx, parent, map[string]any{"findings": []any{}}, meta("u1"), 0); err != nil {
		t.Fatal(err)
	}
	ver, group, err := d.CreateVersionedReview(ctx, parent, child, meta("u1"), nil, nil, nil)
	if err != nil || ver != 2 || group == "" {
		t.Fatalf("CreateVersionedReview = %d, %q, %v", ver, group, err)
	}
	if _, _, err := d.CreateVersionedReview(ctx, parent, uuid.NewString(), meta("u1"), nil, nil, nil); !errors.Is(err, ErrParentNotLatest) {
		t.Fatalf("versioning an older version: err = %v, want ErrParentNotLatest", err)
	}
	if _, _, err := d.CreateVersionedReview(ctx, uuid.NewString(), uuid.NewString(), meta("u1"), nil, nil, nil); !errors.Is(err, ErrParentNotFound) {
		t.Fatalf("unknown parent: err = %v, want ErrParentNotFound", err)
	}
	prev, err := d.GetPreviousVersionReviewID(ctx, child)
	if err != nil || prev == nil || *prev != parent {
		t.Fatalf("previous version = %v, %v", prev, err)
	}
	g, err := d.GetVersionGroup(ctx, child)
	if err != nil || g == nil {
		t.Fatalf("version group = %v, %v", g, err)
	}
}

func TestRetentionPurge(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	old, fresh := uuid.NewString(), uuid.NewString()
	pdf := "/data/uploads/" + old + ".pdf"
	for _, id := range []string{old, fresh} {
		p := &pdf
		if id == fresh {
			p = nil
		}
		if err := d.InsertReview(ctx, id, meta("u1"), p, nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := d.CompleteReview(ctx, id, map[string]any{"findings": []any{}}, meta("u1"), 0); err != nil {
			t.Fatal(err)
		}
	}
	// Related rows that must go with the review.
	uid := "u1"
	d.LogAuditEvent(ctx, old, &uid, nil, "review.created", map[string]any{"x": 1}, nil)
	if _, _, err := d.CreateVersionedReview(ctx, old, uuid.NewString(), meta("u1"), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, "UPDATE reviews SET updated_at = NOW() - INTERVAL '400 days' WHERE id = $1", old); err != nil {
		t.Fatal(err)
	}

	cutoff := time.Now().AddDate(0, 0, -365)
	ids, err := d.ExpiredReviewIDs(ctx, cutoff, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != old {
		t.Fatalf("expired = %v, want [%s]", ids, old)
	}
	// Still older than the cutoff: deleted, PDF path returned.
	path, deleted, err := d.PurgeReview(ctx, old, cutoff)
	if err != nil || !deleted || path == nil || *path != pdf {
		t.Fatalf("PurgeReview = %v, %v, %v", path, deleted, err)
	}
	var n int
	for _, q := range []string{
		"SELECT COUNT(*) FROM reviews WHERE id = $1",
		"SELECT COUNT(*) FROM review_audit_log WHERE review_id = $1",
		"SELECT COUNT(*) FROM review_versions WHERE review_id = $1",
	} {
		if err := d.Pool.QueryRow(ctx, q, old).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s: count %d, err %v", q, n, err)
		}
	}
	// A review changed after listing is kept.
	_, deleted, err = d.PurgeReview(ctx, fresh, cutoff)
	if err != nil || deleted {
		t.Fatalf("fresh review purged: deleted=%v err=%v", deleted, err)
	}
	// Unknown ids are no error.
	if _, deleted, err := d.PurgeReview(ctx, uuid.NewString(), cutoff); err != nil || deleted {
		t.Fatalf("unknown id: deleted=%v err=%v", deleted, err)
	}
}

// An old database without the unique email index can hold two users with the
// same email. The baseline merges them into the most recently updated row.
func TestBaselineMergesDuplicateEmails(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	setup := []string{
		`DROP INDEX idx_users_email_unique`,
		`DROP TABLE goose_db_version`,
		`INSERT INTO users (id, email, name, updated_at) VALUES
		   ('old-sub', 'same@example.org', 'Old', NOW() - INTERVAL '1 day'),
		   ('new-sub', 'same@example.org', 'New', NOW())`,
	}
	for _, q := range setup {
		if _, err := d.Pool.Exec(ctx, q); err != nil {
			t.Fatal(q, err)
		}
	}
	m := meta("old-sub")
	m.UserEmail = "same@example.org"
	id := uuid.NewString()
	if err := d.InsertReview(ctx, id, m, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.Migrate(ctx); err != nil {
		t.Fatalf("migrate with duplicate emails: %v", err)
	}
	var users int
	var owner string
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM users WHERE email = 'same@example.org'`).Scan(&users); err != nil {
		t.Fatal(err)
	}
	if err := d.Pool.QueryRow(ctx, `SELECT user_id FROM reviews WHERE id = $1`, id).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if users != 1 || owner != "new-sub" {
		t.Fatalf("got %d users, owner %q", users, owner)
	}
}

// A result that arrives after the review was deleted (account erasure) must
// not create it again.
func TestTerminalWriteDoesNotRecreateDeletedReview(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	id := uuid.NewString()
	m := meta("owner")
	if err := d.InsertReview(ctx, id, m, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Pool.Exec(ctx, `DELETE FROM reviews WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if err := d.CompleteReview(ctx, id, map[string]any{"findings": []any{}}, m, 0); !errors.Is(err, ErrNotCurrent) {
		t.Fatalf("got %v, want ErrNotCurrent", err)
	}
	if err := d.FailReview(ctx, id, "late", m, 0); !errors.Is(err, ErrNotCurrent) {
		t.Fatalf("got %v, want ErrNotCurrent", err)
	}
	var n int
	if err := d.Pool.QueryRow(ctx, `SELECT count(*) FROM reviews WHERE id = $1`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("deleted review written back: count %d, err %v", n, err)
	}
}

// Review creation waits for a running erasure of the assigned student and is
// refused afterwards, so the new row cannot escape the erasure.
func TestInsertWaitsForErasure(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	student, supervisor := "stud-"+uuid.NewString()[:8], "sup-"+uuid.NewString()[:8]
	tx, err := d.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	MarkErased(student)    // EraseAllUserData marks before its transaction locks
	if err := lockPeople(ctx, tx, student); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		m := meta(supervisor)
		m.StudentID, m.SupervisorID = &student, &supervisor
		done <- d.InsertReview(ctx, uuid.NewString(), m, nil, nil, nil)
	}()
	select {
	case err := <-done:
		t.Fatalf("insert did not wait for the erasure: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrUserErased) {
		t.Fatalf("insert after erasure: got %v, want ErrUserErased", err)
	}
}

// Access checks of soft-deleted versions need the people of the row.
func TestGetReviewPeopleOfDeletedReview(t *testing.T) {
	d := testDB(t)
	ctx := context.Background()
	id := uuid.NewString()
	if err := d.InsertReview(ctx, id, meta("owner"), nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SoftDeleteReview(ctx, id); err != nil {
		t.Fatal(err)
	}
	if r, err := d.GetReviewByID(ctx, id); err != nil || r != nil {
		t.Fatalf("deleted review still returned: %v %v", r, err)
	}
	p, err := d.GetReviewPeople(ctx, id)
	if err != nil || p == nil || p.UserID != "owner" {
		t.Fatalf("people of deleted review: %+v %v", p, err)
	}
	if p, err := d.GetReviewPeople(ctx, uuid.NewString()); err != nil || p != nil {
		t.Fatalf("unknown review: %+v %v", p, err)
	}
}
