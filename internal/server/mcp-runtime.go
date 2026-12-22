package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/workflow"
)

type mcpToolCall func(context.Context, map[string]any) (string, error)

type mcpToolRoute struct {
	id       int
	priority int
	source   string
	// group is the server the route belongs to ("" for tools the
	// configuration defines itself). Routes of one group with the same
	// name fail over to each other; distinct groups never share a name.
	group string
	tool  service.Tool
	call  mcpToolCall
}

type mcpDiscoveredTool struct {
	tool service.Tool
	call mcpToolCall
}

type mcpLazySource struct {
	priority int
	source   string
	// group identifies the server; it defaults to source.
	group    string
	discover func(context.Context) ([]mcpDiscoveredTool, error)
	done     bool
}

// mcpClientLease makes client ownership explicit. HTTP clients are owned by
// the request runtime; stdio clients are borrowed from StdioProcessManager.
type mcpClientLease struct {
	client service.MCPClient
	owned  bool
}

type mcpRuntime struct {
	routes map[string][]mcpToolRoute
	// labels names each group for its tool prefix.
	labels      map[string]string
	sources     []*mcpLazySource
	diagnostics []error
	owned       []service.MCPClient
	children    []*mcpRuntime
	nextOrder   int
	nextRouteID int
	// features collects upstream servers' instructions and resources.
	features mcpFeatureSet
}

func newMCPRuntime() *mcpRuntime {
	return &mcpRuntime{routes: make(map[string][]mcpToolRoute), labels: map[string]string{}}
}

// addTool registers a tool the configuration defines (inline, HTTP,
// builtin, workflow). These keep their plain names.
func (r *mcpRuntime) addTool(tool service.Tool, source string, call mcpToolCall) {
	r.addRoute(r.reserveOrder(), tool, source, "", call)
}

// addServerTool registers a tool served by a server named label (an MCP
// set, an upstream); a name another server also serves is qualified.
func (r *mcpRuntime) addServerTool(tool service.Tool, source, label string, call mcpToolCall) {
	r.labels[source] = label
	r.addRoute(r.reserveOrder(), tool, source, source, call)
}

func (r *mcpRuntime) reserveOrder() int {
	order := r.nextOrder
	r.nextOrder++
	return order
}

func (r *mcpRuntime) addRoute(priority int, tool service.Tool, source, group string, call mcpToolCall) {
	route := mcpToolRoute{
		id:       r.nextRouteID,
		priority: priority,
		source:   source,
		group:    group,
		tool:     tool,
		call:     call,
	}
	r.nextRouteID++
	r.routes[tool.Name] = append(r.routes[tool.Name], route)
	sort.SliceStable(r.routes[tool.Name], func(i, j int) bool {
		left, right := r.routes[tool.Name][i], r.routes[tool.Name][j]
		if left.priority == right.priority {
			return left.id < right.id
		}
		return left.priority < right.priority
	})
}

func (r *mcpRuntime) addSource(source string, discover func(context.Context) ([]mcpDiscoveredTool, error)) {
	r.addSourceIn(source, source, discover)
}

func (r *mcpRuntime) addSourceIn(source, group string, discover func(context.Context) ([]mcpDiscoveredTool, error)) {
	r.sources = append(r.sources, &mcpLazySource{
		priority: r.reserveOrder(),
		source:   source,
		group:    group,
		discover: discover,
	})
}

func (r *mcpRuntime) addClient(ctx context.Context, lease mcpClientLease, source string) {
	priority := r.reserveOrder()
	tools, err := r.discoverClient(ctx, lease, source)
	if err != nil {
		r.addDiagnostic(err)
		return
	}
	for _, tool := range tools {
		r.addRoute(priority, tool.tool, source, source, tool.call)
	}
}

func (r *mcpRuntime) addClientSource(source string, acquire func(context.Context) (mcpClientLease, error)) {
	r.addClientSourceIn(source, source, acquire)
}

