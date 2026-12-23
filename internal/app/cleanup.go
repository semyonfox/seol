package app

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (s *Server) cleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(s.cfg.CleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.cleanupExpired()
		}
	}
}

func (s *Server) cleanupExpired() {
	now := time.Now().UTC().Format(time.RFC3339)
	res, err := s.expireDue.Exec(now)
	if err != nil {
		slog.Error("expire pages", "error", err)
		return
	}
	if changed, err := res.RowsAffected(); err == nil && changed > 0 {
		s.pageCache.clear()
	}
	ids, err := s.unreclaimedPageIDs()
	if err != nil {
		slog.Error("list expired pages", "error", err)
		return
	}
	for _, id := range ids {
		s.reclaimPageFiles(id)
	}
	entries, err := os.ReadDir(s.pagesDir)
	if err != nil {
		slog.Error("read pages directory", "error", err)
		return
	}
	s.sweepStagingEntries(entries)
	s.sweepOrphanedEntries(entries)
}

// skip reclaimed rows so the sweep does not revisit all past uploads
func (s *Server) unreclaimedPageIDs() ([]string, error) {
	rows, err := s.unreclaimed.Query()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// a failed removal leaves files_removed unset so the next sweep retries
func (s *Server) reclaimPageFiles(id string) {
	s.contentMu.Lock()
	defer s.contentMu.Unlock()
	// check before removal because a database trigger cannot undo a disk delete.
	// a dead page cannot return to active while we hold the lock
	var dead bool
	if err := s.db.QueryRow(`SELECT status != 'active' FROM pages WHERE id = ?`, id).Scan(&dead); err != nil || !dead {
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			slog.Error("read page for reclaim", "page_id", id, "error", err)
		}
		return
	}
	if err := s.removePageFiles(id); err != nil {
		slog.Error("clean up page files", "page_id", id, "error", err)
		return
	}
	if _, err := s.db.Exec(`UPDATE pages SET files_removed = 1 WHERE id = ?`, id); err != nil {
		slog.Error("record page file removal", "page_id", id, "error", err)
	}
}

func (s *Server) removePageFiles(id string) error {
	if !validID(id) {
		return errors.New("invalid page id")
	}
	return os.RemoveAll(filepath.Join(s.pagesDir, id))
}

// recheck the deadline in the update because a concurrent renewal may extend it
func (s *Server) expireIfDue(id string) bool {
	now := time.Now().UTC().Format(time.RFC3339)
	result, err := s.db.Exec(`UPDATE pages SET status='expired' WHERE id=? AND status='active' AND expires_at IS NOT NULL AND expires_at<=?`, id, now)
	if err != nil {
		slog.Error("expire page", "page_id", id, "error", err)
		return false
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return false
	}
	s.pageCache.delete(id)
	s.reclaimPageFiles(id)
	return true
}

// a crash before recording a new version can leave it on disk. Sweep
// unreferenced versions so they cannot obstruct later replacements (ADR-0001)
func (s *Server) sweepOrphanedEntries(entries []os.DirEntry) {
	activeVersions, err := s.activePageVersions()
	if err != nil {
		slog.Error("list active page versions", "error", err)
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !validID(entry.Name()) {
			continue
		}
		id := entry.Name()
		if currentVer, ok := activeVersions[id]; ok && s.onlyCurrentVersion(id, currentVer) {
			continue
		}
		s.sweepPageDir(id)
	}
}

func (s *Server) activePageVersions() (map[string]int, error) {
	rows, err := s.activeVersions.Query()
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	versions := make(map[string]int)
	for rows.Next() {
		var id string
		var version int
		if err := rows.Scan(&id, &version); err != nil {
			return nil, err
		}
		versions[id] = version
	}
	return versions, rows.Err()
}

func (s *Server) onlyCurrentVersion(id string, version int) bool {
	entries, err := os.ReadDir(filepath.Join(s.pagesDir, id))
	if err != nil || len(entries) != 1 {
		return false
	}
	return entries[0].Name() == versionDirName(version)
}

// contentMu is process-local. Give other processes a grace period
// to finish placing files before the sweep removes them
func settled(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.ModTime().Before(time.Now().Add(-stagingGrace))
}

func (s *Server) sweepPageDir(id string) {
	s.contentMu.Lock()
	defer s.contentMu.Unlock()
	var status string
	var version int
	err := s.db.QueryRow(`SELECT status, content_version FROM pages WHERE id = ?`, id).Scan(&status, &version)
	if errors.Is(err, sql.ErrNoRows) {
		if !settled(filepath.Join(s.pagesDir, id)) {
			return
		}
		if err := os.RemoveAll(filepath.Join(s.pagesDir, id)); err != nil {
			slog.Error("sweep orphaned page", "page_id", id, "error", err)
		}
		return
	}
	if err != nil {
		slog.Error("read page for sweep", "page_id", id, "error", err)
		return
	}
	if status != "active" {
		return
	}
	versions, err := os.ReadDir(filepath.Join(s.pagesDir, id))
	if err != nil {
		slog.Error("read page versions", "page_id", id, "error", err)
		return
	}
	current := versionDirName(version)
	for _, entry := range versions {
		if entry.Name() == current || !settled(filepath.Join(s.pagesDir, id, entry.Name())) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.pagesDir, id, entry.Name())); err != nil {
			slog.Error("sweep stale page version", "page_id", id, "error", err)
		}
	}
}

// the dot prefix cannot occur in a URL-safe base64 page ID
const stagingPrefix = ".seol-staging-"

// older releases used this prefix and can leave staging orphans
const legacyStagingPrefix = ".upload-"

// the grace period exceeds the upload deadline so an in-flight tree survives cleanup
const stagingGrace = time.Hour

// a crash can leave staging files behind before request cleanup runs
func (s *Server) sweepStagingEntries(entries []os.DirEntry) {
	cutoff := time.Now().Add(-stagingGrace)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), stagingPrefix) && !strings.HasPrefix(entry.Name(), legacyStagingPrefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(s.pagesDir, entry.Name())); err != nil {
			slog.Error("sweep staging entry", "name", entry.Name(), "error", err)
		}
	}
}
