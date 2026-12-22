package pricing

import (
	"os"
	"strings"
	"testing"
	"time"
)

func price(v float64) *float64 { return &v }

func testRule(edit func(*Rule)) Rule {
	r := Rule{Input: price(2), Output: price(2), CacheRead: price(2), CacheWrite: price(2)}
	edit(&r)
	return r
}

func TestRuleMatches(t *testing.T) {
	long := testRule(func(r *Rule) { r.InputTokensOver = 100 })
	peak := testRule(func(r *Rule) {
		r.Days = []string{"mon", "tue", "wed", "thu", "fri"}
		r.UTC = []string{"01:00-04:00", "06:00-10:00"}
		r.ExceptDates = []string{"2027-01-01"}
	})
	allDay := testRule(func(r *Rule) { r.UTC = []string{"00:00-24:00"} })
	for _, tt := range []struct {
		name   string
		rule   Rule
		tokens int
		at     string
		want   bool
	}{
		{"at threshold", long, 100, "2026-12-22T00:00:00Z", false},
		{"over threshold", long, 101, "2026-12-22T00:00:00Z", true},
		{"window start", peak, 0, "2026-12-22T01:00:00Z", true},
		{"window end", peak, 0, "2026-12-22T04:00:00Z", false},
		{"second window", peak, 0, "2026-12-22T09:59:59Z", true},
		{"weekend", peak, 0, "2026-12-26T02:00:00Z", false},
		{"holiday on a friday", peak, 0, "2027-01-01T02:00:00Z", false},
		{"converted to UTC", peak, 0, "2026-12-22T09:30:00+08:00", true},
		{"end of day", allDay, 0, "2026-12-22T23:59:00Z", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tt.at)
			if err != nil {
				t.Fatal(err)
			}
			if got := tt.rule.Matches(tt.tokens, at); got != tt.want {
				t.Fatalf("Matches = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestValidateRules(t *testing.T) {
	for name, edit := range map[string]func(*Rule){
		"no condition":      func(*Rule) {},
		"negative tokens":   func(r *Rule) { r.InputTokensOver = -1 },
		"unknown day":       func(r *Rule) { r.Days = []string{"monday"} },
		"repeated day":      func(r *Rule) { r.Days = []string{"mon", "mon"} },
		"crosses midnight":  func(r *Rule) { r.UTC = []string{"22:00-02:00"} },
		"malformed window":  func(r *Rule) { r.UTC = []string{"1:00-02:00"} },
		"signed clock":      func(r *Rule) { r.UTC = []string{"+1:00-02:00"} },
		"bad date":          func(r *Rule) { r.UTC = []string{"01:00-02:00"}; r.ExceptDates = []string{"2027-02-30"} },
		"dates without day": func(r *Rule) { r.InputTokensOver = 1; r.ExceptDates = []string{"2027-02-01"} },
		"missing price":     func(r *Rule) { r.InputTokensOver = 1; r.CacheWrite = nil },
		"negative price":    func(r *Rule) { r.InputTokensOver = 1; r.Input = price(-1) },
	} {
		if err := ValidateRules([]Rule{testRule(edit)}); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
	if !SameRules(nil, []Rule{}) || SameRules(nil, []Rule{testRule(func(r *Rule) { r.InputTokensOver = 1 })}) {
		t.Error("SameRules is wrong for empty lists")
	}
}

// Peak hours skip Chinese public holidays, so the list must be extended before
// it runs out. This fails from December of the last covered year on.
func TestHolidayListsAreCurrent(t *testing.T) {
	c, err := LoadProviders(os.DirFS("."))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range c.Providers {
		for _, m := range p.Models {
			if strings.Contains(m.Model, "@") {
				t.Errorf("%s/%s: use rules instead of a fixed profile", p.Provider, m.Model)
			}
			for _, r := range m.Rules {
				if n := len(r.ExceptDates); n > 0 {
					last := r.ExceptDates[n-1][:4]
					if limit := last + "-12-01"; time.Now().UTC().Format(time.DateOnly) >= limit {
						t.Errorf("%s/%s: add the holidays after %s to except_dates", p.Provider, m.Model, last)
					}
				}
			}
		}
	}
}
