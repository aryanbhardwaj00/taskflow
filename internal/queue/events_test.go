package queue

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	amqp "github.com/rabbitmq/amqp091-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/model"
)

type fakeAcknowledger struct {
	acked       bool
	nacked      bool
	nackRequeue bool
}

func (f *fakeAcknowledger) Ack(tag uint64, multiple bool) error {
	f.acked = true
	return nil
}

func (f *fakeAcknowledger) Nack(tag uint64, multiple, requeue bool) error {
	f.nacked = true
	f.nackRequeue = requeue
	return nil
}

func (f *fakeAcknowledger) Reject(tag uint64, requeue bool) error {
	f.nacked = true
	f.nackRequeue = requeue
	return nil
}

func TestNewTaskEvent_JSONRoundTrip(t *testing.T) {
	taskID := uuid.New()
	userID := uuid.New()

	ev := NewTaskEvent(
		EventTaskCreated,
		taskID,
		userID,
		"Study AMQP",
		model.StatusTodo,
		model.PriorityHigh,
	)

	assert.NotEqual(t, uuid.Nil, ev.EventID)
	assert.Equal(t, EventTaskCreated, ev.EventType)
	assert.Equal(t, taskID, ev.TaskID)
	assert.Equal(t, userID, ev.UserID)
	assert.False(t, ev.OccurredAt.IsZero())

	raw, err := json.Marshal(ev)
	require.NoError(t, err)

	var decoded TaskEvent
	require.NoError(t, json.Unmarshal(raw, &decoded))

	assert.Equal(t, ev.EventID, decoded.EventID)
	assert.Equal(t, ev.EventType, decoded.EventType)
	assert.Equal(t, ev.TaskID, decoded.TaskID)
	assert.Equal(t, ev.UserID, decoded.UserID)
	assert.Equal(t, ev.Title, decoded.Title)
	assert.Equal(t, ev.Status, decoded.Status)
	assert.Equal(t, ev.Priority, decoded.Priority)
}

func TestNewUserEvent_JSONRoundTrip(t *testing.T) {
	userID := uuid.New()
	ev := NewUserEvent(EventUserRegistered, userID, "user@example.com", "member")

	assert.NotEqual(t, uuid.Nil, ev.EventID)
	assert.Equal(t, EventUserRegistered, ev.EventType)
	assert.False(t, ev.OccurredAt.IsZero())

	raw, err := json.Marshal(ev)
	require.NoError(t, err)

	var decoded UserEvent
	require.NoError(t, json.Unmarshal(raw, &decoded))
	assert.Equal(t, ev.EventID, decoded.EventID)
	assert.Equal(t, ev.UserID, decoded.UserID)
	assert.Equal(t, ev.Email, decoded.Email)
	assert.Equal(t, ev.Role, decoded.Role)
}

func TestProcessDelivery_AckDelayRetryAndDLQ(t *testing.T) {
	ctx := context.Background()

	t.Run("Success: Acks message cleanly", func(t *testing.T) {
		ack := &fakeAcknowledger{}
		msg := amqp.Delivery{
			Acknowledger: ack,
			MessageId:    "evt-1",
			Type:         "task.created",
			Body:         []byte(`{"ok":true}`),
		}

		ProcessDelivery(ctx, "task_events", msg, 3, func(context.Context, []byte) error {
			return nil
		}, nil)

		assert.True(t, ack.acked)
		assert.False(t, ack.nacked)
	})

	t.Run("Malformed JSON: Nacks without requeue straight to DLQ", func(t *testing.T) {
		ack := &fakeAcknowledger{}
		msg := amqp.Delivery{
			Acknowledger: ack,
			MessageId:    "evt-bad",
			Type:         "task.created",
			Body:         []byte(`{bad-json`),
		}

		republishCalled := false
		ProcessDelivery(ctx, "task_events", msg, 3, func(context.Context, []byte) error {
			return errMalformedPayload
		}, func(context.Context, string, []byte, string, string, amqp.Table) error {
			republishCalled = true
			return nil
		})

		assert.False(t, republishCalled)
		assert.True(t, ack.nacked)
		assert.False(t, ack.nackRequeue)
	})

	t.Run("Transient failure below maxRetries: republishes to delay queue with incremented x-retry-count and Acks original", func(t *testing.T) {
		ack := &fakeAcknowledger{}
		msg := amqp.Delivery{
			Acknowledger: ack,
			MessageId:    "evt-retry",
			Type:         "task.created",
			Headers:      amqp.Table{retryCountHeader: int32(1)},
			Body:         []byte(`{"ok":true}`),
		}

		var gotQueue string
		var gotHeaders amqp.Table
		ProcessDelivery(ctx, "task_events", msg, 3, func(context.Context, []byte) error {
			return errors.New("postgres timeout")
		}, func(_ context.Context, targetQueue string, _ []byte, _, _ string, headers amqp.Table) error {
			gotQueue = targetQueue
			gotHeaders = headers
			return nil
		})

		assert.True(t, ack.acked)
		assert.False(t, ack.nacked)
		assert.Equal(t, "task_events.retry.2", gotQueue)
		assert.Equal(t, int32(2), gotHeaders[retryCountHeader])
		assert.Equal(t, "postgres timeout", gotHeaders[lastErrorHeader])
	})

	t.Run("Retries exhausted: Nacks with requeue=false so RabbitMQ moves message to DLQ", func(t *testing.T) {
		ack := &fakeAcknowledger{}
		msg := amqp.Delivery{
			Acknowledger: ack,
			MessageId:    "evt-dlq",
			Type:         "task.created",
			Headers:      amqp.Table{retryCountHeader: int32(3)},
			Body:         []byte(`{"ok":true}`),
		}

		republishCalled := false
		ProcessDelivery(ctx, "task_events", msg, 3, func(context.Context, []byte) error {
			return errors.New("still failing")
		}, func(context.Context, string, []byte, string, string, amqp.Table) error {
			republishCalled = true
			return nil
		})

		assert.False(t, republishCalled)
		assert.True(t, ack.nacked)
		assert.False(t, ack.nackRequeue)
	})
}
