package app

import (
	"archive/zip"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

var errArchiveCollision = uploadError{400, "UNSAFE_ARCHIVE", "Archive contains duplicate or colliding entry names."}

var errInvalidArchive = uploadError{400, "INVALID_ARCHIVE", "ZIP archive is invalid."}

// maxEntryPath keeps every extracted path well inside PATH_MAX once it is
// joined onto the data directory.
const maxEntryPath = 1024

func (s *Server) extractZIP(archive *zip.Reader, destination string) (int64, int, error) {
	var total int64
	files := 0
	if len(archive.File) > s.cfg.MaxFiles {
		return 0, 0, uploadError{413, "TOO_MANY_FILES", "Archive contains too many entries."}
	}
	// A ZIP may legally repeat a name, and a name may collide with a directory
	// created for another entry. Both are client errors, not server faults.
	seenFiles := make(map[string]bool)
	seenDirs := make(map[string]bool)
	for _, entry := range archive.File {
		clean, err := safeEntryPath(entry.Name)
		if err != nil {
			return 0, 0, err
		}
		if clean == "." {
			continue
		}
		if entry.Mode()&os.ModeSymlink != 0 || (!entry.Mode().IsRegular() && !entry.FileInfo().IsDir()) {
			return 0, 0, uploadError{400, "UNSAFE_ARCHIVE", "Archive contains a link or special file."}
		}
		if seenFiles[clean] || conflictsWithParent(seenFiles, clean) {
			return 0, 0, errArchiveCollision
		}
		target := filepath.Join(destination, clean)
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o750); err != nil {
				return 0, 0, err
			}
			markDirs(seenDirs, clean)
			continue
		}
		if seenDirs[clean] {
			return 0, 0, errArchiveCollision
		}
		files++
		if entry.UncompressedSize64 > uint64(s.cfg.MaxExtracted) || total+int64(entry.UncompressedSize64) > s.cfg.MaxExtracted {
			return 0, 0, uploadError{413, "EXTRACTED_TOO_LARGE", "Extracted content exceeds the configured limit."}
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
			return 0, 0, err
		}
		source, err := entry.Open()
		if err != nil {
			return 0, 0, errInvalidArchive
		}
		size, err := copyLimited(target, source, s.cfg.MaxExtracted-total)
		source.Close()
		if err != nil {
			return 0, 0, archiveCopyError(err)
		}
		seenFiles[clean] = true
		markDirs(seenDirs, filepath.Dir(clean))
		total += size
	}
	return total, files, nil
}

// safeEntryPath cleans an archive entry name or rejects it as unsafe.
func safeEntryPath(name string) (string, error) {
	unsafe := uploadError{400, "UNSAFE_ARCHIVE", "Archive contains an unsafe path."}
	name = filepath.ToSlash(name)
	if name == "" || len(name) > maxEntryPath || strings.HasPrefix(name, "/") || strings.ContainsAny(name, "\\\x00") || filepath.IsAbs(name) {
		return "", unsafe
	}
	clean := filepath.Clean(name)
	if clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", uploadError{400, "UNSAFE_ARCHIVE", "Archive contains a traversal path."}
	}
	for _, part := range strings.Split(filepath.ToSlash(clean), "/") {
		if len(part) > 255 {
			return "", unsafe
		}
	}
	return clean, nil
}

// archiveCopyError separates a broken archive, which is the client's fault,
// from a local write failure. Write failures come back as *fs.PathError.
func archiveCopyError(err error) error {
	var known uploadError
	if errors.As(err, &known) {
		return err
	}
	if errors.Is(err, fs.ErrExist) {
		return errArchiveCollision
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return err
	}
	return errInvalidArchive
}

// markDirs records a path and each of its ancestors as directories.
func markDirs(seen map[string]bool, path string) {
	for path != "." && path != string(filepath.Separator) {
		seen[path] = true
		path = filepath.Dir(path)
	}
}

// conflictsWithParent reports whether an ancestor of path was written as a file.
func conflictsWithParent(seenFiles map[string]bool, path string) bool {
	for parent := filepath.Dir(path); parent != "." && parent != string(filepath.Separator); parent = filepath.Dir(parent) {
		if seenFiles[parent] {
			return true
		}
	}
	return false
}
