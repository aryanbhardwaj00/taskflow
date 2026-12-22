package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/queue"
	"github.com/blockaryan/taskflow/internal/repository"
)

const (
	taskCacheTTL = 10 * time.Minute
)

var (
	ErrInvalidTaskTitle    = errors.New("task title cannot be empty")
	ErrInvalidTaskStatus   = errors.New("invalid task status: must be 'todo', 'in_progress', or 'done'")
	ErrInvalidTaskPriority = errors.New("invalid task priority: must be 'low', 'medium', or 'high'")
)

// TaskService defines business operations for managing tasks.
type TaskService interface {
	CreateTask(ctx context.Context, userID uuid.UUID, title, description string, priority model.TaskPriority, dueAt *time.Time) (*model.Task, error)
	GetTask(ctx context.Context, taskID, userID uuid.UUID) (*model.Task, error)
	ListTasks(ctx context.Context, userID uuid.UUID, status *model.TaskStatus, search string, overdueOnly bool, page, pageSize int) ([]model.Task, error)
	UpdateTaskStatus(ctx context.Context, taskID, userID uuid.UUID, status model.TaskStatus, expectedVersion *int) error
	DeleteTask(ctx context.Context, taskID, userID uuid.UUID) error
}

// taskService is the concrete implementation of TaskService.
type taskService struct {
	taskRepo   repository.TaskRepository
	redis      *infra.RedisClient
	publisher  queue.TaskEventPublisher
	tx         repository.Transactor
	outboxRepo repository.OutboxRepository
}

// NewTaskService constructs a new TaskService with repository, cache, queue publisher, and outbox dependencies.
func NewTaskService(
	taskRepo repository.TaskRepository,
	redis *infra.RedisClient,
	publisher queue.TaskEventPublisher,
	tx repository.Transactor,
	outboxRepo repository.OutboxRepository,
) TaskService {
	return &taskService{
		taskRepo:   taskRepo,
		redis:      redis,
		publisher:  publisher,
		tx:         tx,
		outboxRepo: outboxRepo,
	}
}

func taskCacheKey(taskID uuid.UUID) string {
	return fmt.Sprintf("task:%s", taskID.String())
}

func (s *taskService) invalidateTaskCache(ctx context.Context, taskID uuid.UUID) {
	if s.redis == nil {
		return
	}
	if err := s.redis.Del(ctx, taskCacheKey(taskID)); err != nil {
		log.Printf("CACHE WARNING: failed to invalidate cache for task %s: %v\n", taskID, err)
	}
}

// mutateWithOutbox executes mutateFn and records an outbox event atomically when Transactor + OutboxRepository
// are configured; otherwise falls back to direct fail-open RabbitMQ publishing.
func (s *taskService) mutateWithOutbox(
	ctx context.Context,
	mutateFn func(execCtx context.Context) error,
	buildEvent func() queue.TaskEvent,
) error {
	if s.tx != nil && s.outboxRepo != nil {
		return s.tx.WithinTx(ctx, func(txCtx context.Context) error {
			if err := mutateFn(txCtx); err != nil {
				return err
			}
			event := buildEvent()
			payload, err := json.Marshal(event)
			if err != nil {
				return fmt.Errorf("failed to marshal task outbox event: %w", err)
			}
			return s.outboxRepo.Enqueue(txCtx, &model.OutboxEvent{
				EventID:       event.EventID,
				AggregateType: "task",
				AggregateID:   event.TaskID,
				EventType:     string(event.EventType),
				Payload:       payload,
			})
		})
	}

	if err := mutateFn(ctx); err != nil {
		return err
	}

	if s.publisher != nil {
		event := buildEvent()
		if err := s.publisher.PublishTaskEvent(ctx, event); err != nil {
			log.Printf("QUEUE WARNING: failed to publish %s for task %s: %v\n", event.EventType, event.TaskID, err)
		}
	}

	return nil
}

