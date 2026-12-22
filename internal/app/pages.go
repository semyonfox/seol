package app

import (
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const artifactCSP = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline' 'self'; img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' data: blob:; connect-src 'none'; form-action 'none'; frame-src 'none'; child-src 'none'; object-src 'none'; worker-src 'none'; manifest-src 'none'; base-uri 'none'; frame-ancestors 'none'"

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

func removePageFiles(dataDir, id string) error {
	if !validID(id) {
		return errors.New("invalid page id")
	}
	return os.RemoveAll(filepath.Join(dataDir, "pages", id))
}

func validID(id string) bool {
	if len(id) != 22 {
		return false
	}
	for _, r := range id {
		if !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

func (s *Server) servePage(w http.ResponseWriter, r *http.Request) {
	setArtifactCommonHeaders(w)
	// a service worker could keep answering after a page is removed
	if r.Header.Get("Service-Worker") != "" {
		http.Error(w, "Seol pages cannot register service workers.", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if !validID(id) {
		writeNotFoundPage(w)
		return
	}
	meta, err := s.lookupServedPage(r.Context(), id)
	if err != nil {
		writeNotFoundPage(w)
		return
	}
	if meta.status != "active" {
		writeGonePage(w)
		return
	}
	if meta.isExpiredAt(time.Now().UTC()) {
		if expireHookForTest != nil {
			expireHookForTest()
		}
		if s.expireIfDue(id) {
			writeGonePage(w)
			return
		}
		meta, err = s.refreshServedPage(r.Context(), id)
		if err != nil || meta.status != "active" || meta.isExpiredAt(time.Now().UTC()) {
			writeGonePage(w)
			return
		}
	}
	requestPath := r.PathValue("path")
	clean := filepath.Clean(filepath.FromSlash(requestPath))
	if clean == "." {
		clean = "index.html"
	}
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		writeNotFoundPage(w)
		return
	}
	path := filepath.Join(s.versionPath(id, meta.version), clean)
	file, info, err := openRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		// a replace removes the version this request looked up, so follow the row once
		if latest, lookupErr := s.refreshServedPage(r.Context(), id); lookupErr == nil && latest.status == "active" && latest.version != meta.version {
			meta = latest
			path = filepath.Join(s.versionPath(id, meta.version), clean)
			file, info, err = openRegular(path)
		}
	}
	if errors.Is(err, errIsDirectory) {
		if requestPath != "" && !strings.HasSuffix(requestPath, "/") {
			// relative assets need a trailing slash, but a replacement can turn this into a file
			target := r.URL.EscapedPath() + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			w.Header().Set("Cache-Control", "no-cache")
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		path = filepath.Join(path, "index.html")
		file, info, err = openRegular(path)
	}
	if err != nil {
		writeNotFoundPage(w)
		return
	}
	defer file.Close()
	w.Header().Set("Cache-Control", "public, no-cache")
	// Last-Modified can miss two versions written in the same second
	r.Header.Del("If-Modified-Since")
	contentType := contentTypeForPath(path)
	w.Header().Set("Content-Type", contentType)
	mediaType := baseMediaType(contentType)
	setArtifactContentPolicy(w, mediaType)
	compressible := info.Size() >= minGzipBytes && isCompressibleMediaType(mediaType)
	if compressible {
		w.Header().Add("Vary", "Accept-Encoding")
		if r.Method == http.MethodGet && r.Header.Get("Range") == "" && acceptsGzip(r.Header.Get("Accept-Encoding")) {
			serveGzipFile(w, r, file, formatETag(meta.version, info.Size(), info.ModTime().UnixNano(), true))
			return
		}
	}
	w.Header().Set("ETag", formatETag(meta.version, info.Size(), info.ModTime().UnixNano(), false))
	http.ServeContent(w, r, path, time.Time{}, file)
}

func formatETag(version int, size, modNano int64, gz bool) string {
	var buf [64]byte
	b := append(buf[:0], '"', 'v')
	b = strconv.AppendInt(b, int64(version), 10)
	b = append(b, '-')
	b = strconv.AppendInt(b, size, 16)
	b = append(b, '-')
	b = strconv.AppendInt(b, modNano, 16)
	if gz {
		b = append(b, '-', 'g', 'z')
	}
	b = append(b, '"')
	return string(b)
}

func contentTypeForPath(path string) string {
	ext := filepath.Ext(path)
	for i := 0; i < len(ext); i++ {
		if ext[i] >= 'A' && ext[i] <= 'Z' {
			ext = strings.ToLower(ext)
			break
		}
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

var errIsDirectory = errors.New("is a directory")

func openRegular(path string) (*os.File, os.FileInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	if info.IsDir() {
		file.Close()
		return nil, nil, errIsDirectory
	}
	return file, info, nil
}

func setArtifactCommonHeaders(w http.ResponseWriter) {
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	// a same-origin policy would block styles, images and fonts for the sandboxed
	// page's opaque origin. The unguessable URL still controls access (ADR-0002)
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.Header().Set("Permissions-Policy", "accelerometer=(), autoplay=(), camera=(), clipboard-read=(), clipboard-write=(), display-capture=(), encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), web-share=(), xr-spatial-tracking=()")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// browsers can execute scripts in XML as well as HTML and SVG, so sandbox by
// default. PDF, audio and video cannot run page script and need built-in
// viewers the sandbox breaks (ADR-0002)
func setArtifactContentPolicy(w http.ResponseWriter, mediaType string) {
	if mediaType == "application/pdf" || strings.HasPrefix(mediaType, "audio/") || strings.HasPrefix(mediaType, "video/") {
		return
	}
	w.Header().Set("Content-Security-Policy", artifactCSP)
}

const feedbackPageStyle = `
    :root { color-scheme:light; }
    * { box-sizing:border-box; }
    body { margin:0; min-height:100svh; display:grid; place-items:center; padding:2rem 0; background:#faf7f2; color:#201d19; font:1.125rem/1.6 system-ui,sans-serif; }
    main { width:min(34rem,calc(100% - 2rem)); }
    h1 { font-size:clamp(2rem,8vw,4rem); letter-spacing:-.035em; line-height:1.25; margin:0 0 1rem; text-wrap:balance; overflow-wrap:anywhere; }
    p { color:#6d655c; text-wrap:pretty; }
    .eyebrow { font-size:.85rem; color:#b84c20; }
    a { display:inline-flex; align-items:center; min-height:44px; padding:.5rem 0; color:#b84c20; text-underline-offset:.18em; }
    a:focus-visible { outline:3px solid #b84c20; outline-offset:4px; }
`

// tests renew the page between the expiry read and update
var expireHookForTest func()

func writeNotFoundPage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", artifactCSP)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNotFound)
	_, _ = w.Write([]byte(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Link not found | Seol</title>
  <style>` + feedbackPageStyle + `</style>
</head>
<body>
<main>
  <p class="eyebrow">Seol · temporary static hosting</p>
  <h1>This link could not be found</h1>
  <p>This page or file could not be found. Check that you copied the full link.</p>
  <p>Ask the person who shared it for the correct link, or ask the publisher to check that the file was included.</p>
  <a href="/">About Seol</a>
</main>
</body>
</html>`))
}

func writeGonePage(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", artifactCSP)
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusGone)
	_, _ = w.Write([]byte(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>Link unavailable | Seol</title>
  <style>` + feedbackPageStyle + `</style>
</head>
<body>
<main>
  <p class="eyebrow">Seol · temporary static hosting</p>
  <h1>This page is no longer available</h1>
  <p>Seol pages are temporary. This page has expired or been removed.</p>
  <p>Ask the person who shared this page for a new link.</p>
  <a href="/">About Seol</a>
</main>
</body>
</html>`))
}

func isExpired(value string) bool {
	expiry, err := time.Parse(time.RFC3339, value)
	return err == nil && !time.Now().UTC().Before(expiry)
}

// pin the served types so MIME-dependent policy is consistent even in
// the Alpine image, which ships without host MIME tables
func registerContentTypes() {
	for extension, contentType := range map[string]string{
		".css":         "text/css; charset=utf-8",
		".js":          "text/javascript; charset=utf-8",
		".mjs":         "text/javascript; charset=utf-8",
		".json":        "application/json",
		".map":         "application/json",
		".webmanifest": "application/manifest+json",
		".md":          "text/markdown; charset=utf-8",
		".txt":         "text/plain; charset=utf-8",
		".csv":         "text/csv; charset=utf-8",
		".woff":        "font/woff",
		".woff2":       "font/woff2",
		".ttf":         "font/ttf",
		".otf":         "font/otf",
		".ico":         "image/x-icon",
		".mp4":         "video/mp4",
		".webm":        "video/webm",
		".mp3":         "audio/mpeg",
		".wav":         "audio/wav",
		".ogg":         "audio/ogg",
	} {
		_ = mime.AddExtensionType(extension, contentType)
	}
}
