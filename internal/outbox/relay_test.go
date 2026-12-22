package outbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/outbox"
	"github.com/blockaryan/taskflow/internal/queue"
)

type mockOutboxRepo struct {
	mock.Mock
}

func (m *mockOutboxRepo) Enqueue(ctx context.Context, event *model.OutboxEvent) error {
	args := m.Called(ctx, event)
	return args.Error(0)
}

func (m *mockOutboxRepo) ClaimPendingBatch(ctx context.Context, limit int) ([]model.OutboxEvent, error) {
	args := m.Called(ctx, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]model.OutboxEvent), args.Error(1)
}

func (m *mockOutboxRepo) MarkPublished(ctx context.Context, id uuid.UUID) error {
	args := m.Called(ctx, id)
	return args.Error(0)
}

func (m *mockOutboxRepo) MarkRetryOrFailed(ctx context.Context, id uuid.UUID, errMsg string, nextAttemptAt time.Time, maxRetries int) error {
	args := m.Called(ctx, id, errMsg, nextAttemptAt, maxRetries)
	return args.Error(0)
}

type mockTaskPub struct {
	mock.Mock
}

func (m *mockTaskPub) PublishTaskEvent(ctx context.Context, event queue.TaskEvent) error {
	args := m.Called(ctx, event)
	return args.Error(0)
}

func (m *mockTaskPub) Close() error { return nil }

type mockUserPub struct {
	mock.Mock
}

func (m *mockUserPub) PublishUserEvent(ctx context.Context, event queue.UserEvent) error {
	args := m.Called(ctx, event)
	return args.Error(0)
}

func (m *mockUserPub) Close() error { return nil }

func TestRelay_ProcessOnce(t *testing.T) {
	ctx := context.Background()
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("Publishes task and user outbox events and marks them published", func(t *testing.T) {
		repo := new(mockOutboxRepo)
		taskPub := new(mockTaskPub)
		userPub := new(mockUserPub)

		taskEv := queue.NewTaskEvent(queue.EventTaskCreated, uuid.New(), uuid.New(), "Outbox Task", model.StatusTodo, model.PriorityHigh)
		taskPayload, err := json.Marshal(taskEv)
		require.NoError(t, err)

		userEv := queue.NewUserEvent(queue.EventUserRegistered, uuid.New(), "outbox@example.com", "member")
		userPayload, err := json.Marshal(userEv)
		require.NoError(t, err)

		ob1 := model.OutboxEvent{
			ID:            uuid.New(),
			EventID:       taskEv.EventID,
			AggregateType: "task",
			AggregateID:   taskEv.TaskID,
			EventType:     string(taskEv.EventType),
			Payload:       taskPayload,
		}
		ob2 := model.OutboxEvent{
			ID:            uuid.New(),
			EventID:       userEv.EventID,
			AggregateType: "user",
			AggregateID:   userEv.UserID,
			EventType:     string(userEv.EventType),
			Payload:       userPayload,
		}

		repo.On("ClaimPendingBatch", mock.Anything, 25).Return([]model.OutboxEvent{ob1, ob2}, nil)
		taskPub.On("PublishTaskEvent", mock.Anything, mock.MatchedBy(func(e queue.TaskEvent) bool {
			return e.EventID == taskEv.EventID
		})).Return(nil)
		userPub.On("PublishUserEvent", mock.Anything, mock.MatchedBy(func(e queue.UserEvent) bool {
			return e.EventID == userEv.EventID
		})).Return(nil)
		repo.On("MarkPublished", mock.Anything, ob1.ID).Return(nil)
		repo.On("MarkPublished", mock.Anything, ob2.ID).Return(nil)

		relay := outbox.NewRelay(repo, taskPub, userPub, outbox.RelayConfig{}, discardLogger)
		count := relay.ProcessOnce(ctx)

		assert.Equal(t, 2, count)
		repo.AssertExpectations(t)
		taskPub.AssertExpectations(t)
		userPub.AssertExpectations(t)
	})

	t.Run("Schedules retry on publish failure without marking published", func(t *testing.T) {
		repo := new(mockOutboxRepo)
		taskPub := new(mockTaskPub)
		userPub := new(mockUserPub)

		taskEv := queue.NewTaskEvent(queue.EventTaskDeleted, uuid.New(), uuid.New(), "", "", "")
		taskPayload, err := json.Marshal(taskEv)
		require.NoError(t, err)

		ob := model.OutboxEvent{
			ID:            uuid.New(),
			EventID:       taskEv.EventID,
			AggregateType: "task",
			AggregateID:   taskEv.TaskID,
			EventType:     string(taskEv.EventType),
			Payload:       taskPayload,
			RetryCount:    0,
		}

		repo.On("ClaimPendingBatch", mock.Anything, 25).Return([]model.OutboxEvent{ob}, nil)
		taskPub.On("PublishTaskEvent", mock.Anything, mock.Anything).Return(errors.New("broker down"))
		repo.On("MarkRetryOrFailed", mock.Anything, ob.ID, "broker down", mock.AnythingOfType("time.Time"), 10).Return(nil)

		relay := outbox.NewRelay(repo, taskPub, userPub, outbox.RelayConfig{}, discardLogger)
		count := relay.ProcessOnce(ctx)

		assert.Equal(t, 0, count)
		repo.AssertExpectations(t)
		taskPub.AssertExpectations(t)
	})
}
