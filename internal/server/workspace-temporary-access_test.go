package server

import (
	"testing"
	"time"
)

func TestTemporaryAccessExpiry(t *testing.T) {
	at := time.Now().Add(time.Hour)
	tests := []struct {
		name    string
		at      *time.Time
		seconds int64
		ok      bool
	}{
		{"absolute", &at, 0, true},
		{"duration", nil, 3600, true},
		{"both", &at, 3600, false},
		{"neither", nil, 0, false},
		{"negative", nil, -5, false},
		// Would overflow time.Duration and wrap into the allowed window.
		{"overflow", nil, 9_300_000_000, false},
		{"over maximum", nil, 91 * 86400, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, ok := temporaryAccessExpiry(tt.at, tt.seconds); ok != tt.ok {
				t.Fatalf("got %v, want %v", ok, tt.ok)
			}
		})
	}
}
