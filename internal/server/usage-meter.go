package server

import (
	"context"

	"github.com/rakunlabs/at/internal/service"
)

type usageMeterKey struct{}

// usageMeter receives every model call recorded under a context: tokens and
// cost, with priced false when the model has no price.
type usageMeter func(ctx context.Context, usage service.Usage, costCents float64, priced bool)

func contextWithUsageMeter(ctx context.Context, meter usageMeter) context.Context {
	return context.WithValue(ctx, usageMeterKey{}, meter)
}

func meterUsage(ctx context.Context, usage service.Usage, costCents float64, priced bool) {
	if meter, _ := ctx.Value(usageMeterKey{}).(usageMeter); meter != nil && usage.TotalInputTokens()+usage.CompletionTokens > 0 {
		meter(ctx, usage, costCents, priced)
	}
}
