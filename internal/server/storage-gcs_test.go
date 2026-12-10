package server

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func TestGCSStorageCredentialsAreWriteOnly(t *testing.T) {
	key := `{"type":"service_account","private_key":"secret"}`
	current := service.MediaSettings{Version: 3, Backend: service.MediaBackendGCS, GCS: service.MediaGCSSettings{Bucket: "bkt", CredentialsJSON: key}}

	raw, _ := json.Marshal(mediaSettingsRedacted(current))
	if strings.Contains(string(raw), "private_key") || !strings.Contains(string(raw), `"gcs_credentials_set":true`) {
		t.Fatalf("redacted read leaks or misreports the key: %s", raw)
	}

	// The browser echoes back what it read: an empty key keeps the stored one.
	var req mediaSettingsRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		t.Fatalf("read document is not a valid write: %v", err)
	}
	if got := mediaSettingsFromRequest(req, current); got.GCS.CredentialsJSON != key {
		t.Fatalf("stored key dropped on echo: %q", got.GCS.CredentialsJSON)
	}
	req.ClearGCSCredentials = true
	if got := mediaSettingsFromRequest(req, current); got.GCS.CredentialsJSON != "" {
		t.Fatalf("clear kept the key")
	}
	req.ClearGCSCredentials = false
	req.GCS.CredentialsJSON = `{"type":"service_account","n":2}`
	if got := mediaSettingsFromRequest(req, current); got.GCS.CredentialsJSON != req.GCS.CredentialsJSON {
		t.Fatalf("replacement ignored")
	}
}
