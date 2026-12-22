package repository

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/model"
)

var (
	ErrTaskNotFound    = errors.New("task not found")
	ErrVersionConflict = errors.New("task was modified concurrently; version conflict")
)

// TaskListFilter defines optional query filters and pagination for listing tasks.
type TaskListFilter struct {
	Status      *model.TaskStatus
	Search      string
	OverdueOnly bool
	Limit       int
	Offset      int
}

// TaskRepository defines database operations for tasks.
type TaskRepository interface {
	Create(ctx context.Context, task *model.Task) error
	GetByID(ctx context.Context, taskID, userID uuid.UUID) (*model.Task, error)
	ListByUserID(ctx context.Context, userID uuid.UUID, status *model.TaskStatus, limit, offset int) ([]model.Task, error)
	ListFiltered(ctx context.Context, userID uuid.UUID, filter TaskListFilter) ([]model.Task, error)
	UpdateStatus(ctx context.Context, taskID, userID uuid.UUID, status model.TaskStatus, expectedVersion *int) error
	Delete(ctx context.Context, taskID, userID uuid.UUID) error
	ClaimOverdueTasks(ctx context.Context, limit int) ([]model.Task, error)
}

// PostgresTaskRepository implements TaskRepository using PostgreSQL.
type PostgresTaskRepository struct {
	db *infra.DB
}

// NewPostgresTaskRepository constructs a new PostgresTaskRepository.
func NewPostgresTaskRepository(db *infra.DB) *PostgresTaskRepository {
	return &PostgresTaskRepository{db: db}
}

// Create inserts a new task record.
func (r *PostgresTaskRepository) Create(ctx context.Context, task *model.Task) error {
	query := `
		INSERT INTO tasks (user_id, title, description, status, priority, due_at)
		VALUES ($1, $2, $3, $4, $5, $6)
		RETURNING id, version, created_at, updated_at;
	`

	err := getExecutor(ctx, r.db.Pool).QueryRow(
		ctx,
		query,
		task.UserID,
		task.Title,
		task.Description,
		task.Status,
		task.Priority,
		task.DueAt,
	).Scan(&task.ID, &task.Version, &task.CreatedAt, &task.UpdatedAt)

	if err != nil {
		return fmt.Errorf("failed to create task: %w", err)
	}

	return nil
}

// GetByID retrieves a task ensuring it belongs to the authenticated user (IDOR prevention).
func (r *PostgresTaskRepository) GetByID(ctx context.Context, taskID, userID uuid.UUID) (*model.Task, error) {
	query := `
		SELECT id, user_id, title, description, status, priority, version, due_at, reminder_sent_at, created_at, updated_at
		FROM tasks
		WHERE id = $1 AND user_id = $2;
	`

	var task model.Task
	err := getExecutor(ctx, r.db.Pool).QueryRow(ctx, query, taskID, userID).Scan(
		&task.ID,
		&task.UserID,
		&task.Title,
		&task.Description,
		&task.Status,
		&task.Priority,
		&task.Version,
		&task.DueAt,
		&task.ReminderSentAt,
		&task.CreatedAt,
		&task.UpdatedAt,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrTaskNotFound
		}
		return nil, fmt.Errorf("failed to get task: %w", err)
	}

	return &task, nil
}

// ListByUserID retrieves paginated tasks belonging to a user, optionally filtered by status.
func (r *PostgresTaskRepository) ListByUserID(
	ctx context.Context,
	userID uuid.UUID,
	status *model.TaskStatus,
	limit, offset int,
) ([]model.Task, error) {
	return r.ListFiltered(ctx, userID, TaskListFilter{
		Status: status,
		Limit:  limit,
		Offset: offset,
	})
}

// ListFiltered retrieves paginated tasks with optional status, text search, and overdue filters.
func (r *PostgresTaskRepository) ListFiltered(
	ctx context.Context,
	userID uuid.UUID,
	filter TaskListFilter,
) ([]model.Task, error) {
	clauses := []string{"user_id = $1"}
	args := []any{userID}
	argIdx := 2

	if filter.Status != nil {
		clauses = append(clauses, fmt.Sprintf("status = $%d", argIdx))
		args = append(args, *filter.Status)
		argIdx++
	}

	if q := strings.TrimSpace(filter.Search); q != "" {
		clauses = append(clauses, fmt.Sprintf("(title ILIKE $%d OR description ILIKE $%d)", argIdx, argIdx))
		args = append(args, "%"+q+"%")
		argIdx++
	}

	if filter.OverdueOnly {
		clauses = append(clauses, "due_at IS NOT NULL AND due_at < NOW() AND status <> 'done'")
	}

	query := fmt.Sprintf(`
		SELECT id, user_id, title, description, status, priority, version, due_at, reminder_sent_at, created_at, updated_at
		FROM tasks
		WHERE %s
		ORDER BY created_at DESC
		LIMIT $%d OFFSET $%d;
	`, strings.Join(clauses, " AND "), argIdx, argIdx+1)
	args = append(args, filter.Limit, filter.Offset)

	rows, err := getExecutor(ctx, r.db.Pool).Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query tasks: %w", err)
	}
	defer rows.Close()

	return scanTasks(rows)
}

