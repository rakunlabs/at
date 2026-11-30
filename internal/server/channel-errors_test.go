package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func TestChannelErrorMapping(t *testing.T) {
	tests := []struct {
		name    string
		err     error
		status  int
		message string
	}{
		{"not found", service.ErrChannelNotFound, http.StatusNotFound, "channel not found"},
		{"message gone", fmt.Errorf("edit: %w", service.ErrChannelMessageGone), http.StatusNotFound, "message not found"},
		{"name conflict", service.ErrChannelNameConflict, http.StatusConflict, service.ErrChannelNameConflict.Error()},
		{"archived", service.ErrChannelArchived, http.StatusConflict, service.ErrChannelArchived.Error()},
		{"notes conflict", service.ErrChannelNotesConflict, http.StatusConflict, service.ErrChannelNotesConflict.Error()},
		{"approval closed", service.ErrChannelApprovalClosed, http.StatusConflict, service.ErrChannelApprovalClosed.Error()},
		{"invalid", service.ChannelInvalid("topic is too long"), http.StatusBadRequest, "topic is too long"},
		{"storage", fmt.Errorf("%w: file storage is misconfigured", service.ErrChannelStorage), http.StatusServiceUnavailable, "file storage is misconfigured"},
		{"forbidden", service.ChannelForbidden("only channel owners can rename this channel"), http.StatusForbidden, "only channel owners can rename this channel"},
		{"workspace denied", service.ErrAccessDenied, http.StatusForbidden, "workspace access denied"},
		{"unexpected", errors.New("pq: connection reset"), http.StatusInternalServerError, "channel operation failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			channelError(w, httptest.NewRequest(http.MethodGet, "/api/v1/channels/x", nil), tt.err)
			if w.Code != tt.status || !strings.Contains(w.Body.String(), tt.message) {
				t.Fatalf("got %d %s, want %d %q", w.Code, w.Body.String(), tt.status, tt.message)
			}
			if strings.Contains(w.Body.String(), "pq:") {
				t.Fatalf("internal error leaked: %s", w.Body.String())
			}
		})
	}
}

func TestChannelForbiddenMatchesAccessDenied(t *testing.T) {
	err := fmt.Errorf("lock: %w", service.ChannelForbidden("only members can change this channel"))
	if !errors.Is(err, service.ErrAccessDenied) {
		t.Fatal("a channel refusal must still be an access error")
	}
	var forbidden *service.ChannelForbiddenError
	if !errors.As(err, &forbidden) || forbidden.Reason != "only members can change this channel" {
		t.Fatalf("reason lost: %v", err)
	}
}

func TestChannelRunErrorTextHidesInternals(t *testing.T) {
	raw := `upstream 500: {"error":"internal","request_id":"req_secret"}`
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"raw provider error", errors.New(raw), "Details are in the trace"},
		{"rate limit", fmt.Errorf("chat: %w", &service.RateLimitError{StatusCode: 429, Provider: "openai"}), "busy or out of quota"},
		{"deadline", fmt.Errorf("chat: %w", context.DeadlineExceeded), "did not answer in time"},
		{"setup", agentSetupError{"agent has no provider configured"}, "agent has no provider configured"},
		{"guardrail", &service.GuardrailError{PolicyName: "pii", Check: "input", Message: "blocked"}, `guardrail "pii"`},
		{"denied", fmt.Errorf("%w: providers.use", service.ErrAccessDenied), "not allowed to run this agent"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := channelRunErrorText(tt.err)
			if !strings.Contains(got, tt.want) || strings.Contains(got, "req_secret") {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
	if got := channelRunEventErrorText("LLM error: " + raw); strings.Contains(got, "req_secret") {
		t.Fatalf("event error leaked: %q", got)
	}
	if got := channelRunEventErrorText("Budget exceeded: monthly limit"); got != "Budget exceeded: monthly limit" {
		t.Fatalf("budget reason lost: %q", got)
	}
}
