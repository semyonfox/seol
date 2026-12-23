package app

import (
	"database/sql"
	"errors"
	"net/http"
	"time"
)

const (
	// Go resends a POST carrying Idempotency-Key by itself, and older servers would
	// store that twice
	publishKeyHeader = "Seol-Publish-Key"
	keyReusedCode    = "PUBLISH_KEY_REUSED"
)

// long enough for someone to notice a lost reply and publish again
const publishKeyLifetime = 24 * time.Hour

func validPublishKey(key string) bool {
	for i := range len(key) {
		if key[i] <= ' ' || key[i] > '~' {
			return false
		}
	}
	return len(key) <= 255
}

// answers a repeated publish and reports whether it did. callers hold contentMu
// until their row is in, so concurrent retries cannot both miss it (ADR-0004)
func (s *Server) replayPublish(w http.ResponseWriter, key, digest string) bool {
	now := time.Now().UTC()
	var id, published string
	// a replaced page no longer holds what this key published
	err := s.db.QueryRow(`SELECT id, publish_digest FROM pages
		WHERE publisher_id = ? AND publish_key = ? AND created_at > ?
		AND content_version = 1 AND status = 'active' AND (expires_at IS NULL OR expires_at > ?)`,
		s.publisherID, key, now.Add(-publishKeyLifetime).Format(time.RFC3339), now.Format(time.RFC3339)).Scan(&id, &published)
	if errors.Is(err, sql.ErrNoRows) {
		// free a spent key, or the unique index would refuse the new page
		if _, err = s.db.Exec(`UPDATE pages SET publish_key = NULL WHERE publisher_id = ? AND publish_key = ?`, s.publisherID, key); err == nil {
			return false
		}
	}
	var existing page
	if err == nil && published == digest {
		existing, err = s.getPageRecord(id)
	}
	switch {
	case err != nil:
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not check the publish key.")
	case published != digest:
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{
			"code": keyReusedCode, "message": "This key already published different content. Replace that page or use a new key.", "page_id": id,
		}})
	default:
		writeJSON(w, http.StatusCreated, existing)
	}
	return true
}
