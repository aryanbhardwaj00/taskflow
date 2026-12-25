package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// taskSuggestionJSONSchema is passed to Ollama's `format` parameter so the model
// is constrained to return valid JSON matching model.TaskSuggestion.
var taskSuggestionJSONSchema = json.RawMessage(`{
	"type": "object",
	"properties": {
		"title": { "type": "string" },
		"description": { "type": "string" },
		"priority": { "type": "string", "enum": ["low", "medium", "high"] },
		"suggested_due_date": { "type": ["string", "null"] },
		"subtasks": {
			"type": "array",
			"items": {
				"type": "object",
				"properties": {
					"title": { "type": "string" }
				},
				"required": ["title"],
				"additionalProperties": false
			}
		}
	},
	"required": ["title", "description", "priority", "subtasks"],
	"additionalProperties": false
}`)

func buildUpcomingCalendar(today time.Time, days int) string {
	base := dateOnly(today)
	var b strings.Builder
	for i := 0; i < days; i++ {
		d := base.AddDate(0, 0, i)
		label := ""
		switch i {
		case 0:
			label = " (today)"
		case 1:
			label = " (tomorrow)"
		}
		fmt.Fprintf(&b, "- %s = %s%s\n", d.Format(dateLayout), d.Weekday().String(), label)
	}
	return b.String()
}

func buildTaskSuggestionSystemPrompt(today time.Time) string {
	base := dateOnly(today)
	calendar := buildUpcomingCalendar(base, 14)

	return fmt.Sprintf(`You are a task planning assistant for TaskFlow.
Current date: %s (%s).

Reference calendar (use this exact lookup table; do NOT calculate or guess dates or weekdays):
%s
Convert the user's natural-language task note into a single JSON object with:
- "title": short, clear action-oriented task title (non-empty).
- "description": concise summary of the task goal.
- "priority": exactly one of "low", "medium", or "high".
- "suggested_due_date": YYYY-MM-DD or null.
- "subtasks": array of objects {"title": "..."} listing concrete actionable steps with non-empty titles.

Strict rules for "suggested_due_date":
- Always resolve relative dates ("today", "tomorrow", "by Friday", "next Monday", etc.) strictly using the reference calendar above.
- Never guess or invent a due date or weekday.
- If no deadline is mentioned, or the date cannot be confidently determined, return null.

Return ONLY the JSON object. Do not include markdown fences or extra commentary.`,
		base.Format(dateLayout),
		base.Weekday().String(),
		calendar,
	)
}
