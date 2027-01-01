package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/memoryvault"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// Memory scopes as tools name them. "self" is the running agent's own
// folder (agents/<agent-id>), or, with no agent (Chats), the person's
// (users/<user-id>). "shared" is read and written by every agent and person
// of the workspace.
const (
	memoryScopeSelf   = "self"
	memoryScopeShared = "shared"
	memoryScopeAll    = "all"
)

// memoryVaultBase is <assets>/memory/<workspace>; the asset library is never
// swept by the workspace janitor.
func memoryVaultBase(workspaceID string) (string, error) {
	if workspaceID == "" || !filepath.IsLocal(workspaceID) || filepath.Base(workspaceID) != workspaceID {
		return "", fmt.Errorf("no workspace is bound to this run")
	}
	return filepath.Join(workflow.AssetsDir(), "memory", workspaceID), nil
}

type memoryContext struct {
	vault  memoryvault.Vault
	self   memoryvault.Scope
	shared memoryvault.Scope
	// me is the person's own folder, set only in runs nobody else reads.
	me memoryvault.Scope
	// selfLabel says whose the self scope is, for results.
	selfLabel string
	loc       *time.Location
}

func (s *Server) memoryContext(ctx context.Context) (*memoryContext, error) {
	prov, _, ok := service.ExecutionFromContext(ctx)
	if !ok || prov.UserID == "" {
		return nil, fmt.Errorf("no authenticated user is bound to this run")
	}
	base, err := memoryVaultBase(prov.WorkspaceID)
	if err != nil {
		return nil, err
	}
	mc := &memoryContext{
		vault:  memoryvault.Vault{Base: base},
		shared: memoryvault.Scope{Name: memoryScopeShared, Dir: "shared"},
		loc:    time.UTC,
	}
	if agentID := agentIDFromContext(ctx); agentID != "" && memorySafeID(agentID) {
		// The ID may come from a browser request (Chats), so it must name an
		// agent the run can see: someone else's personal agent is refused.
		label := agentID
		if s.agentStore != nil {
			agent, err := s.agentStore.GetAgent(ctx, agentID)
			if err != nil {
				return nil, fmt.Errorf("read agent: %w", err)
			}
			if agent == nil {
				return nil, fmt.Errorf("the agent of this run is not available")
			}
			label = agent.Name
		}
		mc.self = memoryvault.Scope{Name: memoryScopeSelf, Dir: "agents/" + agentID}
		mc.selfLabel = "agent " + label
	} else {
		if !memorySafeID(prov.UserID) {
			return nil, fmt.Errorf("no authenticated user is bound to this run")
		}
		mc.self = memoryvault.Scope{Name: memoryScopeSelf, Dir: "users/" + prov.UserID}
		mc.selfLabel = "your own notes"
	}
	if memoryRunIsPrivate(ctx) && memorySafeID(prov.UserID) {
		mc.me = memoryvault.Scope{Name: memoryScopeMe, Dir: "users/" + prov.UserID}
	}
	if s.userPrefStore != nil {
		if prefs, err := s.userPrefStore.ListUserPreferences(ctx, prov.UserID); err == nil {
			for _, p := range personalUserPreferences(prefs) {
				var zone string
				if p.Key == "timezone" && json.Unmarshal(p.Value, &zone) == nil {
					if loc, err := time.LoadLocation(strings.TrimSpace(zone)); err == nil && zone != "Local" {
						mc.loc = loc
					}
				}
			}
		}
	}
	return mc, nil
}

func memorySafeID(id string) bool {
	return id != "" && len(id) <= 128 && filepath.IsLocal(id) && filepath.Base(id) == id && !strings.HasPrefix(id, ".")
}

// scope resolves a single-scope argument (default self).
func (mc *memoryContext) scope(args map[string]any) (memoryvault.Scope, error) {
	switch v := strings.ToLower(strings.TrimSpace(memoryString(args, "scope"))); v {
	case "", memoryScopeSelf:
		return mc.self, nil
	case memoryScopeShared:
		return mc.shared, nil
	case memoryScopeMe:
		return mc.person()
	default:
		return memoryvault.Scope{}, fmt.Errorf("scope must be self, shared or me")
	}
}

// scopes resolves a reading scope argument (default all).
func (mc *memoryContext) scopes(args map[string]any) ([]memoryvault.Scope, error) {
	switch v := strings.ToLower(strings.TrimSpace(memoryString(args, "scope"))); v {
	case "", memoryScopeAll:
		return []memoryvault.Scope{mc.self, mc.shared}, nil
	case memoryScopeSelf:
		return []memoryvault.Scope{mc.self}, nil
	case memoryScopeShared:
		return []memoryvault.Scope{mc.shared}, nil
	case memoryScopeMe:
		me, err := mc.person()
		return []memoryvault.Scope{me}, err
	default:
		return nil, fmt.Errorf("scope must be self, shared, me or all")
	}
}

