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
	// the database lists every live page ID, and each ID grants access to its
	// page. SQLite gives the WAL and shared-memory files the database's mode.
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
	// WAL with synchronous=NORMAL stays consistent after a crash and can only
	// lose the latest commits on power loss, which suits temporary pages.
	db, err := sql.Open("sqlite", path+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)")
	if err != nil {
		return nil, fmt.Errorf("open database: %w", err)
	}
	// WAL lets readers run beside the single writer. Page serving is read-only,
	// so a few connections keep it from queueing behind uploads.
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

// migratePages adds columns missing from older schemas and backfills them in
// one transaction, so an interrupted upgrade leaves the column absent and the
// next start redoes both. The backfills only touch rows written before their
// column existed, and rerunning them later would rewrite current values.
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
	// recreated on every start so a changed rule replaces the old one.
	for _, statement := range pageLifecycleTriggers {
		if _, err := tx.Exec(statement); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// pageLifecycleTriggers make the database refuse any write that breaks a
// page's lifecycle, wherever the write comes from:
//
//	insert -> active (files kept)
//	active -> expired | deleted
//	expired -> deleted
//	expired | deleted (files kept) -> files removed
//
// a dead page never comes back, removed files never come back, and a live page
// never loses its files. content_version only moves forward, because the sweep
// deletes every version directory the row does not point at.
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
	if _, err := s.db.Exec(`UPDATE pages SET status = 'expired' WHERE status = 'active' AND expires_at IS NOT NULL AND expires_at <= ?`, now); err != nil {
		slog.Error("expire pages", "error", err)
		return
	}
	ids, err := s.unreclaimedPageIDs()
	if err != nil {
		slog.Error("list expired pages", "error", err)
		return
	}
	for _, id := range ids {
		s.reclaimPageFiles(id)
	}
	s.sweepStaging()
	s.sweepOrphanedPages()
}

// unreclaimedPageIDs lists dead pages whose files are still on disk. Without
// the files_removed filter the sweep would re-remove every page ever published
// on every tick.
func (s *Server) unreclaimedPageIDs() ([]string, error) {
	rows, err := s.db.Query(`SELECT id FROM pages WHERE status IN ('expired', 'deleted') AND files_removed = 0`)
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

// reclaimPageFiles removes a dead page's content and records that it is gone. A
// failure leaves the flag unset so the next sweep retries.
func (s *Server) reclaimPageFiles(id string) {
	s.contentMu.Lock()
	defer s.contentMu.Unlock()
	// the files go before the row records it, so the lifecycle trigger alone
	// would only catch a live page after its content was already deleted. No
	// page leaves a dead status, so this check holds until the lock drops.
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

// expireIfDue marks one page expired and reclaims its files, but only if it is
// still due. A replace or expiry change may have extended it since the caller
// read the row, and then it reports false.
func (s *Server) expireIfDue(id string) bool {
	now := time.Now().UTC().Format(time.RFC3339)
	result, err := s.db.Exec(`UPDATE pages SET status='expired' WHERE id=? AND status='active' AND expires_at IS NOT NULL AND expires_at<=?`, id, now)
	if err != nil {
		// the cleanup loop retries, so the caller still serves the page as gone.
		slog.Error("expire page", "page_id", redactedID, "error", redactError(err, id))
		return false
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return false
	}
	s.reclaimPageFiles(id)
	return true
}

func (s *Server) versionPath(id string, version int) string {
	return filepath.Join(s.cfg.DataDir, "pages", id, fmt.Sprintf("v%d", version))
}

// sweepOrphanedPages removes page directories with no live row and version
// directories the row no longer points at. A crash between moving content into
// place and recording it leaves these behind, and a stale next version would
// otherwise block every later replace of that page.
func (s *Server) sweepOrphanedPages() {
	root := filepath.Join(s.cfg.DataDir, "pages")
	entries, err := os.ReadDir(root)
	if err != nil {
		slog.Error("read pages directory", "error", err)
		return
	}
	for _, entry := range entries {
		if entry.IsDir() && validID(entry.Name()) {
			s.sweepPageDir(root, entry.Name())
		}
	}
}

// settled reports whether a directory is old enough that no upload in any
// process can still be moving it into place. contentMu only covers this one.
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
		// expired and deleted pages are reclaimed by their own sweep.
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

// stagingPrefix names the in-progress upload directories and archives that live
// under pages/. It cannot collide with a page ID, which is always 22 characters
// of URL-safe base64.
const stagingPrefix = ".seol-staging-"

// legacyStagingPrefix named staging directories before stagingPrefix. It is
// swept too, so upgrading reclaims orphans left by an earlier version.
const legacyStagingPrefix = ".upload-"

// stagingGrace is far longer than the server write timeout, so the sweep can
// never reclaim an upload that is still being received.
const stagingGrace = time.Hour

// sweepStaging reclaims staging directories and archives orphaned by a crash or
// restart, which the request-scoped cleanup cannot cover.
func (s *Server) sweepStaging() {
	root := filepath.Join(s.cfg.DataDir, "pages")
	entries, err := os.ReadDir(root)
	if err != nil {
		slog.Error("read staging directory", "error", err)
		return
	}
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
