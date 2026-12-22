package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/queue"
	"github.com/blockaryan/taskflow/internal/repository"
	"github.com/blockaryan/taskflow/internal/service"
)

// MockTaskRepository implements repository.TaskRepository for unit testing.
type MockTaskRepository struct {
	mock.Mock
}

func (m *MockTaskRepository) Create(ctx context.Context, task *model.Task) error {
	args := m.Called(ctx, task)
	return args.Error(0)
}

func (m *MockTaskRepository) GetByID(ctx context.Context, id, userID uuid.UUID) (*model.Task, error) {
	args := m.Called(ctx, id, userID)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.Task), args.Error(1)
}

func (m *MockTaskRepository) ListByUserID(ctx context.Context, userID uuid.UUID, status *model.TaskStatus, limit, offset int) ([]model.Task, error) {
	args := m.Called(ctx, userID, status, limit, offset)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]model.Task), args.Error(1)
}

func (m *MockTaskRepository) ListFiltered(ctx context.Context, userID uuid.UUID, filter repository.TaskListFilter) ([]model.Task, error) {
	args := m.Called(ctx, userID, filter)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]model.Task), args.Error(1)
}

func (m *MockTaskRepository) UpdateStatus(ctx context.Context, id, userID uuid.UUID, status model.TaskStatus, expectedVersion *int) error {
	args := m.Called(ctx, id, userID, status, expectedVersion)
	return args.Error(0)
}

func (m *MockTaskRepository) Delete(ctx context.Context, id, userID uuid.UUID) error {
	args := m.Called(ctx, id, userID)
	return args.Error(0)
}

func (m *MockTaskRepository) ClaimOverdueTasks(ctx context.Context, limit int) ([]model.Task, error) {
	args := m.Called(ctx, limit)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]model.Task), args.Error(1)
}

// noopTransactor executes fn synchronously without a real SQL transaction for unit tests.
type noopTransactor struct{}

func (noopTransactor) WithinTx(ctx context.Context, fn func(txCtx context.Context) error) error {
	return fn(ctx)
}

// mockOutboxWriter implements repository.OutboxRepository for unit tests.
type mockOutboxWriter struct {
	mock.Mock
}

func (m *mockOutboxWriter) Enqueue(ctx context.Context, event *model.OutboxEvent) error {
	args := m.Called(ctx, event)
	return args.Error(0)
}

func (m *mockOutboxWriter) ClaimPendingBatch(ctx context.Context, limit int) ([]model.OutboxEvent, error) {
	return nil, nil
}

func (m *mockOutboxWriter) MarkPublished(ctx context.Context, id uuid.UUID) error { return nil }

func (m *mockOutboxWriter) MarkRetryOrFailed(ctx context.Context, id uuid.UUID, errMsg string, nextAttemptAt time.Time, maxRetries int) error {
	return nil
}

// TestCreateTask verifies business rules and defaults when creating a task.
func TestCreateTask(t *testing.T) {
	ctx := context.Background()
	testUserID := uuid.New()

	testCases := []struct {
		name          string
		title         string
		description   string
		priority      model.TaskPriority
		setupMock     func(m *MockTaskRepository)
		expectedErr   error
		checkResponse func(t *testing.T, task *model.Task)
	}{
		{
			name:        "Success: valid task creation with default medium priority",
			title:       "Buy groceries",
			description: "Milk, eggs, coffee",
			priority:    "",
			setupMock: func(m *MockTaskRepository) {
				m.On("Create", mock.Anything, mock.MatchedBy(func(task *model.Task) bool {
					return task.Title == "Buy groceries" &&
						task.Description == "Milk, eggs, coffee" &&
						task.Priority == model.PriorityMedium &&
						task.Status == model.StatusTodo &&
						task.UserID == testUserID
				})).Return(nil)
			},
			expectedErr: nil,
			checkResponse: func(t *testing.T, task *model.Task) {
				assert.NotNil(t, task)
				assert.Equal(t, "Buy groceries", task.Title)
				assert.Equal(t, model.PriorityMedium, task.Priority)
				assert.Equal(t, model.StatusTodo, task.Status)
			},
		},
		{
			name:        "Success: valid task creation with explicit high priority",
			title:       "Deploy to production",
			description: "Run migrations and boot containers",
			priority:    model.PriorityHigh,
			setupMock: func(m *MockTaskRepository) {
				m.On("Create", mock.Anything, mock.MatchedBy(func(task *model.Task) bool {
					return task.Priority == model.PriorityHigh
				})).Return(nil)
			},
			expectedErr: nil,
			checkResponse: func(t *testing.T, task *model.Task) {
				assert.NotNil(t, task)
				assert.Equal(t, model.PriorityHigh, task.Priority)
			},
		},
		{
			name:        "Failure: empty title",
			title:       "   ",
			description: "Some description",
			priority:    model.PriorityMedium,
			setupMock:   func(m *MockTaskRepository) {},
			expectedErr: service.ErrInvalidTaskTitle,
			checkResponse: func(t *testing.T, task *model.Task) {
				assert.Nil(t, task)
			},
		},
		{
			name:        "Failure: invalid priority string",
			title:       "Urgent bug fix",
			description: "Fix memory leak",
			priority:    "urgent",
			setupMock:   func(m *MockTaskRepository) {},
			expectedErr: service.ErrInvalidTaskPriority,
			checkResponse: func(t *testing.T, task *model.Task) {
				assert.Nil(t, task)
			},
		},
		{
			name:        "Failure: repository database error",
			title:       "Test task",
			description: "Database is down",
			priority:    model.PriorityLow,
			setupMock: func(m *MockTaskRepository) {
				m.On("Create", mock.Anything, mock.Anything).Return(errors.New("db connection lost"))
			},
			expectedErr: errors.New("db connection lost"),
			checkResponse: func(t *testing.T, task *model.Task) {
				assert.Nil(t, task)
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockRepo := new(MockTaskRepository)
			tc.setupMock(mockRepo)

			taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)
			task, err := taskSvc.CreateTask(ctx, testUserID, tc.title, tc.description, tc.priority, nil)

			if tc.expectedErr != nil {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tc.expectedErr.Error())
			} else {
				assert.NoError(t, err)
			}

			tc.checkResponse(t, task)
			mockRepo.AssertExpectations(t)
		})
	}
}

