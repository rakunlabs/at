package server

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// chatStartPresetKey names the per-account choice of which setup a NEW chat
// starts with, inside the existing user_preferences table (no migration).
const chatStartPresetKey = "playground_start_preset"

// chatStartPresetMaxIDLen bounds the stored preset ids. Preset ids are ULIDs
// minted by the server; anything far longer is not one.
const chatStartPresetMaxIDLen = 128

// Start modes for a new chat.
const (
	// chatStartLast starts with the preset applied most recently. It is the
	// default: picking Build or Plan once should not have to be repeated in
	// every new chat.
	chatStartLast = "last"
	// chatStartDefault starts with the account's remembered setup
	// (/chats/defaults), always asking before shell commands.
	chatStartDefault = "default"
	// chatStartFixed always starts with PresetID.
	chatStartFixed = "preset"
)

// chatStartPreset is the stored and wire shape.
//
// The ids name a personal or workspace preset; the page resolves them against
// the lists it loaded, so a deleted preset simply falls back to the account
// default instead of being an error here. Unlike the account default, a
// preset carries its shell approval mode, and starting a chat with it keeps
// that mode — the composer shows it on every chat.
type chatStartPreset struct {
	Mode         string `json:"mode"`
	PresetID     string `json:"preset_id,omitempty"`
	LastPresetID string `json:"last_preset_id,omitempty"`
}

func (p *chatStartPreset) normalize() error {
	p.Mode = strings.TrimSpace(p.Mode)
	p.PresetID = strings.TrimSpace(p.PresetID)
	p.LastPresetID = strings.TrimSpace(p.LastPresetID)
	switch p.Mode {
	case "":
		p.Mode = chatStartLast
	case chatStartLast, chatStartDefault, chatStartFixed:
	default:
		return errBadStartMode
	}
	if len(p.PresetID) > chatStartPresetMaxIDLen || len(p.LastPresetID) > chatStartPresetMaxIDLen {
		return errBadStartPresetID
	}
	if p.Mode == chatStartFixed && p.PresetID == "" {
		return errMissingStartPreset
	}
	return nil
}

type startPresetError string

func (e startPresetError) Error() string { return string(e) }

const (
	errBadStartMode       = startPresetError("mode must be last, default or preset")
	errBadStartPresetID   = startPresetError("preset id is too long")
	errMissingStartPreset = startPresetError("preset_id is required when mode is preset")
)

// ChatStartPresetAPI handles GET and PUT /api/v1/chats/start-preset.
//
// The owner is the authenticated subject, as for /chats/defaults and
// /chats/presets; nothing in the request names a user.
func (s *Server) ChatStartPresetAPI(w http.ResponseWriter, r *http.Request) {
	_, owner := s.playgroundAccess(w, r)
	if owner == "" {
		return
	}
	if s.userPrefStore == nil {
		nativeError(w, http.StatusServiceUnavailable, "preference storage unavailable")
		return
	}

	switch r.Method {
	case http.MethodGet:
		pref, err := s.userPrefStore.GetUserPreference(r.Context(), owner, chatStartPresetKey)
		if err != nil {
			nativeError(w, http.StatusServiceUnavailable, "preference storage unavailable")
			return
		}
		out := chatStartPreset{Mode: chatStartLast}
		if pref != nil && len(pref.Value) > 0 {
			var stored chatStartPreset
			// A value written by a newer client must not break the page.
			if json.Unmarshal(pref.Value, &stored) == nil && stored.normalize() == nil {
				out = stored
			}
		}
		httpResponseJSON(w, out, http.StatusOK)
	case http.MethodPut:
		var req chatStartPreset
		if !decodePlaygroundBody(w, r, &req) {
			return
		}
		if err := req.normalize(); err != nil {
			nativeError(w, http.StatusBadRequest, err.Error())
			return
		}
		encoded, err := json.Marshal(req)
		if err != nil {
			nativeError(w, http.StatusBadRequest, "invalid start preset")
			return
		}
		if err := s.userPrefStore.SetUserPreference(r.Context(), service.UserPreference{
			UserID: owner,
			Key:    chatStartPresetKey,
			Value:  json.RawMessage(encoded),
		}); err != nil {
			nativeError(w, http.StatusServiceUnavailable, "preference storage unavailable")
			return
		}
		httpResponseJSON(w, req, http.StatusOK)
	default:
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}
