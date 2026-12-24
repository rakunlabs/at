package nodes_test

import (
	"context"
	"errors"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

func TestChannelPostNode(t *testing.T) {
	factory := workflow.GetNodeFactory("channel_post")
	node, err := factory(service.WorkflowNode{Data: map[string]any{"channel": "{{.where}}", "message": "Build {{.id}} failed", "thread": "{{.root}}"}})
	if err != nil {
		t.Fatal(err)
	}
	var got workflow.ChannelPost
	var fail error
	reg := &workflow.Registry{Dependencies: &workflow.Dependencies{ChannelPoster: func(_ context.Context, p workflow.ChannelPost) (*workflow.ChannelPostResult, error) {
		got = p
		if fail != nil {
			return nil, fail
		}
		return &workflow.ChannelPostResult{Status: "posted", MessageID: "m1", ThreadRootID: "m1"}, nil
	}}}
	if err := node.Validate(t.Context(), reg); err != nil {
		t.Fatal(err)
	}
	in := map[string]any{"data": map[string]any{"where": "ops", "id": 7, "root": "r1"}}
	out, err := node.Run(t.Context(), reg, in)
	if err != nil || got.Channel != "ops" || got.Content != "Build 7 failed" || got.ThreadRootID != "r1" || out.Data()["message_id"] != "m1" {
		t.Fatalf("post: %+v %v %v", got, out, err)
	}
	// A refusal goes to the error port instead of failing the run.
	fail = errors.New("no such channel")
	out, err = node.Run(t.Context(), reg, in)
	if err != nil || out.Data()["error"] != "no such channel" {
		t.Fatalf("error port: %v %v", out, err)
	}
	empty, _ := factory(service.WorkflowNode{Data: map[string]any{"channel": "ops"}})
	if empty.Validate(t.Context(), reg) == nil {
		t.Fatal("empty message accepted")
	}
}
