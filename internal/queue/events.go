package queue

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/blockaryan/taskflow/internal/model"
)

// EventType identifies the kind of task domain event emitted to the queue.
type EventType string

const (
	EventTaskCreated       EventType = "task.created"
	EventTaskStatusUpdated EventType = "task.status_updated"
	EventTaskDeleted       EventType = "task.deleted"
)

// TaskEvent is the JSON message payload published to RabbitMQ when task state changes.
type TaskEvent struct {
	EventID    uuid.UUID          `json:"event_id"`
	EventType  EventType          `json:"event_type"`
	TaskID     uuid.UUID          `json:"task_id"`
	UserID     uuid.UUID          `json:"user_id"`
	Title      string             `json:"title,omitempty"`
	Status     model.TaskStatus   `json:"status,omitempty"`
	Priority   model.TaskPriority `json:"priority,omitempty"`
	OccurredAt time.Time          `json:"occurred_at"`
}

// NewTaskEvent constructs a TaskEvent with a unique EventID and UTC timestamp.
func NewTaskEvent(eventType EventType, taskID, userID uuid.UUID, title string, status model.TaskStatus, priority model.TaskPriority) TaskEvent {
	return TaskEvent{
		EventID:    uuid.New(),
		EventType:  eventType,
		TaskID:     taskID,
		UserID:     userID,
		Title:      title,
		Status:     status,
		Priority:   priority,
		OccurredAt: time.Now().UTC(),
	}
}

// TaskEventPublisher defines the contract for publishing task events asynchronously.
type TaskEventPublisher interface {
	PublishTaskEvent(ctx context.Context, event TaskEvent) error
	Close() error
}
