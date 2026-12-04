package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/store/postgres"
	"github.com/rakunlabs/at/internal/store/postgres/postgrestest"
)

func newConnTestServer(t *testing.T) (*Server, *postgres.Postgres) {
	t.Helper()
	store := postgrestest.New(t, nil)
	s := &Server{
		connectionStore: store,
		agentStore:      store,
		variableStore:   store,
	}
	return s, store
}

func TestConnectionAPI_CreateAndList(t *testing.T) {
	s, _ := newConnTestServer(t)

	// Create
	body := `{
		"provider": "youtube",
		"name": "Main Channel",
		"account_label": "@rakunlabs",
		"credentials": {
			"client_id": "id-1",
			"client_secret": "secret-1",
			"refresh_token": "refresh-1"
		}
	}`
	req := legacyScopedRequest(http.MethodPost, "/api/v1/connections", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.CreateConnectionAPI(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status %d, body=%s", w.Code, w.Body.String())
	}
	var created connectionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.ID == "" {
		t.Fatal("missing ID")
	}
	if !created.Credentials.RefreshTokenSet {
		t.Error("RefreshTokenSet should be true")
	}
	if created.Credentials.RefreshToken != "" {
		t.Error("secrets should be redacted in create response (no ?reveal)")
	}

	// List: filter by provider.
	req = legacyScopedRequest(http.MethodGet, "/api/v1/connections?provider=youtube", nil)
	w = httptest.NewRecorder()
	s.ListConnectionsAPI(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list: status %d", w.Code)
	}
	var list []connectionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list) != 1 || list[0].Name != "Main Channel" {
		t.Fatalf("list: %+v", list)
	}
}

func TestConnectionAPI_UniqueViolation(t *testing.T) {
	s, _ := newConnTestServer(t)

	body := `{"provider":"youtube","name":"X","credentials":{"refresh_token":"r"}}`
	for i := 0; i < 2; i++ {
		req := legacyScopedRequest(http.MethodPost, "/api/v1/connections", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.CreateConnectionAPI(w, req)
		if i == 0 && w.Code != http.StatusCreated {
			t.Fatalf("first create: status %d", w.Code)
		}
		if i == 1 && w.Code != http.StatusConflict {
			t.Fatalf("duplicate create: expected 409, got %d: %s", w.Code, w.Body.String())
		}
	}
}

func TestConnectionAPI_DeleteWithReferences(t *testing.T) {
	s, store := newConnTestServer(t)
	seedTestProvider(t, store, "anthropic")

	// Create the connection.
	conn, err := store.CreateConnection(legacyScopedContext(), service.Connection{
		Provider: "youtube",
		Name:     "Main",
		Credentials: service.ConnectionCredentials{
			RefreshToken: "r1",
		},
	})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}

	// Create two agents referencing it.
	agent1, err := store.CreateAgent(legacyScopedContext(), service.Agent{
		Name: "Agent One",
		Config: service.AgentConfig{
			Provider:    "anthropic",
			Connections: map[string]string{"youtube": conn.ID},
		},
	})
	if err != nil {
		t.Fatalf("CreateAgent 1: %v", err)
	}
	seedTestSkill(t, store, "youtube_publish")
	agent2, err := store.CreateAgent(legacyScopedContext(), service.Agent{
		Name: "Agent Two",
		Config: service.AgentConfig{
			Provider: "anthropic",
			Skills: []service.SkillRef{
				{ID: "youtube_publish", Connections: map[string]string{"youtube": conn.ID}},
			},
		},
	})
	if err != nil {
		t.Fatalf("CreateAgent 2: %v", err)
	}

	// Delete without force: should 409 with the list.
	req := legacyScopedRequest(http.MethodDelete, "/api/v1/connections/"+conn.ID, nil)
	req.SetPathValue("id", conn.ID)
	w := httptest.NewRecorder()
	s.DeleteConnectionAPI(w, req)
	if w.Code != http.StatusConflict {
		t.Fatalf("delete without force: expected 409, got %d: %s", w.Code, w.Body.String())
	}
	var conflict map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &conflict)
	refs, _ := conflict["used_by_agents"].([]any)
	if len(refs) != 2 {
		t.Errorf("expected 2 agent refs, got %d: %v", len(refs), conflict)
	}

	// Delete with force: should succeed and strip references.
	req = legacyScopedRequest(http.MethodDelete, "/api/v1/connections/"+conn.ID+"?force=true", nil)
	req.SetPathValue("id", conn.ID)
	w = httptest.NewRecorder()
	s.DeleteConnectionAPI(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("delete with force: status %d: %s", w.Code, w.Body.String())
	}

	// Verify references were stripped.
	a1, _ := store.GetAgent(legacyScopedContext(), agent1.ID)
	if a1 != nil && a1.Config.Connections["youtube"] != "" {
		t.Errorf("agent1 still references connection: %v", a1.Config.Connections)
	}
	a2, _ := store.GetAgent(legacyScopedContext(), agent2.ID)
	if a2 != nil && len(a2.Config.Skills) > 0 && a2.Config.Skills[0].Connections["youtube"] != "" {
		t.Errorf("agent2 skill override still present: %v", a2.Config.Skills[0].Connections)
	}
	gone, _ := store.GetConnection(legacyScopedContext(), conn.ID)
	if gone != nil {
		t.Errorf("connection not deleted: %+v", gone)
	}
}