// CreateTask validates input, applies defaults, and persists a new task atomically with its outbox event.
func (s *taskService) CreateTask(
	ctx context.Context,
	userID uuid.UUID,
	title, description string,
	priority model.TaskPriority,
	dueAt *time.Time,
) (*model.Task, error) {
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		return nil, ErrInvalidTaskTitle
	}

	if priority == "" {
		priority = model.PriorityMedium
	} else if priority != model.PriorityLow && priority != model.PriorityMedium && priority != model.PriorityHigh {
		return nil, ErrInvalidTaskPriority
	}

	task := &model.Task{
		UserID:      userID,
		Title:       cleanTitle,
		Description: strings.TrimSpace(description),
		Status:      model.StatusTodo,
		Priority:    priority,
		Version:     1,
		DueAt:       dueAt,
	}

	err := s.mutateWithOutbox(
		ctx,
		func(execCtx context.Context) error {
			return s.taskRepo.Create(execCtx, task)
		},
		func() queue.TaskEvent {
			return queue.NewTaskEventFromContext(ctx, queue.EventTaskCreated, task.ID, task.UserID, task.Title, task.Status, task.Priority)
		},
	)
	if err != nil {
		return nil, err
	}

	return task, nil
}

// GetTask retrieves a single task ensuring user ownership.
func (s *taskService) GetTask(ctx context.Context, taskID, userID uuid.UUID) (*model.Task, error) {
	cacheKey := taskCacheKey(taskID)

	if s.redis != nil {
		cachedJson, err := s.redis.Get(ctx, cacheKey)
		if err == nil {
			var task model.Task
			if err := json.Unmarshal([]byte(cachedJson), &task); err == nil && task.UserID == userID {
				return &task, nil
			}
		} else if !errors.Is(err, redis.Nil) {
			log.Printf("CACHE WARNING: Redis error on Get: %v\n", err)
		}
	}

	task, err := s.taskRepo.GetByID(ctx, taskID, userID)
	if err != nil {
		return nil, err
	}

	if s.redis != nil {
		if data, err := json.Marshal(task); err == nil {
			if err := s.redis.Set(ctx, cacheKey, string(data), taskCacheTTL); err != nil {
				log.Printf("CACHE WARNING: failed to cache task in Redis: %v\n", err)
			}
		}
	}

	return task, nil
}

// ListTasks calculates safe pagination offsets and fetches filtered user tasks.
func (s *taskService) ListTasks(
	ctx context.Context,
	userID uuid.UUID,
	status *model.TaskStatus,
	search string,
	overdueOnly bool,
	page, pageSize int,
) ([]model.Task, error) {
	if page < 1 {
		page = 1
	}
	if pageSize < 1 || pageSize > 50 {
		pageSize = 10
	}

	offset := (page - 1) * pageSize

	if status != nil {
		if *status != model.StatusTodo && *status != model.StatusInProgress && *status != model.StatusDone {
			return nil, ErrInvalidTaskStatus
		}
	}

	return s.taskRepo.ListFiltered(ctx, userID, repository.TaskListFilter{
		Status:      status,
		Search:      search,
		OverdueOnly: overdueOnly,
		Limit:       pageSize,
		Offset:      offset,
	})
}

// UpdateTaskStatus updates PostgreSQL (enforcing optimistic locking when expectedVersion is set),
// records an outbox event, and invalidates the Redis cache.
func (s *taskService) UpdateTaskStatus(
	ctx context.Context,
	taskID, userID uuid.UUID,
	status model.TaskStatus,
	expectedVersion *int,
) error {
	if status != model.StatusTodo && status != model.StatusInProgress && status != model.StatusDone {
		return ErrInvalidTaskStatus
	}

	err := s.mutateWithOutbox(
		ctx,
		func(execCtx context.Context) error {
			return s.taskRepo.UpdateStatus(execCtx, taskID, userID, status, expectedVersion)
		},
		func() queue.TaskEvent {
			return queue.NewTaskEventFromContext(ctx, queue.EventTaskStatusUpdated, taskID, userID, "", status, "")
		},
	)
	if err != nil {
		return err
	}

	s.invalidateTaskCache(ctx, taskID)
	return nil
}

// DeleteTask removes task from PostgreSQL, records an outbox event, and invalidates the Redis cache.
func (s *taskService) DeleteTask(ctx context.Context, taskID, userID uuid.UUID) error {
	err := s.mutateWithOutbox(
		ctx,
		func(execCtx context.Context) error {
			return s.taskRepo.Delete(execCtx, taskID, userID)
		},
		func() queue.TaskEvent {
			return queue.NewTaskEventFromContext(ctx, queue.EventTaskDeleted, taskID, userID, "", "", "")
		},
	)
	if err != nil {
		return err
	}

	s.invalidateTaskCache(ctx, taskID)
	return nil
}
