package workflow

import "context"

// ChannelPost is a message automation posts in a team channel.
type ChannelPost struct {
	Channel      string // name (with or without #) or ID
	Content      string
	ThreadRootID string
	Files        []ChannelPostFile
}

// ChannelPostFile is one file to attach.
type ChannelPostFile struct {
	Name    string
	Content []byte
}

// ChannelPostResult identifies the posted message. ThreadRootID is the
// thread to continue in: the one replied to, or the message itself.
type ChannelPostResult struct {
	Status       string `json:"status"`
	ChannelID    string `json:"channel_id"`
	Channel      string `json:"channel"`
	MessageID    string `json:"message_id"`
	ThreadRootID string `json:"thread_root_id"`
	Note         string `json:"note,omitempty"`
}

// ChannelPosterFunc posts as the account the run is bound to.
type ChannelPosterFunc func(context.Context, ChannelPost) (*ChannelPostResult, error)

// WorkflowNameFromContext names the workflow being run ("" outside one).
func WorkflowNameFromContext(ctx context.Context) string {
	info, _ := ctx.Value(workflowTraceKey{}).(workflowTraceInfo)
	if info.name == "" {
		return info.id
	}
	return info.name
}
