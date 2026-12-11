package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"sort"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// Skills extension, server side: a gateway MCP server publishes AT skills
// (config.published_skills) as skill://<name>/… resources with skills/list,
// skills/get and resources/directory/read, so Claude Code, Cursor or any
// MCP host can load them next to the server's tools. With
// config.proxy_upstream_skills the skills of the server's MCP-set upstreams
// are republished too, under skill://upstream.<server>/…, byte for byte so
// their digests stay valid.
//
// Skills are resolved on every request under the server's execution
// identity (skills.use admission), so a skill that is deleted or no longer
// usable disappears without editing the server.
const (
	gatewaySkillMaxPublished = 100
	gatewayUpstreamSkillHost = "upstream."
)

// servedSkill is one skill this endpoint serves.
type servedSkill struct {
	entry service.MCPSkillEntry
	// Own skills: file contents by URI. Proxied skills read through origin.
	files  map[string][]byte
	origin *proxiedSkillOrigin
}

type proxiedSkillOrigin struct {
	server   mcpFeatureServer
	original string // the upstream's SKILL.md URI
	prefix   string // skill://upstream.<server>
}

func (o *proxiedSkillOrigin) upstreamURI(uri string) string {
	return "skill://" + strings.TrimPrefix(uri, o.prefix+"/")
}

func gatewayPublishesSkills(srv *service.MCPServer) bool {
	return srv != nil && (len(srv.Config.PublishedSkills) > 0 || srv.Config.ProxyUpstreamSkills)
}

// validatePublishedSkills bounds config.published_skills.
func validatePublishedSkills(cfg *service.MCPServerConfig) error {
	if len(cfg.PublishedSkills) > gatewaySkillMaxPublished {
		return fmt.Errorf("an MCP server can publish at most %d skills", gatewaySkillMaxPublished)
	}
	seen := map[string]bool{}
	out := cfg.PublishedSkills[:0]
	for _, ref := range cfg.PublishedSkills {
		ref = strings.TrimSpace(ref)
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ref)
	}
	cfg.PublishedSkills = out
	return nil
}

// buildServedSkill renders an AT skill as an Agent Skills directory: a
// SKILL.md whose name is a valid skill name (the URI's last segment) and
// its bundled resources as sibling files.
func buildServedSkill(skill *service.Skill, slug string) (*servedSkill, error) {
	copied := *skill
	copied.Name = slug
	if strings.TrimSpace(copied.Description) == "" {
		copied.Description = skill.Name
	}
	md, err := skillToMarkdown(&copied)
	if err != nil {
		return nil, err
	}
	fm, _, err := service.ParseSkillFrontmatter(md)
	if err != nil {
		return nil, err
	}
	root := "skill://" + slug
	out := &servedSkill{files: map[string][]byte{root + "/SKILL.md": md}}
	for _, res := range skill.Resources {
		p := path.Clean(strings.TrimPrefix(strings.ReplaceAll(res.Path, "\\", "/"), "./"))
		if p == "." || p == "SKILL.md" || strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") {
			continue
		}
		out.files[root+"/"+p] = []byte(res.Content)
	}
	uris := make([]string, 0, len(out.files))
	for uri := range out.files {
		uris = append(uris, uri)
	}
	sort.Strings(uris)
	files := make([]service.MCPSkillFile, 0, len(uris))
	for _, uri := range uris {
		data := out.files[uri]
		files = append(files, service.MCPSkillFile{URI: uri, Digest: service.MCPSkillDigest(data), Size: int64(len(data))})
	}
	out.entry = service.MCPSkillEntry{URI: root + "/SKILL.md", Frontmatter: fm, Files: files}
	if err := out.entry.Validate(); err != nil {
		return nil, err
	}
	return out, nil
}

// gatewayServedSkills resolves the skills srv publishes. runtime is used
// only for proxied upstream skills and may be nil.
func (s *Server) gatewayServedSkills(ctx context.Context, srv *service.MCPServer, runtime *mcpRuntime) []*servedSkill {
	var out []*servedSkill
	lookup := s.storeSkillLookup(ctx)
	if _, _, bound := service.ExecutionFromContext(ctx); bound {
		lookup = s.executionSkillLookup(ctx)
	}
	used := map[string]bool{}
	if lookup != nil {
		for _, ref := range srv.Config.PublishedSkills {
			skill, err := lookup(ref)
			if err != nil || skill == nil {
				slog.Warn("published MCP skill unavailable", "mcp_server", srv.Name, "skill", ref, "error", err)
				continue
			}
			slug := slugifyClaudeName(skill.Name, "skill")
			base, n := slug, 2
			for used[slug] {
				slug = fmt.Sprintf("%s-%d", strings.TrimRight(base[:min(len(base), 60)], "-"), n)
				n++
			}
			served, err := buildServedSkill(skill, slug)
			if err != nil {
				slog.Warn("published MCP skill cannot be served", "mcp_server", srv.Name, "skill", ref, "error", err)
				continue
			}
			used[slug] = true
			out = append(out, served)
		}
	}
	if srv.Config.ProxyUpstreamSkills && runtime != nil {
		out = append(out, proxiedUpstreamSkills(ctx, runtime)...)
	}
	return out
}

