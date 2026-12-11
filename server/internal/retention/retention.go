// Package retention deletes old data once a day: reviews (with their PDFs and
// dependent rows) whose last change is older than RETENTION_DAYS, expired login
// sessions, and uploaded PDFs older than 24 hours.
package retention

import (
	"context"
	"log/slog"
	"time"

	"github.com/ls1intum/proposal-checker/server/internal/db"
	"github.com/ls1intum/proposal-checker/server/internal/metrics"
	"github.com/ls1intum/proposal-checker/server/internal/uploads"
)

// Job runs the purge.
type Job struct {
	DB      *db.DB
	Uploads *uploads.Store
	Days    int
	// Active reports whether a review has a running in-memory pipeline.
	Active func(id string) bool
}

// RunOnce performs one purge and returns the number of deleted reviews.
func (j *Job) RunOnce(ctx context.Context) int {
	if n, err := j.DB.DeleteExpiredAppSessions(ctx); err != nil {
		slog.Error("retention: deleting expired sessions failed", "error", err)
	} else if n > 0 {
		slog.Info("retention: deleted expired sessions", "count", n)
	}
	j.Uploads.Cleanup()
	if j.Days <= 0 {
		return 0
	}
	cutoff := time.Now().Add(-time.Duration(j.Days) * 24 * time.Hour)
	deleted := 0
	for {
		ids, err := j.DB.ExpiredReviewIDs(ctx, cutoff, 200)
		if err != nil {
			slog.Error("retention: listing reviews failed", "error", err)
			return deleted
		}
		progress := false
		for _, id := range ids {
			if j.Active != nil && j.Active(id) {
				continue
			}
			path, ok, err := j.DB.PurgeReview(ctx, id, cutoff)
			if err != nil {
				slog.Error("retention: deleting review failed", "review", id, "error", err)
				continue
			}
			if !ok {
				continue
			}
			progress = true
			deleted++
			metrics.RetentionDeleted.Inc()
			if path != nil && *path != "" {
				if err := j.Uploads.Delete(*path); err != nil {
					slog.Warn("retention: PDF not deleted (the 24 h cleanup will retry)", "error", err)
				}
			}
		}
		if len(ids) < 200 || !progress {
			break
		}
	}
	if deleted > 0 {
		slog.Info("retention: deleted old reviews", "count", deleted, "days", j.Days)
	}
	return deleted
}

// Start runs the purge after startup and then every 24 hours until ctx ends.
func (j *Job) Start(ctx context.Context) {
	go func() {
		timer := time.NewTimer(time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				j.RunOnce(ctx)
				timer.Reset(24 * time.Hour)
			}
		}
	}()
}
