package openai

import (
	"testing"
	"time"

	"github.com/rakunlabs/at/internal/service"
)

func TestReplaceRetiredSpeechModel(t *testing.T) {
	before, after := speechAPIShutdown.Add(-time.Hour), speechAPIShutdown
	req := service.AudioGenerateRequest{Model: "tts-1", Voice: "nova", Speed: 2}
	if got := replaceRetiredSpeechModel(req, before); got != req {
		t.Fatalf("changed before shutdown: %+v", got)
	}
	got := replaceRetiredSpeechModel(req, after)
	if got.Model != DefaultSpeechModel || got.Voice != "marin" || got.Speed != 1.5 {
		t.Fatalf("after shutdown: %+v", got)
	}
	other := service.AudioGenerateRequest{Model: "my-voice-model", Voice: "nova"}
	if got := replaceRetiredSpeechModel(other, after); got != other {
		t.Fatalf("unrelated model changed: %+v", got)
	}
}
