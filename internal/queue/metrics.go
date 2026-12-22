package queue

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

var (
	// WorkerEventsProcessedTotal counts consumed queue events partitioned by event_type and outcome (ack, retry, dlq).
	WorkerEventsProcessedTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "taskflow_worker_events_processed_total",
			Help: "Total number of RabbitMQ events processed by TaskFlow worker.",
		},
		[]string{"event_type", "outcome"},
	)

	// WorkerEventDurationSeconds tracks consumer handler execution time per event_type.
	WorkerEventDurationSeconds = promauto.NewHistogramVec(
		prometheus.HistogramOpts{
			Name:    "taskflow_worker_event_duration_seconds",
			Help:    "Histogram of worker event processing duration in seconds.",
			Buckets: []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
		},
		[]string{"event_type"},
	)

	// OutboxEventsRelayedTotal counts outbox relay publish outcomes (published, error).
	OutboxEventsRelayedTotal = promauto.NewCounterVec(
		prometheus.CounterOpts{
			Name: "taskflow_outbox_events_relayed_total",
			Help: "Total number of transactional outbox events relayed to RabbitMQ.",
		},
		[]string{"status"},
	)
)
