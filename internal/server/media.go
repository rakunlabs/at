package server

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/oklog/ulid/v2"
	"github.com/rakunlabs/ada/middleware/auth/identity"

	"github.com/rakunlabs/at/internal/nativeauth"
	"github.com/rakunlabs/at/internal/service"
	"github.com/rakunlabs/at/internal/service/blob"
)

const (
	// mediaMultipartMemoryBytes is the in-memory share of the multipart
	// parser; the remainder spills to a temporary file that is removed with
	// the form.
	mediaMultipartMemoryBytes = 1 << 20
	// mediaSettingsBodyMaxBytes bounds a settings request. The document is a
	// handful of short strings.
	mediaSettingsBodyMaxBytes = 64 << 10
	// mediaServeCacheSeconds lets a browser reuse an attachment it just
	// rendered. Objects are immutable (the key contains a ULID), but the
	// cache must stay private: the response is owner scoped.
	mediaServeCacheSeconds = 300
)

// mediaAllowedContentTypes maps the image types the browser may render inline
// to their canonical extension. It is no longer an upload allowlist — any
// file is stored — but it still decides inline rendering (together with
// mediaInlineContentType) and the extension of a nameless image.
var mediaAllowedContentTypes = map[string]string{
	"image/png":  ".png",
	"image/jpeg": ".jpg",
	"image/gif":  ".gif",
	"image/webp": ".webp",
}

// mediaSettingsResponse is MediaSettings with the S3 secret removed and
// replaced by a boolean. The secret never leaves the server: it is readable
// only by the uploader inside the process.
type mediaSettingsResponse struct {
	service.MediaSettings
	SecretAccessKeySet bool `json:"secret_access_key_set"`
	GCSCredentialsSet  bool `json:"gcs_credentials_set"`
}

// mediaSettingsRequest mirrors MediaSettings and additionally tolerates the
// read-only secret_access_key_set field, so a client can PUT back exactly the
// document GET returned.
type mediaSettingsRequest struct {
	Version            int64                           `json:"version"`
	Backend            string                          `json:"backend"`
	Filesystem         service.MediaFilesystemSettings `json:"filesystem"`
	S3                 service.MediaS3Settings         `json:"s3"`
	GCS                service.MediaGCSSettings        `json:"gcs"`
	SecretAccessKeySet *bool                           `json:"secret_access_key_set"`
	GCSCredentialsSet  *bool                           `json:"gcs_credentials_set"`
	// ClearGCSCredentials removes the stored key, falling back to
	// Application Default Credentials; an empty key alone keeps it.
	ClearGCSCredentials bool `json:"clear_gcs_credentials"`
}

// storageSettingsAccess resolves only the installation-wide backend policy.
// It deliberately does not return MediaStorer, whose object methods are
// owner-scoped to Chats and are not the future Files authorization boundary.
func (s *Server) storageSettingsAccess(w http.ResponseWriter, r *http.Request) service.StorageSettingsStorer {
	w.Header().Set("Cache-Control", "no-store")
	if nativeauth.RuntimeFromRequest(r, s.nativeAuth) == nil {
		nativeError(w, http.StatusServiceUnavailable, "storage requires native authentication")
		return nil
	}
	id := identity.FromContext(r.Context())
	if id == nil || id.Subject == "" || !id.HasRole("admin") {
		nativeError(w, http.StatusForbidden, "storage settings require a native administrator")
		return nil
	}
	if s.store == nil {
		nativeError(w, http.StatusServiceUnavailable, "store not configured")
		return nil
	}
	store, ok := s.store.(service.StorageSettingsStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "storage unavailable")
		return nil
	}
	return store
}

func mediaSettingsRedacted(settings service.MediaSettings) mediaSettingsResponse {
	out := mediaSettingsResponse{MediaSettings: settings, SecretAccessKeySet: settings.S3.SecretAccessKey != "", GCSCredentialsSet: settings.GCS.CredentialsJSON != ""}
	out.S3.SecretAccessKey = ""
	out.GCS.CredentialsJSON = ""
	return out
}

