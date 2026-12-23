// Package mailer sends email through SMTP or Nightmail: the installation's
// security notices, the Email workflow step and the send_email tool.
package mailer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

// temporaryError marks a failure that is safe to retry with the same message.
type temporaryError struct{ error }

func (e temporaryError) Unwrap() error { return e.error }

// ErrDisabled means the installation does not send email.
var ErrDisabled = errors.New("email is not configured")

const (
	sendTimeout     = 30 * time.Second
	fileSendTimeout = 5 * time.Minute
	sendTries       = 3
)

// Service reads the settings at delivery time, so a change applies on every
// replica without a restart. Queued mail is best effort and lost on shutdown.
type Service struct {
	store      service.MailSettingsStorer
	queue      chan func(context.Context) (Message, error)
	retryDelay time.Duration
}

func NewService(store service.MailSettingsStorer) *Service {
	return &Service{store: store, queue: make(chan func(context.Context) (Message, error), 256), retryDelay: 5 * time.Second}
}

func (s *Service) Start(ctx context.Context) {
	for range 2 {
		go func() {
			for {
				select {
				case <-ctx.Done():
					return
				case build := <-s.queue:
					s.deliver(ctx, build)
				}
			}
		}()
	}
}

func (s *Service) deliver(ctx context.Context, build func(context.Context) (Message, error)) {
	buildCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	m, err := build(buildCtx)
	cancel()
	if err != nil {
		slog.Error("prepare email failed", "error", err.Error())
		return
	}
	if len(m.To) == 0 {
		return
	}
	m.ID = ulid.Make().String()
	for try := 1; ; try++ {
		err = s.Send(ctx, m)
		if err == nil || errors.Is(err, ErrDisabled) {
			return
		}
		var temporary temporaryError
		if try == sendTries || !errors.As(err, &temporary) {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(try) * s.retryDelay):
		}
	}
	slog.Error("send email failed", "subject", m.Subject, "error", err.Error())
}

// Enabled reports whether email can be sent. A read failure counts as disabled.
func (s *Service) Enabled(ctx context.Context) bool {
	settings, err := s.store.GetMailSettings(ctx)
	if err != nil {
		slog.Error("read email settings failed", "error", err.Error())
		return false
	}
	return settings.Enabled
}

// Enqueue schedules a message without blocking the caller. build runs in the
// background; a message without a recipient is skipped.
func (s *Service) Enqueue(build func(context.Context) (Message, error)) {
	select {
	case s.queue <- build:
	default:
		slog.Warn("email queue full; message dropped")
	}
}

// Send delivers one message now with the saved settings.
func (s *Service) Send(ctx context.Context, m Message) error {
	settings, err := s.store.GetMailSettings(ctx)
	if err != nil {
		return fmt.Errorf("read email settings: %w", err)
	}
	if !settings.Enabled {
		return ErrDisabled
	}
	return Send(ctx, settings.MailServer, m)
}

// Send delivers one message through the given server.
func Send(ctx context.Context, server service.MailServer, m Message) error {
	if err := Validate(server, m); err != nil {
		return err
	}
	if m.ID == "" {
		m.ID = ulid.Make().String()
	}
	timeout := sendTimeout
	if m.files() > 0 {
		timeout = fileSendTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	switch server.Provider {
	case service.MailProviderSMTP:
		return sendSMTP(ctx, server, m)
	case service.MailProviderNightmail:
		return sendNightmail(ctx, server, m)
	}
	return fmt.Errorf("unknown email provider %q", server.Provider)
}
