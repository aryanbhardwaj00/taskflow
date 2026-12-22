package main

import (
	"context"
	"log"
	"os/signal"
	"syscall"
	"time"

	"github.com/blockaryan/taskflow/internal/config"
	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/queue"
)

func main() {
	cfg, err := config.Load()
	if err != nil {
		log.Fatalf("Worker failed to load configuration: %v\n", err)
	}

	rmqClient, err := queue.NewRabbitMQClient(cfg.RabbitMQ.URL, cfg.RabbitMQ.QueueName)
	if err != nil {
		log.Fatalf("Worker failed to connect to RabbitMQ: %v\n", err)
	}
	defer rmqClient.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	log.Printf("TaskFlow worker started (env: %s, queue: %s)", cfg.App.Env, cfg.RabbitMQ.QueueName)

	if err := rmqClient.ConsumeTaskEvents(ctx, handleTaskEvent); err != nil {
		log.Fatalf("Worker stopped with error: %v\n", err)
	}

	log.Println("Worker exited cleanly.")
}

// handleTaskEvent processes a single task event from RabbitMQ.
// This is where asynchronous side-effects (notifications, audit logs, webhooks) belong.
func handleTaskEvent(ctx context.Context, event queue.TaskEvent) error {
	// Simulate lightweight async processing work (e.g., sending an email or audit log)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(50 * time.Millisecond):
	}

	switch event.EventType {
	case queue.EventTaskCreated:
		log.Printf("[WORKER] Event=%s TaskID=%s UserID=%s Title=%q Priority=%s OccurredAt=%s",
			event.EventType, event.TaskID, event.UserID, event.Title, event.Priority, event.OccurredAt.Format(time.RFC3339))
		if event.Priority == model.PriorityHigh {
			log.Printf("[WORKER] High-priority task alert queued for user %s (task: %s)", event.UserID, event.Title)
		}
	case queue.EventTaskStatusUpdated:
		log.Printf("[WORKER] Event=%s TaskID=%s UserID=%s NewStatus=%s OccurredAt=%s",
			event.EventType, event.TaskID, event.UserID, event.Status, event.OccurredAt.Format(time.RFC3339))
		if event.Status == model.StatusDone {
			log.Printf("[WORKER] Task completed notification ready for user %s (task %s)", event.UserID, event.TaskID)
		}
	case queue.EventTaskDeleted:
		log.Printf("[WORKER] Event=%s TaskID=%s UserID=%s OccurredAt=%s",
			event.EventType, event.TaskID, event.UserID, event.OccurredAt.Format(time.RFC3339))
	default:
		log.Printf("[WORKER] Unknown event type=%s TaskID=%s", event.EventType, event.TaskID)
	}

	return nil
}
