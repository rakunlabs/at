package workflow

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/rakunlabs/at/internal/service"
)

// runLogMaxDataBytes bounds the step data one run keeps for its history.
const runLogMaxDataBytes = 1 << 20

// RunLog collects a bounded summary of one run for run history: which steps
// ran, how long, how they ended and, when data capture is on, what they
// returned. Child runs of Workflow Call steps are not included.
type RunLog struct {
	captureData bool

	mu      sync.Mutex
	traceID string
	steps   map[string]*service.WorkflowRunStep
	order   []string
	data    map[string]service.WorkflowRunStepData
	sizes   map[string]int
	size    int
}

// NewRunLog creates a run log. captureData also keeps step outputs, which may
// hold prompts and other content.
func NewRunLog(captureData bool) *RunLog {
	return &RunLog{captureData: captureData, steps: map[string]*service.WorkflowRunStep{}, data: map[string]service.WorkflowRunStepData{}, sizes: map[string]int{}}
}

// SetRunLog attaches a run log to the engine's next run.
func (e *Engine) SetRunLog(log *RunLog) { e.runLog = log }

func (l *RunLog) setTrace(span *traceSpan) {
	if l == nil || span == nil || !span.parent.Used() {
		return
	}
	l.mu.Lock()
	l.traceID = span.parent.TraceID
	l.mu.Unlock()
}

func (l *RunLog) observe(ev NodeEvent) {
	if l == nil || ev.NodeID == "" {
		return
	}
	switch ev.EventType {
	case "started", "completed", "error", "error_handled", "skipped":
	default:
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	step := l.steps[ev.NodeID]
	if step == nil {
		step = &service.WorkflowRunStep{NodeID: ev.NodeID, NodeType: ev.NodeType}
		l.steps[ev.NodeID] = step
		l.order = append(l.order, ev.NodeID)
	}
	switch ev.EventType {
	case "started":
		step.Runs++
		// A failure of an earlier Loop item stays visible.
		if step.Failed == 0 {
			step.Status = "running"
		}
		return
	case "skipped":
		// A Loop body step skipped for one item may have run for others.
		if step.Status == "" || step.Status == "running" {
			step.Status = "skipped"
		}
	case "completed":
		if step.Failed == 0 {
			step.Status = "completed"
		}
		if l.captureData {
			l.keep(ev)
		}
	default:
		step.Failed++
		step.Status = "failed"
		if ev.EventType == "error_handled" {
			step.Status = "handled"
		}
		step.Error = truncateLogText(ev.Error)
	}
	step.DurationMs += ev.DurationMs
}

// keep stores the latest output of a step within the run's data budget.
func (l *RunLog) keep(ev NodeEvent) {
	entry := service.WorkflowRunStepData{Omitted: ev.DataOmitted}
	size := 0
	if !ev.DataOmitted {
		encoded, err := json.Marshal(redactSecrets(ev.Data))
		if err != nil || l.size-l.sizes[ev.NodeID]+len(encoded) > runLogMaxDataBytes {
			entry.Omitted = true
		} else {
			entry.Output, size = encoded, len(encoded)
		}
	}
	l.size += size - l.sizes[ev.NodeID]
	l.sizes[ev.NodeID], l.data[ev.NodeID] = size, entry
}

func truncateLogText(s string) string {
	const limit = 1000
	if r := []rune(s); len(r) > limit {
		return string(r[:limit]) + "…"
	}
	return s
}

// Result returns the collected steps, their data and the trace ID ("" when
// the run recorded no trace).
func (l *RunLog) Result() ([]service.WorkflowRunStep, map[string]service.WorkflowRunStepData, string) {
	if l == nil {
		return nil, nil, ""
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	steps := make([]service.WorkflowRunStep, 0, len(l.order))
	for _, id := range l.order {
		steps = append(steps, *l.steps[id])
	}
	data := make(map[string]service.WorkflowRunStepData, len(l.data))
	for id, entry := range l.data {
		data[id] = entry
	}
	return steps, data, l.traceID
}

// SnapshotRunData encodes run inputs or outputs for history. Values over the
// preview bound or that are not JSON are reported as omitted.
func SnapshotRunData(data map[string]any) (json.RawMessage, bool) {
	snapshot, omitted := snapshotNodeData(data)
	if omitted {
		return nil, true
	}
	encoded, err := json.Marshal(redactSecrets(snapshot))
	return encoded, err != nil
}

// secretFields are header and field names whose values never reach history.
// Webhook inputs carry the caller's headers, credentials included.
var secretFields = map[string]bool{
	"authorization": true, "proxy-authorization": true, "cookie": true, "set-cookie": true,
	"x-api-key": true, "x-gitlab-token": true, "x-at-token": true, "api_key": true, "apikey": true,
	"password": true, "secret": true, "client_secret": true, "access_token": true, "refresh_token": true,
	"private_key": true,
}

func redactSecrets(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if text, ok := item.(string); ok && text != "" && secretFields[strings.ToLower(k)] {
				out[k] = "***"
				continue
			}
			out[k] = redactSecrets(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactSecrets(item)
		}
		return out
	}
	return v
}