func (r *mcpRuntime) addClientSourceIn(source, group string, acquire func(context.Context) (mcpClientLease, error)) {
	r.addSourceIn(source, group, func(ctx context.Context) ([]mcpDiscoveredTool, error) {
		lease, err := acquire(ctx)
		if err != nil {
			return nil, fmt.Errorf("connect to %s: %w", source, err)
		}
		return r.discoverClient(ctx, lease, source)
	})
}

func (r *mcpRuntime) discoverClient(ctx context.Context, lease mcpClientLease, source string) ([]mcpDiscoveredTool, error) {
	if lease.owned {
		r.owned = append(r.owned, lease.client)
	}
	r.features.add(lease.client, mcpServerLabel(strings.Trim(strings.TrimPrefix(source, "MCP upstream "), `"`)))

	tools, err := lease.client.ListTools(ctx)
	if err != nil {
		return nil, fmt.Errorf("list tools from %s: %w", source, err)
	}

	client := lease.client
	discovered := make([]mcpDiscoveredTool, 0, len(tools))
	for _, tool := range tools {
		tool := tool
		discovered = append(discovered, mcpDiscoveredTool{tool: tool, call: func(ctx context.Context, args map[string]any) (string, error) {
			result, err := client.CallTool(ctx, tool.Name, args)
			if service.IsToolResultError(err) {
				// The server's own message, unprefixed, is what a script shows.
				return "", err
			}
			if err != nil {
				return "", fmt.Errorf("call %s tool %q: %w", source, tool.Name, err)
			}
			return result, nil
		}})
	}
	return discovered, nil
}

func (r *mcpRuntime) addDiagnostic(err error) {
	if err != nil {
		r.diagnostics = append(r.diagnostics, err)
		slog.Warn("MCP runtime discovery failed", "error", err)
	}
}

// sortedRoutes returns every route in precedence order.
func (r *mcpRuntime) sortedRoutes() []mcpToolRoute {
	var routes []mcpToolRoute
	for _, namedRoutes := range r.routes {
		routes = append(routes, namedRoutes...)
	}
	sort.SliceStable(routes, func(i, j int) bool {
		if routes[i].priority == routes[j].priority {
			return routes[i].id < routes[j].id
		}
		return routes[i].priority < routes[j].priority
	})
	return routes
}

// mcpExposed is the naming of the routes known so far.
type mcpExposed struct {
	names  []string                  // exposed names in precedence order
	routes map[string][]mcpToolRoute // exposed name → routes in precedence order
	// aliases keeps every server tool callable as prefix__tool even while
	// its plain name is not shared, so a qualified name a client listed
	// still works when the other server is unreachable at call time.
	aliases map[string][]mcpToolRoute
	// shared lists the qualified names behind a plain name several servers serve.
	shared map[string][]string
}

func (e mcpExposed) lookup(name string) []mcpToolRoute {
	if routes := e.routes[name]; len(routes) > 0 {
		return routes
	}
	return e.aliases[name]
}

