package model

import (
	"time"

	"github.com/google/uuid"
)

// TaskAuditLog represents an immutable audit trail entry recorded asynchronously by the worker.
type TaskAuditLog struct {
	ID          uuid.UUID    `json:"id"`
	EventID     uuid.UUID    `json:"event_id"`
	EventType   string       `json:"event_type"`
	TaskID      uuid.UUID    `json:"task_id"`
	UserID      uuid.UUID    `json:"user_id"`
	Title       string       `json:"title,omitempty"`
	Status      TaskStatus   `json:"status,omitempty"`
	Priority    TaskPriority `json:"priority,omitempty"`
	OccurredAt  time.Time    `json:"occurred_at"`
	ProcessedAt time.Time    `json:"processed_at"`
}
