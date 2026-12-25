package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/blockaryan/taskflow/internal/config"
	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/queue"
	"github.com/blockaryan/taskflow/internal/repository"
)

const overdueSweepInterval = 30 * time.Second

func main() {
	cfg, err := config.LoadWorker()
	if err != nil {
		log.Fatalf("Worker failed to load configuration: %v\n", err)
	}

	logger := infra.NewLogger(cfg.App.Env)

	db, err := infra.NewPostgresDB(cfg.DB)
	if err != nil {
		log.Fatalf("Worker failed to connect to PostgreSQL: %v\n", err)
	}
	defer db.Close()

	rmqClient, err := queue.NewRabbitMQClient(cfg.RabbitMQ)
	if err != nil {
		log.Fatalf("Worker failed to connect to RabbitMQ: %v\n", err)
	}
	defer rmqClient.Close()

	auditRepo := repository.NewPostgresAuditRepository(db)
	taskRepo := repository.NewPostgresTaskRepository(db)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Expose worker health & Prometheus metrics endpoint
	metricsSrv := startMetricsServer(cfg.App.WorkerMetricsPort, logger)

	logger.Info("taskflow worker started",
		"env", cfg.App.Env,
		"exchange", cfg.RabbitMQ.ExchangeName,
		"task_queue", cfg.RabbitMQ.TaskQueueName,
		"user_queue", cfg.RabbitMQ.UserQueueName,
		"metrics_port", cfg.App.WorkerMetricsPort,
	)

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	wg.Add(3)
	go func() {
		defer wg.Done()
		if err := rmqClient.ConsumeTaskEvents(ctx, newTaskEventHandler(auditRepo, logger)); err != nil {
			errCh <- err
			stop()
		}
	}()

	go func() {
		defer wg.Done()
		if err := rmqClient.ConsumeUserEvents(ctx, newUserEventHandler(logger)); err != nil {
			errCh <- err
			stop()
		}
	}()

	go func() {
		defer wg.Done()
		runOverdueSweeper(ctx, taskRepo, rmqClient, logger)
	}()

	wg.Wait()
	close(errCh)

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		logger.Warn("worker metrics server shutdown error", "error", err)
	}

	for err := range errCh {
		if err != nil {
			log.Fatalf("Worker exited with error: %v\n", err)
		}
	}

	logger.Info("worker exited cleanly")
}

func startMetricsServer(port string, logger *slog.Logger) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok","service":"taskflow-worker"}`))
	})
	mux.Handle("/metrics", promhttp.Handler())

	srv := &http.Server{
		Addr:         fmt.Sprintf(":%s", port),
		Handler:      mux,
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
	}

	go func() {
		logger.Info("worker metrics server listening", "port", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("worker metrics server failed", "error", err)
		}
	}()

	return srv
}

func newTaskEventHandler(auditRepo repository.AuditRepository, logger *slog.Logger) func(context.Context, queue.TaskEvent) error {
	return func(ctx context.Context, event queue.TaskEvent) error {
		entry := &model.TaskAuditLog{
			EventID:    event.EventID,
			EventType:  string(event.EventType),
			TaskID:     event.TaskID,
			UserID:     event.UserID,
			Title:      event.Title,
			Status:     event.Status,
			Priority:   event.Priority,
			OccurredAt: event.OccurredAt,
		}

		if err := auditRepo.RecordTaskEvent(ctx, entry); err != nil {
			return err
		}

		evLogger := logger.With(
			"event_id", event.EventID,
			"event_type", event.EventType,
			"task_id", event.TaskID,
			"user_id", event.UserID,
		)
		if event.RequestID != "" {
			evLogger = evLogger.With("request_id", event.RequestID)
		}

		switch event.EventType {
		case queue.EventTaskCreated:
			evLogger.Info("recorded task.created audit log", "title", event.Title, "priority", event.Priority)
			if event.Priority == model.PriorityHigh {
				evLogger.Info("high-priority task alert queued", "title", event.Title)
			}
		case queue.EventTaskStatusUpdated:
			evLogger.Info("recorded task.status_updated audit log", "status", event.Status)
			if event.Status == model.StatusDone {
				evLogger.Info("task completed notification dispatched")
			}
		case queue.EventTaskDeleted:
			evLogger.Info("recorded task.deleted audit log")
		case queue.EventTaskOverdue:
			evLogger.Info("recorded task.overdue reminder audit log", "title", event.Title)
		default:
			evLogger.Info("recorded task audit log")
		}

		return nil
	}
}

func newUserEventHandler(logger *slog.Logger) func(context.Context, queue.UserEvent) error {
	return func(ctx context.Context, event queue.UserEvent) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}

		evLogger := logger.With(
			"event_id", event.EventID,
			"event_type", event.EventType,
			"user_id", event.UserID,
			"email", event.Email,
		)
		if event.RequestID != "" {
			evLogger = evLogger.With("request_id", event.RequestID)
		}

		switch event.EventType {
		case queue.EventUserRegistered:
			evLogger.Info("welcome email dispatched", "role", event.Role)
		default:
			evLogger.Info("processed unknown user event")
		}

		return nil
	}
}

func runOverdueSweeper(
	ctx context.Context,
	taskRepo repository.TaskRepository,
	pub queue.TaskEventPublisher,
	logger *slog.Logger,
) {
	ticker := time.NewTicker(overdueSweepInterval)
	defer ticker.Stop()

	sweep := func() {
		tasks, err := taskRepo.ClaimOverdueTasks(ctx, 25)
		if err != nil {
			logger.Error("overdue task sweep failed", "error", err)
			return
		}
		for _, task := range tasks {
			ev := queue.NewTaskEvent(queue.EventTaskOverdue, task.ID, task.UserID, task.Title, task.Status, task.Priority)
			if err := pub.PublishTaskEvent(ctx, ev); err != nil {
				logger.Warn("failed to publish task.overdue event", "task_id", task.ID, "error", err)
				continue
			}
			logger.Info("overdue task reminder queued", "task_id", task.ID, "user_id", task.UserID, "due_at", task.DueAt)
		}
	}

	for {
		select {
		case <-ctx.Done():
			logger.Info("overdue task sweeper shutting down")
			return
		case <-ticker.C:
			sweep()
		}
	}
}
