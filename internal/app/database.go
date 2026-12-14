package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type page struct {
	ID             string  `json:"id"`
	URL            string  `json:"url"`
	Title          string  `json:"title,omitempty"`
	Status         string  `json:"status"`
	CreatedAt      string  `json:"created_at"`
	UpdatedAt      string  `json:"updated_at"`
	ExpiresAt      *string `json:"expires_at"`
	SizeBytes      int64   `json:"size_bytes"`
	FileCount      int     `json:"file_count"`
	ContentVersion int     `json:"content_version"`
	TTLSeconds     int64   `json:"ttl_seconds"`
	PublisherID    string  `json:"publisher_id,omitempty"`
}

func openDatabase(path string) (*sql.DB, error) {
	// page IDs grant access, and SQLite uses the database mode for its WAL files
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	chmodErr := file.Chmod(0o600)
	if err := errors.Join(chmodErr, file.Close()); err != nil {
		return nil, fmt.Errorf("restrict database permissions: %w", err)
	}
	// an earlier version may have left these world readable.
	for _, sidecar := range []string{path + "-wal", path + "-shm"} {
		if err := os.Chmod(sidecar, 0o600); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("restrict database permissions: %w", err)
		}
	}
	// WAL with synchronous=NORMAL stays consistent after a crash. Losing
	// recent commits on power loss is acceptable for temporary pages
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// WAL lets page reads run alongside the single writer
	db.SetMaxOpenConns(4)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS pages (
		id TEXT PRIMARY KEY,
		title TEXT NOT NULL DEFAULT '',
		status TEXT NOT NULL DEFAULT 'active',
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL DEFAULT '',
		expires_at TEXT,
		size_bytes INTEGER NOT NULL,
		file_count INTEGER NOT NULL DEFAULT 1,
		content_version INTEGER NOT NULL DEFAULT 1,
		ttl_seconds INTEGER NOT NULL DEFAULT 86400,
		files_removed INTEGER NOT NULL DEFAULT 0,
		publisher_id TEXT NOT NULL DEFAULT ''
	)`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("initialize database: %w", err)
	}
	if err := migratePages(db); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate database: %w", err)
	}
	return db, nil
}

// the schema and backfills commit together so a partial upgrade can be retried.
// backfill only new columns so a later startup cannot overwrite current values
func migratePages(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	columns, err := pageColumnNames(tx)
	if err != nil {
		return err
	}
	for _, migration := range []struct {
		name       string
		definition string
		backfill   string
	}{
		{"title", "title TEXT NOT NULL DEFAULT ''", ""},
		{"status", "status TEXT NOT NULL DEFAULT 'active'", ""},
		{"updated_at", "updated_at TEXT NOT NULL DEFAULT ''", `UPDATE pages SET updated_at = created_at WHERE updated_at = ''`},
		{"expires_at", "expires_at TEXT", ""},
		{"file_count", "file_count INTEGER NOT NULL DEFAULT 1", ""},
		{"content_version", "content_version INTEGER NOT NULL DEFAULT 1", ""},
		{"ttl_seconds", "ttl_seconds INTEGER NOT NULL DEFAULT 86400", `UPDATE pages SET ttl_seconds = MIN(604800, MAX(1, CAST((julianday(expires_at) - julianday(created_at)) * 86400 AS INTEGER))) WHERE expires_at IS NOT NULL`},
		{"files_removed", "files_removed INTEGER NOT NULL DEFAULT 0", ""},
		{"publisher_id", "publisher_id TEXT NOT NULL DEFAULT ''", ""},
	} {
		if columns[migration.name] {
			continue
		}
		if _, err := tx.Exec(`ALTER TABLE pages ADD COLUMN ` + migration.definition); err != nil {
			return err
		}
		if migration.backfill != "" {
			if _, err := tx.Exec(migration.backfill); err != nil {
				return err
			}
		}
	}
	// recreate the triggers on startup so upgrades replace the old rules
	for _, statement := range pageLifecycleTriggers {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	for _, index := range pageIndexes {
		if _, err := tx.Exec(index); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// dead pages and removed files cannot come back. Keep content versions
// moving forward because the sweep removes unreferenced versions (ADR-0001)
var pageLifecycleTriggers = []string{
	`DROP TRIGGER IF EXISTS pages_lifecycle_insert`,
	`CREATE TRIGGER pages_lifecycle_insert BEFORE INSERT ON pages
	WHEN NEW.status IS NOT 'active' OR NEW.files_removed IS NOT 0
	BEGIN SELECT RAISE(ABORT, 'page lifecycle: a page must start active with its files'); END`,
	`DROP TRIGGER IF EXISTS pages_lifecycle_update`,
	`CREATE TRIGGER pages_lifecycle_update BEFORE UPDATE ON pages
	WHEN NOT (
		(NEW.status IS OLD.status
			OR (OLD.status = 'active' AND NEW.status IN ('expired', 'deleted'))
			OR (OLD.status = 'expired' AND NEW.status = 'deleted'))
		AND NEW.files_removed IN (0, 1)
		AND NEW.files_removed >= OLD.files_removed
		AND (NEW.files_removed = 0 OR NEW.status != 'active')
		AND NEW.content_version >= OLD.content_version
	)
	BEGIN SELECT RAISE(ABORT, 'page lifecycle: illegal transition'); END`,
}

var pageIndexes = []string{
	`CREATE INDEX IF NOT EXISTS idx_pages_active_created ON pages(created_at DESC) WHERE status = 'active'`,
	`CREATE INDEX IF NOT EXISTS idx_pages_active_expires ON pages(expires_at) WHERE status = 'active' AND expires_at IS NOT NULL`,
	`CREATE INDEX IF NOT EXISTS idx_pages_unreclaimed ON pages(id) WHERE status IN ('expired', 'deleted') AND files_removed = 0`,
	`CREATE INDEX IF NOT EXISTS idx_pages_active_versions ON pages(id, content_version) WHERE status = 'active'`,
}

func pageColumnNames(tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.Query(`PRAGMA table_info(pages)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var index, notNull, primaryKey int
		var name, dataType string
		var defaultValue sql.NullString
		if err := rows.Scan(&index, &name, &dataType, &notNull, &defaultValue, &primaryKey); err != nil {
			return nil, err
		}
		columns[name] = true
	}
	return columns, rows.Err()
}

