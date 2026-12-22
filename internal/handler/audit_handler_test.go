package handler_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	"github.com/blockaryan/taskflow/internal/handler"
	"github.com/blockaryan/taskflow/internal/middleware"
	"github.com/blockaryan/taskflow/internal/model"
)

// MockAuditRepository implements repository.AuditRepository for handler tests.
type MockAuditRepository struct {
	mock.Mock
}

func (m *MockAuditRepository) RecordTaskEvent(ctx context.Context, entry *model.TaskAuditLog) error {
	args := m.Called(ctx, entry)
	return args.Error(0)
}

func (m *MockAuditRepository) ListByTaskID(ctx context.Context, taskID, userID uuid.UUID, limit, offset int) ([]model.TaskAuditLog, error) {
	args := m.Called(ctx, taskID, userID, limit, offset)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]model.TaskAuditLog), args.Error(1)
}

func (m *MockAuditRepository) ListByUserID(ctx context.Context, userID uuid.UUID, limit, offset int) ([]model.TaskAuditLog, error) {
	args := m.Called(ctx, userID, limit, offset)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).([]model.TaskAuditLog), args.Error(1)
}

func setupAuditRouter(mockRepo *MockAuditRepository, currentUserID *uuid.UUID) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if currentUserID != nil {
			c.Set(middleware.ContextUserIDKey, *currentUserID)
		}
		c.Next()
	})

	h := handler.NewAuditHandler(mockRepo)
	r.GET("/api/v1/audit", h.ListByUser)
	r.GET("/api/v1/tasks/:id/audit", h.ListByTask)
	return r
}

func TestAuditHandler_ListByUser(t *testing.T) {
	userID := uuid.New()

	t.Run("Success: 200 OK with audit logs", func(t *testing.T) {
		mockRepo := new(MockAuditRepository)
		router := setupAuditRouter(mockRepo, &userID)

		expected := []model.TaskAuditLog{
			{
				ID:         uuid.New(),
				EventID:    uuid.New(),
				EventType:  "task.created",
				TaskID:     uuid.New(),
				UserID:     userID,
				Title:      "Test",
				OccurredAt: time.Now().UTC(),
			},
		}
		mockRepo.On("ListByUserID", mock.Anything, userID, 20, 0).Return(expected, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/audit", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		mockRepo.AssertExpectations(t)
	})

	t.Run("Failure: 401 Unauthorized when unauthenticated", func(t *testing.T) {
		mockRepo := new(MockAuditRepository)
		router := setupAuditRouter(mockRepo, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/audit", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("Failure: 500 Internal Server Error on repository failure", func(t *testing.T) {
		mockRepo := new(MockAuditRepository)
		router := setupAuditRouter(mockRepo, &userID)

		mockRepo.On("ListByUserID", mock.Anything, userID, 20, 0).Return(nil, errors.New("db down"))

		req := httptest.NewRequest(http.MethodGet, "/api/v1/audit", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
		mockRepo.AssertExpectations(t)
	})
}

func TestAuditHandler_ListByTask(t *testing.T) {
	userID := uuid.New()
	taskID := uuid.New()

	t.Run("Success: 200 OK for valid task ID", func(t *testing.T) {
		mockRepo := new(MockAuditRepository)
		router := setupAuditRouter(mockRepo, &userID)

		mockRepo.On("ListByTaskID", mock.Anything, taskID, userID, 10, 10).Return([]model.TaskAuditLog{}, nil)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+taskID.String()+"/audit?page=2&limit=10", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusOK, w.Code)
		mockRepo.AssertExpectations(t)
	})

	t.Run("Failure: 400 Bad Request on invalid task ID", func(t *testing.T) {
		mockRepo := new(MockAuditRepository)
		router := setupAuditRouter(mockRepo, &userID)

		req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/invalid-uuid/audit", nil)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}
