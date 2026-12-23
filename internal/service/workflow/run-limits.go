package workflow

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

// maxWorkflowDepth bounds how deep workflows may start each other, through
// Workflow Call steps, workflow tools or agents. Without it a workflow that
// calls itself keeps starting runs until the process is out of memory.
const maxWorkflowDepth = 10

// ErrWorkflowDepth reports a chain of nested workflows that is too deep.
var ErrWorkflowDepth = fmt.Errorf("workflows are nested more than %d levels deep; check for a workflow that calls itself", maxWorkflowDepth)

// ErrRunTimeout reports a run ended by its own time limit.
var ErrRunTimeout = errors.New("workflow exceeded its time limit")

type workflowDepthKey struct{}

// withRunLimits applies the nesting bound and the workflow's time limit.
func withRunLimits(ctx context.Context, settings *service.WorkflowSettings) (context.Context, context.CancelFunc, error) {
	depth, _ := ctx.Value(workflowDepthKey{}).(int)
	ctx = context.WithValue(ctx, workflowDepthKey{}, depth+1)
	if depth >= maxWorkflowDepth {
		return ctx, func() {}, ErrWorkflowDepth
	}
	if err := settings.Validate(); err != nil {
		return ctx, func() {}, fmt.Errorf("validation: %w", err)
	}
	if settings == nil || settings.TimeoutSeconds == 0 {
		return ctx, func() {}, nil
	}
	limit := time.Duration(settings.TimeoutSeconds) * time.Second
	ctx, cancel := context.WithTimeoutCause(ctx, limit, fmt.Errorf("%w of %s", ErrRunTimeout, limit))
	return ctx, cancel, nil
}

// explainRunError replaces a bare deadline error with the time limit that
// caused it, keeping the failing step in the message.
func explainRunError(ctx context.Context, err error) error {
	if err == nil || errors.Is(err, ErrRunTimeout) || !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if cause := context.Cause(ctx); errors.Is(cause, ErrRunTimeout) {
		return fmt.Errorf("%w: %w", cause, err)
	}
	return err
}
