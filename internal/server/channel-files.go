package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/oklog/ulid/v2"

	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/blob"
)

const (
	// channelFileModelBytes bounds what one file contributes to an agent's
	// request; larger files are only named.
	channelFileModelBytes = 5 << 20
	// channelFilesModelBytes bounds all files of one request.
	channelFilesModelBytes = 12 << 20
	// channelFileTextBytes: UTF-8 text up to this size is given as text.
	channelFileTextBytes = 256 << 10
)

// channelFileName keeps only a safe display base name.
func channelFileName(raw string) (string, error) {
	name := path.Base(strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/"))
	if name == "" || name == "." || name == ".." || name == "/" || len(name) > 255 || !utf8.ValidString(name) || strings.IndexFunc(name, unicode.IsControl) >= 0 {
		return "", errors.New("invalid file name")
	}
	return name, nil
}

func (s *Server) channelFileBackend(ctx context.Context) (blob.Store, service.StorageSettings, error) {
	settingsStore, ok := s.store.(service.StorageSettingsStorer)
	if !ok {
		return nil, service.StorageSettings{}, fmt.Errorf("%w: storage unavailable", service.ErrChannelStorage)
	}
	settings, err := settingsStore.GetStorageSettings(ctx)
	if err != nil {
		return nil, service.StorageSettings{}, fmt.Errorf("read storage settings: %w", err)
	}
	if settings == nil || !settings.Enabled() {
		return nil, service.StorageSettings{}, fmt.Errorf("%w: file storage is not configured; an administrator can set it up under Settings → Storage", service.ErrChannelStorage)
	}
	target, err := blob.New(*settings)
	if err != nil {
		slog.Error("channel file storage misconfigured", "backend", settings.Backend, "error", err)
		return nil, service.StorageSettings{}, fmt.Errorf("%w: file storage is misconfigured", service.ErrChannelStorage)
	}
	return target, *settings, nil
}

func channelFileKey(settings service.StorageSettings, workspace, channel, id string) string {
	key := "workspaces/" + workspace + "/channels/" + channel + "/" + id
	key = settings.ObjectPrefix() + key
	return key
}

// UploadChannelFileAPI handles POST /api/v1/channels/{id}/files (multipart
// "file"). The file waits, visible only to its uploader, until a message
// attaches it.
func (s *Server) UploadChannelFileAPI(w http.ResponseWriter, r *http.Request) {
	principal, admitted := service.AccessPrincipalFromContext(r.Context())
	if !admitted || principal.WorkspaceID == "" || principal.UserID == "" {
		nativeError(w, http.StatusForbidden, "sign in to share files")
		return
	}
	channelID := r.PathValue("id")
	// Visibility first, so a probe never reaches the storage backend.
	if store, ok := s.store.(service.ChannelStorer); ok {
		if _, err := store.GetChannel(r.Context(), channelID); err != nil {
			channelError(w, r, err)
			return
		}
	}
	if _, _, err := s.channelFileBackend(r.Context()); err != nil {
		channelError(w, r, err)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, service.ChannelFileMaxBytes+(64<<10))
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			nativeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("files can be at most %d MiB", service.ChannelFileMaxBytes>>20))
			return
		}
		nativeError(w, http.StatusBadRequest, "invalid multipart form")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll() //nolint:errcheck
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		nativeError(w, http.StatusBadRequest, "file field is required")
		return
	}
	defer file.Close() //nolint:errcheck
	data, err := io.ReadAll(io.LimitReader(file, service.ChannelFileMaxBytes+1))
	if err != nil {
		nativeError(w, http.StatusBadRequest, "could not read the file")
		return
	}
	if len(data) > service.ChannelFileMaxBytes {
		nativeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("files can be at most %d MiB", service.ChannelFileMaxBytes>>20))
		return
	}
	created, err := s.storeChannelFile(r.Context(), principal.WorkspaceID, principal.UserID, channelID, header.Filename, data)
	if err != nil {
		channelError(w, r, err)
		return
	}
	httpResponseJSON(w, created, http.StatusCreated)
}

