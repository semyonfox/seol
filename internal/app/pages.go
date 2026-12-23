package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type stats struct {
	ActivePages   int     `json:"active_pages"`
	ExpiredPages  int     `json:"expired_pages"`
	DeletedPages  int     `json:"deleted_pages"`
	StoredBytes   int64   `json:"stored_bytes"`
	StoredFiles   int     `json:"stored_files"`
	NearestExpiry *string `json:"nearest_expiry"`
}

func (s *Server) getStats(w http.ResponseWriter, r *http.Request) {
	var result stats
	var nearest sql.NullString
	err := s.db.QueryRowContext(r.Context(), `
		SELECT
			COUNT(*) FILTER (WHERE status = 'active'),
			COUNT(*) FILTER (WHERE status = 'expired'),
			COUNT(*) FILTER (WHERE status = 'deleted'),
			COALESCE(SUM(size_bytes) FILTER (WHERE status = 'active'), 0),
			COALESCE(SUM(file_count) FILTER (WHERE status = 'active'), 0),
			MIN(expires_at) FILTER (WHERE status = 'active' AND expires_at IS NOT NULL)
		FROM pages`).Scan(&result.ActivePages, &result.ExpiredPages, &result.DeletedPages, &result.StoredBytes, &result.StoredFiles, &nearest)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not calculate statistics.")
		return
	}
	if nearest.Valid {
		result.NearestExpiry = &nearest.String
	}
	writeJSON(w, http.StatusOK, result)
}

func (s *Server) listPages(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit := 50
	if value, err := strconv.Atoi(q.Get("limit")); err == nil && value > 0 && value <= 200 {
		limit = value
	}
	// dead rows are retained for stats and would push live ones out of the list
	var (
		rows *sql.Rows
		err  error
	)
	if q.Get("status") == "all" {
		rows, err = s.db.QueryContext(r.Context(), `SELECT `+pageColumns+` FROM pages ORDER BY created_at DESC LIMIT ?`, limit)
	} else {
		rows, err = s.listActivePages.QueryContext(r.Context(), limit)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not list pages.")
		return
	}
	defer rows.Close()
	pages := make([]page, 0, limit)
	for rows.Next() {
		p, err := s.scanPage(rows)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not list pages.")
			return
		}
		pages = append(pages, p)
	}
	if err := rows.Err(); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not list pages.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pages": pages})
}

func (s *Server) getPage(w http.ResponseWriter, r *http.Request) {
	p, err := s.getPageRecord(r.PathValue("id"))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Page not found.")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not read page.")
		return
	}
	writeJSON(w, http.StatusOK, p)
}

var errPageNotActive = errors.New("page is not active")

func (s *Server) activePage(id string) (page, error) {
	p, err := s.getPageRecord(id)
	if err == nil && p.Status != "active" {
		return p, errPageNotActive
	}
	return p, err
}

func writePageLookupError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) || errors.Is(err, errPageNotActive) {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "Active page not found.")
		return
	}
	writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not read page.")
}

func (s *Server) deletePage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	result, err := s.db.ExecContext(r.Context(), `UPDATE pages SET status='deleted',updated_at=? WHERE id=? AND status!='deleted'`, time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not delete page.")
		return
	}
	count, err := result.RowsAffected()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not delete page.")
		return
	}
	if count == 0 {
		var exists int
		if s.db.QueryRowContext(r.Context(), `SELECT 1 FROM pages WHERE id=?`, id).Scan(&exists) != nil {
			writeError(w, http.StatusNotFound, "NOT_FOUND", "Page not found.")
			return
		}
	}
	s.pageCache.delete(id)
	s.reclaimPageFiles(id)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) updatePage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	current, err := s.activePage(id)
	if err != nil {
		writePageLookupError(w, err)
		return
	}
	var request struct {
		ExpiresIn string `json:"expires_in"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || strings.TrimSpace(request.ExpiresIn) == "" {
		writeError(w, http.StatusBadRequest, "INVALID_REQUEST", "Provide expires_in as JSON.")
		return
	}
	ttl, err := s.resolveExpiry(request.ExpiresIn, ttlDuration(current.TTLSeconds))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_EXPIRY", err.Error())
		return
	}
	now := time.Now().UTC()
	updated, err := s.scanPage(s.db.QueryRowContext(r.Context(), `UPDATE pages SET updated_at=?,expires_at=?,ttl_seconds=? WHERE id=? AND status='active' RETURNING `+pageColumns,
		now.Format(time.RFC3339), expiresAt(ttl, now), ttlSeconds(ttl), id))
	if errors.Is(err, sql.ErrNoRows) {
		writeError(w, http.StatusConflict, "CONFLICT", "Page changed while updating expiry; retry.")
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not update expiry.")
		return
	}
	s.pageCache.delete(id)
	writeJSON(w, http.StatusOK, updated)
}

const pageIDLength = 22

func validID(id string) bool {
	if len(id) != pageIDLength {
		return false
	}
	for i := range len(id) {
		if !isIDByte(id[i]) {
			return false
		}
	}
	return true
}

func isIDByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}
