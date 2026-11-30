package server

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rakunlabs/at/internal/service"
)

func uploadChannelFile(t *testing.T, ctx context.Context, s *Server, channelID, name string, data []byte) (*httptest.ResponseRecorder, service.ChannelAttachment) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, _ := mw.CreateFormFile("file", name)
	_, _ = part.Write(data)
	_ = mw.Close()
	r := httptest.NewRequest(http.MethodPost, "/", &body).WithContext(ctx)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.SetPathValue("id", channelID)
	w := httptest.NewRecorder()
	s.UploadChannelFileAPI(w, r)
	var out service.ChannelAttachment
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w, out
}

func getChannelFile(ctx context.Context, s *Server, channelID, fileID string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx)
	r.SetPathValue("id", channelID)
	r.SetPathValue("file", fileID)
	w := httptest.NewRecorder()
	s.ChannelFileAPI(w, r)
	return w
}

func testPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{255, 0, 0, 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestChannelFiles: upload, send with a message, read by another member,
// refused for a non-member of a private channel and for anyone before it is
// sent; the mentioned agent receives the image and the text file's contents.
func TestChannelFiles(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPrivate, "reader")
	if _, err := sc.f.store.SaveStorageSettings(t.Context(), service.StorageSettings{
		Version: 1, Backend: service.StorageBackendFilesystem, Filesystem: service.StorageFilesystemSettings{Root: t.TempDir()},
	}); err != nil {
		t.Fatal(err)
	}
	member, _, err := sc.f.store.ResolveWorkspaceAccess(t.Context(), sc.f.workspace, sc.f.member, "")
	if err != nil {
		t.Fatal(err)
	}
	memberCtx := service.WithAccessPrincipal(t.Context(), member)

	// A non-member cannot upload into a private channel.
	if w, _ := uploadChannelFile(t, memberCtx, sc.f.s, sc.ch.ID, "x.txt", []byte("x")); w.Code != http.StatusNotFound {
		t.Fatalf("outsider upload: %d %s", w.Code, w.Body.String())
	}
	w, pic := uploadChannelFile(t, sc.browser, sc.f.s, sc.ch.ID, "../../etc/shot.png", testPNG(t))
	if w.Code != http.StatusCreated || pic.Name != "shot.png" || pic.ContentType != "image/png" {
		t.Fatalf("upload png: %d %s", w.Code, w.Body.String())
	}
	_, notes := uploadChannelFile(t, sc.browser, sc.f.s, sc.ch.ID, "notes.txt", []byte("budget is 42"))
	_, page := uploadChannelFile(t, sc.browser, sc.f.s, sc.ch.ID, "page.html", []byte("<html><script>alert(1)</script></html>"))
	_, bin := uploadChannelFile(t, sc.browser, sc.f.s, sc.ch.ID, "data.bin", []byte{0, 1, 2, 3, 0xff, 0xfe})

	// Pending: the uploader can read it, nobody else.
	if w := getChannelFile(sc.browser, sc.f.s, sc.ch.ID, pic.ID); w.Code != http.StatusOK {
		t.Fatalf("own pending: %d", w.Code)
	}
	if err := sc.f.store.AddChannelMembers(sc.browser, sc.ch.ID, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: sc.f.member}}); err != nil {
		t.Fatal(err)
	}
	if w := getChannelFile(memberCtx, sc.f.s, sc.ch.ID, pic.ID); w.Code != http.StatusNotFound {
		t.Fatalf("someone else's pending file: %d", w.Code)
	}
	// Another member cannot attach someone else's upload.
	if w := channelRequest(t, memberCtx, sc.f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{"content": "mine", "file_ids": []string{pic.ID}}, map[string]string{"id": sc.ch.ID}); w.Code != http.StatusBadRequest {
		t.Fatalf("stole a file: %d %s", w.Code, w.Body.String())
	}

	sc.llm.scripts["ROLE=reader"] = []*service.LLMResponse{{Content: "I see a red pixel and the budget.", Finished: true}}
	w = channelRequest(t, sc.browser, sc.f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{
		"content": "@reader look", "mentions": []map[string]string{{"kind": "agent", "id": sc.agents["reader"].ID}},
		"file_ids": []string{pic.ID, notes.ID, page.ID, bin.ID},
	}, map[string]string{"id": sc.ch.ID})
	if w.Code != http.StatusCreated {
		t.Fatalf("post: %d %s", w.Code, w.Body.String())
	}
	var posted struct {
		Message service.ChannelMessage   `json:"message"`
		Runs    []service.ChannelMessage `json:"runs"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &posted)
	if len(posted.Message.Attachments) != 4 || posted.Message.Attachments[0].ID != pic.ID {
		t.Fatalf("attachments: %+v", posted.Message.Attachments)
	}
	// Sent files cannot be attached again.
	if w := channelRequest(t, sc.browser, sc.f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{"content": "again", "file_ids": []string{pic.ID}}, map[string]string{"id": sc.ch.ID}); w.Code != http.StatusBadRequest {
		t.Fatalf("reattached: %d", w.Code)
	}

	got := getChannelFile(memberCtx, sc.f.s, sc.ch.ID, pic.ID)
	if got.Code != http.StatusOK || got.Header().Get("Content-Type") != "image/png" || !strings.HasPrefix(got.Header().Get("Content-Disposition"), "inline") || got.Header().Get("Content-Security-Policy") != "sandbox" {
		t.Fatalf("member read: %d %v", got.Code, got.Header())
	}
	html := getChannelFile(memberCtx, sc.f.s, sc.ch.ID, page.ID)
	if !strings.HasPrefix(html.Header().Get("Content-Disposition"), "attachment") {
		t.Fatalf("html served inline: %v", html.Header())
	}

	answer := waitChannelMessage(t, sc.f.store, sc.browser, sc.ch.ID, posted.Runs[0].ID)
	if answer.Status != service.ChannelMessagePosted {
		t.Fatalf("answer: %+v", answer)
	}
	sc.llm.mu.Lock()
	msgs := sc.llm.last["ROLE=reader"]
	sc.llm.mu.Unlock()
	var sawImage, sawText, sawHTMLNote bool
	for _, m := range msgs {
		blocks, ok := m.Content.([]service.ContentBlock)
		if !ok {
			continue
		}
		for _, b := range blocks {
			if b.Type == "image" && b.Source != nil && b.Source.MediaType == "image/png" {
				sawImage = true
			}
			if b.Type == "text" && strings.Contains(b.Text, "budget is 42") {
				sawText = true
			}
			if b.Type == "text" && strings.Contains(b.Text, "data.bin") && strings.Contains(b.Text, "not readable") {
				sawHTMLNote = true
			}
		}
	}
	if !sawImage || !sawText || !sawHTMLNote {
		t.Fatalf("agent input image=%v text=%v html=%v: %+v", sawImage, sawText, sawHTMLNote, msgs)
	}

	// Deleting the message hides its files; the sweep removes them.
	if w := channelRequest(t, sc.browser, sc.f.s.DeleteChannelMessageAPI, http.MethodDelete, "/", nil, map[string]string{"id": sc.ch.ID, "message": posted.Message.ID}); w.Code/100 != 2 {
		t.Fatalf("delete: %d", w.Code)
	}
	if w := getChannelFile(memberCtx, sc.f.s, sc.ch.ID, pic.ID); w.Code != http.StatusNotFound {
		t.Fatalf("file of deleted message: %d", w.Code)
	}
	objs, err := sc.f.store.SweepChannelFiles(t.Context(), 24)
	if err != nil || len(objs) != 4 {
		t.Fatalf("sweep: %d %v", len(objs), err)
	}
}

// TestChannelEditFiles: editing a message adds pending uploads, keeps or
// removes its files, refuses someone else's upload and an empty result, and
// a removed file is no longer readable and is swept.
func TestChannelEditFiles(t *testing.T) {
	sc := newChannelScenario(t, service.ChannelPrivate)
	if _, err := sc.f.store.SaveStorageSettings(t.Context(), service.StorageSettings{
		Version: 1, Backend: service.StorageBackendFilesystem, Filesystem: service.StorageFilesystemSettings{Root: t.TempDir()},
	}); err != nil {
		t.Fatal(err)
	}
	member, _, err := sc.f.store.ResolveWorkspaceAccess(t.Context(), sc.f.workspace, sc.f.member, "")
	if err != nil {
		t.Fatal(err)
	}
	memberCtx := service.WithAccessPrincipal(t.Context(), member)
	if err := sc.f.store.AddChannelMembers(sc.browser, sc.ch.ID, []service.ChannelRef{{Kind: service.ChannelMemberUser, ID: sc.f.member}}); err != nil {
		t.Fatal(err)
	}
	_, a := uploadChannelFile(t, sc.browser, sc.f.s, sc.ch.ID, "a.txt", []byte("first"))
	w := channelRequest(t, sc.browser, sc.f.s.PostChannelMessageAPI, http.MethodPost, "/", map[string]any{"content": "files", "file_ids": []string{a.ID}}, map[string]string{"id": sc.ch.ID})
	if w.Code != http.StatusCreated {
		t.Fatalf("post: %d %s", w.Code, w.Body.String())
	}
	var posted struct {
		Message service.ChannelMessage `json:"message"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &posted)
	msgID := posted.Message.ID
	edit := func(ctx context.Context, body map[string]any) (*httptest.ResponseRecorder, service.ChannelMessage) {
		w := channelRequest(t, ctx, sc.f.s.EditChannelMessageAPI, http.MethodPatch, "/", body, map[string]string{"id": sc.ch.ID, "message": msgID})
		var m service.ChannelMessage
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return w, m
	}

	// Add a second file and keep the first, text unchanged.
	_, b := uploadChannelFile(t, sc.browser, sc.f.s, sc.ch.ID, "b.txt", []byte("second"))
	w, m := edit(sc.browser, map[string]any{"file_ids": []string{b.ID, a.ID}})
	if w.Code != http.StatusOK || m.Content != "files" || len(m.Attachments) != 2 || m.Attachments[0].ID != b.ID || m.EditedAt == "" {
		t.Fatalf("add: %d %s", w.Code, w.Body.String())
	}
	// Someone else's pending upload cannot be attached.
	_, theirs := uploadChannelFile(t, memberCtx, sc.f.s, sc.ch.ID, "c.txt", []byte("theirs"))
	if w, _ := edit(sc.browser, map[string]any{"file_ids": []string{a.ID, theirs.ID}}); w.Code != http.StatusBadRequest {
		t.Fatalf("attached another person's upload: %d", w.Code)
	}
	// Only the author edits.
	if w, _ := edit(memberCtx, map[string]any{"file_ids": []string{}}); w.Code != http.StatusNotFound {
		t.Fatalf("member edited: %d %s", w.Code, w.Body.String())
	}
	// Remove the first file and change the text.
	w, m = edit(sc.browser, map[string]any{"content": "one file", "file_ids": []string{b.ID}})
	if w.Code != http.StatusOK || m.Content != "one file" || len(m.Attachments) != 1 || m.Attachments[0].ID != b.ID {
		t.Fatalf("remove: %d %s", w.Code, w.Body.String())
	}
	if got := getChannelFile(memberCtx, sc.f.s, sc.ch.ID, a.ID); got.Code != http.StatusNotFound {
		t.Fatalf("removed file still readable: %d", got.Code)
	}
	if got := getChannelFile(memberCtx, sc.f.s, sc.ch.ID, b.ID); got.Code != http.StatusOK {
		t.Fatalf("kept file: %d", got.Code)
	}
	// No text and no files is refused; text alone still works.
	if w, _ := edit(sc.browser, map[string]any{"content": "", "file_ids": []string{}}); w.Code != http.StatusBadRequest {
		t.Fatalf("emptied message: %d", w.Code)
	}
	if w, m := edit(sc.browser, map[string]any{"content": "text only"}); w.Code != http.StatusOK || len(m.Attachments) != 1 {
		t.Fatalf("text edit kept files: %d %+v", w.Code, m.Attachments)
	}
}