// storeChannelFile stores a pending file for userID (the caller), to be
// attached to a message next. Errors carry a reason for the person.
func (s *Server) storeChannelFile(ctx context.Context, workspaceID, userID, channelID, rawName string, data []byte) (*service.ChannelAttachment, error) {
	files, ok := s.store.(service.ChannelFileStorer)
	objects, ok2 := s.store.(service.StorageObjectStorer)
	if !ok || !ok2 {
		return nil, fmt.Errorf("%w: channel files unavailable", service.ErrChannelStorage)
	}
	name, err := channelFileName(rawName)
	if err != nil {
		return nil, service.ChannelInvalid("%s", err.Error())
	}
	if len(data) == 0 {
		return nil, service.ChannelInvalid("the file is empty")
	}
	if len(data) > service.ChannelFileMaxBytes {
		return nil, service.ChannelInvalid("files can be at most %d MiB", service.ChannelFileMaxBytes>>20)
	}
	target, settings, err := s.channelFileBackend(ctx)
	if err != nil {
		return nil, err
	}
	// The bytes decide the type; the name refines only generic sniffs and
	// can never make a file render inline.
	contentType := artifactContentType(name, data)
	objectKey := channelFileKey(settings, workspaceID, channelID, ulid.Make().String())
	sum := sha256.Sum256(data)
	if err := target.Put(ctx, objectKey, contentType, data); err != nil {
		slog.Error("channel file upload failed", "backend", settings.Backend, "error", err.Error())
		return nil, fmt.Errorf("%w: storage rejected the file", service.ErrChannelStorage)
	}
	cleanup := func() {
		if err := target.Delete(context.WithoutCancel(ctx), objectKey); err != nil {
			slog.Warn("orphaned channel file blob", "key", objectKey, "error", err.Error())
		}
	}
	obj, err := objects.PutStorageObject(ctx, service.StoredObject{
		WorkspaceID: workspaceID, OwnerUserID: userID, Namespace: service.StorageNamespaceChannels,
		Path: channelID + "/" + path.Base(objectKey), Backend: settings.Backend, StorageKey: objectKey,
		ContentType: contentType, SizeBytes: int64(len(data)), Checksum: hex.EncodeToString(sum[:]),
	})
	if err != nil {
		cleanup()
		return nil, fmt.Errorf("record channel file: %w", err)
	}
	created, err := files.CreateChannelFile(ctx, service.ChannelFile{
		ChannelAttachment: service.ChannelAttachment{Name: name, ContentType: contentType, SizeBytes: int64(len(data))},
		ChannelID:         channelID, StorageObjectID: obj.ID,
	})
	if err != nil {
		_, _ = objects.DeleteStorageObject(context.WithoutCancel(ctx), workspaceID, service.StorageNamespaceChannels, obj.Path)
		cleanup()
		return nil, err
	}
	return &created.ChannelAttachment, nil
}

// channelFileFailure is the reason a file could not be attached, as members
// may read it.
func channelFileFailure(err error) string {
	for _, known := range []error{service.ErrChannelInvalid, service.ErrChannelStorage} {
		if errors.Is(err, known) {
			return strings.TrimPrefix(err.Error(), known.Error()+": ")
		}
	}
	return "the file could not be stored"
}

