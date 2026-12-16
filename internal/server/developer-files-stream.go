package server

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/rakunlabs/at/internal/service"
)

// developerStreamHead is the JSON line the helper writes before streamed
// bytes (cat / zip operations).
type developerStreamHead struct {
	Error  string `json:"error"`
	Size   int64  `json:"size"`
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
	Name   string `json:"name"`
}

// developerContentType is the type a space file is served with. Only types
// that cannot run script on AT's origin are named; everything else is
// octet-stream, and the response is sandboxed regardless.
func developerContentType(rel string) string {
	contentType := mime.TypeByExtension(path.Ext(rel))
	base, _, _ := strings.Cut(contentType, ";")
	switch {
	case strings.HasPrefix(base, "image/") && base != "image/svg+xml",
		strings.HasPrefix(base, "video/"), strings.HasPrefix(base, "audio/"),
		base == "application/pdf", base == "text/plain":
		return contentType
	}
	return "application/octet-stream"
}

func setDeveloperRawHeaders(w http.ResponseWriter, r *http.Request, rel string) {
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("Cache-Control", "private, no-store")
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(rel)}))
	}
}

// parseByteRange reads a single "bytes=a-b" or "bytes=a-" range. Suffix
// ranges and multiple ranges are answered with the whole file (ok=false),
// which RFC 9110 allows.
func parseByteRange(header string) (offset, length int64, ok bool) {
	spec, found := strings.CutPrefix(strings.TrimSpace(header), "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, -1, false
	}
	startText, endText, found := strings.Cut(spec, "-")
	if !found || startText == "" {
		return 0, -1, false
	}
	start, err := strconv.ParseInt(startText, 10, 64)
	if err != nil || start < 0 {
		return 0, -1, false
	}
	if endText == "" {
		return start, -1, true
	}
	end, err := strconv.ParseInt(endText, 10, 64)
	if err != nil || end < start {
		return 0, -1, false
	}
	return start, end - start + 1, true
}

// developerHelperStream starts a streaming helper operation and reads its
// head line. ok=false means the space has no streaming helper (python3
// fallback, or an older helper that does not know the operation): the caller
// falls back. The returned body must be closed.
func (s *Server) developerHelperStream(r *http.Request, h *developerRuntimeHandle, op string, args ...string) (head developerStreamHead, body io.Reader, closeFn func() int, ok bool, err error) {
	command, argv, err := s.developerFSCommand(r.Context(), h, op, "", args...)
	if err != nil {
		return head, nil, nil, false, err
	}
	if command == "python3" {
		return head, nil, nil, false, nil
	}
	proc, err := h.manager.StartProcess(r.Context(), h.scope, h.cfg, service.DeveloperWorkspaceRoot, nil, io.Discard, append([]string{command}, argv...)...)
	if err != nil {
		return head, nil, nil, false, err
	}
	_ = proc.Stdin.Close()
	closeFn = func() int {
		_ = proc.Close()
		code, _ := proc.Wait()
		return code
	}
	reader := bufio.NewReaderSize(proc.Stdout, 64<<10)
	line, readErr := reader.ReadBytes('\n')
	if readErr != nil && len(line) == 0 {
		closeFn()
		return head, nil, nil, false, fmt.Errorf("file helper ended without an answer")
	}
	if err := json.Unmarshal(line, &head); err != nil {
		closeFn()
		return head, nil, nil, false, fmt.Errorf("unexpected answer from the file helper")
	}
	if head.Error == "unknown operation" {
		closeFn()
		return head, nil, nil, false, nil
	}
	return head, reader, closeFn, true, nil
}

// streamDeveloperFile serves a file through the helper's cat operation.
// It reports false when the space cannot stream, leaving the response
// untouched for the buffered fallback.
func (s *Server) streamDeveloperFile(w http.ResponseWriter, r *http.Request, h *developerRuntimeHandle, rel string) bool {
	offset, length, ranged := parseByteRange(r.Header.Get("Range"))
	if r.Method == http.MethodHead {
		offset, length, ranged = 0, 0, false
	}
	lengthArg := ""
	if length >= 0 {
		lengthArg = strconv.FormatInt(length, 10)
	}
	head, body, closeFn, ok, err := s.developerHelperStream(r, h, "cat", rel, strconv.FormatInt(offset, 10), lengthArg)
	if err != nil {
		httpResponse(w, err.Error(), http.StatusBadGateway)
		return true
	}
	if !ok {
		return false
	}
	defer closeFn()
	if head.Error != "" {
		if head.Error == "range not satisfiable" {
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(head.Size, 10))
			httpResponse(w, head.Error, http.StatusRequestedRangeNotSatisfiable)
			return true
		}
		developerFSResponse(w, nil, &developerFSError{message: head.Error})
		return true
	}
	w.Header().Set("Content-Type", developerContentType(rel))
	w.Header().Set("Accept-Ranges", "bytes")
	setDeveloperRawHeaders(w, r, rel)
	if r.Method == http.MethodHead {
		w.Header().Set("Content-Length", strconv.FormatInt(head.Size, 10))
		w.WriteHeader(http.StatusOK)
		return true
	}
	w.Header().Set("Content-Length", strconv.FormatInt(head.Length, 10))
	status := http.StatusOK
	if ranged {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", head.Offset, head.Offset+head.Length-1, head.Size))
		status = http.StatusPartialContent
	}
	w.WriteHeader(status)
	if _, err := io.Copy(w, body); err != nil {
		// The client went away (a video seeking elsewhere); not an error.
		return true
	}
	return true
}

// DownloadDeveloperFolderAPI streams a folder as a zip archive. It needs
// the at-devfs helper; the python3 fallback cannot stream archives.
func (s *Server) DownloadDeveloperFolderAPI(w http.ResponseWriter, r *http.Request) {
	rel, err := developerQueryPath(r, "path")
	if err != nil {
		httpResponse(w, err.Error(), http.StatusBadRequest)
		return
	}
	h, ok := s.developerRuntime(w, r)
	if !ok {
		return
	}
	head, body, closeFn, ok, err := s.developerHelperStream(r, h, "zip", rel)
	if err != nil {
		httpResponse(w, err.Error(), http.StatusBadGateway)
		return
	}
	if !ok {
		httpResponse(w, "folder downloads need the at-devfs helper, which this space's image or platform does not have; download single files instead", http.StatusNotImplemented)
		return
	}
	if head.Error != "" {
		closeFn()
		developerFSResponse(w, nil, &developerFSError{message: head.Error})
		return
	}
	name := head.Name
	if name == "" {
		name = "folder"
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, copyErr := io.Copy(w, body)
	if code := closeFn(); code != 0 && copyErr == nil {
		// Headers are gone; the archive is truncated. Log it so the
		// operator can see why a download was incomplete.
		slog.Warn("developer space: folder archive ended early", "path", rel, "exit_code", code)
	}
}