func (r *mcpRuntime) skillServers() []mcpFeatureServer {
	r.features.mu.Lock()
	out := append([]mcpFeatureServer(nil), r.features.skills...)
	r.features.mu.Unlock()
	for _, child := range r.children {
		out = append(out, child.skillServers()...)
	}
	return out
}

// proxiedUpstreamSkills lists the skill:// skills of every upstream and
// rewrites them under skill://upstream.<server>. Other schemes are skipped:
// their URIs cannot be namespaced without changing their meaning.
func proxiedUpstreamSkills(ctx context.Context, runtime *mcpRuntime) []*servedSkill {
	var out []*servedSkill
	usedHosts := map[string]bool{}
	for _, server := range runtime.skillServers() {
		sf, ok := server.features.(service.MCPSkillFeatures)
		if !ok {
			continue
		}
		entries, err := sf.ListSkills(ctx)
		if err != nil {
			slog.Warn("upstream MCP skills unavailable", "server", server.name, "error", err)
			continue
		}
		host := gatewayUpstreamSkillHost + slugifyClaudeName(server.name, "server")
		if usedHosts[host] {
			continue
		}
		usedHosts[host] = true
		prefix := "skill://" + host
		for _, e := range entries {
			rest, ok := strings.CutPrefix(e.URI, "skill://")
			if !ok {
				continue
			}
			origin := &proxiedSkillOrigin{server: server, original: e.URI, prefix: prefix}
			entry := service.MCPSkillEntry{URI: prefix + "/" + rest, Frontmatter: e.Frontmatter, Dynamic: e.Dynamic}
			for _, f := range e.Files {
				fileRest, ok := strings.CutPrefix(f.URI, "skill://")
				if !ok {
					entry.Files = nil
					break
				}
				entry.Files = append(entry.Files, service.MCPSkillFile{URI: prefix + "/" + fileRest, Digest: f.Digest, Size: f.Size})
			}
			if entry.Validate() != nil {
				continue
			}
			out = append(out, &servedSkill{entry: entry, origin: origin})
		}
	}
	return out
}

// gatewaySkillSurface is what one request needs: the served skills and,
// for proxied ones, the runtime that reaches the upstreams.
type gatewaySkillSurface struct {
	skills  []*servedSkill
	runtime *mcpRuntime
}

func (s *Server) gatewaySkillSurface(ctx context.Context, srv *service.MCPServer) (*gatewaySkillSurface, error) {
	surface := &gatewaySkillSurface{}
	if srv.Config.ProxyUpstreamSkills {
		runtime, err := s.gatewayMCPRuntime(ctx, srv)
		if err != nil {
			return nil, err
		}
		runtime.ListTools(ctx) // connects the upstreams
		surface.runtime = runtime
	}
	surface.skills = s.gatewayServedSkills(ctx, srv, surface.runtime)
	return surface, nil
}

func (g *gatewaySkillSurface) close(ctx context.Context) {
	if g.runtime != nil {
		closeMCPRuntime(ctx, g.runtime)
	}
}

// skillFor returns the skill containing uri (its SKILL.md, a file, or a
// directory inside it).
func (g *gatewaySkillSurface) skillFor(uri string) *servedSkill {
	var best *servedSkill
	for _, sk := range g.skills {
		root := sk.entry.Root()
		if uri == sk.entry.URI || uri == root || strings.HasPrefix(uri, root+"/") {
			if best == nil || len(root) > len(best.entry.Root()) {
				best = sk
			}
		}
	}
	return best
}

func guessMimeType(uri string) string {
	switch ext := strings.ToLower(path.Ext(uri)); ext {
	case ".md", ".markdown":
		return "text/markdown"
	case "":
		return "text/plain"
	default:
		if t := mime.TypeByExtension(ext); t != "" {
			return t
		}
		return "text/plain"
	}
}

func (g *gatewaySkillSurface) resourcesList() []service.MCPResource {
	out := []service.MCPResource{}
	for _, sk := range g.skills {
		for _, f := range sk.entry.Files {
			r := service.MCPResource{URI: f.URI, Name: path.Base(f.URI), MimeType: guessMimeType(f.URI), Size: f.Size}
			if f.URI == sk.entry.URI {
				r.Name, r.Description, r.MimeType = sk.entry.Name(), sk.entry.Description(), "text/markdown"
			}
			out = append(out, r)
		}
	}
	return out
}

func (g *gatewaySkillSurface) read(ctx context.Context, uri string) ([]service.MCPResourceContents, *service.MCPError) {
	sk := g.skillFor(uri)
	if sk == nil {
		return nil, &service.MCPError{Code: -32602, Message: "resource not found: " + uri}
	}
	if sk.origin == nil {
		data, ok := sk.files[uri]
		if !ok {
			return nil, &service.MCPError{Code: -32602, Message: "resource not found: " + uri}
		}
		return []service.MCPResourceContents{{URI: uri, MimeType: guessMimeType(uri), Text: string(data)}}, nil
	}
	contents, err := sk.origin.server.features.ReadResource(ctx, sk.origin.upstreamURI(uri))
	if err != nil {
		return nil, &service.MCPError{Code: -32602, Message: err.Error()}
	}
	for i := range contents {
		contents[i].URI = uri
	}
	return contents, nil
}