func (mc *memoryContext) person() (memoryvault.Scope, error) {
	if mc.me.Dir == "" {
		return memoryvault.Scope{}, fmt.Errorf("the person's own notes are not available in a run whose answers others read")
	}
	return mc.me, nil
}

func memoryString(args map[string]any, key string) string {
	s, _ := args[key].(string)
	return s
}

func memoryStrings(args map[string]any, key string) []string {
	switch v := args[key].(type) {
	case string:
		return strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' })
	case []any:
		var out []string
		for _, e := range v {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func memoryInt(args map[string]any, key string) int {
	switch v := args[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	}
	return 0
}

func memoryJSON(v any) (string, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("encode result: %w", err)
	}
	return string(data), nil
}

func memoryError(err error, name string) error {
	if errors.Is(err, memoryvault.ErrNotFound) {
		return fmt.Errorf("note %q not found; use memory_search or memory_list to find it", name)
	}
	return err
}

func (s *Server) execMemoryWrite(ctx context.Context, args map[string]any) (string, error) {
	mc, err := s.memoryContext(ctx)
	if err != nil {
		return "", err
	}
	scope, err := mc.scope(args)
	if err != nil {
		return "", err
	}
	name, content := memoryString(args, "note"), memoryString(args, "content")
	if strings.TrimSpace(content) == "" {
		return "", fmt.Errorf("content is required")
	}
	note, created, err := mc.vault.Write(scope, name, content, memoryvault.WriteOptions{
		Mode: strings.ToLower(memoryString(args, "mode")), Tags: memoryStrings(args, "tags"), Aliases: memoryStrings(args, "aliases"),
	})
	if err != nil {
		return "", err
	}
	return memoryJSON(map[string]any{
		"scope": note.Scope, "note": note.Name, "created": created, "tags": note.Tags, "links": note.Links, "updated": note.Updated,
	})
}

func (s *Server) execMemoryRead(ctx context.Context, args map[string]any) (string, error) {
	mc, err := s.memoryContext(ctx)
	if err != nil {
		return "", err
	}
	name := memoryString(args, "note")
	var note *memoryvault.Note
	if memoryString(args, "scope") == "" {
		// Self first, then shared, the order links resolve in.
		for _, sc := range []memoryvault.Scope{mc.self, mc.shared} {
			if note, err = mc.vault.Read(sc, name); err == nil || !errors.Is(err, memoryvault.ErrNotFound) {
				break
			}
		}
	} else {
		var scope memoryvault.Scope
		if scope, err = mc.scope(args); err != nil {
			return "", err
		}
		note, err = mc.vault.Read(scope, name)
	}
	if err != nil {
		return "", memoryError(err, name)
	}
	return memoryJSON(note)
}

func (s *Server) execMemoryDelete(ctx context.Context, args map[string]any) (string, error) {
	mc, err := s.memoryContext(ctx)
	if err != nil {
		return "", err
	}
	scope, err := mc.scope(args)
	if err != nil {
		return "", err
	}
	name := memoryString(args, "note")
	if err := mc.vault.Delete(scope, name); err != nil {
		return "", memoryError(err, name)
	}
	return memoryJSON(map[string]any{"deleted": true, "scope": scope.Name, "note": strings.TrimSuffix(strings.TrimSpace(name), ".md")})
}

func (s *Server) execMemorySearch(ctx context.Context, args map[string]any) (string, error) {
	mc, err := s.memoryContext(ctx)
	if err != nil {
		return "", err
	}
	scopes, err := mc.scopes(args)
	if err != nil {
		return "", err
	}
	hits, err := mc.vault.Search(scopes, memoryString(args, "query"), memoryvault.SearchOptions{
		Tags: memoryStrings(args, "tags"), Folder: memoryString(args, "folder"), Limit: memoryInt(args, "limit"),
	})
	if err != nil {
		return "", err
	}
	if hits == nil {
		hits = []memoryvault.Summary{}
	}
	return memoryJSON(map[string]any{"results": hits, "count": len(hits)})
}

func (s *Server) execMemoryList(ctx context.Context, args map[string]any) (string, error) {
	mc, err := s.memoryContext(ctx)
	if err != nil {
		return "", err
	}
	scopes, err := mc.scopes(args)
	if err != nil {
		return "", err
	}
	notes, total, err := mc.vault.List(scopes, memoryvault.ListOptions{
		Folder: memoryString(args, "folder"), Tag: memoryString(args, "tag"), Limit: memoryInt(args, "limit"),
	})
	if err != nil {
		return "", err
	}
	return memoryJSON(map[string]any{"self": mc.selfLabel, "notes": notes, "total": total})
}

func (s *Server) execMemoryLinks(ctx context.Context, args map[string]any) (string, error) {
	mc, err := s.memoryContext(ctx)
	if err != nil {
		return "", err
	}
	all := []memoryvault.Scope{mc.self, mc.shared}
	name := memoryString(args, "note")
	if strings.TrimSpace(name) == "" {
		g, err := mc.vault.Graph(all)
		if err != nil {
			return "", err
		}
		return memoryJSON(g)
	}
	scopeName := strings.ToLower(strings.TrimSpace(memoryString(args, "scope")))
	if scopeName == "" {
		scopeName = memoryScopeSelf
		if _, err := mc.vault.Read(mc.self, name); errors.Is(err, memoryvault.ErrNotFound) {
			scopeName = memoryScopeShared
		}
	}
	if scopeName != memoryScopeSelf && scopeName != memoryScopeShared {
		return "", fmt.Errorf("scope must be self or shared")
	}
	links, err := mc.vault.LinksOf(all, scopeName, name)
	if err != nil {
		return "", memoryError(err, name)
	}
	return memoryJSON(links)
}

func (s *Server) execMemoryDaily(ctx context.Context, args map[string]any) (string, error) {
	mc, err := s.memoryContext(ctx)
	if err != nil {
		return "", err
	}
	scope, err := mc.scope(args)
	if err != nil {
		return "", err
	}
	now := time.Now()
	if entry := memoryString(args, "entry"); strings.TrimSpace(entry) != "" {
		if d := strings.TrimSpace(memoryString(args, "date")); d != "" && !strings.EqualFold(d, "today") {
			return "", fmt.Errorf("entries are added to today's note only")
		}
		note, err := mc.vault.AppendDaily(scope, entry, now, mc.loc)
		if err != nil {
			return "", err
		}
		return memoryJSON(map[string]any{"scope": note.Scope, "note": note.Name, "appended": true})
	}
	day, err := memoryvault.ParseDay(memoryString(args, "date"), now, mc.loc)
	if err != nil {
		return "", err
	}
	name := memoryvault.DailyName(day)
	note, err := mc.vault.Read(scope, name)
	if errors.Is(err, memoryvault.ErrNotFound) {
		return memoryJSON(map[string]any{"scope": scope.Name, "note": name, "exists": false})
	}
	if err != nil {
		return "", err
	}
	return memoryJSON(note)
}

// removeWorkspaceMemory deletes a deleted workspace's vault.
func removeWorkspaceMemory(workspaceID string) error {
	if workspaceID == service.DefaultWorkspaceID || !memorySafeID(workspaceID) {
		return nil
	}
	root, err := os.OpenRoot(filepath.Join(workflow.AssetsDir(), "memory"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close() //nolint:errcheck
	return root.RemoveAll(workspaceID)
}

// removeUserMemory deletes a deleted account's personal notes in every
// workspace. Shared notes it wrote stay: they belong to the workspace.
func (s *Server) removeUserMemory(userID string) {
	if !memorySafeID(userID) {
		return
	}
	root, err := os.OpenRoot(filepath.Join(workflow.AssetsDir(), "memory"))
	if err != nil {
		return
	}
	defer root.Close() //nolint:errcheck
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		for _, dir := range []string{"users", "proposals"} {
			if err := root.RemoveAll(filepath.Join(e.Name(), dir, userID)); err != nil {
				slog.Warn("account deleted but its memory notes could not be removed", "user_id", userID, "workspace_id", e.Name(), "error", err.Error())
			}
		}
	}
}

const memoryScopeHelp = "self = this agent's own notes (in Chats without an agent: the person's own notes); shared = notes every agent and member of the workspace reads and writes; me = the own notes of the person you work for, for their preferences and anything personal (only in private runs). An agent's self notes are seen by everyone who uses that agent."

var memoryToolSchemas = []builtinToolDef{
	{Name: "memory_write", Description: "Save long-term memory as a Markdown note (Obsidian style) that persists across conversations. Use [[Note name]] to link notes and #tags in the text. Frontmatter may be given as a leading --- YAML --- block; it is merged with the stored one, tags and aliases accumulate, and created/updated are kept automatically. mode replace (default) rewrites the body, append adds to the end, prepend to the start. Prefer one note per topic, person or project and update it instead of creating near-duplicates; search first. " + memoryScopeHelp, InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"note":    map[string]any{"type": "string", "description": "Note name, folders separated by '/', e.g. 'Projects/AT gateway' (no .md needed)"},
		"content": map[string]any{"type": "string", "description": "Markdown body, optionally starting with YAML frontmatter"},
		"mode":    map[string]any{"type": "string", "enum": []string{"replace", "append", "prepend"}},
		"scope":   map[string]any{"type": "string", "enum": []string{"self", "shared", "me"}, "description": "Default self"},
		"tags":    map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Tags to add (without #)"},
		"aliases": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Other names this note can be linked by"},
	}, "required": []string{"note", "content"}}},
	{Name: "memory_read", Description: "Read one memory note: body, frontmatter, tags and the [[links]] it contains. Without scope it looks in self, then shared.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"note":  map[string]any{"type": "string", "description": "Note name, e.g. 'People/Ada'"},
		"scope": map[string]any{"type": "string", "enum": []string{"self", "shared", "me"}},
	}, "required": []string{"note"}}},
	{Name: "memory_search", Description: "Search memory notes. Every word must appear in the title, name, aliases, tags or text; #tag words filter by tag (nested tags match, #project matches #project/at). Returns ranked notes with a snippet; read the ones you need with memory_read. Search before answering questions about earlier work, people or decisions. " + memoryScopeHelp, InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"query":  map[string]any{"type": "string", "description": "Words and/or #tags"},
		"scope":  map[string]any{"type": "string", "enum": []string{"self", "shared", "me", "all"}, "description": "Default all"},
		"folder": map[string]any{"type": "string", "description": "Only notes under this folder"},
		"tags":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
		"limit":  map[string]any{"type": "integer", "description": "Default 20, at most 100"},
	}, "required": []string{"query"}}},
	{Name: "memory_list", Description: "List memory notes, most recently updated first, optionally under a folder or with a tag. Use it to see what you remember when starting work.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"scope":  map[string]any{"type": "string", "enum": []string{"self", "shared", "me", "all"}, "description": "Default all"},
		"folder": map[string]any{"type": "string"},
		"tag":    map[string]any{"type": "string"},
		"limit":  map[string]any{"type": "integer", "description": "Default 50, at most 200"},
	}}},
	{Name: "memory_links", Description: "Link graph of memory. With a note: the notes it links to, links that point nowhere yet, and backlinks (notes that link to it). Without a note: broken links and orphan notes across the vault, useful for tidying memory.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"note":  map[string]any{"type": "string"},
		"scope": map[string]any{"type": "string", "enum": []string{"self", "shared"}, "description": "Where the note is; default self, then shared"},
	}}},
	{Name: "memory_daily", Description: "Daily notes (daily/YYYY-MM-DD). With entry: append a timestamped line to today's note, e.g. what you did, decided or still need to do, so a later run can pick up from it. Without entry: read a day's note (date YYYY-MM-DD, today or yesterday; default today). Dates use the person's saved timezone, else UTC.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"entry": map[string]any{"type": "string"},
		"date":  map[string]any{"type": "string"},
		"scope": map[string]any{"type": "string", "enum": []string{"self", "shared", "me"}, "description": "Default self"},
	}}},
	{Name: "memory_propose", Description: "Suggest a change to memory that the person approves or rejects later. Use it instead of memory_write or memory_delete for shared notes you are not sure about, and when tidying memory: merging duplicates, condensing or removing outdated notes. " + memoryScopeHelp, InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"action":  map[string]any{"type": "string", "enum": []string{"create", "append", "replace", "delete"}},
		"note":    map[string]any{"type": "string"},
		"content": map[string]any{"type": "string", "description": "Full new text, or the text to append; not used for delete"},
		"reason":  map[string]any{"type": "string", "description": "One sentence for the person who decides"},
		"scope":   map[string]any{"type": "string", "enum": []string{"self", "shared", "me"}, "description": "Default self"},
	}, "required": []string{"action", "note", "reason"}}},
	{Name: "memory_delete", Description: "Delete a memory note that is wrong or no longer needed.", InputSchema: map[string]any{"type": "object", "properties": map[string]any{
		"note":  map[string]any{"type": "string"},
		"scope": map[string]any{"type": "string", "enum": []string{"self", "shared", "me"}, "description": "Default self"},
	}, "required": []string{"note"}}},
}
