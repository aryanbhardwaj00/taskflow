package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blockaryan/taskflow/internal/infra"
)

type stubOllamaClient struct {
	resp       string
	err        error
	lastSystem string
}

func (s *stubOllamaClient) Chat(_ context.Context, messages []infra.OllamaMessage, _ json.RawMessage) (string, error) {
	if len(messages) > 0 {
		s.lastSystem = messages[0].Content
	}
	return s.resp, s.err
}

func TestBuildTaskSuggestionSystemPrompt_IncludesAccurateCalendar(t *testing.T) {
	// Tuesday, December 22, 2026
	today := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	require.Equal(t, time.Tuesday, today.Weekday())

	prompt := buildTaskSuggestionSystemPrompt(today)
	assert.Contains(t, prompt, "2026-12-22 = Tuesday (today)")
	assert.Contains(t, prompt, "2026-12-23 = Wednesday (tomorrow)")
	assert.Contains(t, prompt, "2026-12-24 = Thursday")
	assert.Contains(t, prompt, "2026-12-25 = Friday")
	assert.Contains(t, prompt, "2026-12-28 = Monday")
	assert.Contains(t, prompt, "Never guess or invent a due date or weekday.")
}

func TestAIService_RelativeDueDateSafeguards(t *testing.T) {
	// Wednesday, December 23, 2026
	wednesday := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	require.Equal(t, time.Wednesday, wednesday.Weekday())

	// Tuesday, December 22, 2026 (matches the reported Friday -> Dec 24 bug)
	tuesday := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	require.Equal(t, time.Tuesday, tuesday.Weekday())

	testCases := []struct {
		name            string
		today           time.Time
		input           string
		llmDueDate      string // JSON value inserted into suggested_due_date
		expectedDate    *string
		expectedWeekday time.Weekday
	}{
		{
			name:            "By Friday corrects wrong Thursday date (from Tuesday)",
			today:           tuesday,
			input:           "Finish this task by Friday.",
			llmDueDate:      `"2026-12-24"`, // Thursday (wrong!)
			expectedDate:    ptr("2026-12-25"),
			expectedWeekday: time.Friday,
		},
		{
			name:            "By Friday resolves accurately (from Wednesday)",
			today:           wednesday,
			input:           "Finish this task by Friday.",
			llmDueDate:      `"2026-12-24"`,
			expectedDate:    ptr("2026-12-25"),
			expectedWeekday: time.Friday,
		},
		{
			name:            "Tomorrow resolves accurately",
			today:           wednesday,
			input:           "Complete this task tomorrow.",
			llmDueDate:      `null`,
			expectedDate:    ptr("2026-12-24"),
			expectedWeekday: time.Thursday,
		},
		{
			name:            "Next Monday resolves accurately",
			today:           wednesday,
			input:           "Complete this task next Monday.",
			llmDueDate:      `"2026-12-29"`, // Tuesday (wrong!)
			expectedDate:    ptr("2026-12-28"),
			expectedWeekday: time.Monday,
		},
		{
			name:         "No deadline clears hallucinated date",
			today:        wednesday,
			input:        "Refactor the logging helper to reduce clutter.",
			llmDueDate:   `"2026-12-29"`,
			expectedDate: nil,
		},
		{
			name:         "Modal verb 'may' without deadline clears hallucinated date",
			today:        wednesday,
			input:        "This task may take some effort to clean up.",
			llmDueDate:   `"2026-12-30"`,
			expectedDate: nil,
		},
		{
			name:            "Explicit calendar date is preserved",
			today:           wednesday,
			input:           "Submit tax report by January 15, 2027.",
			llmDueDate:      `"2027-01-15"`,
			expectedDate:    ptr("2027-01-15"),
			expectedWeekday: time.Friday,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubOllamaClient{
				resp: `{"title":"Test task","description":"Test desc","priority":"medium","suggested_due_date":` + tc.llmDueDate + `,"subtasks":[]}`,
			}
			svc := &aiService{
				ollamaClient: stub,
				timeout:      5 * time.Second,
				now:          func() time.Time { return tc.today },
			}

			res, err := svc.SuggestTask(context.Background(), tc.input)
			require.NoError(t, err)
			require.NotNil(t, res)

			if tc.expectedDate == nil {
				assert.Nil(t, res.SuggestedDueDate)
				return
			}

			require.NotNil(t, res.SuggestedDueDate)
			assert.Equal(t, *tc.expectedDate, *res.SuggestedDueDate)

			parsed, parseErr := time.Parse(dateLayout, *res.SuggestedDueDate)
			require.NoError(t, parseErr)
			assert.Equal(t, tc.expectedWeekday, parsed.Weekday())
		})
	}
}

func TestResolveRelativeDueDate_NextSameWeekdayIsNextWeek(t *testing.T) {
	monday := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	require.Equal(t, time.Monday, monday.Weekday())

	date, ok := resolveRelativeDueDate("Complete this task next Monday.", monday)
	require.True(t, ok)
	assert.Equal(t, "2026-12-28", date)
}

func ptr(s string) *string { return &s }
