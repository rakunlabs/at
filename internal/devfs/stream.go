package devfs

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Limits for streamed reads. Media and folder downloads are bounded so a
// single request cannot pull an entire disk through AT.
const (
	maxZipFiles = 50000
	maxZipBytes = 4 << 30
)

// openRoot resolves the operation root (a project folder, or the whole
// workspace) and checks it stays inside the workspace.
func openRoot(workspace, rootArg string) (*fsOp, error) {
	ws, err := resolvePath(workspace, true)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace: %w", err)
	}
	root := ws
	if rootArg != "" {
		if root, err = resolvePath(filepath.Join(ws, rootArg), false); err != nil {
			return nil, err
		}
	}
	if !within(root, ws) {
		return nil, refuse("path escapes the workspace")
	}
	return &fsOp{root: root}, nil
}

// runStream serves the "cat" and "zip" operations. stdout is one JSON head
// line, then the raw payload:
//
//	cat root path [offset] [length] → {"size", "offset", "length", "mtime"} + bytes
//	zip root path                   → {"name"} + a zip archive of the folder
//
// A refusal is a single {"error": ...} line with exit code 3, written before
// any payload, so the caller can still answer with a proper status.
func runStream(workspace string, argv []string, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		var r *refusal
		if errors.As(err, &r) {
			_ = writeJSON(stdout, map[string]any{"error": r.message})
			return 3
		}
		_, _ = fmt.Fprintln(stderr, err.Error())
		return 1
	}
	if len(argv) < 3 {
		return fail(refuse("missing arguments"))
	}
	o, err := openRoot(workspace, argv[1])
	if err != nil {
		return fail(err)
	}
	switch argv[0] {
	case "cat":
		var offset, length int64 = 0, -1
		if len(argv) > 3 && argv[3] != "" {
			if offset, err = strconv.ParseInt(argv[3], 10, 64); err != nil || offset < 0 {
				return fail(refuse("invalid offset"))
			}
		}
		if len(argv) > 4 && argv[4] != "" {
			if length, err = strconv.ParseInt(argv[4], 10, 64); err != nil || length < 0 {
				return fail(refuse("invalid length"))
			}
		}
		return o.cat(argv[2], offset, length, stdout, fail)
	case "zip":
		return o.zipFolder(argv[2], stdout, fail)
	}
	return fail(refuse("unknown operation"))
}

func (o *fsOp) cat(rel string, offset, length int64, stdout io.Writer, fail func(error) int) int {
	target, err := o.resolve(rel, true, false)
	if err != nil {
		return fail(err)
	}
	f, err := os.Open(target)
	if err != nil {
		return fail(err)
	}
	defer f.Close() //nolint:errcheck
	info, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if !info.Mode().IsRegular() {
		return fail(refuse("not a file"))
	}
	size := info.Size()
	if offset > size {
		return fail(refuse("range not satisfiable"))
	}
	if length < 0 || offset+length > size {
		length = size - offset
	}
	if err := writeJSON(stdout, map[string]any{"size": size, "offset": offset, "length": length, "mtime": info.ModTime().Unix()}); err != nil {
		return 1
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return 1
	}
	if _, err := io.Copy(stdout, io.LimitReader(f, length)); err != nil {
		return 1
	}
	return 0
}

// zipFolder streams a zip of a folder. Symlinks are stored as links, never
// followed, so an archive cannot carry anything from outside the project;
// special files are skipped. Bounded by file count and total size.
func (o *fsOp) zipFolder(rel string, stdout io.Writer, fail func(error) int) int {
	target, err := o.resolve(rel, true, true)
	if err != nil {
		return fail(err)
	}
	if !isDir(target) {
		return fail(refuse("not a directory"))
	}
	name := filepath.Base(target)
	if target == o.root && rel == "" {
		name = "workspace"
	}
	if err := writeJSON(stdout, map[string]any{"name": name}); err != nil {
		return 1
	}
	zw := zip.NewWriter(stdout)
	var files int
	var total int64
	walkErr := filepath.WalkDir(target, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are skipped, not fatal
		}
		relName, _ := filepath.Rel(target, p)
		if relName == "." {
			return nil
		}
		zipName := name + "/" + filepath.ToSlash(relName)
		info, err := os.Lstat(p)
		if err != nil {
			return nil
		}
		files++
		if files > maxZipFiles {
			return errors.New("folder has too many files to download")
		}
		header, err := zip.FileInfoHeader(info)
		if err != nil {
			return nil
		}
		header.Name = zipName
		switch {
		case info.IsDir():
			header.Name += "/"
			_, err = zw.CreateHeader(header)
			return err
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return nil
			}
			header.Method = zip.Store
			w, err := zw.CreateHeader(header)
			if err != nil {
				return err
			}
			_, err = io.WriteString(w, link)
			return err
		case info.Mode().IsRegular():
			total += info.Size()
			if total > maxZipBytes {
				return errors.New("folder is larger than the 4 GiB download limit")
			}
			header.Method = zip.Deflate
			if compressedAlready(p) {
				header.Method = zip.Store
			}
			w, err := zw.CreateHeader(header)
			if err != nil {
				return err
			}
			f, err := os.Open(p)
			if err != nil {
				return nil
			}
			defer f.Close() //nolint:errcheck
			_, err = io.Copy(w, f)
			return err
		}
		return nil
	})
	if walkErr != nil {
		// The head is already written; a truncated archive is the only signal
		// left, and the caller sees the non-zero exit.
		_ = zw.Close()
		return 1
	}
	if err := zw.Close(); err != nil {
		return 1
	}
	return 0
}

// compressedAlready reports formats that do not shrink further, stored
// rather than deflated to save CPU.
func compressedAlready(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".zip", ".gz", ".tgz", ".xz", ".bz2", ".zst", ".7z", ".rar",
		".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif",
		".mp3", ".mp4", ".mov", ".webm", ".mkv", ".ogg", ".flac", ".m4a", ".pdf":
		return true
	}
	return false
}
