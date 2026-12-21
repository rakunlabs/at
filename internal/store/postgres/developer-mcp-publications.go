package postgres

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/doug-martin/goqu/v9"
	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
)

type publicationPayload struct {
	Template *service.DeveloperMCPServer `json:"template,omitempty"`
	Tools    []service.Tool              `json:"tools,omitempty"`
	Pin      string                      `json:"pin,omitempty"`
}

func (p *Postgres) ListDeveloperMCPPublications(ctx context.Context, id string) ([]service.DeveloperMCPPublication, error) {
	a, err := developerSpaceActor(ctx)
	if err != nil {
		return nil, err
	}
	var rows []struct {
		ID      string `db:"id"`
		Owner   string `db:"owner_user_id"`
		Space   string `db:"space_id"`
		Name    string `db:"name"`
		Kind    string `db:"kind"`
		Payload string `db:"payload"`
	}
	q := p.goqu.From(p.workspaceTable("developer_mcp_publications")).Where(goqu.Ex{"workspace_id": a.WorkspaceID})
	if id != "" {
		q = q.Where(goqu.Ex{"id": id})
	}
	if err := q.Order(goqu.C("name").Asc(), goqu.C("id").Asc()).ScanStructsContext(ctx, &rows); err != nil {
		return nil, fmt.Errorf("list space MCP publications: %w", err)
	}
	out := make([]service.DeveloperMCPPublication, 0, len(rows))
	for _, r := range rows {
		var data publicationPayload
		if err := json.Unmarshal([]byte(r.Payload), &data); err != nil {
			return nil, fmt.Errorf("decode space publication: %w", err)
		}
		out = append(out, service.DeveloperMCPPublication{ID: r.ID, Owner: r.Owner, Space: r.Space, Name: r.Name, Kind: r.Kind, Mine: a.UserID == r.Owner, Template: data.Template, Tools: data.Tools, Pin: data.Pin})
	}
	return out, nil
}

func (p *Postgres) PublishDeveloperMCP(ctx context.Context, pub service.DeveloperMCPPublication) error {
	space, err := p.GetDeveloperSpace(ctx, pub.Space)
	if err != nil {
		return err
	}
	if space == nil {
		return service.ErrAccessDenied
	}
	data, err := json.Marshal(publicationPayload{Template: pub.Template, Tools: pub.Tools, Pin: pub.Pin})
	if err != nil {
		return fmt.Errorf("encode publication: %w", err)
	}
	_, err = p.goqu.Insert(p.workspaceTable("developer_mcp_publications")).Rows(goqu.Record{
		"id": ulid.Make().String(), "owner_user_id": space.OwnerUserID, "workspace_id": space.WorkspaceID, "space_id": space.ID, "name": pub.Name, "kind": pub.Kind, "payload": string(data),
	}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("publish space MCP: %w", err)
	}
	return nil
}

func (p *Postgres) UnpublishDeveloperMCP(ctx context.Context, id string) error {
	a, err := developerSpaceActor(ctx)
	if err != nil {
		return err
	}
	res, err := p.goqu.Delete(p.workspaceTable("developer_mcp_publications")).Where(goqu.Ex{"workspace_id": a.WorkspaceID, "owner_user_id": a.UserID, "id": id}).Executor().ExecContext(ctx)
	if err != nil {
		return fmt.Errorf("remove space publication: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return service.ErrDeveloperSpaceNotFound
	}
	return nil
}
