package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/queue"
	"github.com/blockaryan/taskflow/internal/repository"
)

const (
	defaultPollInterval = 1 * time.Second
	defaultBatchSize    = 25
	defaultMaxRetries   = 10
)

// RelayConfig tunes outbox polling and retry behavior.
type RelayConfig struct {
	PollInterval time.Duration
	BatchSize    int
	MaxRetries   int
}

// Relay polls outbox_events in PostgreSQL and publishes pending domain events to RabbitMQ.
type Relay struct {
	outboxRepo repository.OutboxRepository
	taskPub    queue.TaskEventPublisher
	userPub    queue.UserEventPublisher
	cfg        RelayConfig
	logger     *slog.Logger
}

// NewRelay constructs an OutboxRelay.
func NewRelay(
	outboxRepo repository.OutboxRepository,
	taskPub queue.TaskEventPublisher,
	userPub queue.UserEventPublisher,
	cfg RelayConfig,
	logger *slog.Logger,
) *Relay {
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = defaultPollInterval
	}
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = defaultBatchSize
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = defaultMaxRetries
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &Relay{
		outboxRepo: outboxRepo,
		taskPub:    taskPub,
		userPub:    userPub,
		cfg:        cfg,
		logger:     logger,
	}
}

// Run polls and relays outbox events until ctx is canceled.
func (r *Relay) Run(ctx context.Context) {
	ticker := time.NewTicker(r.cfg.PollInterval)
	defer ticker.Stop()

	r.logger.Info("outbox relay started",
		"poll_interval", r.cfg.PollInterval.String(),
		"batch_size", r.cfg.BatchSize,
		"max_retries", r.cfg.MaxRetries,
	)

	// Drain immediately on startup before waiting for the first tick.
	r.ProcessOnce(ctx)

	for {
		select {
		case <-ctx.Done():
			r.logger.Info("outbox relay shutting down gracefully")
			return
		case <-ticker.C:
			r.ProcessOnce(ctx)
		}
	}
}

// ProcessOnce claims a batch of pending outbox events and attempts to publish each one.
func (r *Relay) ProcessOnce(ctx context.Context) int {
	if ctx.Err() != nil {
		return 0
	}

	events, err := r.outboxRepo.ClaimPendingBatch(ctx, r.cfg.BatchSize)
	if err != nil {
		r.logger.Error("outbox relay failed to claim batch", "error", err)
		return 0
	}

	published := 0
	for _, ev := range events {
		if err := r.publishEvent(ctx, ev); err != nil {
			backoff := retryBackoff(ev.RetryCount)
			nextAttempt := time.Now().UTC().Add(backoff)
			if markErr := r.outboxRepo.MarkRetryOrFailed(ctx, ev.ID, err.Error(), nextAttempt, r.cfg.MaxRetries); markErr != nil {
				r.logger.Error("outbox relay failed to record retry state", "outbox_id", ev.ID, "error", markErr)
			} else {
				r.logger.Warn("outbox event publish failed; scheduled retry",
					"outbox_id", ev.ID,
					"event_id", ev.EventID,
					"event_type", ev.EventType,
					"retry_count", ev.RetryCount+1,
					"next_attempt", nextAttempt.Format(time.RFC3339),
					"error", err,
				)
			}
			queue.OutboxEventsRelayedTotal.WithLabelValues("error").Inc()
			continue
		}

		if err := r.outboxRepo.MarkPublished(ctx, ev.ID); err != nil {
			r.logger.Error("outbox relay failed to mark published", "outbox_id", ev.ID, "error", err)
			continue
		}

		queue.OutboxEventsRelayedTotal.WithLabelValues("published").Inc()
		published++
	}

	return published
}

func (r *Relay) publishEvent(ctx context.Context, ev model.OutboxEvent) error {
	switch ev.AggregateType {
	case "task":
		if r.taskPub == nil {
			return fmt.Errorf("task event publisher not configured")
		}
		var taskEv queue.TaskEvent
		if err := json.Unmarshal(ev.Payload, &taskEv); err != nil {
			return fmt.Errorf("invalid task outbox payload: %w", err)
		}
		return r.taskPub.PublishTaskEvent(ctx, taskEv)
	case "user":
		if r.userPub == nil {
			return fmt.Errorf("user event publisher not configured")
		}
		var userEv queue.UserEvent
		if err := json.Unmarshal(ev.Payload, &userEv); err != nil {
			return fmt.Errorf("invalid user outbox payload: %w", err)
		}
		return r.userPub.PublishUserEvent(ctx, userEv)
	default:
		return fmt.Errorf("unsupported outbox aggregate_type %q", ev.AggregateType)
	}
}

func retryBackoff(retryCount int) time.Duration {
	if retryCount < 0 {
		retryCount = 0
	}
	if retryCount > 5 {
		retryCount = 5
	}
	return time.Duration(1<<retryCount) * time.Second
}