// exposedRoutes names the routes known so far. Groups are planned in
// configuration order, including sources not (or not successfully)
// discovered, so prefixes do not shift with discovery order or outages.
func (r *mcpRuntime) exposedRoutes() mcpExposed {
	routes := r.sortedRoutes()
	type keyed struct {
		priority int
		group    mcpNameGroup
	}
	var ordered []keyed
	index := map[string]int{}
	seen := map[[2]string]bool{}
	for _, route := range routes {
		i, ok := index[route.group]
		if !ok {
			i = len(ordered)
			index[route.group] = i
			ordered = append(ordered, keyed{priority: route.priority, group: mcpNameGroup{Key: route.group, Label: r.groupLabel(route.group), Local: route.group == ""}})
		}
		if key := [2]string{route.group, route.tool.Name}; !seen[key] {
			seen[key] = true
			ordered[i].group.Tools = append(ordered[i].group.Tools, route.tool.Name)
		}
	}
	for _, source := range r.sources {
		if _, ok := index[source.group]; !ok {
			index[source.group] = len(ordered)
			ordered = append(ordered, keyed{priority: source.priority, group: mcpNameGroup{Key: source.group, Label: r.groupLabel(source.group)}})
		}
	}
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].priority < ordered[j].priority })
	groups := make([]mcpNameGroup, len(ordered))
	for i, k := range ordered {
		groups[i] = k.group
	}
	plan := planMCPToolNames(groups)

	out := mcpExposed{routes: map[string][]mcpToolRoute{}, aliases: map[string][]mcpToolRoute{}, shared: plan.Shared}
	for _, route := range routes {
		name := plan.Names[route.group][route.tool.Name]
		if _, ok := out.routes[name]; !ok {
			out.names = append(out.names, name)
		}
		out.routes[name] = append(out.routes[name], route)
		if prefix := plan.Prefixes[route.group]; prefix != "" && name == route.tool.Name {
			alias := mcpQualifiedToolName(prefix, route.tool.Name)
			out.aliases[alias] = append(out.aliases[alias], route)
		}
	}
	return out
}

func (r *mcpRuntime) groupLabel(group string) string {
	if label := r.labels[group]; label != "" {
		return label
	}
	return mcpSourceLabel(group)
}

func (r *mcpRuntime) Tools() []service.Tool {
	exposed := r.exposedRoutes()
	tools := make([]service.Tool, 0, len(exposed.names))
	seen := make(map[string]bool)
	for _, name := range exposed.names {
		seen[name] = true
		tool := exposed.routes[name][0].tool
		tool.Name = name
		tools = append(tools, tool)
	}
	for _, tool := range r.features.Tools() {
		if !seen[tool.Name] {
			tools = append(tools, tool)
		}
	}
	return tools
}

func (r *mcpRuntime) ListTools(ctx context.Context) []service.Tool {
	for _, source := range r.sources {
		if ctx.Err() != nil {
			break
		}
		r.discoverSource(ctx, source)
	}
	return r.Tools()
}

// Diagnostics returns discovery failures collected while resolving lazy tool
// sources. ListTools remains best-effort because one unavailable upstream must
// not hide tools from healthy sources; callers that present discovery state can
// surface these warnings alongside the partial result.
func (r *mcpRuntime) Diagnostics() []string {
	out := make([]string, 0, len(r.diagnostics))
	for _, err := range r.diagnostics {
		out = append(out, err.Error())
	}
	return out
}

func (r *mcpRuntime) CallTool(ctx context.Context, name string, args map[string]any) (string, error) {
	if name == codeModeToolName {
		// A script started through this runtime (a gateway MCP server, an
		// MCP set) reaches every tool the runtime serves. A surface that
		// already recorded its own toolset (an agent loop) keeps it.
		if _, ok := service.CodeModeToolsFromContext(ctx); !ok {
			ctx = service.ContextWithCodeModeTools(ctx, r.codeModeProvider())
		}
	}
	// A configured tool keeps its plain name whatever the servers expose, so
	// it is called without connecting them. Any other name depends on every
	// server's tools, so all lazy sources are discovered first.
	if routes := r.exposedRoutes().routes[name]; len(routes) == 0 || routes[0].group != "" {
		for _, source := range r.sources {
			if ctx.Err() != nil {
				break
			}
			r.discoverSource(ctx, source)
		}
	}
	exposed := r.exposedRoutes()

	var callErrs []error
	if result, ok, err := callRoutes(ctx, exposed.lookup(name), args, &callErrs); ok {
		return result, err
	}

	if len(callErrs) == 0 && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if alternatives := exposed.shared[name]; len(callErrs) == 0 && len(alternatives) > 0 {
		return "", &mcpToolNotFoundError{name: name, alternatives: alternatives}
	}
	if len(callErrs) == 0 && r.features.Owns(name) {
		return r.features.Call(ctx, name, args)
	}
	if len(callErrs) > 0 {
		return "", fmt.Errorf("all MCP routes for tool %q failed: %w", name, errors.Join(callErrs...))
	}
	return "", &mcpToolNotFoundError{name: name, diagnostics: append([]error(nil), r.diagnostics...)}
}