// mediaAccess mirrors playgroundAccess: native authentication must be
// configured and the store must actually implement media storage. Settings are
// administrator-only; object routes only need an authenticated native subject,
// because every object read and write is scoped to that subject and the
// admitted workspace. The apiGroup
// middleware is the outer boundary and currently admits administrators only,
// so this handler-level check is deliberately the narrower of the two rather
// than the only one.
func (s *Server) mediaAccess(w http.ResponseWriter, r *http.Request, admin bool) (service.MediaStorer, string) {
	w.Header().Set("Cache-Control", "no-store")
	// Authentication settings live in the database, so the coordinator is
	// resolved per request; the boot-time field is nil on a normal server.
	if nativeauth.RuntimeFromRequest(r, s.nativeAuth) == nil {
		nativeError(w, http.StatusServiceUnavailable, "media storage requires native authentication")
		return nil, ""
	}
	id := identity.FromContext(r.Context())
	if id == nil || id.Subject == "" {
		nativeError(w, http.StatusForbidden, "media storage requires a native user")
		return nil, ""
	}
	if admin && !id.HasRole("admin") {
		nativeError(w, http.StatusForbidden, "media storage settings require a native administrator")
		return nil, ""
	}
	if s.store == nil {
		nativeError(w, http.StatusServiceUnavailable, "store not configured")
		return nil, ""
	}
	store, ok := s.store.(service.MediaStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "media storage unavailable")
		return nil, ""
	}
	return store, id.Subject
}

func mediaStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrMediaNotFound):
		nativeError(w, http.StatusNotFound, "media object not found")
	case errors.Is(err, service.ErrMediaConflict):
		nativeError(w, http.StatusConflict, "storage settings were changed by someone else; reload and retry")
	default:
		nativeError(w, http.StatusServiceUnavailable, "media storage unavailable")
	}
}

func decodeMediaSettingsBody(w http.ResponseWriter, r *http.Request, dst *mediaSettingsRequest) bool {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, mediaSettingsBodyMaxBytes))
	d.DisallowUnknownFields()
	err := d.Decode(dst)
	if err == nil {
		if trailing := d.Decode(new(any)); !errors.Is(trailing, io.EOF) {
			err = trailing
			if err == nil {
				err = errors.New("trailing JSON")
			}
		}
	}
	if err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			nativeError(w, http.StatusRequestEntityTooLarge, "request body is too large")
			return false
		}
		nativeError(w, http.StatusBadRequest, "invalid storage settings request")
		return false
	}
	return true
}

// mediaSettingsFromRequest folds a submitted document onto the stored one. An
// empty incoming secret means "keep the stored secret": the browser never
// receives it, so it cannot echo it back, and requiring a retype on every
// unrelated edit would train administrators to paste secrets around.
func mediaSettingsFromRequest(req mediaSettingsRequest, current service.MediaSettings) service.MediaSettings {
	settings := service.MediaSettings{Version: req.Version, Backend: req.Backend, Filesystem: req.Filesystem, S3: req.S3, GCS: req.GCS}
	if settings.S3.SecretAccessKey == "" {
		settings.S3.SecretAccessKey = current.S3.SecretAccessKey
	}
	if strings.TrimSpace(settings.GCS.CredentialsJSON) == "" && !req.ClearGCSCredentials {
		settings.GCS.CredentialsJSON = current.GCS.CredentialsJSON
	}
	return settings.Normalized()
}