// UpdateStatus changes the status of a task belonging to the user and increments version.
// When expectedVersion is non-nil, enforces optimistic locking and returns ErrVersionConflict on mismatch.
func (r *PostgresTaskRepository) UpdateStatus(
	ctx context.Context,
	taskID, userID uuid.UUID,
	status model.TaskStatus,
	expectedVersion *int,
) error {
	exec := getExecutor(ctx, r.db.Pool)

	if expectedVersion == nil {
		query := `
			UPDATE tasks
			SET status = $1, version = version + 1, updated_at = CURRENT_TIMESTAMP
			WHERE id = $2 AND user_id = $3;
		`
		tag, err := exec.Exec(ctx, query, status, taskID, userID)
		if err != nil {
			return fmt.Errorf("failed to update task status: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return ErrTaskNotFound
		}
		return nil
	}

	query := `
		UPDATE tasks
		SET status = $1, version = version + 1, updated_at = CURRENT_TIMESTAMP
		WHERE id = $2 AND user_id = $3 AND version = $4;
	`
	tag, err := exec.Exec(ctx, query, status, taskID, userID, *expectedVersion)
	if err != nil {
		return fmt.Errorf("failed to update task status: %w", err)
	}
	if tag.RowsAffected() > 0 {
		return nil
	}

	var exists int
	checkErr := exec.QueryRow(ctx, `SELECT 1 FROM tasks WHERE id = $1 AND user_id = $2;`, taskID, userID).Scan(&exists)
	if checkErr == nil {
		return ErrVersionConflict
	}
	if errors.Is(checkErr, pgx.ErrNoRows) {
		return ErrTaskNotFound
	}
	return fmt.Errorf("failed to verify task existence: %w", checkErr)
}

// Delete removes a task belonging to the user.
func (r *PostgresTaskRepository) Delete(ctx context.Context, taskID, userID uuid.UUID) error {
	query := `
		DELETE FROM tasks
		WHERE id = $1 AND user_id = $2;
	`

	tag, err := getExecutor(ctx, r.db.Pool).Exec(ctx, query, taskID, userID)
	if err != nil {
		return fmt.Errorf("failed to delete task: %w", err)
	}

	if tag.RowsAffected() == 0 {
		return ErrTaskNotFound
	}

	return nil
}

// ClaimOverdueTasks atomically marks overdue, un-notified tasks as reminded using SKIP LOCKED.
func (r *PostgresTaskRepository) ClaimOverdueTasks(ctx context.Context, limit int) ([]model.Task, error) {
	if limit <= 0 {
		limit = 20
	}

	query := `
		UPDATE tasks
		SET reminder_sent_at = NOW(), updated_at = CURRENT_TIMESTAMP
		WHERE id IN (
			SELECT id FROM tasks
			WHERE due_at IS NOT NULL
			  AND due_at < NOW()
			  AND reminder_sent_at IS NULL
			  AND status <> 'done'
			ORDER BY due_at ASC
			LIMIT $1
			FOR UPDATE SKIP LOCKED
		)
		RETURNING id, user_id, title, description, status, priority, version, due_at, reminder_sent_at, created_at, updated_at;
	`

	rows, err := r.db.Pool.Query(ctx, query, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to claim overdue tasks: %w", err)
	}
	defer rows.Close()

	return scanTasks(rows)
}

func scanTasks(rows pgx.Rows) ([]model.Task, error) {
	tasks := make([]model.Task, 0)
	for rows.Next() {
		var task model.Task
		if err := rows.Scan(
			&task.ID,
			&task.UserID,
			&task.Title,
			&task.Description,
			&task.Status,
			&task.Priority,
			&task.Version,
			&task.DueAt,
			&task.ReminderSentAt,
			&task.CreatedAt,
			&task.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("failed to scan task: %w", err)
		}
		tasks = append(tasks, task)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows error: %w", err)
	}

	return tasks, nil
}