// codeModeProvider serves code_execute with the runtime's own tools. Every
// lazy source is discovered before the script starts, so the concurrent
// nested calls only read the route table. Each nested call goes through the
// same route (and so the same admission) as a direct tools/call.
func (r *mcpRuntime) codeModeProvider() service.CodeModeProvider {
	return func(ctx context.Context) (*service.CodeModeToolset, func(), error) {
		tools := r.ListTools(ctx)
		return &service.CodeModeToolset{Tools: tools, Call: r.CallTool}, nil, nil
	}
}

// callRoutes tries one exposed name's routes (one server, or the configured
// tools of that name) in order. ok reports a settled call: a result, or a
// failure the tool itself reported, which another route would not answer
// differently.
func callRoutes(ctx context.Context, routes []mcpToolRoute, args map[string]any, callErrs *[]error) (string, bool, error) {
	for _, route := range routes {
		result, err := route.call(ctx, args)
		if err == nil {
			return result, true, nil
		}
		if service.IsToolResultError(err) {
			return "", true, err
		}
		*callErrs = append(*callErrs, fmt.Errorf("%s: %w", route.source, err))
	}
	return "", false, nil
}

func (r *mcpRuntime) discoverSource(ctx context.Context, source *mcpLazySource) {
	if source.done {
		return
	}
	source.done = true
	tools, err := source.discover(ctx)
	if err != nil {
		r.addDiagnostic(err)
		return
	}
	for _, tool := range tools {
		r.addRoute(source.priority, tool.tool, source.source, source.group, tool.call)
	}
}

