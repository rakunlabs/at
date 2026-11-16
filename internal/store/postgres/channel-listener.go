package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/rakunlabs/at/internal/service"
)

var _ service.ChannelListener = (*Postgres)(nil)

// ListenChannelEvents holds one dedicated connection outside the pool,
// LISTENs on the channel notification name and calls onEvent for every
// notification until ctx ends or the connection fails. It returns once the
// LISTEN is established (ready is closed) or fails.
func (p *Postgres) ListenChannelEvents(ctx context.Context, ready func(), onEvent func(service.ChannelEvent)) error {
	if p.datasource == "" {
		return fmt.Errorf("channel listener: datasource unavailable")
	}
	conn, err := pgx.Connect(ctx, p.datasource)
	if err != nil {
		return fmt.Errorf("channel listener connect: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx)) //nolint:errcheck
	if p.schema != "" {
		if _, err := conn.Exec(ctx, "SET search_path TO "+pgx.Identifier{p.schema}.Sanitize()); err != nil {
			return fmt.Errorf("channel listener search_path: %w", err)
		}
	}
	if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{service.ChannelNotifyChannelName}.Sanitize()); err != nil {
		return fmt.Errorf("channel listener listen: %w", err)
	}
	if ready != nil {
		ready()
	}
	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("channel listener wait: %w", err)
		}
		var ev service.ChannelEvent
		if err := json.Unmarshal([]byte(n.Payload), &ev); err != nil {
			slog.Warn("channel listener: malformed notification", "error", err)
			continue
		}
		onEvent(ev)
	}
}