// TestGetTask verifies retrieval and repository fallback logic.
func TestGetTask(t *testing.T) {
	ctx := context.Background()
	testUserID := uuid.New()
	testTaskID := uuid.New()

	t.Run("Success: task fetched from database", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		expectedTask := &model.Task{
			ID:        testTaskID,
			UserID:    testUserID,
			Title:     "Existing Task",
			Status:    model.StatusTodo,
			Priority:  model.PriorityMedium,
			Version:   1,
			CreatedAt: time.Now(),
			UpdatedAt: time.Now(),
		}

		mockRepo.On("GetByID", mock.Anything, testTaskID, testUserID).Return(expectedTask, nil)

		taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)
		task, err := taskSvc.GetTask(ctx, testTaskID, testUserID)

		assert.NoError(t, err)
		assert.Equal(t, expectedTask, task)
		mockRepo.AssertExpectations(t)
	})

	t.Run("Failure: task not found in database", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockRepo.On("GetByID", mock.Anything, testTaskID, testUserID).Return(nil, repository.ErrTaskNotFound)

		taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)
		task, err := taskSvc.GetTask(ctx, testTaskID, testUserID)

		assert.ErrorIs(t, err, repository.ErrTaskNotFound)
		assert.Nil(t, task)
		mockRepo.AssertExpectations(t)
	})
}

// TestListTasks verifies pagination offset calculations, search, overdue, and status validation.
func TestListTasks(t *testing.T) {
	ctx := context.Background()
	testUserID := uuid.New()

	statusTodo := model.StatusTodo
	invalidStatus := model.TaskStatus("archived")

	testCases := []struct {
		name          string
		status        *model.TaskStatus
		search        string
		overdueOnly   bool
		page          int
		pageSize      int
		setupMock     func(m *MockTaskRepository)
		expectedErr   error
		expectedCount int
	}{
		{
			name:     "Success: default pagination (page 0 and pageSize 99 clamped)",
			status:   nil,
			page:     0,
			pageSize: 99,
			setupMock: func(m *MockTaskRepository) {
				m.On("ListFiltered", mock.Anything, testUserID, repository.TaskListFilter{
					Status: nil,
					Limit:  10,
					Offset: 0,
				}).Return([]model.Task{
					{ID: uuid.New(), UserID: testUserID, Title: "Task 1"},
					{ID: uuid.New(), UserID: testUserID, Title: "Task 2"},
				}, nil)
			},
			expectedErr:   nil,
			expectedCount: 2,
		},
		{
			name:        "Success: page 2 with status, search, and overdue filter",
			status:      &statusTodo,
			search:      "deploy",
			overdueOnly: true,
			page:        2,
			pageSize:    5,
			setupMock: func(m *MockTaskRepository) {
				m.On("ListFiltered", mock.Anything, testUserID, repository.TaskListFilter{
					Status:      &statusTodo,
					Search:      "deploy",
					OverdueOnly: true,
					Limit:       5,
					Offset:      5,
				}).Return([]model.Task{
					{ID: uuid.New(), UserID: testUserID, Title: "Deploy API", Status: model.StatusTodo},
				}, nil)
			},
			expectedErr:   nil,
			expectedCount: 1,
		},
		{
			name:        "Failure: invalid status filter",
			status:      &invalidStatus,
			page:        1,
			pageSize:    10,
			setupMock:   func(m *MockTaskRepository) {},
			expectedErr: service.ErrInvalidTaskStatus,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockRepo := new(MockTaskRepository)
			tc.setupMock(mockRepo)

			taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)
			tasks, err := taskSvc.ListTasks(ctx, testUserID, tc.status, tc.search, tc.overdueOnly, tc.page, tc.pageSize)

			if tc.expectedErr != nil {
				assert.ErrorIs(t, err, tc.expectedErr)
			} else {
				assert.NoError(t, err)
				assert.Len(t, tasks, tc.expectedCount)
			}

			mockRepo.AssertExpectations(t)
		})
	}
}