func (r *mcpRuntime) Close(ctx context.Context) error {
	var errs []error
	for _, child := range r.children {
		if err := child.Close(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	for _, client := range r.owned {
		if err := closeMCPClient(ctx, client); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func closeMCPClient(ctx context.Context, client service.MCPClient) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		if closer, ok := client.(service.MCPClientContextCloser); ok {
			done <- closer.CloseContext(ctx)
			return
		}
		done <- client.Close()
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

const mcpRuntimeCloseTimeout = time.Second

func closeMCPRuntime(parent context.Context, runtime *mcpRuntime) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), mcpRuntimeCloseTimeout)
	defer cancel()
	if err := runtime.Close(ctx); err != nil {
		slog.Warn("close MCP runtime failed", "error", err)
	}
}

type mcpToolNotFoundError struct {
	name        string
	diagnostics []error
	// alternatives are the qualified names of a plain name several servers serve.
	alternatives []string
}

func (e *mcpToolNotFoundError) Error() string {
	if len(e.alternatives) > 0 {
		return fmt.Sprintf("unknown tool: %s is served by several MCP servers; call one of: %s", e.name, strings.Join(e.alternatives, ", "))
	}
	if len(e.diagnostics) == 0 {
		return fmt.Sprintf("unknown tool: %s", e.name)
	}
	return fmt.Sprintf("unknown tool: %s; MCP discovery failed: %v", e.name, errors.Join(e.diagnostics...))
}

// A tool absent because its upstream was denied is an admission failure,
// not an upstream outage. Preserve the causes for HTTP status selection.
func (e *mcpToolNotFoundError) Unwrap() []error {
	return e.diagnostics
}

type mcpRuntimeBuilder struct {
	server          *Server
	acquireUpstream func(context.Context, service.MCPUpstream) (mcpClientLease, error)
	acquireURL      func(context.Context, string) (mcpClientLease, error)
}

func (s *Server) newMCPRuntimeBuilder() *mcpRuntimeBuilder {
	return &mcpRuntimeBuilder{
		server:          s,
		acquireUpstream: s.acquireMCPClient,
		acquireURL: func(ctx context.Context, url string) (mcpClientLease, error) {
			client, err := service.NewHTTPMCPClient(ctx, url)
			return mcpClientLease{client: client, owned: true}, err
		},
	}
}

// buildGateway preserves gateway dispatch precedence:
// HTTP > upstream > referenced set > URL > builtin > workflow.
func (b *mcpRuntimeBuilder) buildGateway(ctx context.Context, srv *service.MCPServer) *mcpRuntime {
	runtime := newMCPRuntime()
	b.addInlineTools(runtime, srv)
	b.addHTTPTools(runtime, srv, true)
	b.addUpstreams(runtime, srv.Config.MCPUpstreams)

	for _, setName := range srv.Servers {
		setName := setName
		source := fmt.Sprintf("MCP set %q", setName)
		runtime.labels[source] = setName
		runtime.addSource(source, func(ctx context.Context) ([]mcpDiscoveredTool, error) {
			child, err := b.buildSet(ctx, setName)
			if err != nil {
				return nil, err
			}
			runtime.children = append(runtime.children, child)
			tools := child.ListTools(ctx)
			discovered := make([]mcpDiscoveredTool, 0, len(tools))
			for _, tool := range tools {
				tool := tool
				discovered = append(discovered, mcpDiscoveredTool{tool: tool, call: func(ctx context.Context, args map[string]any) (string, error) {
					return child.CallTool(ctx, tool.Name, args)
				}})
			}
			return discovered, nil
		})
	}

	for _, url := range srv.URLs {
		url := url
		source := fmt.Sprintf("MCP URL %q", url)
		runtime.addClientSource(source, func(ctx context.Context) (mcpClientLease, error) {
			return b.acquireURL(ctx, url)
		})
	}

	b.addBuiltins(ctx, runtime, srv.Config)
	b.addWorkflows(ctx, runtime, srv.Config)
	return runtime
}

// buildSet preserves direct MCP-set dispatch precedence:
// builtin > workflow > upstream > HTTP.
func (b *mcpRuntimeBuilder) buildSet(ctx context.Context, setName string) (*mcpRuntime, error) {
	srv, err := b.server.mcpSetToVirtualServer(ctx, setName)
	if err != nil {
		return nil, err
	}

	runtime := newMCPRuntime()
	b.addInlineTools(runtime, srv)
	b.addBuiltins(ctx, runtime, srv.Config)
	b.addWorkflows(ctx, runtime, srv.Config)
	b.addUpstreams(runtime, srv.Config.MCPUpstreams)
	b.addHTTPTools(runtime, srv, false)
	return runtime, nil
}

func (b *mcpRuntimeBuilder) addInlineTools(runtime *mcpRuntime, srv *service.MCPServer) {
	for _, configured := range srv.Config.InlineTools {
		configured := configured
		schema := configured.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		tool := service.Tool{Name: configured.Name, Description: configured.Description, InputSchema: schema}
		runtime.addTool(tool, "MCP inline tool", func(ctx context.Context, args map[string]any) (string, error) {
			if err := workflow.AuthorizeToolHandler(ctx, configured.Name, configured.HandlerType, configured.SourceSkillID, configured.Handler); err != nil {
				return "", err
			}
			lookup, lister, err := b.server.inlineToolVariables(ctx, configured)
			if err != nil {
				return "", err
			}
			if configured.HandlerType == "bash" {
				return workflow.ExecuteBashHandler(ctx, configured.Handler, args, lister, 0)
			}
			return workflow.ExecuteJSHandlerWithOptions(configured.Handler, args, workflow.JSHandlerOptions{Context: ctx, VarLookup: lookup})
		})
	}
}

func (b *mcpRuntimeBuilder) addHTTPTools(runtime *mcpRuntime, srv *service.MCPServer, gatewayResult bool) {
	for _, httpTool := range srv.Config.HTTPTools {
		httpTool := httpTool
		schema := httpTool.InputSchema
		if schema == nil {
			schema = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		tool := service.Tool{Name: httpTool.Name, Description: httpTool.Description, InputSchema: schema}
		runtime.addTool(tool, "HTTP tool", func(ctx context.Context, args map[string]any) (string, error) {
			if gatewayResult {
				return b.server.callGatewayMCPHTTPTool(ctx, httpTool, args)
			}
			return b.server.callHTTPToolInline(ctx, httpTool, args, srv)
		})
	}
}

func (b *mcpRuntimeBuilder) addUpstreams(runtime *mcpRuntime, upstreams []service.MCPUpstream) {
	for _, upstream := range upstreams {
		upstream := upstream
		name := upstream.URL + upstream.Command
		source := fmt.Sprintf("MCP upstream %q", name)
		group := "upstream:" + mcpUpstreamIdentity(upstream)
		runtime.labels[group] = mcpUpstreamLabel(upstream)
		runtime.addClientSourceIn(source, group, func(ctx context.Context) (mcpClientLease, error) {
			return b.acquireUpstream(ctx, upstream)
		})
	}
}

func (b *mcpRuntimeBuilder) addBuiltins(ctx context.Context, runtime *mcpRuntime, config service.MCPServerConfig) {
	enabled := make(map[string]bool, len(config.EnabledBuiltinTools))
	for _, name := range config.EnabledBuiltinTools {
		enabled[name] = true
	}
	inScope := func(name string) bool { return enabled[name] }
	for _, toolName := range config.EnabledBuiltinTools {
		if b.server.checkBuiltinToolFeatures(ctx, toolName) != nil {
			continue
		}
		if !isKnownBuiltinTool(toolName) {
			continue
		}
		for _, builtin := range builtinTools {
			if builtin.Name != toolName {
				continue
			}
			builtin := builtin
			tool := service.Tool{Name: builtin.Name, Description: builtin.Description, InputSchema: builtin.InputSchema}
			imageConfig := (*service.ImageGenerationConfig)(nil)
			if builtin.Name == "generate_image" {
				imageConfig = config.ImageGeneration
				tool = generateImageToolForConfig(tool, imageConfig)
			}
			runtime.addTool(tool, "builtin", func(ctx context.Context, args map[string]any) (string, error) {
				if imageConfig != nil {
					args = applyImageGenerationConfig(args, imageConfig)
				}
				result, err := b.server.dispatchBuiltinTool(service.ContextWithBuiltinToolScope(ctx, inScope), builtin.Name, args)
				if err != nil {
					return "", fmt.Errorf("builtin tool execution failed: %w", err)
				}
				return result, nil
			})
			break
		}
	}
}

func (b *mcpRuntimeBuilder) addWorkflows(ctx context.Context, runtime *mcpRuntime, config service.MCPServerConfig) {
	if b.server.workflowStore == nil {
		return
	}
	for _, workflowID := range config.WorkflowIDs {
		wf, err := b.server.workflowStore.GetWorkflow(ctx, workflowID)
		if err != nil {
			runtime.addDiagnostic(fmt.Errorf("load workflow %q: %w", workflowID, err))
			continue
		}
		if wf == nil {
			continue
		}
		tool := b.server.activeWorkflowToolDef(ctx, wf)
		runtime.addTool(tool, fmt.Sprintf("workflow %q", workflowID), func(ctx context.Context, args map[string]any) (string, error) {
			result, err := b.server.executeWorkflowTool(ctx, wf, args)
			if err != nil {
				return "", fmt.Errorf("workflow tool execution failed: %w", err)
			}
			return result, nil
		})
	}
}