// directory lists the direct children of a directory inside a served
// skill, from its manifest (or the upstream for dynamic proxied skills).
func (g *gatewaySkillSurface) directory(ctx context.Context, uri string) ([]service.MCPResource, *service.MCPError) {
	uri = strings.TrimSuffix(uri, "/")
	sk := g.skillFor(uri)
	if sk == nil {
		return nil, &service.MCPError{Code: -32602, Message: "directory not found: " + uri}
	}
	if sk.entry.Dynamic && sk.origin != nil {
		sf, ok := sk.origin.server.features.(service.MCPSkillFeatures)
		if !ok || !sk.origin.server.features.Capabilities().DirectoryRead {
			return nil, &service.MCPError{Code: -32602, Message: "directory listing is not available for " + uri}
		}
		children, err := sf.ReadDirectory(ctx, sk.origin.upstreamURI(uri))
		if err != nil {
			return nil, &service.MCPError{Code: -32602, Message: err.Error()}
		}
		for i := range children {
			children[i].URI = sk.origin.prefix + "/" + strings.TrimPrefix(children[i].URI, "skill://")
		}
		return children, nil
	}
	seen := map[string]bool{}
	out := []service.MCPResource{}
	for _, f := range sk.entry.Files {
		rest, ok := strings.CutPrefix(f.URI, uri+"/")
		if !ok {
			continue
		}
		if i := strings.Index(rest, "/"); i >= 0 {
			child := uri + "/" + rest[:i]
			if !seen[child] {
				seen[child] = true
				out = append(out, service.MCPResource{URI: child, Name: rest[:i], MimeType: "inode/directory"})
			}
			continue
		}
		out = append(out, service.MCPResource{URI: f.URI, Name: rest, MimeType: guessMimeType(f.URI), Size: f.Size})
	}
	if len(out) == 0 {
		return nil, &service.MCPError{Code: -32602, Message: "not a directory: " + uri}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].URI < out[j].URI })
	return out, nil
}

// gwGenMCPSkillMethod serves resources/* and skills/* for a server that
// publishes skills. It reports false for methods it does not own.
func (s *Server) gwGenMCPSkillMethod(w http.ResponseWriter, r *http.Request, req service.MCPRequest, srv *service.MCPServer) bool {
	switch req.Method {
	case "resources/list", "resources/templates/list", "resources/read", "resources/directory/read", "skills/list", "skills/get":
	default:
		return false
	}
	if !gatewayPublishesSkills(srv) {
		return false // the caller answers method not found in the right era
	}
	ctx := r.Context()
	var params struct {
		URI string `json:"uri"`
	}
	if raw, err := json.Marshal(req.Params); err == nil {
		_ = json.Unmarshal(raw, &params)
	}
	if req.Method == "resources/templates/list" {
		mcpResultFor(w, r, rpcID(req), cacheable(r, map[string]any{"resourceTemplates": []any{}}))
		return true
	}
	surface, err := s.gatewaySkillSurface(ctx, srv)
	if err != nil {
		mcpError(w, rpcID(req), -32000, err.Error())
		return true
	}
	defer surface.close(ctx)

	switch req.Method {
	case "resources/list":
		mcpResultFor(w, r, rpcID(req), cacheable(r, map[string]any{"resources": surface.resourcesList()}))
	case "skills/list":
		entries := make([]service.MCPSkillEntry, 0, len(surface.skills))
		for _, sk := range surface.skills {
			entries = append(entries, sk.entry)
		}
		mcpResultFor(w, r, rpcID(req), cacheable(r, map[string]any{"skills": entries}))
	case "skills/get":
		for _, sk := range surface.skills {
			if sk.entry.URI == params.URI {
				mcpResultFor(w, r, rpcID(req), map[string]any{"skill": sk.entry})
				return true
			}
		}
		mcpError(w, rpcID(req), -32602, "not a skill served by this server: "+params.URI)
	case "resources/read":
		contents, mcpErr := surface.read(ctx, params.URI)
		if mcpErr != nil {
			mcpErrorFull(w, rpcID(req), mcpErr)
			return true
		}
		mcpResultFor(w, r, rpcID(req), cacheable(r, map[string]any{"contents": contents}))
	case "resources/directory/read":
		children, mcpErr := surface.directory(ctx, params.URI)
		if mcpErr != nil {
			mcpErrorFull(w, rpcID(req), mcpErr)
			return true
		}
		mcpResultFor(w, r, rpcID(req), map[string]any{"resources": children})
	}
	return true
}

// gatewaySkillCapabilities adds the resources capability and the skills
// extension to an initialize / server/discover capability object.
func gatewaySkillCapabilities(caps map[string]any, srv *service.MCPServer) {
	if !gatewayPublishesSkills(srv) {
		return
	}
	caps["resources"] = map[string]any{}
	caps["extensions"] = map[string]any{service.MCPSkillsExtension: map[string]any{"directoryRead": true}}
}