// TestUpdateTaskStatus verifies status transition validations, optimistic locking, and error propagation.
func TestUpdateTaskStatus(t *testing.T) {
	ctx := context.Background()
	testUserID := uuid.New()
	testTaskID := uuid.New()
	v1 := 1

	t.Run("Success: valid status transition with optimistic version", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockRepo.On("UpdateStatus", mock.Anything, testTaskID, testUserID, model.StatusInProgress, &v1).Return(nil)

		taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)
		err := taskSvc.UpdateTaskStatus(ctx, testTaskID, testUserID, model.StatusInProgress, &v1)

		assert.NoError(t, err)
		mockRepo.AssertExpectations(t)
	})

	t.Run("Failure: optimistic locking version conflict", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockRepo.On("UpdateStatus", mock.Anything, testTaskID, testUserID, model.StatusDone, &v1).
			Return(repository.ErrVersionConflict)

		taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)
		err := taskSvc.UpdateTaskStatus(ctx, testTaskID, testUserID, model.StatusDone, &v1)

		assert.ErrorIs(t, err, repository.ErrVersionConflict)
		mockRepo.AssertExpectations(t)
	})

	t.Run("Failure: invalid status string", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)

		err := taskSvc.UpdateTaskStatus(ctx, testTaskID, testUserID, "completed", nil)
		assert.ErrorIs(t, err, service.ErrInvalidTaskStatus)
	})

	t.Run("Failure: task not found in database", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockRepo.On("UpdateStatus", mock.Anything, testTaskID, testUserID, model.StatusDone, (*int)(nil)).Return(repository.ErrTaskNotFound)

		taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)
		err := taskSvc.UpdateTaskStatus(ctx, testTaskID, testUserID, model.StatusDone, nil)

		assert.ErrorIs(t, err, repository.ErrTaskNotFound)
		mockRepo.AssertExpectations(t)
	})
}

// TestDeleteTask verifies task deletion and error handling.
func TestDeleteTask(t *testing.T) {
	ctx := context.Background()
	testUserID := uuid.New()
	testTaskID := uuid.New()

	t.Run("Success: task deleted cleanly", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockRepo.On("Delete", mock.Anything, testTaskID, testUserID).Return(nil)

		taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)
		err := taskSvc.DeleteTask(ctx, testTaskID, testUserID)

		assert.NoError(t, err)
		mockRepo.AssertExpectations(t)
	})

	t.Run("Failure: task not found or not owned by user", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockRepo.On("Delete", mock.Anything, testTaskID, testUserID).Return(repository.ErrTaskNotFound)

		taskSvc := service.NewTaskService(mockRepo, nil, nil, nil, nil)
		err := taskSvc.DeleteTask(ctx, testTaskID, testUserID)

		assert.ErrorIs(t, err, repository.ErrTaskNotFound)
		mockRepo.AssertExpectations(t)
	})
}

// MockTaskEventPublisher implements queue.TaskEventPublisher for unit testing.
type MockTaskEventPublisher struct {
	mock.Mock
}

func (m *MockTaskEventPublisher) PublishTaskEvent(ctx context.Context, event queue.TaskEvent) error {
	args := m.Called(ctx, event)
	return args.Error(0)
}

func (m *MockTaskEventPublisher) Close() error {
	args := m.Called()
	return args.Error(0)
}

