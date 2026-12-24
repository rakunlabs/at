package nodes

import (
	"context"
	"fmt"
	"strings"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// channelPostNode posts a message in a team channel as the account the
// workflow runs as.
//
// Config (node.Data):
//
//	"channel":     string — channel name or ID (template, required)
//	"message":     string — Markdown message (template); @name mentions a member
//	"thread":      string — message ID whose thread to reply in (template, optional)
//	"attachments": string — run-workspace file paths, one per line (template, optional)
//
// Input ports:  "data", "values" (template context), "attachments"
// Output ports: "success" / "error" by outcome, and "always". They carry
//
//	{status, channel_id, channel, message_id, thread_root_id} or {status, error}
type channelPostNode struct {
	channel, message, thread, attachments string
}

func init() {
	workflow.RegisterNodeType("channel_post", newChannelPostNode)
	// It writes under the run account's own channel access, no host primitive.
	service.RegisterExecutionCapability("node", "channel_post", false)
}

func newChannelPostNode(node service.WorkflowNode) (workflow.Noder, error) {
	n := &channelPostNode{}
	n.channel, _ = node.Data["channel"].(string)
	n.message, _ = node.Data["message"].(string)
	n.thread, _ = node.Data["thread"].(string)
	n.attachments, _ = node.Data["attachments"].(string)
	return n, nil
}

func (n *channelPostNode) Type() string { return "channel_post" }

func (n *channelPostNode) Meta() workflow.NodeMeta {
	return workflow.NodeMeta{
		Type:        "channel_post",
		Label:       "Post to channel",
		Category:    "processing",
		Description: "Post a message in a team channel; a mentioned agent starts working on it",
		Inputs: []workflow.PortMeta{
			{Name: "data", Type: workflow.PortTypeData, Accept: []workflow.PortType{workflow.PortTypeText}, Label: "Data", Position: "left"},
			{Name: "values", Type: workflow.PortTypeData, Label: "Values", Position: "left"},
			{Name: "attachments", Type: workflow.PortTypeData, Label: "Attachments", Position: "left"},
		},
		Outputs: []workflow.PortMeta{
			{Name: "success", Type: workflow.PortTypeData, Label: "Success", Position: "right"},
			{Name: "error", Type: workflow.PortTypeData, Label: "Error", Position: "right"},
			{Name: "always", Type: workflow.PortTypeData, Label: "Always", Position: "right"},
		},
		Fields: []workflow.FieldMeta{
			{Name: "label", Type: "string", Required: true, Description: "Display name"},
			{Name: "channel", Type: "string", Required: true, Description: "Channel name or ID (Go template)"},
			{Name: "message", Type: "string", Required: true, Description: "Markdown message (Go template); @name mentions a member"},
			{Name: "thread", Type: "string", Description: "Reply in this message's thread, e.g. {{.thread_root_id}} of an earlier post (Go template)"},
			{Name: "attachments", Type: "string", Description: "Run-workspace file paths to attach, one per line (Go template)"},
		},
		Color: "sky",
	}
}

func (n *channelPostNode) Validate(_ context.Context, reg *workflow.Registry) error {
	if strings.TrimSpace(n.channel) == "" {
		return fmt.Errorf("channel_post: 'channel' is required")
	}
	if strings.TrimSpace(n.message) == "" {
		return fmt.Errorf("channel_post: 'message' is required")
	}
	if reg != nil && (reg.Dependencies == nil || reg.ChannelPoster == nil) {
		return fmt.Errorf("channel_post: channels are not available")
	}
	return nil
}

func (n *channelPostNode) Run(ctx context.Context, reg *workflow.Registry, inputs map[string]any) (workflow.NodeResult, error) {
	tmplCtx := buildTemplateContext(inputs)
	funcs := varFuncMap(reg)
	rendered := map[string]string{}
	for name, text := range map[string]string{"channel": n.channel, "message": n.message, "thread": n.thread, "attachments": n.attachments} {
		value, err := renderEmailTemplate(name, text, tmplCtx, funcs)
		if err != nil {
			return nil, fmt.Errorf("channel_post: %w", err)
		}
		rendered[name] = value
	}
	files, err := resolveStepAttachments(ctx, inputs, rendered["attachments"])
	if err != nil {
		return nil, fmt.Errorf("channel_post: %w", err)
	}
	post := workflow.ChannelPost{Channel: rendered["channel"], Content: rendered["message"], ThreadRootID: strings.TrimSpace(rendered["thread"])}
	for _, f := range files {
		post.Files = append(post.Files, workflow.ChannelPostFile{Name: f.Name, Content: f.Content})
	}
	result, err := reg.ChannelPoster(ctx, post)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return workflow.NewSelectionResult(map[string]any{"status": "failed", "error": err.Error()}, []string{"always", "error"}), nil
	}
	out := map[string]any{
		"status": result.Status, "channel_id": result.ChannelID, "channel": result.Channel,
		"message_id": result.MessageID, "thread_root_id": result.ThreadRootID,
	}
	if result.Note != "" {
		out["note"] = result.Note
	}
	return workflow.NewSelectionResult(out, []string{"always", "success"}), nil
}
