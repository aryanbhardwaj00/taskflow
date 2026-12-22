package repository

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/model"
)

// AuditRepository defines persistence operations for asynchronous task audit logs.
type AuditRepository interface {
	RecordTaskEvent(ctx context.Context, entry *model.TaskAuditLog) error
	ListByTaskID(ctx context.Context, taskID, userID uuid.UUID, limit, offset int) ([]model.TaskAuditLog, error)
	ListByUserID(ctx context.Context, userID uuid.UUID, limit, offset int) ([]model.TaskAuditLog, error)
}

// PostgresAuditRepository implements AuditRepository using PostgreSQL.
type PostgresAuditRepository struct {
	db *infra.DB
}

// NewPostgresAuditRepository constructs a new PostgresAuditRepository.
func NewPostgresAuditRepository(db *infra.DB) *PostgresAuditRepository {
	return &PostgresAuditRepository{db: db}
}

// RecordTaskEvent inserts an audit entry idempotently using ON CONFLICT (event_id) DO NOTHING.
func (r *PostgresAuditRepository) RecordTaskEvent(ctx context.Context, entry *model.TaskAuditLog) error {
	query := `
		INSERT INTO task_audit_logs (event_id, event_type, task_id, user_id, title, status, priority, occurred_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (event_id) DO NOTHING;
	`

	_, err := r.db.Pool.Exec(
		ctx,
		query,
		entry.EventID,
		entry.EventType,
		entry.TaskID,
		entry.UserID,
		entry.Title,
		string(entry.Status),
		string(entry.Priority),
		entry.OccurredAt,
	)
	if err != nil {
		return fmt.Errorf("failed to record task audit log: %w", err)
	}

	return nil
}

// ListByTaskID returns chronological audit logs for a specific task owned by userID.
func (r *PostgresAuditRepository) ListByTaskID(
	ctx context.Context,
	taskID, userID uuid.UUID,
	limit, offset int,
) ([]model.TaskAuditLog, error) {
	query := `
		SELECT id, event_id, event_type, task_id, user_id, title, status, priority, occurred_at, processed_at
		FROM task_audit_logs
		WHERE task_id = $1 AND user_id = $2
		ORDER BY occurred_at DESC
		LIMIT $3 OFFSET $4;
	`

	rows, err := r.db.Pool.Query(ctx, query, taskID, userID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("failed to query task audit logs: %w", err)
	}
	defer rows.Close()

	return scanAuditLogs(rows)
}

// ListByUserID returns chronological audit logs across all tasks owned by userID.
func (r *PostgresAuditRepository) ListByUserID(
	ctx context.Context,
	userID uuid.UUID,
	limit, offset int,
) ([]model.TaskAuditLog, error) {
	query := `
		SELECT id, event_id, event_type, task_id, user_id, title, status, priority, occurred_at, processed_at
		FROM task_audit_logs
		WHERE user_id = $1
		ORDER BY occurred_at DESC
		LIMIT $2 OFFSET $3;
	`

	rows, err := r.db.Pool.Query(ctx, query, userID, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("failed to query user audit logs: %w", err)
	}
	defer rows.Close()

	return scanAuditLogs(rows)
}

func scanAuditLogs(rows pgx.Rows) ([]model.TaskAuditLog, error) {
	logs := make([]model.TaskAuditLog, 0)
	for rows.Next() {
		var entry model.TaskAuditLog
		var status, priority string
		if err := rows.Scan(
			&entry.ID,
			&entry.EventID,
			&entry.EventType,
			&entry.TaskID,
			&entry.UserID,
			&entry.Title,
			&status,
			&priority,
			&entry.OccurredAt,
			&entry.ProcessedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan audit log: %w", err)
		}
		entry.Status = model.TaskStatus(status)
		entry.Priority = model.TaskPriority(priority)
		logs = append(logs, entry)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("audit log rows error: %w", err)
	}

	return logs, nil
}
