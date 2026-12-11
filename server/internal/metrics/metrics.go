// Package metrics holds the application metrics exported to Prometheus.
package metrics

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// ReviewsStarted counts started pipeline runs (uploads, retries, versions).
	ReviewsStarted = promauto.NewCounter(prometheus.CounterOpts{
		Name: "proposal_checker_reviews_started_total",
		Help: "Review pipeline runs started.",
	})
	// ReviewsFinished counts finished pipeline runs by result (done, error).
	ReviewsFinished = promauto.NewCounterVec(prometheus.CounterOpts{
		Name: "proposal_checker_reviews_finished_total",
		Help: "Review pipeline runs finished, by result.",
	}, []string{"result"})
	// RetentionDeleted counts reviews removed by the retention job.
	RetentionDeleted = promauto.NewCounter(prometheus.CounterOpts{
		Name: "proposal_checker_retention_deleted_reviews_total",
		Help: "Reviews deleted by the retention job.",
	})
)
