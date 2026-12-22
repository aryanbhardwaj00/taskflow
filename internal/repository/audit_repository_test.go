//go:build integration

package repository_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/repository"
)

func TestPostgresAuditRepository_RecordAndList(t *testing.T) {
	db, teardown := setupTestDB(t)
	defer teardown()

	auditRepo := repository.NewPostgresAuditRepository(db)
	ctx := context.Background()

	userA := createTestUser(t, db)
	userB := createTestUser(t, db)
	taskID := uuid.New()
	eventID := uuid.New()

	entry := &model.TaskAuditLog{
		EventID:    eventID,
		EventType:  "task.created",
		TaskID:     taskID,
		UserID:     userA.ID,
		Title:      "Audited Task",
		Status:     model.StatusTodo,
		Priority:   model.PriorityHigh,
		OccurredAt: time.Now().UTC(),
	}

	// First insert succeeds
	require.NoError(t, auditRepo.RecordTaskEvent(ctx, entry))
	// Duplicate delivery with same event_id is idempotent (ignored without error)
	require.NoError(t, auditRepo.RecordTaskEvent(ctx, entry))

	byTask, err := auditRepo.ListByTaskID(ctx, taskID, userA.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, byTask, 1)
	assert.Equal(t, eventID, byTask[0].EventID)
	assert.Equal(t, "Audited Task", byTask[0].Title)

	// IDOR check: userB cannot see userA's task audit logs
	otherUserLogs, err := auditRepo.ListByTaskID(ctx, taskID, userB.ID, 10, 0)
	require.NoError(t, err)
	assert.Empty(t, otherUserLogs)

	byUser, err := auditRepo.ListByUserID(ctx, userA.ID, 10, 0)
	require.NoError(t, err)
	require.Len(t, byUser, 1)
}
