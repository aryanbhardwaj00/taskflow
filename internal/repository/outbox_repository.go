package repository

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/model"
)

// OutboxRepository persists and claims outbox events for reliable async publishing.
type OutboxRepository interface {
	Enqueue(ctx context.Context, event *model.OutboxEvent) error
	ClaimPendingBatch(ctx context.Context, limit int) ([]model.OutboxEvent, error)
	MarkPublished(ctx context.Context, id uuid.UUID) error
	MarkRetryOrFailed(ctx context.Context, id uuid.UUID, errMsg string, nextAttemptAt time.Time, maxRetries int) error
}

// PostgresOutboxRepository implements OutboxRepository using PostgreSQL.
type PostgresOutboxRepository struct {
	db *infra.DB
}

// NewPostgresOutboxRepository constructs a PostgresOutboxRepository.
func NewPostgresOutboxRepository(db *infra.DB) *PostgresOutboxRepository {
	return &PostgresOutboxRepository{db: db}
}

// Enqueue inserts a new pending outbox event (participating in any active tx in ctx).
func (r *PostgresOutboxRepository) Enqueue(ctx context.Context, event *model.OutboxEvent) error {
	query := `
		INSERT INTO outbox_events (event_id, aggregate_type, aggregate_id, event_type, payload, status)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, created_at;
	`

	exec := getExecutor(ctx, r.db.Pool)
	err := exec.QueryRow(
		ctx,
		query,
		event.EventID,
		event.AggregateType,
		event.AggregateID,
		event.EventType,
		event.Payload,
		string(model.OutboxStatusPending),
	).Scan(&event.ID, &event.CreatedAt)
	if err != nil {
		return fmt.Errorf("failed to enqueue outbox event: %w", err)
	}

	event.Status = model.OutboxStatusPending
	return nil
}

// ClaimPendingBatch atomically claims up to limit pending (or stale processing) rows
// using FOR UPDATE SKIP LOCKED so concurrent relay workers never claim the same event.
func (r *PostgresOutboxRepository) ClaimPendingBatch(ctx context.Context, limit int) ([]model.OutboxEvent, error) {
	if limit <= 0 {
		limit = 20
	}

	query := `
		UPDATE outbox_events
		SET status = 'processing', claimed_at = NOW()
		WHERE id IN (
			SELECT id FROM outbox_events
			WHERE (status = 'pending' AND next_attempt_at <= NOW())
			   OR (status = 'processing' AND claimed_at < NOW() - INTERVAL '30 seconds')
			ORDER BY created_at ASC
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, event_id, aggregate_type, aggregate_id, event_type, payload, status, retry_count, last_error, next_attempt_at, created_at;
	`

	rows, err := r.db.Pool.Query(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to claim outbox batch: %w", err)
	}
	defer rows.Close()

	events := make([]model.OutboxEvent, 0)
	for rows.Next() {
		var ev model.OutboxEvent
		var status string
		if err := rows.Scan(
			&ev.ID,
			&ev.EventID,
			&ev.AggregateType,
			&ev.AggregateID,
			&ev.EventType,
			&ev.Payload,
			&status,
			&ev.RetryCount,
			&ev.LastError,
			&ev.NextAttemptAt,
			&ev.CreatedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan outbox event: %w", err)
		}
		ev.Status = model.OutboxStatus(status)
		events = append(events, ev)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("outbox rows error: %w", err)
	}

	return events, nil
}

// MarkPublished marks an outbox event as published.
func (r *PostgresOutboxRepository) MarkPublished(ctx context.Context, id uuid.UUID) error {
	query := `
		UPDATE outbox_events
		SET status = 'published', published_at = NOW(), last_error = ''
		WHERE id = $1;
	`
	if _, err := r.db.Pool.Exec(ctx, query, id); err != nil {
		return fmt.Errorf("failed to mark outbox event published: %w", err)
	}
	return nil
}

// MarkRetryOrFailed increments retry_count and either reschedules or marks failed after maxRetries.
func (r *PostgresOutboxRepository) MarkRetryOrFailed(
	ctx context.Context,
	id uuid.UUID,
	errMsg string,
	nextAttemptAt time.Time,
	maxRetries int,
) error {
	query := `
		UPDATE outbox_events
		SET retry_count = retry_count + 1,
		    last_error = $2,
		    next_attempt_at = $3,
		    status = CASE WHEN retry_count + 1 >= $4 THEN 'failed' ELSE 'pending' END
		WHERE id = $1;
	`
	if _, err := r.db.Pool.Exec(ctx, query, id, errMsg, nextAttemptAt, maxRetries); err != nil {
		return fmt.Errorf("failed to update outbox retry state: %w", err)
	}
	return nil
}
