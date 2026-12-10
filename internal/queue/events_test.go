package queue_test

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/queue"
)

func TestNewTaskEvent_JSONRoundTrip(t *testing.T) {
	taskID := uuid.New()
	userID := uuid.New()

	ev := queue.NewTaskEvent(
		queue.EventTaskCreated,
		taskID,
		userID,
		"Study AMQP",
		model.StatusTodo,
		model.PriorityHigh,
	)

	assert.NotEqual(t, uuid.Nil, ev.EventID)
	assert.Equal(t, queue.EventTaskCreated, ev.EventType)
	assert.Equal(t, taskID, ev.TaskID)
	assert.Equal(t, userID, ev.UserID)
	assert.False(t, ev.OccurredAt.IsZero())

	raw, err := json.Marshal(ev)
	require.NoError(t, err)

	var decoded queue.TaskEvent
	require.NoError(t, json.Unmarshal(raw, &decoded))

	assert.Equal(t, ev.EventID, decoded.EventID)
	assert.Equal(t, ev.EventType, decoded.EventType)
	assert.Equal(t, ev.TaskID, decoded.TaskID)
	assert.Equal(t, ev.UserID, decoded.UserID)
	assert.Equal(t, ev.Title, decoded.Title)
	assert.Equal(t, ev.Status, decoded.Status)
	assert.Equal(t, ev.Priority, decoded.Priority)
}