func (s *Server) scanPage(scanner interface{ Scan(...any) error }) (page, error) {
	var p page
	var expires sql.NullString
	err := scanner.Scan(&p.ID, &p.Title, &p.Status, &p.CreatedAt, &p.UpdatedAt, &expires, &p.SizeBytes, &p.FileCount, &p.ContentVersion, &p.TTLSeconds, &p.PublisherID)
	if expires.Valid {
		p.ExpiresAt = &expires.String
	}
	p.URL = s.cfg.PublicBaseURL + "/p/" + p.ID + "/"
	return p, err
}

const pageColumns = `id, title, status, created_at, updated_at, expires_at, size_bytes, file_count, content_version, ttl_seconds, publisher_id`

func (s *Server) getPageRecord(id string) (page, error) {
	return s.scanPage(s.db.QueryRow(`SELECT `+pageColumns+` FROM pages WHERE id = ?`, id))
}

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
	s.sweepStagingEntries(s.pagesDir, entries)
	s.sweepOrphanedEntries(s.pagesDir, entries)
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
			slog.Error("read page for reclaim", "page_id", redactedID, "error", redactError(err, id))
		}
		return
	}
	if err := removePageFiles(s.cfg.DataDir, id); err != nil {
		slog.Error("clean up page files", "page_id", redactedID, "error", redactError(err, id))
		return
	}
	if _, err := s.db.Exec(`UPDATE pages SET files_removed = 1 WHERE id = ?`, id); err != nil {
		slog.Error("record page file removal", "page_id", redactedID, "error", redactError(err, id))
	}
}

// recheck the deadline in the update because a concurrent renewal may extend it
func (s *Server) expireIfDue(id string) bool {
	now := time.Now().UTC().Format(time.RFC3339)
	result, err := s.db.Exec(`UPDATE pages SET status='expired' WHERE id=? AND status='active' AND expires_at IS NOT NULL AND expires_at<=?`, id, now)
	if err != nil {
		slog.Error("expire page", "page_id", redactedID, "error", redactError(err, id))
		return false
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return false
	}
	s.pageCache.delete(id)
	s.reclaimPageFiles(id)
	return true
}

func versionDirName(version int) string {
	if version == 1 {
		return "v1"
	}
	return "v" + strconv.Itoa(version)
}

func (s *Server) versionPath(id string, version int) string {
	return filepath.Join(s.pagesDir, id, versionDirName(version))
}

// a crash before recording a new version can leave it on disk. Sweep
// unreferenced versions so they cannot obstruct later replacements (ADR-0001)
func (s *Server) sweepOrphanedPages() {
	entries, err := os.ReadDir(s.pagesDir)
	if err != nil {
		slog.Error("read pages directory", "error", err)
		return
	}
	s.sweepOrphanedEntries(s.pagesDir, entries)
}

func (s *Server) sweepOrphanedEntries(root string, entries []os.DirEntry) {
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
		if currentVer, ok := activeVersions[id]; ok && s.onlyCurrentVersion(root, id, currentVer) {
			continue
		}
		s.sweepPageDir(root, id)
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

func (s *Server) onlyCurrentVersion(root, id string, version int) bool {
	entries, err := os.ReadDir(filepath.Join(root, id))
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

func (s *Server) sweepPageDir(root, id string) {
	s.contentMu.Lock()
	defer s.contentMu.Unlock()
	var status string
	var version int
	err := s.db.QueryRow(`SELECT status, content_version FROM pages WHERE id = ?`, id).Scan(&status, &version)
	if errors.Is(err, sql.ErrNoRows) {
		if !settled(filepath.Join(root, id)) {
			return
		}
		if err := os.RemoveAll(filepath.Join(root, id)); err != nil {
			slog.Error("sweep orphaned page", "page_id", redactedID, "error", redactError(err, id))
		}
		return
	}
	if err != nil {
		slog.Error("read page for sweep", "page_id", redactedID, "error", redactError(err, id))
		return
	}
	if status != "active" {
		return
	}
	versions, err := os.ReadDir(filepath.Join(root, id))
	if err != nil {
		slog.Error("read page versions", "page_id", redactedID, "error", redactError(err, id))
		return
	}
	current := filepath.Base(s.versionPath(id, version))
	for _, entry := range versions {
		if entry.Name() == current || !settled(filepath.Join(root, id, entry.Name())) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, id, entry.Name())); err != nil {
			slog.Error("sweep stale page version", "page_id", redactedID, "error", redactError(err, id))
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
func (s *Server) sweepStaging() {
	entries, err := os.ReadDir(s.pagesDir)
	if err != nil {
		slog.Error("read staging directory", "error", err)
		return
	}
	s.sweepStagingEntries(s.pagesDir, entries)
}

func (s *Server) sweepStagingEntries(root string, entries []os.DirEntry) {
	cutoff := time.Now().Add(-stagingGrace)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), stagingPrefix) && !strings.HasPrefix(entry.Name(), legacyStagingPrefix) {
			continue
		}
		info, err := entry.Info()
		if err != nil || info.ModTime().After(cutoff) {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, entry.Name())); err != nil {
			slog.Error("sweep staging entry", "name", entry.Name(), "error", err)
		}
	}
}