func TestConnectionAPI_CopyAppFrom(t *testing.T) {
	s, store := newConnTestServer(t)
	src, err := store.CreateConnection(legacyScopedContext(), service.Connection{
		Provider: "youtube", Name: "First channel",
		Credentials: service.ConnectionCredentials{ClientID: "app-id", ClientSecret: "app-secret", RefreshToken: "first-refresh"},
	})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	other, err := store.CreateConnection(legacyScopedContext(), service.Connection{
		Provider: "spotify", Name: "Music", Credentials: service.ConnectionCredentials{ClientID: "s", ClientSecret: "s"},
	})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}

	create := func(body string) *httptest.ResponseRecorder {
		req := legacyScopedRequest(http.MethodPost, "/api/v1/connections", bytes.NewBufferString(body))
		w := httptest.NewRecorder()
		s.CreateConnectionAPI(w, req)
		return w
	}

	tests := []struct {
		name   string
		body   string
		status int
	}{
		{"unknown source", `{"provider":"youtube","name":"X","copy_app_from":"missing"}`, http.StatusNotFound},
		{"other provider", `{"provider":"youtube","name":"Y","copy_app_from":"` + other.ID + `"}`, http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if w := create(tt.body); w.Code != tt.status {
				t.Fatalf("status %d, want %d: %s", w.Code, tt.status, w.Body.String())
			}
		})
	}

	w := create(`{"provider":"youtube","name":"Second channel","copy_app_from":"` + src.ID + `"}`)
	if w.Code != http.StatusCreated {
		t.Fatalf("create: status %d: %s", w.Code, w.Body.String())
	}
	var created connectionResponse
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got, err := store.GetConnection(legacyScopedContext(), created.ID)
	if err != nil || got == nil {
		t.Fatalf("GetConnection: %v", err)
	}
	if got.Credentials.ClientID != "app-id" || got.Credentials.ClientSecret != "app-secret" {
		t.Errorf("app not copied: %+v", got.Credentials)
	}
	if got.Credentials.RefreshToken != "" {
		t.Errorf("refresh token must not be copied, got %q", got.Credentials.RefreshToken)
	}
}

func TestConnectionAPI_ListIncludesUsage(t *testing.T) {
	s, store := newConnTestServer(t)
	seedTestProvider(t, store, "anthropic")

	conn, _ := store.CreateConnection(legacyScopedContext(), service.Connection{
		Provider: "youtube",
		Name:     "Shared",
		Credentials: service.ConnectionCredentials{
			RefreshToken: "r",
		},
	})
	// Two agents share the same connection.
	for _, name := range []string{"A", "B"} {
		_, err := store.CreateAgent(legacyScopedContext(), service.Agent{
			Name: name,
			Config: service.AgentConfig{
				Provider:    "anthropic",
				Connections: map[string]string{"youtube": conn.ID},
			},
		})
		if err != nil {
			t.Fatalf("CreateAgent %s: %v", name, err)
		}
	}

	req := legacyScopedRequest(http.MethodGet, "/api/v1/connections", nil)
	w := httptest.NewRecorder()
	s.ListConnectionsAPI(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("list: %d", w.Code)
	}
	var list []connectionResponse
	_ = json.Unmarshal(w.Body.Bytes(), &list)
	if len(list) != 1 {
		t.Fatalf("expected 1 connection, got %d", len(list))
	}
	if len(list[0].UsedByAgents) != 2 {
		t.Errorf("expected 2 using agents, got %d: %+v", len(list[0].UsedByAgents), list[0].UsedByAgents)
	}
}

func TestConnectionAPI_RevealSecrets(t *testing.T) {
	s, store := newConnTestServer(t)

	conn, _ := store.CreateConnection(legacyScopedContext(), service.Connection{
		Provider: "youtube",
		Name:     "Secret",
		Credentials: service.ConnectionCredentials{
			ClientID:     "id-x",
			ClientSecret: "secret-x",
			RefreshToken: "refresh-x",
		},
	})

	// Without ?reveal: secrets redacted.
	req := legacyScopedRequest(http.MethodGet, "/api/v1/connections/"+conn.ID, nil)
	req.SetPathValue("id", conn.ID)
	w := httptest.NewRecorder()
	s.GetConnectionAPI(w, req)
	var got connectionResponse
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Credentials.ClientSecret != "" {
		t.Error("ClientSecret leaked without reveal")
	}
	if !got.Credentials.ClientSecretSet {
		t.Error("ClientSecretSet should be true")
	}
	if got.Credentials.ClientID != "id-x" {
		t.Errorf("ClientID should not be redacted: got %q", got.Credentials.ClientID)
	}

	// With ?reveal=true: secrets returned.
	req = legacyScopedRequest(http.MethodGet, "/api/v1/connections/"+conn.ID+"?reveal=true", nil)
	req.SetPathValue("id", conn.ID)
	w = httptest.NewRecorder()
	s.GetConnectionAPI(w, req)
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	if got.Credentials.ClientSecret != "secret-x" || got.Credentials.RefreshToken != "refresh-x" {
		t.Errorf("expected secrets revealed, got %+v", got.Credentials)
	}
}
