package workflow

import (
	"context"
	"fmt"

	"github.com/rakunlabs/at/internal/service"
)

// PublishedGraph returns the graph that triggers, tools and other workflows
// run: the active version, or the saved graph of a workflow that has none.
// It never falls back to the draft when the active version cannot be read,
// because the draft may hold unpublished work.
func PublishedGraph(ctx context.Context, versions service.WorkflowVersionStorer, wf *service.Workflow) (service.WorkflowGraph, *int, error) {
	if wf.ActiveVersion == nil || versions == nil {
		return wf.Graph, nil, nil
	}
	ver, err := versions.GetWorkflowVersion(ctx, wf.ID, *wf.ActiveVersion)
	if err != nil {
		return service.WorkflowGraph{}, nil, fmt.Errorf("load published version %d of workflow %q: %w", *wf.ActiveVersion, wf.Name, err)
	}
	if ver == nil {
		return service.WorkflowGraph{}, nil, fmt.Errorf("published version %d of workflow %q not found", *wf.ActiveVersion, wf.Name)
	}
	version := ver.Version
	return ver.Graph, &version, nil
}
