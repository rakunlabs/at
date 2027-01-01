package server

import "github.com/rakunlabs/ada"

// Register on the existing API group: its workspace admission, feature gate
// and middleware chain are inherited unchanged. Do not create a second group.
func (s *Server) registerChatSessionRoutes(api *ada.Mux) {
	api.GET("/v1/chat/sessions", s.ListChatSessionsAPI)
	api.POST("/v1/chat/sessions", s.CreateChatSessionAPI)
	api.GET("/v1/chat/sessions/{id}", s.GetChatSessionAPI)
	api.PUT("/v1/chat/sessions/{id}", s.UpdateChatSessionAPI)
	api.DELETE("/v1/chat/sessions/{id}", s.DeleteChatSessionAPI)
	api.GET("/v1/chat/sessions/{id}/messages", s.ListChatMessagesAPI)
	api.DELETE("/v1/chat/sessions/{id}/messages", s.DeleteChatMessagesAPI)
	api.POST("/v1/chat/sessions/{id}/messages", s.SendChatMessageAPI)
	api.GET("/v1/chat/sessions/{id}/streams/{stream}", s.ChatStreamAPI)
	api.DELETE("/v1/chat/sessions/{id}/streams/{stream}", s.ChatStreamAPI)
	api.POST("/v1/chat/sessions/{id}/confirm", s.ConfirmToolCallAPI)
	api.POST("/v1/chat/sessions/{id}/steer", s.SteerChatSessionAPI)
}

