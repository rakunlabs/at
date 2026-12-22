package pricing

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Rule is a conditional rate that replaces a model's base prices for one
// request. Every condition that is set must hold; the first matching rule of a
// model wins and applies to all tokens of the request.
type Rule struct {
	// InputTokensOver matches requests with more input tokens than this,
	// counting prompt-cache reads and writes.
	InputTokensOver int `json:"input_tokens_over,omitempty"`
	// Days limits the rule to UTC weekdays ("mon" … "sun"); empty means all.
	Days []string `json:"days,omitempty"`
	// UTC lists "HH:MM-HH:MM" windows, start inclusive and end exclusive.
	// "24:00" is a valid end; a window cannot cross midnight.
	UTC []string `json:"utc,omitempty"`
	// ExceptDates are UTC dates (YYYY-MM-DD) on which the rule never applies.
	ExceptDates []string `json:"except_dates,omitempty"`

	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

const (
	maxRules           = 20
	maxRuleWindows     = 24
	maxRuleExceptDates = 400
)

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Scheduled reports whether the rule depends on when the request was sent.
func (r Rule) Scheduled() bool {
	return len(r.Days) > 0 || len(r.UTC) > 0
}

// Matches reports whether the rule prices a request with this many input
// tokens that was sent at the given time.
func (r Rule) Matches(inputTokens int, at time.Time) bool {
	if r.InputTokensOver > 0 && inputTokens <= r.InputTokensOver {
		return false
	}
	at = at.UTC()
	if len(r.Days) > 0 && !slices.Contains(r.Days, weekdays[at.Weekday()]) {
		return false
	}
	if slices.Contains(r.ExceptDates, at.Format(time.DateOnly)) {
		return false
	}
	if len(r.UTC) == 0 {
		return true
	}
	minute := at.Hour()*60 + at.Minute()
	for _, window := range r.UTC {
		start, end, err := parseWindow(window)
		if err == nil && minute >= start && minute < end {
			return true
		}
	}
	return false
}

// MatchRule returns the first rule that prices the request.
func MatchRule(rules []Rule, inputTokens int, at time.Time) (Rule, bool) {
	for _, r := range rules {
		if r.complete() && r.Matches(inputTokens, at) {
			return r, true
		}
	}
	return Rule{}, false
}

// SameRules compares two rule lists; nil and empty are equal.
func SameRules(a, b []Rule) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(left) == string(right)
}

// ValidateRules checks conditions and prices of every rule.
func ValidateRules(rules []Rule) error {
	if len(rules) > maxRules {
		return fmt.Errorf("at most %d pricing rules are allowed", maxRules)
	}
	for i, r := range rules {
		if err := r.validate(); err != nil {
			return fmt.Errorf("pricing rule %d: %w", i+1, err)
		}
	}
	return nil
}

func (r Rule) complete() bool {
	return r.Input != nil && r.Output != nil && r.CacheRead != nil && r.CacheWrite != nil
}

func (r Rule) validate() error {
	if r.InputTokensOver < 0 {
		return fmt.Errorf("input_tokens_over cannot be negative")
	}
	if r.InputTokensOver == 0 && !r.Scheduled() {
		return fmt.Errorf("set input_tokens_over, days or utc")
	}
	if len(r.ExceptDates) > 0 && !r.Scheduled() {
		return fmt.Errorf("except_dates needs days or utc")
	}
	for i, day := range r.Days {
		if !slices.Contains(weekdays, day) || slices.Contains(r.Days[:i], day) {
			return fmt.Errorf("invalid or repeated day %q (use mon, tue, wed, thu, fri, sat, sun)", day)
		}
	}
	if len(r.UTC) > maxRuleWindows || len(r.ExceptDates) > maxRuleExceptDates {
		return fmt.Errorf("too many utc windows or except_dates")
	}
	for _, window := range r.UTC {
		if _, _, err := parseWindow(window); err != nil {
			return err
		}
	}
	for _, date := range r.ExceptDates {
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			return fmt.Errorf("invalid except_dates entry %q (use YYYY-MM-DD)", date)
		}
	}
	if !r.complete() {
		return fmt.Errorf("input, output, cache_read and cache_write are required")
	}
	for _, v := range []*float64{r.Input, r.Output, r.CacheRead, r.CacheWrite} {
		if *v < 0 || math.IsNaN(*v) || math.IsInf(*v, 0) {
			return fmt.Errorf("prices must be non-negative finite numbers")
		}
	}
	return nil
}

func parseWindow(window string) (start, end int, err error) {
	from, to, ok := strings.Cut(window, "-")
	if ok {
		start, ok = parseClock(from)
	}
	if ok {
		end, ok = parseClock(to)
	}
	if !ok || start >= end {
		return 0, 0, fmt.Errorf("invalid utc window %q (use HH:MM-HH:MM within one day)", window)
	}
	return start, end, nil
}

func parseClock(s string) (int, bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, false
	}
	hour, errH := strconv.ParseUint(s[:2], 10, 8)
	minute, errM := strconv.ParseUint(s[3:], 10, 8)
	if errH != nil || errM != nil || minute > 59 || hour > 24 || (hour == 24 && minute != 0) {
		return 0, false
	}
	return int(hour)*60 + int(minute), true
}
