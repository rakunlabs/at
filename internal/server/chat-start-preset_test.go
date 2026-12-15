package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

func chatStartPresetRequest(s *Server, token, method, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/at/api/v1/chats/start-preset", strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	r.Header.Set("X-AT-Workspace-ID", "legacy-default")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.server.ServeHTTP(w, r)

	return w
}

func TestChatStartPresetNormalize(t *testing.T) {
	for _, tc := range []struct {
		in      chatStartPreset
		want    string
		wantErr bool
	}{
		{in: chatStartPreset{}, want: chatStartLast},
		{in: chatStartPreset{Mode: " default "}, want: chatStartDefault},
		{in: chatStartPreset{Mode: "preset", PresetID: "p1"}, want: chatStartFixed},
		{in: chatStartPreset{Mode: "preset"}, wantErr: true},
		{in: chatStartPreset{Mode: "always"}, wantErr: true},
		{in: chatStartPreset{Mode: "last", LastPresetID: strings.Repeat("x", chatStartPresetMaxIDLen+1)}, wantErr: true},
	} {
		err := tc.in.normalize()
		if (err != nil) != tc.wantErr {
			t.Fatalf("%+v: err %v, want error %v", tc.in, err, tc.wantErr)
		}
		if err == nil && tc.in.Mode != tc.want {
			t.Fatalf("%+v: mode %q, want %q", tc.in, tc.in.Mode, tc.want)
		}
	}
}

// The start choice is per account: a new chat for one person must not start
// with another person's preset, and an unsaved choice is "last".
func TestChatStartPresetOwnerScope(t *testing.T) {
	s, _, tokens := playgroundFixture(t)

	if w := chatStartPresetRequest(s, "", "GET", ""); w.Code != 401 {
		t.Fatalf("anonymous: %d %s", w.Code, w.Body)
	}
	if w := chatStartPresetRequest(s, tokens[0], "GET", ""); w.Code != 200 || strings.TrimSpace(w.Body.String()) != `{"mode":"last"}` {
		t.Fatalf("unsaved: %d %s", w.Code, w.Body)
	}

	if w := chatStartPresetRequest(s, tokens[0], "PUT", `{"mode":"last","last_preset_id":"01BUILD"}`); w.Code != 200 {
		t.Fatalf("save: %d %s", w.Code, w.Body)
	}
	w := chatStartPresetRequest(s, tokens[0], "GET", "")
	var got chatStartPreset
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Mode != chatStartLast || got.LastPresetID != "01BUILD" {
		t.Fatalf("round trip: %+v", got)
	}

	if w := chatStartPresetRequest(s, tokens[1], "GET", ""); strings.TrimSpace(w.Body.String()) != `{"mode":"last"}` {
		t.Fatalf("choice leaked across accounts: %s", w.Body)
	}

	for name, body := range map[string]string{
		"unknown mode":      `{"mode":"always"}`,
		"preset without id": `{"mode":"preset"}`,
		"unknown field":     `{"mode":"last","user_id":"someone"}`,
		"trailing object":   `{"mode":"last"}{}`,
	} {
		if w := chatStartPresetRequest(s, tokens[0], "PUT", body); w.Code != 400 {
			t.Fatalf("%s accepted: %d %s", name, w.Code, w.Body)
		}
	}
	w = chatStartPresetRequest(s, tokens[0], "GET", "")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.LastPresetID != "01BUILD" {
		t.Fatalf("rejected write changed the choice: %s", w.Body)
	}
}

func TestChatStartPresetAdmission(t *testing.T) {
	policies := map[string]string{}
	for _, p := range workspaceBusinessPolicies() {
		policies[p.Method+" "+p.Pattern] = p.Capability
	}
	for _, pattern := range []string{"GET /chats/start-preset", "PUT /chats/start-preset"} {
		if got := policies[pattern]; got != "models.use" {
			t.Errorf("%s admitted on %q, want models.use", pattern, got)
		}
	}
}