func (s *Server) registerChatWorkbenchRoutes(api *ada.Mux) {
	// Shared completion endpoint used by embedded AI assistants.
	api.POST("/v1/chat/completions", s.AdminChatCompletions)

	// Per-account transcripts and replay.
	api.GET("/v1/chats/conversations", s.PlaygroundConversationsAPI)
	api.POST("/v1/chats/completions", s.AdminChatCompletions)
	api.POST("/v1/chats/speech", s.ChatSpeechAPI)
	api.GET("/v1/chats/streams/{stream}", s.ChatStreamAPI)
	api.DELETE("/v1/chats/streams/{stream}", s.ChatStreamAPI)
	api.POST("/v1/chats/conversations", s.PlaygroundConversationsAPI)
	api.GET("/v1/chats/conversations/{id}", s.PlaygroundConversationAPI)
	api.PATCH("/v1/chats/conversations/{id}", s.PlaygroundConversationAPI)
	api.DELETE("/v1/chats/conversations/{id}", s.PlaygroundConversationAPI)
	api.POST("/v1/chats/conversations/{id}/fork", s.PlaygroundForkAPI)
	api.GET("/v1/chats/conversations/{id}/messages", s.PlaygroundMessagesAPI)
	api.POST("/v1/chats/conversations/{id}/messages", s.PlaygroundMessagesAPI)
	api.DELETE("/v1/chats/conversations/{id}/messages", s.PlaygroundMessagesAPI)
	api.GET("/v1/chats/conversations/{id}/branches", s.PlaygroundBranchesAPI)
	api.POST("/v1/chats/conversations/{id}/branches/{branch}/activate", s.PlaygroundBranchActivateAPI)

	// List activity (running / finished unread) and agent messages between
	// chats working on the same Developer Space project.
	api.GET("/v1/chats/activity", s.PlaygroundActivityAPI)
	api.POST("/v1/chats/conversations/{id}/seen", s.PlaygroundSeenAPI)
	api.POST("/v1/chats/conversations/{id}/inbox", s.ChatAgentInboxAPI)
	api.POST("/v1/chats/conversations/{id}/agent-tool", s.ChatAgentToolAPI)
	// Messages written while a background run works; the run (or the next
	// one the server starts) takes them, so the page may be closed.
	api.GET("/v1/chats/conversations/{id}/queue", s.ChatQueueAPI)
	api.POST("/v1/chats/conversations/{id}/queue", s.ChatQueueAPI)
	api.DELETE("/v1/chats/conversations/{id}/queue", s.ChatQueueAPI)

	// Which tab answers a foreground turn: other devices watch it and may
	// take it over, but cannot write while it runs.
	api.GET("/v1/chats/conversations/{id}/presence", s.ChatPresenceAPI)
	api.PUT("/v1/chats/conversations/{id}/presence", s.ChatPresenceAPI)
	api.DELETE("/v1/chats/conversations/{id}/presence", s.ChatPresenceAPI)

	// Server-side runs that keep answering after the page is closed.
	api.POST("/v1/chats/conversations/{id}/run", s.ChatRunAPI)
	api.GET("/v1/chats/conversations/{id}/run", s.ChatRunStatusAPI)
	api.DELETE("/v1/chats/conversations/{id}/run", s.CancelChatRunAPI)
	api.GET("/v1/chats/conversations/{id}/streams/{stream}", s.ChatRunStreamAPI)
	api.DELETE("/v1/chats/conversations/{id}/streams/{stream}", s.ChatRunStreamAPI)

	// Explicit chat sharing, with its own feature and ownership checks.
	api.POST("/v1/chats/conversations/{id}/shares/preview", s.ChatSharePreviewAPI)
	api.POST("/v1/chats/conversations/{id}/shares", s.PublishChatShareAPI)
	api.GET("/v1/chats/conversations/{id}/share", s.ChatConversationShareAPI)
	api.GET("/v1/chats/shares/{id}", s.ChatShareAPI)
	api.PUT("/v1/chats/shares/{id}", s.ChatShareAPI)
	api.DELETE("/v1/chats/shares/{id}", s.ChatShareAPI)
	api.POST("/v1/chats/shares/{id}/import", s.ImportChatShareAPI)
	api.GET("/v1/chats/shares/{id}/media/{media}", s.ChatShareMediaAPI)

	api.GET("/v1/chats/defaults", s.PlaygroundDefaultsAPI)
	api.PUT("/v1/chats/defaults", s.PlaygroundDefaultsAPI)
	api.GET("/v1/chats/presets", s.ChatPresetsAPI)
	api.PUT("/v1/chats/presets", s.ChatPresetsAPI)
	api.GET("/v1/chats/start-preset", s.ChatStartPresetAPI)
	api.PUT("/v1/chats/start-preset", s.ChatStartPresetAPI)
	api.GET("/v1/chats/workspace-presets", s.WorkspaceChatPresetsAPI)
	api.POST("/v1/chats/workspace-presets", s.WorkspaceChatPresetsAPI)
	api.PUT("/v1/chats/workspace-presets/{id}", s.WorkspaceChatPresetsAPI)
	api.DELETE("/v1/chats/workspace-presets/{id}", s.WorkspaceChatPresetsAPI)
	api.GET("/v1/chats/commands", s.ChatCommandsAPI)
	api.PUT("/v1/chats/commands", s.ChatCommandsAPI)
	api.GET("/v1/chats/workspace-commands", s.WorkspaceChatCommandsAPI)
	api.POST("/v1/chats/workspace-commands", s.WorkspaceChatCommandsAPI)
	api.PUT("/v1/chats/workspace-commands/{id}", s.WorkspaceChatCommandsAPI)
	api.DELETE("/v1/chats/workspace-commands/{id}", s.WorkspaceChatCommandsAPI)

	// Stored here, but local MCP tools are dialled only by the browser.
	api.GET("/v1/chats/local-mcp-servers", s.LocalMCPServersAPI)
	api.PUT("/v1/chats/local-mcp-servers", s.LocalMCPServersAPI)
	api.POST("/v1/chats/local-mcp-servers/{id}/reveal", s.LocalMCPServerRevealAPI)
	api.GET("/v1/chats/workspace-local-mcp-servers", s.WorkspaceLocalMCPServersAPI)
	api.POST("/v1/chats/workspace-local-mcp-servers", s.WorkspaceLocalMCPServersAPI)
	api.PUT("/v1/chats/workspace-local-mcp-servers/{id}", s.WorkspaceLocalMCPServersAPI)
	api.DELETE("/v1/chats/workspace-local-mcp-servers/{id}", s.WorkspaceLocalMCPServersAPI)
	api.POST("/v1/chats/workspace-local-mcp-servers/{id}/reveal", s.WorkspaceLocalMCPServerRevealAPI)
	// OAuth sign-ins to local MCP servers: obtained and refreshed by the
	// browser, stored here per account, never used by the server.
	api.GET("/v1/chats/local-mcp-oauth", s.LocalMCPOAuthStatusAPI)
	api.PUT("/v1/chats/local-mcp-oauth/{id}", s.LocalMCPOAuthAPI)
	api.DELETE("/v1/chats/local-mcp-oauth/{id}", s.LocalMCPOAuthAPI)
	api.POST("/v1/chats/local-mcp-oauth/{id}/reveal", s.LocalMCPOAuthAPI)
	api.POST("/v1/chats/tool-observations", s.ChatToolObservationAPI)
	// Stored here, but local providers are called only by the browser.
	api.GET("/v1/chats/local-providers", s.LocalChatProvidersAPI)
	api.PUT("/v1/chats/local-providers", s.LocalChatProvidersAPI)
	api.POST("/v1/chats/local-providers/{id}/reveal", s.LocalChatProviderRevealAPI)
	api.POST("/v1/chats/generation-observations", s.ChatGenerationObservationAPI)
	api.POST("/v1/chats/skill-runs", s.ChatSkillRunAPI)
	api.GET("/v1/chats/skill-runs/{id}", s.ChatSkillRunStatusAPI)
	api.GET("/v1/chats/subagents", s.ChatSubagentListAPI)
	api.POST("/v1/chats/subagents", s.ChatSubagentStartAPI)
	api.GET("/v1/chats/subagents/agents", s.ChatSubagentAgentsAPI)
	api.POST("/v1/chats/subagents/link", s.ChatSubagentLinkAPI)
	api.POST("/v1/chats/subagents/reported", s.ChatSubagentReportedAPI)
	api.POST("/v1/chats/subagents/claim", s.ChatSubagentClaimAPI)
	api.GET("/v1/chats/subagents/{id}", s.ChatSubagentGetAPI)
	api.DELETE("/v1/chats/subagents/{id}", s.ChatSubagentCancelAPI)
}

