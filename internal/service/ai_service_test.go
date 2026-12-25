package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/model"
	"github.com/blockaryan/taskflow/internal/service"
)

// MockOllamaClient mocks infra.OllamaClient so unit tests run without a live Ollama server.
type MockOllamaClient struct {
	mock.Mock
}

func (m *MockOllamaClient) Chat(ctx context.Context, messages []infra.OllamaMessage, jsonSchema json.RawMessage) (string, error) {
	args := m.Called(ctx, messages, jsonSchema)
	return args.String(0), args.Error(1)
}

func TestAIService_SuggestTask(t *testing.T) {
	ctx := context.Background()

	testCases := []struct {
		name        string
		description string
		mockResp    string
		mockErr     error
		skipMock    bool
		expectedErr error
		checkResult func(t *testing.T, res *model.TaskSuggestion)
	}{
		{
			name:        "Success: valid AI-generated JSON with due date and subtasks",
			description: "Prepare backend deployment by Friday. Configure database, set up Docker and test deployment.",
			mockResp: `{
				"title": "  Prepare backend deployment  ",
				"description": "Prepare the application for production deployment.",
				"priority": "HIGH",
				"suggested_due_date": "2026-12-25",
				"subtasks": [
					{"title": "Configure production database"},
					{"title": "Set up Docker"},
					{"title": "Test deployment"}
				]
			}`,
			checkResult: func(t *testing.T, res *model.TaskSuggestion) {
				require.NotNil(t, res)
				assert.Equal(t, "Prepare backend deployment", res.Title)
				assert.Equal(t, "Prepare the application for production deployment.", res.Description)
				assert.Equal(t, model.PriorityHigh, res.Priority)
				require.NotNil(t, res.SuggestedDueDate)
				assert.Equal(t, "2026-12-25", *res.SuggestedDueDate)
				require.Len(t, res.Subtasks, 3)
				assert.Equal(t, "Configure production database", res.Subtasks[0].Title)
			},
		},
		{
			name:        "Success: valid AI JSON with null due date and missing subtasks normalized to empty slice",
			description: "Clean up old branches",
			mockResp: `{
				"title": "Clean up old git branches",
				"description": "Delete merged feature branches.",
				"priority": "low",
				"suggested_due_date": null
			}`,
			checkResult: func(t *testing.T, res *model.TaskSuggestion) {
				require.NotNil(t, res)
				assert.Nil(t, res.SuggestedDueDate)
				assert.NotNil(t, res.Subtasks)
				assert.Empty(t, res.Subtasks)
			},
		},
		{
			name:        "Failure: empty user description",
			description: "   ",
			skipMock:    true,
			expectedErr: service.ErrInvalidAIInput,
		},
		{
			name:        "Failure: missing title in AI response",
			description: "Do something",
			mockResp:    `{"title":"   ","description":"desc","priority":"medium","subtasks":[]}`,
			expectedErr: service.ErrInvalidAIResponse,
		},
		{
			name:        "Failure: invalid priority in AI response",
			description: "Urgent task",
			mockResp:    `{"title":"Fix prod","description":"desc","priority":"urgent","subtasks":[]}`,
			expectedErr: service.ErrInvalidAIResponse,
		},
		{
			name:        "Failure: empty subtask title in AI response",
			description: "Ship feature",
			mockResp:    `{"title":"Ship feature","description":"desc","priority":"high","subtasks":[{"title":"   "}]}`,
			expectedErr: service.ErrInvalidAIResponse,
		},
		{
			name:        "Failure: invalid due date format",
			description: "Finish report by Friday",
			mockResp:    `{"title":"Finish report","description":"desc","priority":"medium","suggested_due_date":"Friday","subtasks":[]}`,
			expectedErr: service.ErrInvalidAIResponse,
		},
		{
			name:        "Failure: malformed JSON from model",
			description: "Write docs",
			mockResp:    `Sure! Here is your JSON: {not valid json`,
			expectedErr: service.ErrInvalidAIResponse,
		},
		{
			name:        "Failure: Ollama unavailable",
			description: "Deploy app",
			mockErr:     infra.ErrOllamaUnavailable,
			expectedErr: service.ErrAIServiceUnavailable,
		},
		{
			name:        "Failure: Ollama timeout",
			description: "Deploy app",
			mockErr:     infra.ErrOllamaTimeout,
			expectedErr: service.ErrAITimeout,
		},
		{
			name:        "Failure: Ollama request canceled",
			description: "Deploy app",
			mockErr:     infra.ErrOllamaCanceled,
			expectedErr: service.ErrAIRequestCanceled,
		},
		{
			name:        "Failure: Ollama bad response maps to ErrInvalidAIResponse",
			description: "Deploy app",
			mockErr:     infra.ErrOllamaBadResponse,
			expectedErr: service.ErrInvalidAIResponse,
		},
		{
			name:        "Failure: unexpected Ollama request failure maps to ErrAIUnexpected",
			description: "Deploy app",
			mockErr:     infra.ErrOllamaRequestFailed,
			expectedErr: service.ErrAIUnexpected,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			mockClient := new(MockOllamaClient)
			if !tc.skipMock {
				mockClient.On("Chat", mock.Anything, mock.AnythingOfType("[]infra.OllamaMessage"), mock.MatchedBy(func(s json.RawMessage) bool {
					return len(s) > 0
				})).Return(tc.mockResp, tc.mockErr)
			}

			svc := service.NewAIService(mockClient, 5*time.Second)
			res, err := svc.SuggestTask(ctx, tc.description)

			if tc.expectedErr != nil {
				require.ErrorIs(t, err, tc.expectedErr)
				assert.Nil(t, res)
			} else {
				require.NoError(t, err)
				tc.checkResult(t, res)
			}

			mockClient.AssertExpectations(t)
		})
	}
}
