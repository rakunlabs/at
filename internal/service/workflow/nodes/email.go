package nodes

import (
	"context"
	"fmt"
	"strings"

	"github.com/rytsh/mugo/templatex"

	"github.com/rakunlabs/at/internal/render"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/mailer"
	"github.com/rakunlabs/at/internal/service/workflow"
)

func (*emailNode) Meta() workflow.NodeMeta {
	return workflow.NodeMeta{
		Type:        "email",
		Label:       "Email",
		Category:    "processing",
		Description: "Send an email through one of the workspace's email servers, with Go template support",
		Inputs: []workflow.PortMeta{
			{Name: "data", Type: workflow.PortTypeData, Accept: []workflow.PortType{workflow.PortTypeText}, Label: "Data", Position: "left"},
			{Name: "values", Type: workflow.PortTypeData, Label: "Values", Position: "left"},
			{Name: "attachments", Type: workflow.PortTypeData, Label: "Attachments", Position: "left"},
			{Name: "inline_images", Type: workflow.PortTypeData, Accept: []workflow.PortType{workflow.PortTypeText}, Label: "Inline images", Position: "left"},
		},
		Outputs: []workflow.PortMeta{
			{Name: "success", Type: workflow.PortTypeData, Label: "Success", Position: "right"},
			{Name: "error", Type: workflow.PortTypeData, Label: "Error", Position: "right"},
			{Name: "always", Type: workflow.PortTypeData, Label: "Always", Position: "right"},
		},
		Fields: []workflow.FieldMeta{
			{Name: "label", Type: "string", Required: true, Description: "Display name"},
			{Name: "config_id", Type: "string", Required: true, Description: "ID of the email server (node config of type email)"},
			{Name: "to", Type: "string", Required: true, Description: "Recipient addresses (Go template, comma-separated)"},
			{Name: "cc", Type: "string", Description: "CC addresses"},
			{Name: "bcc", Type: "string", Description: "BCC addresses"},
			{Name: "subject", Type: "string", Description: "Email subject (Go template)"},
			{Name: "body", Type: "string", Description: "Email body (Go template)"},
			{Name: "content_type", Type: "string", Default: "text/plain", Enum: []string{"text/plain", "text/html"}, Description: "Content type"},
			{Name: "from", Type: "string", Description: "Sender override (Go template)"},
			{Name: "reply_to", Type: "string", Description: "Reply-to address (Go template)"},
			{Name: "attachments", Type: "string", Description: "Run-workspace file paths to attach, one per line (Go template)"},
			{Name: "inline_images", Type: "string", Description: "Run-workspace image paths to show inside an HTML body, one per line (Go template)"},
		},
		Color: "amber",
	}
}

// emailNode sends an email using a referenced NodeConfig for server
// settings. All string config fields (to, cc, bcc, subject, body, from,
// reply_to) support Go text/template syntax.
//
// Config (node.Data):
//
//	"config_id":     string — ID of the NodeConfig (type "email") with the server settings (required)
//	"to":            string — comma-separated recipient list template (required)
//	"cc":            string — comma-separated CC list template (optional)
//	"bcc":           string — comma-separated BCC list template (optional)
//	"subject":       string — subject line template (required)
//	"body":          string — email body template (required)
//	"content_type":  string — "text/plain" or "text/html" (default "text/plain")
//	"from":          string — sender address override template (optional; defaults to config value)
//	"reply_to":      string — Reply-To header template (optional)
//	"attachments":   string — run-workspace file paths, one per line or comma-separated (template, optional)
//	"inline_images": string — run-workspace image paths embedded in an HTML body (template, optional)
//
// The NodeConfig data is service.EmailServerConfig (SMTP or Nightmail).
//
// Input ports:
//
//	"data"   — upstream data; also available as template context
//	"values" — additional template variables (merged on top of data)
//	"attachments" — file references, paths or inline {name, content_base64}
//	                items (see parseAttachmentInput); combined with the field
//	"inline_images" — images in the same shapes, embedded (Content-ID) rather
//	                attached; requires content_type text/html. The body
//	                references them with {{cid "name"}} / {{cid 0}}; any image
//	                it does not reference is appended at the end of the body.
//
// Template functions: getVar, cid, and markdown (renders model Markdown to
// HTML with raw HTML dropped) — e.g. {{markdown .response}}.
//
// Attachment files are read from the run workspace (runs/<run_id>), the
// directory HTTP Request's save_response and exec's AT_WORK_DIR write to.
//
// Output ports (selection-based):
//
//	index 0 = "error"   — activated on send failure
//	index 1 = "success" — activated on successful send
//	index 2 = "always"  — always activated
type emailNode struct {
	configID    string
	toTmpl      string
	ccTmpl      string
	bccTmpl     string
	subjectTmpl string
	bodyTmpl    string
	contentType string
	fromTmpl    string
	replyToTmpl string
	attachTmpl  string
	inlineTmpl  string
}

