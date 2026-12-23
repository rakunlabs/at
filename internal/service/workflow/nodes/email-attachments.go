package nodes

import (
	"context"
	"encoding/base64"
	"fmt"
	"path"
	"strings"

	"github.com/rakunlabs/at/internal/service/mailer"
	"github.com/rakunlabs/at/internal/service/workflow"
)

// attachmentSpec is one requested attachment before its bytes are loaded:
// either a stored file (workspacePath) or inline base64 content.
type attachmentSpec struct {
	workspacePath string
	name          string
	contentType   string
	inline        []byte
	hasInline     bool
}

// parseAttachmentField splits the rendered attachments field into run
// workspace paths. Newlines and commas separate entries.
func parseAttachmentField(runDir, rendered string) ([]attachmentSpec, error) {
	var specs []attachmentSpec
	for _, line := range strings.FieldsFunc(rendered, func(r rune) bool { return r == '\n' || r == ',' }) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		rel, err := cleanRunPath(line)
		if err != nil {
			return nil, err
		}
		specs = append(specs, attachmentSpec{workspacePath: path.Join(runDir, rel), name: path.Base(rel)})
	}
	return specs, nil
}

// parseAttachmentInput accepts what upstream nodes naturally produce:
//   - a path string, or a list of them
//   - a file reference {path|workspace_path, name?, content_type?}
//     (the "file" output of HTTP Request, or any node that emits the shape)
//   - an inline object {name, content_base64, content_type?} from a Script node
//   - an object wrapping one of the above under "file" or "attachments"
//   - a list mixing any of these
func parseAttachmentInput(runDir string, value any) ([]attachmentSpec, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case string:
		return parseAttachmentField(runDir, v)
	case []any:
		var specs []attachmentSpec
		for i, item := range v {
			parsed, err := parseAttachmentInput(runDir, item)
			if err != nil {
				return nil, fmt.Errorf("attachment %d: %w", i+1, err)
			}
			specs = append(specs, parsed...)
		}
		return specs, nil
	case []string:
		items := make([]any, len(v))
		for i := range v {
			items[i] = v[i]
		}
		return parseAttachmentInput(runDir, items)
	case map[string]any:
		return parseAttachmentObject(runDir, v)
	default:
		return nil, fmt.Errorf("unsupported attachment value of type %T", value)
	}
}

func parseAttachmentObject(runDir string, v map[string]any) ([]attachmentSpec, error) {
	name, _ := v["name"].(string)
	name = safeFileName(name)
	contentType, _ := v["content_type"].(string)

	if encoded, ok := v["content_base64"].(string); ok {
		if name == "" {
			return nil, fmt.Errorf("inline attachment requires a name")
		}
		content, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil {
			return nil, fmt.Errorf("inline attachment %q: invalid base64: %w", name, err)
		}
		return []attachmentSpec{{name: name, contentType: contentType, inline: content, hasInline: true}}, nil
	}

	if workspacePath, ok := v["workspace_path"].(string); ok && strings.TrimSpace(workspacePath) != "" {
		cleaned, err := cleanRunPath(workspacePath)
		if err != nil {
			return nil, err
		}
		if name == "" {
			name = path.Base(cleaned)
		}
		return []attachmentSpec{{workspacePath: cleaned, name: name, contentType: contentType}}, nil
	}

	if p, ok := v["path"].(string); ok && strings.TrimSpace(p) != "" {
		rel, err := cleanRunPath(p)
		if err != nil {
			return nil, err
		}
		if name == "" {
			name = path.Base(rel)
		}
		return []attachmentSpec{{workspacePath: path.Join(runDir, rel), name: name, contentType: contentType}}, nil
	}

	for _, key := range []string{"file", "attachments"} {
		if nested, ok := v[key]; ok {
			return parseAttachmentInput(runDir, nested)
		}
	}

	return nil, fmt.Errorf("attachment object needs path, workspace_path or content_base64")
}

// loadAttachments reads every requested file through the execution root, so
// containment and file admission match the file tools. Count and total size
// are bounded because the whole message is assembled in memory.
func loadAttachments(ctx context.Context, specs []attachmentSpec) ([]mailer.File, error) {
	if len(specs) > maxAttachmentCount {
		return nil, fmt.Errorf("too many attachments: %d (maximum %d)", len(specs), maxAttachmentCount)
	}
	var total int64
	out := make([]mailer.File, 0, len(specs))
	for _, spec := range specs {
		content := spec.inline
		if !spec.hasInline {
			var err error
			content, err = workflow.ReadWorkspaceFile(ctx, spec.workspacePath, maxAttachmentTotalBytes-total)
			if err != nil {
				return nil, fmt.Errorf("attachment %q: %w", spec.name, err)
			}
		}
		total += int64(len(content))
		if total > maxAttachmentTotalBytes {
			return nil, fmt.Errorf("attachments exceed %d bytes in total", maxAttachmentTotalBytes)
		}
		out = append(out, mailer.File{
			Name:        spec.name,
			ContentType: attachmentContentType(spec.contentType, spec.name, content),
			Content:     content,
		})
	}
	return out, nil
}
