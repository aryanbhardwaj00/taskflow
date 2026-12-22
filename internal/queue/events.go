package queue

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/model"
)

// EventType identifies the kind of domain event emitted to RabbitMQ.
// Values also serve as AMQP topic routing keys (e.g., "task.created", "user.registered").
type EventType string

const (
	EventTaskCreated       EventType = "task.created"
	EventTaskStatusUpdated EventType = "task.status_updated"
	EventTaskDeleted       EventType = "task.deleted"
	EventTaskOverdue       EventType = "task.overdue"
	EventUserRegistered    EventType = "user.registered"
)

// TaskEvent is the JSON payload published to RabbitMQ when task state changes.
type TaskEvent struct {
	EventID    uuid.UUID          `json:"event_id"`
	EventType  EventType          `json:"event_type"`
	RequestID  string             `json:"request_id,omitempty"`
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

// NewTaskEventFromContext constructs a TaskEvent carrying the correlation request_id from ctx.
func NewTaskEventFromContext(ctx context.Context, eventType EventType, taskID, userID uuid.UUID, title string, status model.TaskStatus, priority model.TaskPriority) TaskEvent {
	ev := NewTaskEvent(eventType, taskID, userID, title, status, priority)
	ev.RequestID = infra.RequestIDFromContext(ctx)
	return ev
}

// UserEvent is the JSON payload published to RabbitMQ when user lifecycle events occur.
type UserEvent struct {
	EventID    uuid.UUID `json:"event_id"`
	EventType  EventType `json:"event_type"`
	RequestID  string    `json:"request_id,omitempty"`
	UserID     uuid.UUID `json:"user_id"`
	Email      string    `json:"email"`
	Role       string    `json:"role"`
	OccurredAt time.Time `json:"occurred_at"`
}

// NewUserEvent constructs a UserEvent with a unique EventID and UTC timestamp.
func NewUserEvent(eventType EventType, userID uuid.UUID, email, role string) UserEvent {
	return UserEvent{
		EventID:    uuid.New(),
		EventType:  eventType,
		UserID:     userID,
		Email:      email,
		Role:       role,
		OccurredAt: time.Now().UTC(),
	}
}

// NewUserEventFromContext constructs a UserEvent carrying the correlation request_id from ctx.
func NewUserEventFromContext(ctx context.Context, eventType EventType, userID uuid.UUID, email, role string) UserEvent {
	ev := NewUserEvent(eventType, userID, email, role)
	ev.RequestID = infra.RequestIDFromContext(ctx)
	return ev
}

// TaskEventPublisher defines the contract for publishing task events asynchronously.
type TaskEventPublisher interface {
	PublishTaskEvent(ctx context.Context, event TaskEvent) error
	Close() error
}

// UserEventPublisher defines the contract for publishing user lifecycle events asynchronously.
type UserEventPublisher interface {
	PublishUserEvent(ctx context.Context, event UserEvent) error
	Close() error
}
