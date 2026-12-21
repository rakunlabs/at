package service

import "context"

// Live publications contain only the approved schemas and a pin to the
// server definition. The owner’s config never goes to a subscriber.
type DeveloperMCPPublication struct {
	ID       string              `json:"id"`
	Owner    string              `json:"owner"`
	Space    string              `json:"-"`
	Name     string              `json:"name"`
	Kind     string              `json:"kind"`
	Template *DeveloperMCPServer `json:"template,omitempty"`
	Tools    []Tool              `json:"tools,omitempty"`
	Pin      string              `json:"-"`
	Mine     bool                `json:"mine"`
}

type DeveloperMCPPublisher interface {
	ListDeveloperMCPPublications(ctx context.Context, id string) ([]DeveloperMCPPublication, error)
	PublishDeveloperMCP(ctx context.Context, pub DeveloperMCPPublication) error
	UnpublishDeveloperMCP(ctx context.Context, id string) error
}
