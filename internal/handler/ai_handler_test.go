package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/handler"
	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/service"
)

// MockAIService implements service.AIService for handler unit tests.
type MockAIService struct {
	mock.Mock
}

func (m *MockAIService) SuggestTask(ctx context.Context, description string) (*model.TaskSuggestion, error) {
	args := m.Called(ctx, description)
	if args.Get(0) == nil {
		return nil, args.Error(1)
	}
	return args.Get(0).(*model.TaskSuggestion), args.Error(1)
}

func setupAIRouter(mockSvc *MockAIService) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	h := handler.NewAIHandler(mockSvc)
	r.POST("/api/v1/ai/suggest-task", h.SuggestTask)
	return r
}

func TestAIHandler_SuggestTask(t *testing.T) {
	t.Run("Success: 200 OK returns structured task suggestion", func(t *testing.T) {
		mockSvc := new(MockAIService)
		router := setupAIRouter(mockSvc)

		due := "2026-12-25"
		expected := &model.TaskSuggestion{
			Title:            "Prepare backend deployment",
			Description:      "Prepare the application for production deployment.",
			Priority:         model.PriorityHigh,
			SuggestedDueDate: &due,
			Subtasks: []model.SubtaskSuggestion{
				{Title: "Configure production database"},
				{Title: "Set up Docker"},
				{Title: "Test deployment"},
			},
		}

		mockSvc.On("SuggestTask", mock.Anything, "Prepare backend deployment by Friday").
			Return(expected, nil)

		body, _ := json.Marshal(handler.SuggestTaskRequest{
			Description: "Prepare backend deployment by Friday",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/suggest-task", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		require.Equal(t, http.StatusOK, w.Code)
		var resp model.TaskSuggestion
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		assert.Equal(t, expected.Title, resp.Title)
		assert.Equal(t, expected.Priority, resp.Priority)
		require.NotNil(t, resp.SuggestedDueDate)
		assert.Equal(t, "2026-12-25", *resp.SuggestedDueDate)
		assert.Len(t, resp.Subtasks, 3)
		mockSvc.AssertExpectations(t)
	})

	t.Run("Failure: 400 Bad Request when description missing", func(t *testing.T) {
		mockSvc := new(MockAIService)
		router := setupAIRouter(mockSvc)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/suggest-task", bytes.NewReader([]byte(`{}`)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("Failure: 503 Service Unavailable without leaking internal error details", func(t *testing.T) {
		mockSvc := new(MockAIService)
		router := setupAIRouter(mockSvc)

		mockSvc.On("SuggestTask", mock.Anything, "Deploy app").
			Return(nil, service.ErrAIServiceUnavailable)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/suggest-task", bytes.NewReader([]byte(`{"description":"Deploy app"}`)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusServiceUnavailable, w.Code)
		assert.NotContains(t, w.Body.String(), "11434")
		mockSvc.AssertExpectations(t)
	})

	t.Run("Failure: 504 Gateway Timeout on ErrAITimeout", func(t *testing.T) {
		mockSvc := new(MockAIService)
		router := setupAIRouter(mockSvc)

		mockSvc.On("SuggestTask", mock.Anything, "Deploy app").
			Return(nil, service.ErrAITimeout)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/suggest-task", bytes.NewReader([]byte(`{"description":"Deploy app"}`)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusGatewayTimeout, w.Code)
		mockSvc.AssertExpectations(t)
	})

	t.Run("Failure: 502 Bad Gateway on ErrInvalidAIResponse", func(t *testing.T) {
		mockSvc := new(MockAIService)
		router := setupAIRouter(mockSvc)

		mockSvc.On("SuggestTask", mock.Anything, "Deploy app").
			Return(nil, service.ErrInvalidAIResponse)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/suggest-task", bytes.NewReader([]byte(`{"description":"Deploy app"}`)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusBadGateway, w.Code)
		mockSvc.AssertExpectations(t)
	})

	t.Run("Failure: 499 Client Closed Request on ErrAIRequestCanceled", func(t *testing.T) {
		mockSvc := new(MockAIService)
		router := setupAIRouter(mockSvc)

		mockSvc.On("SuggestTask", mock.Anything, "Deploy app").
			Return(nil, service.ErrAIRequestCanceled)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/suggest-task", bytes.NewReader([]byte(`{"description":"Deploy app"}`)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, 499, w.Code)
		assert.NotContains(t, w.Body.String(), "ollama")
		mockSvc.AssertExpectations(t)
	})

	t.Run("Failure: 500 Internal Server Error on ErrAIUnexpected without leaking details", func(t *testing.T) {
		mockSvc := new(MockAIService)
		router := setupAIRouter(mockSvc)

		mockSvc.On("SuggestTask", mock.Anything, "Deploy app").
			Return(nil, service.ErrAIUnexpected)

		req := httptest.NewRequest(http.MethodPost, "/api/v1/ai/suggest-task", bytes.NewReader([]byte(`{"description":"Deploy app"}`)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)

		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.NotContains(t, w.Body.String(), "ollama")
		mockSvc.AssertExpectations(t)
	})
}