// StorageSettingsAPI handles the installation-wide durable storage policy.
func (s *Server) StorageSettingsAPI(w http.ResponseWriter, r *http.Request) {
	store := s.storageSettingsAccess(w, r)
	if store == nil {
		return
	}
	current, err := store.GetStorageSettings(r.Context())
	if err != nil {
		mediaStoreError(w, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		httpResponseJSON(w, mediaSettingsRedacted(*current), http.StatusOK)
	case http.MethodPut:
		var req mediaSettingsRequest
		if !decodeMediaSettingsBody(w, r, &req) {
			return
		}
		settings := mediaSettingsFromRequest(req, *current)
		if err := settings.Validate(); err != nil {
			nativeError(w, http.StatusBadRequest, err.Error())
			return
		}
		saved, err := store.SaveStorageSettings(r.Context(), settings)
		if err != nil {
			mediaStoreError(w, err)
			return
		}
		httpResponseJSON(w, mediaSettingsRedacted(*saved), http.StatusOK)
	default:
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// StorageSettingsTestAPI probes submitted settings without saving them.
func (s *Server) StorageSettingsTestAPI(w http.ResponseWriter, r *http.Request) {
	store := s.storageSettingsAccess(w, r)
	if store == nil {
		return
	}
	if r.Method != http.MethodPost {
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	current, err := store.GetStorageSettings(r.Context())
	if err != nil {
		mediaStoreError(w, err)
		return
	}
	var req mediaSettingsRequest
	if !decodeMediaSettingsBody(w, r, &req) {
		return
	}
	settings := mediaSettingsFromRequest(req, *current)
	if err := settings.Validate(); err != nil {
		nativeError(w, http.StatusBadRequest, err.Error())
		return
	}
	target, err := blob.New(settings)
	if err != nil {
		nativeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := target.Check(r.Context()); err != nil {
		httpResponseJSON(w, map[string]any{"ok": false, "message": err.Error()}, http.StatusBadGateway)
		return
	}
	httpResponseJSON(w, map[string]any{"ok": true}, http.StatusOK)
}

// mediaBackend resolves the configured backend for a write. A disabled
// installation is a 503 with instructions, not a silent no-op.
func (s *Server) mediaBackend(w http.ResponseWriter, r *http.Request, store service.MediaStorer) (blob.Store, service.MediaSettings, bool) {
	settings, err := store.GetMediaSettings(r.Context())
	if err != nil {
		mediaStoreError(w, err)
		return nil, service.MediaSettings{}, false
	}
	if !settings.Enabled() {
		nativeError(w, http.StatusServiceUnavailable, "storage is disabled; an administrator must configure a filesystem, s3 or gcs backend in storage settings")
		return nil, *settings, false
	}
	target, err := blob.New(*settings)
	if err != nil {
		slog.Error("media storage is misconfigured", "backend", settings.Backend, "error", err.Error())
		nativeError(w, http.StatusServiceUnavailable, "storage is misconfigured; an administrator must fix it in storage settings")
		return nil, *settings, false
	}
	return target, *settings, true
}

// mediaStorageKey is always server generated:
// "<workspace>/<owner>/<ulid><ext>" under the configured prefix, with the
// extension derived from the SNIFFED content type. A client filename never
// reaches the storage layer. The workspace segment also keeps backend objects
// visibly partitioned; database admission remains the security boundary.
func mediaStorageKey(settings service.MediaSettings, workspace, owner, ext string) string {
	key := workspace + "/" + owner + "/" + ulid.Make().String() + ext
	return settings.ObjectPrefix() + key
}

// MediaUploadAPI handles POST /v1/media: a multipart upload of one file of
// any type in the "file" field.
func (s *Server) MediaUploadAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.mediaAccess(w, r, false)
	if store == nil {
		return
	}
	if r.Method != http.MethodPost {
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	principal, admitted := service.AccessPrincipalFromContext(r.Context())
	if !admitted || principal.WorkspaceID == "" {
		nativeError(w, http.StatusForbidden, "media storage requires a selected workspace")
		return
	}
	target, settings, ok := s.mediaBackend(w, r, store)
	if !ok {
		return
	}
	if err := r.ParseMultipartForm(mediaMultipartMemoryBytes); err != nil {
		nativeError(w, http.StatusBadRequest, "invalid multipart form")
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll() //nolint:errcheck // best effort
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		nativeError(w, http.StatusBadRequest, "file field is required")
		return
	}
	defer file.Close() //nolint:errcheck
	head := make([]byte, 512)
	headN, err := io.ReadFull(file, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		nativeError(w, http.StatusBadRequest, "failed to read the uploaded file")
		return
	}
	if headN == 0 {
		nativeError(w, http.StatusBadRequest, "uploaded file is empty")
		return
	}
	hash := sha256.New()
	_, _ = hash.Write(head[:headN])
	rest, err := io.Copy(hash, file)
	if err != nil {
		nativeError(w, http.StatusBadRequest, "failed to read the uploaded file")
		return
	}
	size := int64(headN) + rest
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		nativeError(w, http.StatusBadRequest, "failed to rewind the uploaded file")
		return
	}
	// Any file may be stored. The client's Content-Type is advisory at best
	// and hostile at worst, so the bytes decide the recorded type; the file
	// name only refines a generic sniff and can never promote a file into a
	// type the browser renders inline (artifactContentType). Serving is what
	// keeps this safe: only images, PDF, audio and video are ever inline, and
	// everything else is an attachment under CSP sandbox + nosniff.
	contentType := artifactContentType(header.Filename, head[:headN])
	ext := strings.ToLower(filepath.Ext(header.Filename))
	if !artifactExtensionPattern.MatchString(ext) || mediaInlineContentType(mime.TypeByExtension(ext)) && !mediaInlineContentType(contentType) {
		// No usable extension, or one claiming an inline type the bytes
		// do not have: fall back to the sniffed type's canonical one.
		ext = mediaAllowedContentTypes[contentType]
		if ext == "" {
			if exts, _ := mime.ExtensionsByType(contentType); len(exts) > 0 {
				ext = exts[0]
			}
		}
	}
	key := mediaStorageKey(settings, principal.WorkspaceID, owner, ext)
	checksum := hex.EncodeToString(hash.Sum(nil))
	if err := target.PutReader(r.Context(), key, contentType, file, size, checksum); err != nil {
		// The raw error can name buckets and hosts, so it is logged rather
		// than returned to a user who may not administer the installation.
		slog.Error("media upload failed", "backend", settings.Backend, "key", key, "error", err.Error())
		nativeError(w, http.StatusBadGateway, "media storage rejected the upload")
		return
	}
	created, err := store.CreateMediaObject(r.Context(), service.MediaObject{
		WorkspaceID: principal.WorkspaceID,
		OwnerUserID: owner,
		Backend:     settings.Backend,
		StorageKey:  key,
		ContentType: contentType,
		SizeBytes:   size,
		Checksum:    checksum,
	})
	if err != nil {
		// Without a row the blob is unreachable, so remove it instead of
		// leaking storage on every failed insert.
		if deleteErr := target.Delete(r.Context(), key); deleteErr != nil {
			slog.Error("orphaned media blob", "key", key, "error", deleteErr.Error())
		}
		mediaStoreError(w, err)
		return
	}
	httpResponseJSON(w, created, http.StatusCreated)
}

// mediaListMaxLimit bounds one page of GET /v1/media.
const mediaListMaxLimit = 200

// MediaListAPI handles GET /v1/media: the caller's own media in the selected
// workspace, newest first, paged by ?before=<id>&limit=N.
func (s *Server) MediaListAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.mediaAccess(w, r, false)
	if store == nil {
		return
	}
	lister, ok := store.(service.MediaListStorer)
	if !ok {
		nativeError(w, http.StatusServiceUnavailable, "media listing unavailable")
		return
	}
	principal, admitted := service.AccessPrincipalFromContext(r.Context())
	if !admitted || principal.WorkspaceID == "" {
		nativeError(w, http.StatusForbidden, "media storage requires a selected workspace")
		return
	}
	query := r.URL.Query()
	for key := range query {
		if key != "before" && key != "limit" {
			nativeError(w, http.StatusBadRequest, fmt.Sprintf("unknown query parameter %q", key))
			return
		}
	}
	limit := 100
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > mediaListMaxLimit {
			nativeError(w, http.StatusBadRequest, fmt.Sprintf("limit must be between 1 and %d", mediaListMaxLimit))
			return
		}
		limit = n
	}
	before := query.Get("before")
	if before != "" {
		if _, err := ulid.ParseStrict(before); err != nil {
			nativeError(w, http.StatusBadRequest, "before must be a media object id")
			return
		}
	}
	// One extra row tells whether another page exists.
	objects, err := lister.ListMediaObjects(r.Context(), principal.WorkspaceID, owner, before, limit+1)
	if err != nil {
		mediaStoreError(w, err)
		return
	}
	next := ""
	if len(objects) > limit {
		objects = objects[:limit]
		next = objects[limit-1].ID
	}
	httpResponseJSON(w, map[string]any{"data": objects, "next_before": next}, http.StatusOK)
}

// MediaObjectAPI handles GET and DELETE /v1/media/{id}.
func (s *Server) MediaObjectAPI(w http.ResponseWriter, r *http.Request) {
	store, owner := s.mediaAccess(w, r, false)
	if store == nil {
		return
	}
	principal, admitted := service.AccessPrincipalFromContext(r.Context())
	if !admitted || principal.WorkspaceID == "" {
		nativeError(w, http.StatusForbidden, "media storage requires a selected workspace")
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.mediaServe(w, r, store, principal.WorkspaceID, owner)
	case http.MethodDelete:
		s.mediaDelete(w, r, store, principal.WorkspaceID, owner)
	default:
		nativeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

// mediaServe streams one object. Workspace and ownership are resolved before
// any blob read, and a foreign object answers 404, never 403: 403 would confirm
// that the identifier exists.
func (s *Server) mediaServe(w http.ResponseWriter, r *http.Request, store service.MediaStorer, workspace, owner string) {
	object, err := store.GetMediaObject(r.Context(), workspace, owner, r.PathValue("id"))
	if err != nil {
		mediaStoreError(w, err)
		return
	}
	target, settings, ok := s.mediaBackend(w, r, store)
	if !ok {
		return
	}
	// Objects pin the backend that holds them, so a reconfiguration cannot
	// make AT look for an old object in a new place.
	if object.Backend != settings.Backend {
		nativeError(w, http.StatusConflict, fmt.Sprintf("media object is stored on the %q backend while %q is configured", object.Backend, settings.Backend))
		return
	}
	if r.URL.Query().Get("thumb") == "1" && mediaInlineContentType(object.ContentType) {
		key := mediaThumbKey(object.ID)
		thumb, ok := mediaThumbs.get(key)
		if !ok {
			if reader, _, err := target.Get(r.Context(), object.StorageKey); err == nil {
				thumb, ok = mediaThumbnail(r.Context(), key, object.ContentType, object.SizeBytes, reader)
				_ = reader.Close()
			}
		}
		if ok {
			w.Header().Set("Content-Type", thumb.contentType)
			w.Header().Set("Content-Length", strconv.Itoa(len(thumb.data)))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Header().Set("Content-Security-Policy", "sandbox")
			w.Header().Set("Content-Disposition", "inline")
			// The object behind an ID never changes, so neither does its thumbnail.
			w.Header().Set("Cache-Control", fmt.Sprintf("private, max-age=%d, immutable", mediaThumbCacheMaxAge))
			_, _ = w.Write(thumb.data)
			return
		}
		// Not thumbnailable (video, WebP, very large): serve the original.
	}
	reader, _, err := target.Get(r.Context(), object.StorageKey)
	if err != nil {
		slog.Error("media read failed", "backend", object.Backend, "key", object.StorageKey, "error", err.Error())
		nativeError(w, http.StatusBadGateway, "media storage could not return the object")
		return
	}
	defer reader.Close() //nolint:errcheck
	// The type recorded at upload time is authoritative: it was sniffed from
	// the bytes and checked against the allowlist. The backend's own claim is
	// ignored, and nosniff stops the browser from inventing a third answer.
	w.Header().Set("Content-Type", object.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(object.SizeBytes, 10))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// An uploaded file must never run as an active document on the admin origin.
	w.Header().Set("Content-Security-Policy", "sandbox")
	if mediaInlineContentType(object.ContentType) {
		w.Header().Set("Content-Disposition", "inline")
	} else {
		// Anything that could be interpreted as a document (HTML, SVG, …) is
		// only ever downloaded, never rendered on the application origin.
		w.Header().Set("Content-Disposition", "attachment")
	}
	w.Header().Set("Cache-Control", fmt.Sprintf("private, max-age=%d", mediaServeCacheSeconds))
	if _, err := io.Copy(w, reader); err != nil {
		slog.Warn("media stream interrupted", "id", object.ID, "error", err.Error())
	}
}

// mediaDelete removes the row first, then the blob: the row is the only thing
// that makes an object reachable, so a failed blob deletion leaves garbage
// rather than a dangling reference.
func (s *Server) mediaDelete(w http.ResponseWriter, r *http.Request, store service.MediaStorer, workspace, owner string) {
	object, err := store.DeleteMediaObject(r.Context(), workspace, owner, r.PathValue("id"))
	if err != nil {
		mediaStoreError(w, err)
		return
	}
	settings, err := store.GetMediaSettings(r.Context())
	if err == nil && settings.Backend == object.Backend {
		if target, buildErr := blob.New(*settings); buildErr == nil {
			if deleteErr := target.Delete(r.Context(), object.StorageKey); deleteErr != nil {
				slog.Error("media blob deletion failed", "key", object.StorageKey, "error", deleteErr.Error())
			}
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