// ChannelFileAPI handles GET /api/v1/channels/{id}/files/{file}: download a
// file of a visible message (or the caller's own pending upload).
// DELETE removes the caller's own unsent upload.
func (s *Server) ChannelFileAPI(w http.ResponseWriter, r *http.Request) {
	files, ok := s.store.(service.ChannelFileStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "channel files unavailable")
		return
	}
	channelID, fileID := r.PathValue("id"), r.PathValue("file")
	if r.Method == http.MethodDelete {
		obj, err := files.DeletePendingChannelFile(r.Context(), channelID, fileID)
		if err != nil {
			channelError(w, r, err)
			return
		}
		if obj != nil {
			s.deleteStorageBlobs(context.WithoutCancel(r.Context()), []service.StoredObject{*obj})
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	file, obj, err := files.GetChannelFile(r.Context(), channelID, fileID)
	if err != nil {
		channelError(w, r, err)
		return
	}
	target, settings, err := s.channelFileBackend(r.Context())
	if err != nil {
		channelError(w, r, err)
		return
	}
	if obj.Backend != settings.Backend {
		nativeError(w, http.StatusConflict, "this file is on a storage backend that is no longer configured")
		return
	}
	reader, _, err := target.Get(r.Context(), obj.StorageKey)
	if err != nil {
		slog.Error("channel file read failed", "key", obj.StorageKey, "error", err.Error())
		nativeError(w, http.StatusBadGateway, "storage could not return the file")
		return
	}
	defer reader.Close() //nolint:errcheck
	disposition := "attachment"
	if mediaInlineContentType(file.ContentType) && r.URL.Query().Get("download") == "" {
		disposition = "inline"
	}
	w.Header().Set("Content-Type", file.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(obj.SizeBytes, 10))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Disposition", disposition+"; filename*=UTF-8''"+urlPathEscape(file.Name))
	w.Header().Set("Cache-Control", "private, max-age=300")
	if _, err := io.Copy(w, reader); err != nil {
		slog.Warn("channel file stream interrupted", "id", file.ID, "error", err.Error())
	}
}

func urlPathEscape(name string) string {
	var b strings.Builder
	for _, c := range []byte(name) {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// startChannelFileSweeper removes unsent uploads after a day and the files of
// deleted messages.
func (s *Server) startChannelFileSweeper(ctx context.Context) {
	files, ok := s.store.(service.ChannelFileStorer)
	if !ok {
		return
	}
	go func() {
		ticker := time.NewTicker(time.Hour)
		defer ticker.Stop()
		for {
			objs, err := files.SweepChannelFiles(ctx, service.ChannelPendingFileHours)
			if err != nil && ctx.Err() == nil {
				slog.Warn("channel file sweep failed", "error", err)
			}
			s.deleteStorageBlobs(ctx, objs)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

// channelFileBlocks reads a message's files for an agent: images and PDFs
// as their native blocks, small text inline, anything else by name. Files
// are read with the run's identity, so visibility is checked again.
func (s *Server) channelFileBlocks(ctx context.Context, msg service.ChannelMessage, budget *int) []service.ContentBlock {
	files, ok := s.store.(service.ChannelFileStorer)
	if !ok || len(msg.Attachments) == 0 {
		return nil
	}
	target, settings, backendErr := s.channelFileBackend(ctx)
	var blocks []service.ContentBlock
	for _, a := range msg.Attachments {
		note := fmt.Sprintf("Attached file: %s (%s, %s)", a.Name, a.ContentType, humanBytes(a.SizeBytes))
		if backendErr != nil {
			blocks = append(blocks, service.ContentBlock{Type: "text", Text: note + " — not included, file storage is unavailable."})
			continue
		}
		if a.SizeBytes > channelFileModelBytes || int(a.SizeBytes) > *budget {
			blocks = append(blocks, service.ContentBlock{Type: "text", Text: note + " — not included, too large."})
			continue
		}
		kind := ""
		switch a.ContentType {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			kind = "image"
		case "application/pdf":
			kind = "document"
		default:
			if a.SizeBytes <= channelFileTextBytes && (strings.HasPrefix(a.ContentType, "text/") || a.ContentType == "application/json") {
				kind = "text"
			}
		}
		if kind == "" {
			blocks = append(blocks, service.ContentBlock{Type: "text", Text: note + " — this type is not readable here."})
			continue
		}
		_, obj, err := files.GetChannelFile(ctx, msg.ChannelID, a.ID)
		if err != nil || obj.Backend != settings.Backend {
			blocks = append(blocks, service.ContentBlock{Type: "text", Text: note + " — no longer available."})
			continue
		}
		data, err := readChannelBlob(ctx, target, obj.StorageKey)
		if err != nil {
			blocks = append(blocks, service.ContentBlock{Type: "text", Text: note + " — could not be read."})
			continue
		}
		*budget -= len(data)
		switch kind {
		case "text":
			if !utf8.Valid(data) {
				blocks = append(blocks, service.ContentBlock{Type: "text", Text: note + " — not valid UTF-8 text."})
				continue
			}
			blocks = append(blocks, service.ContentBlock{Type: "text", Text: note + "\n```\n" + string(data) + "\n```"})
		default:
			blocks = append(blocks, service.ContentBlock{Type: "text", Text: note},
				service.ContentBlock{Type: kind, Source: &service.MediaSource{Type: "base64", MediaType: a.ContentType, Data: base64.StdEncoding.EncodeToString(data), Filename: a.Name}})
		}
	}
	return blocks
}

func readChannelBlob(ctx context.Context, target blob.Store, key string) ([]byte, error) {
	reader, _, err := target.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	defer reader.Close() //nolint:errcheck
	var buf bytes.Buffer
	if _, err := io.Copy(&buf, io.LimitReader(reader, channelFileModelBytes+1)); err != nil {
		return nil, err
	}
	if buf.Len() > channelFileModelBytes {
		return nil, errors.New("file too large")
	}
	return buf.Bytes(), nil
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
