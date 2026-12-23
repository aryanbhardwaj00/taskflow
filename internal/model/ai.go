package model

// SubtaskSuggestion represents a single suggested subtask returned by the AI assistant.
type SubtaskSuggestion struct {
	Title string `json:"title"`
}

// TaskSuggestion represents an AI-generated, validated task suggestion.
// Suggestions are returned to the client for review and are not persisted automatically.
type TaskSuggestion struct {
	Title            string              `json:"title"`
	Description      string              `json:"description"`
	Priority         TaskPriority        `json:"priority"`
	SuggestedDueDate *string             `json:"suggested_due_date,omitempty"`
	Subtasks         []SubtaskSuggestion `json:"subtasks"`
}