func init() {
	workflow.RegisterNodeType("email", newEmailNode)
}

func newEmailNode(node service.WorkflowNode) (workflow.Noder, error) {
	configID, _ := node.Data["config_id"].(string)
	to, _ := node.Data["to"].(string)
	cc, _ := node.Data["cc"].(string)
	bcc, _ := node.Data["bcc"].(string)
	subject, _ := node.Data["subject"].(string)
	body, _ := node.Data["body"].(string)
	contentType, _ := node.Data["content_type"].(string)
	if contentType == "" {
		contentType = "text/plain"
	}
	from, _ := node.Data["from"].(string)
	replyTo, _ := node.Data["reply_to"].(string)
	attachments, _ := node.Data["attachments"].(string)
	inlineImages, _ := node.Data["inline_images"].(string)

	return &emailNode{
		configID:    configID,
		toTmpl:      to,
		ccTmpl:      cc,
		bccTmpl:     bcc,
		subjectTmpl: subject,
		bodyTmpl:    body,
		contentType: contentType,
		fromTmpl:    from,
		replyToTmpl: replyTo,
		attachTmpl:  strings.TrimSpace(attachments),
		inlineTmpl:  strings.TrimSpace(inlineImages),
	}, nil
}

func (n *emailNode) Type() string { return "email" }

func (n *emailNode) Validate(_ context.Context, reg *workflow.Registry) error {
	if n.configID == "" {
		return fmt.Errorf("email: 'config_id' is required")
	}
	if n.toTmpl == "" {
		return fmt.Errorf("email: 'to' is required")
	}
	if n.subjectTmpl == "" {
		return fmt.Errorf("email: 'subject' is required")
	}
	if n.bodyTmpl == "" {
		return fmt.Errorf("email: 'body' is required")
	}
	if n.inlineTmpl != "" && n.contentType != "text/html" {
		return fmt.Errorf("email: inline images need content_type text/html")
	}
	if reg.NodeConfigLookup == nil {
		return fmt.Errorf("email: node config lookup not available")
	}
	return nil
}

func (n *emailNode) Run(ctx context.Context, reg *workflow.Registry, inputs map[string]any) (workflow.NodeResult, error) {
	// Look up SMTP configuration.
	cfg, err := reg.NodeConfigLookup(n.configID)
	if err != nil {
		return nil, fmt.Errorf("email: lookup config %q: %w", n.configID, err)
	}
	if cfg == nil {
		return nil, fmt.Errorf("email: config %q not found", n.configID)
	}
	if cfg.Type != service.NodeConfigTypeEmail {
		return nil, fmt.Errorf("email: config %q has type %q, expected \"email\"", n.configID, cfg.Type)
	}
	serverConfig, err := service.ParseEmailServer(cfg.Data)
	if err != nil {
		return nil, fmt.Errorf("email: config %q: %w", n.configID, err)
	}
	server := serverConfig.Server()

	// Build template context.
	tmplCtx := buildTemplateContext(inputs)
	extraFuncs := varFuncMap(reg)
	extraFuncs["markdown"] = mailer.MarkdownToHTML

	// Inline images are resolved first so the body template can reference
	// them with {{cid ...}}.
	inlineImages, err := n.resolveInlineImages(ctx, inputs, tmplCtx, extraFuncs)
	if err != nil {
		return nil, err
	}
	if len(inlineImages) > 0 && n.contentType != "text/html" {
		return nil, fmt.Errorf("email: inline images need content_type text/html")
	}
	inlineImageFuncs(inlineImages, tmplCtx, extraFuncs)

	// Render all template fields.
	to, err := renderEmailTemplate("to", n.toTmpl, tmplCtx, extraFuncs)
	if err != nil {
		return nil, err
	}
	cc, err := renderEmailTemplate("cc", n.ccTmpl, tmplCtx, extraFuncs)
	if err != nil {
		return nil, err
	}
	bcc, err := renderEmailTemplate("bcc", n.bccTmpl, tmplCtx, extraFuncs)
	if err != nil {
		return nil, err
	}
	subject, err := renderEmailTemplate("subject", n.subjectTmpl, tmplCtx, extraFuncs)
	if err != nil {
		return nil, err
	}
	body, err := renderEmailTemplate("body", n.bodyTmpl, tmplCtx, extraFuncs)
	if err != nil {
		return nil, err
	}
	body = appendUnreferencedImages(body, inlineImages)

	// Resolve sender: node override > config default.
	from, err := renderEmailTemplate("from", n.fromTmpl, tmplCtx, extraFuncs)
	if err != nil {
		return nil, err
	}
	if from != "" {
		server.From, server.FromName = from, ""
	}

	replyTo, err := renderEmailTemplate("reply_to", n.replyToTmpl, tmplCtx, extraFuncs)
	if err != nil {
		return nil, err
	}

	attachments, err := n.resolveAttachments(ctx, inputs, tmplCtx, extraFuncs)
	if err != nil {
		return nil, err
	}

	message := mailer.Message{To: splitAddresses(to), Cc: splitAddresses(cc), Bcc: splitAddresses(bcc), ReplyTo: replyTo, Subject: subject, Attachments: attachments}
	if n.contentType == "text/html" {
		message.HTML = body
	} else {
		message.Text = body
	}
	for _, img := range inlineImages {
		file := img.File
		file.ContentID = img.contentID
		message.Inline = append(message.Inline, file)
	}
	// Mistakes in the step fail the node; only delivery reaches the error port.
	if err := mailer.Validate(server, message); err != nil {
		return nil, fmt.Errorf("email: %w", err)
	}
	sendErr := mailer.Send(ctx, server, message)

	outData := map[string]any{
		"status": "sent",
	}
	if len(attachments) > 0 {
		names := make([]string, len(attachments))
		for i, a := range attachments {
			names[i] = a.Name
		}
		outData["attachments"] = names
	}
	if len(inlineImages) > 0 {
		names := make([]string, len(inlineImages))
		for i, img := range inlineImages {
			names[i] = img.Name
		}
		outData["inline_images"] = names
	}

	// Selection-based routing by port name.
	selection := []string{"always"}
	if sendErr != nil {
		outData["error"] = sendErr.Error()
		outData["status"] = "failed"
		selection = append(selection, "error")
	} else {
		selection = append(selection, "success")
	}

	return workflow.NewSelectionResult(outData, selection), nil
}