func TestTaskService_QueueEventPublishingAndOutbox(t *testing.T) {
	ctx := context.Background()
	testUserID := uuid.New()
	testTaskID := uuid.New()

	t.Run("CreateTask publishes task.created event in direct mode", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockPub := new(MockTaskEventPublisher)

		mockRepo.On("Create", mock.Anything, mock.AnythingOfType("*model.Task")).Return(nil)
		mockPub.On("PublishTaskEvent", mock.Anything, mock.MatchedBy(func(ev queue.TaskEvent) bool {
			return ev.EventType == queue.EventTaskCreated &&
				ev.UserID == testUserID &&
				ev.Title == "Learn RabbitMQ" &&
				ev.Priority == model.PriorityHigh &&
				ev.Status == model.StatusTodo &&
				ev.EventID != uuid.Nil
		})).Return(nil)

		taskSvc := service.NewTaskService(mockRepo, nil, mockPub, nil, nil)
		task, err := taskSvc.CreateTask(ctx, testUserID, "Learn RabbitMQ", "Start slow", model.PriorityHigh, nil)

		assert.NoError(t, err)
		assert.NotNil(t, task)
		mockRepo.AssertExpectations(t)
		mockPub.AssertExpectations(t)
	})

	t.Run("CreateTask enqueues outbox event atomically when Transactor + OutboxRepository are provided", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockOutbox := new(mockOutboxWriter)

		mockRepo.On("Create", mock.Anything, mock.AnythingOfType("*model.Task")).Run(func(args mock.Arguments) {
			task := args.Get(1).(*model.Task)
			task.ID = testTaskID
		}).Return(nil)
		mockOutbox.On("Enqueue", mock.Anything, mock.MatchedBy(func(ev *model.OutboxEvent) bool {
			return ev.AggregateType == "task" &&
				ev.AggregateID == testTaskID &&
				ev.EventType == string(queue.EventTaskCreated)
		})).Return(nil)

		taskSvc := service.NewTaskService(mockRepo, nil, nil, noopTransactor{}, mockOutbox)
		task, err := taskSvc.CreateTask(ctx, testUserID, "Transactional Task", "", model.PriorityMedium, nil)

		assert.NoError(t, err)
		assert.NotNil(t, task)
		mockRepo.AssertExpectations(t)
		mockOutbox.AssertExpectations(t)
	})

	t.Run("CreateTask fails open if direct queue publish returns error", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockPub := new(MockTaskEventPublisher)

		mockRepo.On("Create", mock.Anything, mock.AnythingOfType("*model.Task")).Return(nil)
		mockPub.On("PublishTaskEvent", mock.Anything, mock.AnythingOfType("queue.TaskEvent")).
			Return(errors.New("rabbitmq channel closed"))

		taskSvc := service.NewTaskService(mockRepo, nil, mockPub, nil, nil)
		task, err := taskSvc.CreateTask(ctx, testUserID, "Resilient Task", "", model.PriorityMedium, nil)

		assert.NoError(t, err)
		assert.NotNil(t, task)
		mockRepo.AssertExpectations(t)
		mockPub.AssertExpectations(t)
	})

	t.Run("UpdateTaskStatus publishes task.status_updated event", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockPub := new(MockTaskEventPublisher)

		mockRepo.On("UpdateStatus", mock.Anything, testTaskID, testUserID, model.StatusDone, (*int)(nil)).Return(nil)
		mockPub.On("PublishTaskEvent", mock.Anything, mock.MatchedBy(func(ev queue.TaskEvent) bool {
			return ev.EventType == queue.EventTaskStatusUpdated &&
				ev.TaskID == testTaskID &&
				ev.UserID == testUserID &&
				ev.Status == model.StatusDone
		})).Return(nil)

		taskSvc := service.NewTaskService(mockRepo, nil, mockPub, nil, nil)
		err := taskSvc.UpdateTaskStatus(ctx, testTaskID, testUserID, model.StatusDone, nil)

		assert.NoError(t, err)
		mockRepo.AssertExpectations(t)
		mockPub.AssertExpectations(t)
	})

	t.Run("DeleteTask publishes task.deleted event", func(t *testing.T) {
		mockRepo := new(MockTaskRepository)
		mockPub := new(MockTaskEventPublisher)

		mockRepo.On("Delete", mock.Anything, testTaskID, testUserID).Return(nil)
		mockPub.On("PublishTaskEvent", mock.Anything, mock.MatchedBy(func(ev queue.TaskEvent) bool {
			return ev.EventType == queue.EventTaskDeleted &&
				ev.TaskID == testTaskID &&
				ev.UserID == testUserID
		})).Return(nil)

		taskSvc := service.NewTaskService(mockRepo, nil, mockPub, nil, nil)
		err := taskSvc.DeleteTask(ctx, testTaskID, testUserID)

		assert.NoError(t, err)
		mockRepo.AssertExpectations(t)
		mockPub.AssertExpectations(t)
	})
}
