package service

import (
	"regexp"
	"strings"
	"time"
)

var (
	dayAfterTomorrowRe = regexp.MustCompile(`\bday\s+after\s+tomorrow\b`)
	tomorrowRe         = regexp.MustCompile(`\btomorrow\b`)
	todayRe            = regexp.MustCompile(`\b(today|tonight|eod|end\s+of\s+day)\b`)
	nextWeekdayRe      = regexp.MustCompile(`\bnext\s+(monday|tuesday|wednesday|thursday|friday|saturday|sunday)\b`)
	relativeWeekdayRe  = regexp.MustCompile(`\b(?:by|on|this|before|due|until|for)\s+(monday|tuesday|wednesday|thursday|friday|saturday|sunday)\b`)

	// dateHintRe checks whether the user text contains any plausible date or deadline clue
	// so we can clear hallucinated dates when no deadline was mentioned.
	dateHintRe = regexp.MustCompile(`(?i)\b(` +
		`monday|tuesday|wednesday|thursday|friday|saturday|sunday|` +
		`january|february|march|april|june|july|august|september|october|november|december|` +
		`jan|feb|mar|apr|jun|jul|aug|sep|sept|oct|nov|dec|` +
		`may\s+\d{1,2}|` +
		`today|tomorrow|tonight|yesterday|` +
		`next\s+week|this\s+week|end\s+of\s+week|eow|eod|end\s+of\s+day|` +
		`next\s+month|this\s+month|` +
		`in\s+\d+\s+(?:day|days|week|weeks|month|months)|` +
		`deadline|due\s+(?:date|by|on|in)|` +
		`\d{4}-\d{2}-\d{2}|\d{1,2}[/-]\d{1,2}|\d{1,2}(?:st|nd|rd|th)` +
		`)\b`)
)

var weekdayByName = map[string]time.Weekday{
	"sunday":    time.Sunday,
	"monday":    time.Monday,
	"tuesday":   time.Tuesday,
	"wednesday": time.Wednesday,
	"thursday":  time.Thursday,
	"friday":    time.Friday,
	"saturday":  time.Saturday,
}

func dateOnly(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// resolveRelativeDueDate deterministically resolves unambiguous relative deadline phrases
// against today's calendar date so LLM arithmetic mistakes cannot produce wrong weekdays.
func resolveRelativeDueDate(input string, today time.Time) (string, bool) {
	lower := strings.ToLower(input)
	base := dateOnly(today)

	if dayAfterTomorrowRe.MatchString(lower) {
		return base.AddDate(0, 0, 2).Format(dateLayout), true
	}
	if tomorrowRe.MatchString(lower) {
		return base.AddDate(0, 0, 1).Format(dateLayout), true
	}
	if todayRe.MatchString(lower) {
		return base.Format(dateLayout), true
	}

	if m := nextWeekdayRe.FindStringSubmatch(lower); len(m) == 2 {
		target := weekdayByName[m[1]]
		daysAhead := (int(target) - int(base.Weekday()) + 7) % 7
		if daysAhead == 0 {
			daysAhead = 7
		}
		return base.AddDate(0, 0, daysAhead).Format(dateLayout), true
	}

	if m := relativeWeekdayRe.FindStringSubmatch(lower); len(m) == 2 {
		target := weekdayByName[m[1]]
		daysAhead := (int(target) - int(base.Weekday()) + 7) % 7
		return base.AddDate(0, 0, daysAhead).Format(dateLayout), true
	}

	return "", false
}

func hasDateHint(input string) bool {
	return dateHintRe.MatchString(input)
}

// applyDueDateSafeguard enforces deterministic calendar dates for recognized relative phrases
// and clears invented dates when the user input mentions no deadline.
func applyDueDateSafeguard(input string, today time.Time, suggested *string) *string {
	if resolved, ok := resolveRelativeDueDate(input, today); ok {
		return &resolved
	}
	if !hasDateHint(input) {
		return nil
	}
	return suggested
}