// resolveAttachments combines the templated field with the attachments input
// port and loads every file. No run workspace is needed when nothing is attached.
func (n *emailNode) resolveAttachments(ctx context.Context, inputs map[string]any, tmplCtx map[string]any, funcs map[string]any) ([]mailer.File, error) {
	rendered, err := renderEmailTemplate("attachments", n.attachTmpl, tmplCtx, funcs)
	if err != nil {
		return nil, err
	}
	files, err := resolveStepAttachments(ctx, inputs, rendered)
	if err != nil {
		return nil, fmt.Errorf("email: %w", err)
	}
	return files, nil
}

// resolveStepAttachments loads the files named by a step's rendered
// attachments field and its attachments input port.
func resolveStepAttachments(ctx context.Context, inputs map[string]any, rendered string) ([]mailer.File, error) {
	portValue, hasPort := inputs["attachments"]
	if strings.TrimSpace(rendered) == "" && (!hasPort || portValue == nil) {
		return nil, nil
	}

	runDir, err := runWorkspaceDir(ctx)
	if err != nil {
		return nil, fmt.Errorf("attachments need a workflow run workspace: %w", err)
	}
	specs, err := parseAttachmentField(runDir, rendered)
	if err != nil {
		return nil, fmt.Errorf("attachments: %w", err)
	}
	if hasPort {
		fromPort, err := parseAttachmentInput(runDir, portValue)
		if err != nil {
			return nil, fmt.Errorf("attachments input: %w", err)
		}
		specs = append(specs, fromPort...)
	}
	return loadAttachments(ctx, specs)
}

// renderEmailTemplate renders a Go text/template string, returning empty string for empty templates.
func renderEmailTemplate(name, tmplText string, ctx map[string]any, funcs map[string]any) (string, error) {
	if tmplText == "" {
		return "", nil
	}
	result, err := render.ExecuteWithData(tmplText, ctx, templatex.WithExecFuncMap(funcs))
	if err != nil {
		return "", fmt.Errorf("email: template %q: %w", name, err)
	}
	return string(result), nil
}

// splitAddresses splits a list of email addresses by comma or semicolon,
// trimming whitespace and stripping brackets.
func splitAddresses(s string) []string {
	if s == "" {
		return nil
	}
	// Normalize separators: replace semicolon with comma
	s = strings.ReplaceAll(s, ";", ",")
	// Remove brackets if present (e.g. ["a@b.com", "c@d.com"] -> "a@b.com", "c@d.com")
	s = strings.ReplaceAll(s, "[", "")
	s = strings.ReplaceAll(s, "]", "")
	s = strings.ReplaceAll(s, "\"", "") // Remove quotes commonly found in JSON arrays

	parts := strings.Split(s, ",")
	addrs := make([]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			addrs = append(addrs, p)
		}
	}
	return addrs
}
