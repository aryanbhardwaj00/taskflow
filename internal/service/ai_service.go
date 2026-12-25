package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/blockaryan/taskflow/internal/infra"
	"github.com/blockaryan/taskflow/internal/model"
)

const (
	maxAIDescriptionLength = 2000
	defaultAITimeout       = 30 * time.Second
	dateLayout             = "2006-01-02"
)

var (
	// ErrInvalidAIInput indicates the user's natural-language input failed validation.
	ErrInvalidAIInput = errors.New("task description must be non-empty and at most 2000 characters")
	// ErrAIRequestCanceled indicates the caller canceled the AI suggestion request.
	ErrAIRequestCanceled = errors.New("AI suggestion request was canceled")
	// ErrAIServiceUnavailable indicates the local LLM provider could not be reached.
	ErrAIServiceUnavailable = errors.New("AI assistant is temporarily unavailable")
	// ErrAITimeout indicates the AI suggestion request exceeded its timeout.
	ErrAITimeout = errors.New("AI suggestion request timed out")
	// ErrInvalidAIResponse indicates the model returned malformed or invalid JSON output.
	ErrInvalidAIResponse = errors.New("AI assistant returned an invalid suggestion")
	// ErrAIUnexpected indicates an unexpected internal error while calling the AI provider.
	ErrAIUnexpected = errors.New("unexpected AI assistant error")
)

// AIService generates structured, validated task suggestions from natural language.
type AIService interface {
	SuggestTask(ctx context.Context, description string) (*model.TaskSuggestion, error)
}

type aiService struct {
	ollamaClient infra.OllamaClient
	timeout      time.Duration
	now          func() time.Time
}

// NewAIService constructs an AIService backed by a reusable OllamaClient.
func NewAIService(ollamaClient infra.OllamaClient, timeout time.Duration) AIService {
	if timeout <= 0 {
		timeout = defaultAITimeout
	}

	return &aiService{
		ollamaClient: ollamaClient,
		timeout:      timeout,
		now:          time.Now,
	}
}

// SuggestTask calls Ollama with a strict JSON schema, parses the output into model.TaskSuggestion,
// validates every field, and applies deterministic calendar safeguards before returning.
func (s *aiService) SuggestTask(ctx context.Context, description string) (*model.TaskSuggestion, error) {
	cleanInput := strings.TrimSpace(description)
	if cleanInput == "" || len([]rune(cleanInput)) > maxAIDescriptionLength {
		return nil, ErrInvalidAIInput
	}

	if s.ollamaClient == nil {
		return nil, ErrAIServiceUnavailable
	}

	now := s.now()
	reqCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()

	messages := []infra.OllamaMessage{
		{
			Role:    "system",
			Content: buildTaskSuggestionSystemPrompt(now),
		},
		{
			Role:    "user",
			Content: cleanInput,
		},
	}

	rawContent, err := s.ollamaClient.Chat(reqCtx, messages, taskSuggestionJSONSchema)
	if err != nil {
		switch {
		case errors.Is(err, infra.ErrOllamaCanceled), errors.Is(err, context.Canceled), errors.Is(ctx.Err(), context.Canceled):
			return nil, fmt.Errorf("%w: %w", ErrAIRequestCanceled, err)
		case errors.Is(err, infra.ErrOllamaTimeout), errors.Is(err, context.DeadlineExceeded), errors.Is(reqCtx.Err(), context.DeadlineExceeded):
			return nil, fmt.Errorf("%w: %w", ErrAITimeout, err)
		case errors.Is(err, infra.ErrOllamaUnavailable):
			return nil, fmt.Errorf("%w: %w", ErrAIServiceUnavailable, err)
		case errors.Is(err, infra.ErrOllamaBadResponse):
			return nil, fmt.Errorf("%w: %w", ErrInvalidAIResponse, err)
		default:
			return nil, fmt.Errorf("%w: %w", ErrAIUnexpected, err)
		}
	}

	suggestion, err := parseAndValidateSuggestion(rawContent)
	if err != nil {
		return nil, err
	}

	suggestion.SuggestedDueDate = applyDueDateSafeguard(cleanInput, now, suggestion.SuggestedDueDate)
	return suggestion, nil
}

func parseAndValidateSuggestion(rawJSON string) (*model.TaskSuggestion, error) {
	var suggestion model.TaskSuggestion
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawJSON)), &suggestion); err != nil {
		return nil, fmt.Errorf("%w: malformed JSON", ErrInvalidAIResponse)
	}

	suggestion.Title = strings.TrimSpace(suggestion.Title)
	if suggestion.Title == "" {
		return nil, fmt.Errorf("%w: title is required", ErrInvalidAIResponse)
	}

	suggestion.Description = strings.TrimSpace(suggestion.Description)

	priority := model.TaskPriority(strings.ToLower(strings.TrimSpace(string(suggestion.Priority))))
	switch priority {
	case model.PriorityLow, model.PriorityMedium, model.PriorityHigh:
		suggestion.Priority = priority
	default:
		return nil, fmt.Errorf("%w: invalid priority", ErrInvalidAIResponse)
	}

	if suggestion.SuggestedDueDate != nil {
		dueStr := strings.TrimSpace(*suggestion.SuggestedDueDate)
		if dueStr == "" {
			suggestion.SuggestedDueDate = nil
		} else {
			if _, err := time.Parse(dateLayout, dueStr); err != nil {
				return nil, fmt.Errorf("%w: invalid due date", ErrInvalidAIResponse)
			}
			suggestion.SuggestedDueDate = &dueStr
		}
	}

	if suggestion.Subtasks == nil {
		suggestion.Subtasks = []model.SubtaskSuggestion{}
	}
	for i := range suggestion.Subtasks {
		title := strings.TrimSpace(suggestion.Subtasks[i].Title)
		if title == "" {
			return nil, fmt.Errorf("%w: subtask title cannot be empty", ErrInvalidAIResponse)
		}
		suggestion.Subtasks[i].Title = title
	}

	return &suggestion, nil
}
