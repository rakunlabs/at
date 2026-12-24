package server

import (
	"context"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func TestUsageMeterReceivesOnlyRealCalls(t *testing.T) {
	var cost float64
	calls := 0
	ctx := contextWithUsageMeter(t.Context(), func(_ context.Context, _ service.Usage, cents float64, priced bool) {
		calls++
		if priced {
			cost += cents
		}
	})
	meterUsage(ctx, service.Usage{PromptTokens: 10}, 1.5, true)
	meterUsage(ctx, service.Usage{CacheReadTokens: 10}, 0.5, true)
	meterUsage(ctx, service.Usage{}, 0, true) // a failed call used nothing
	meterUsage(t.Context(), service.Usage{PromptTokens: 10}, 9, true)
	if calls != 2 || cost != 2 {
		t.Fatalf("calls=%d cost=%v", calls, cost)
	}
}