func (s *Server) registerChannelRoutes(api *ada.Mux) {
	api.GET("/v1/channels", s.ListChannelsAPI)
	api.POST("/v1/channels", s.CreateChannelAPI)
	api.POST("/v1/channels/dm", s.OpenDirectMessageAPI)
	api.GET("/v1/channels/ws", s.ChannelSocketAPI)
	api.GET("/v1/channels/directory", s.ChannelDirectoryAPI)
	api.GET("/v1/channels/approvals", s.ListChannelApprovalsAPI)
	api.GET("/v1/channels/inbox", s.ChannelInboxAPI)
	api.GET("/v1/channels/threads", s.ListChannelThreadsAPI)
	api.PUT("/v1/channels/{id}/threads/{message}/follow", s.FollowChannelThreadAPI)
	api.POST("/v1/channels/{id}/unread", s.MarkChannelUnreadAPI)
	api.PUT("/v1/channels/{id}/notify", s.SetChannelNotifyAPI)
	api.GET("/v1/channels/search", s.SearchChannelsAPI)
	api.GET("/v1/channels/push/key", s.ChannelPushKeyAPI)
	api.PUT("/v1/channels/{id}/messages/{message}/reactions", s.SetChannelReactionAPI)
	api.PUT("/v1/channels/{id}/messages/{message}/pin", s.SetChannelPinAPI)
	api.POST("/v1/channels/{id}/commands", s.ChannelCommandAPI)
	api.POST("/v1/channels/{id}/messages/{message}/task", s.ChannelMessageTaskAPI)
	api.GET("/v1/channels/{id}/pins", s.ListChannelPinsAPI)
	api.POST("/v1/channels/{id}/files", s.UploadChannelFileAPI)
	api.GET("/v1/channels/{id}/files/{file}", s.ChannelFileAPI)
	api.DELETE("/v1/channels/{id}/files/{file}", s.ChannelFileAPI)
	api.GET("/v1/channels/push/devices", s.ChannelPushDevicesAPI)
	api.POST("/v1/channels/push/devices", s.SaveChannelPushDeviceAPI)
	api.PATCH("/v1/channels/push/devices/{id}", s.UpdateChannelPushDeviceAPI)
	api.DELETE("/v1/channels/push/devices/{id}", s.DeleteChannelPushDeviceAPI)
	api.POST("/v1/channels/push/unsubscribe", s.UnsubscribeChannelPushAPI)
	api.POST("/v1/channels/approvals/{id}", s.DecideChannelApprovalAPI)
	api.GET("/v1/channels/settings", s.ChannelSettingsAPI)
	api.PUT("/v1/channels/settings", s.ChannelSettingsAPI)
	api.GET("/v1/channels/{id}", s.GetChannelAPI)
	api.PATCH("/v1/channels/{id}", s.UpdateChannelAPI)
	api.GET("/v1/channels/{id}/developer-spaces", s.ChannelDeveloperSpacesAPI)
	api.PUT("/v1/channels/{id}/developer-spaces", s.ChannelDeveloperSpacesAPI)
	api.GET("/v1/channels/{id}/notes", s.GetChannelNotesAPI)
	api.PUT("/v1/channels/{id}/notes", s.SaveChannelNotesAPI)
	api.POST("/v1/channels/{id}/join", s.JoinChannelAPI)
	api.POST("/v1/channels/{id}/members", s.AddChannelMembersAPI)
	api.DELETE("/v1/channels/{id}/members/{kind}/{member}", s.RemoveChannelMemberAPI)
	api.PUT("/v1/channels/{id}/agents/{agent}/auto-reply", s.SetChannelAgentAutoReplyAPI)
	api.POST("/v1/channels/{id}/read", s.MarkChannelReadAPI)
	api.GET("/v1/channels/{id}/messages", s.ListChannelMessagesAPI)
	api.POST("/v1/channels/{id}/messages", s.PostChannelMessageAPI)
	api.GET("/v1/channels/{id}/messages/{message}", s.GetChannelMessageAPI)
	api.PATCH("/v1/channels/{id}/messages/{message}", s.EditChannelMessageAPI)
	api.DELETE("/v1/channels/{id}/messages/{message}", s.DeleteChannelMessageAPI)
	api.POST("/v1/channels/{id}/messages/{message}/stop", s.StopChannelRunAPI)
}
