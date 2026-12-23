package app

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/semyonfox/seol/assets"
	_ "modernc.org/sqlite"
)

var version = "dev"

func Version() string { return version }

type Server struct {
	cfg             Config
	db              *sql.DB
	servedPage      *sql.Stmt
	listActivePages *sql.Stmt
	expireDue       *sql.Stmt
	unreclaimed     *sql.Stmt
	activeVersions  *sql.Stmt
	pageCache       pageMetaCache
	httpServer      *http.Server
	uploadLimiter   *uploadRateLimiter
	uploadSlots     chan struct{}
	landing         staticBody
	landingJS       staticBody
	landingCSP      string
	uploadToken     []byte
	publisherID     string
	pagesDir        string
	// hold across row and directory changes so replacement, deletion, expiry and
	// cleanup see both changes together (ADR-0001)
	contentMu sync.Mutex
}

func New(cfg Config) (*Server, error) {
	cfg = configWithDefaults(cfg)
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	pagesDir := filepath.Join(cfg.DataDir, "pages")
	if err := os.MkdirAll(pagesDir, 0o750); err != nil {
		return nil, fmt.Errorf("create data directory: %w", err)
	}
	landing, err := renderLandingPage(cfg)
	if err != nil {
		return nil, err
	}
	registerContentTypes()
	db, err := openDatabase(filepath.Join(cfg.DataDir, "seol.db"))
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:           cfg,
		db:            db,
		uploadLimiter: newUploadRateLimiter(cfg.UploadsPerMinute, time.Minute),
		uploadSlots:   make(chan struct{}, cfg.MaxConcurrent),
		landing:       newStaticBody(landing),
		landingJS:     newStaticBody(assets.LandingJS),
		landingCSP:    landingCSP(cfg),
		uploadToken:   []byte(cfg.UploadToken),
		publisherID:   publisherID(cfg.UploadToken),
		pagesDir:      pagesDir,
	}
	for _, prepared := range []struct {
		statement   **sql.Stmt
		name, query string
	}{
		{&s.servedPage, "page lookup", `SELECT status, expires_at, content_version FROM pages WHERE id = ?`},
		{&s.listActivePages, "page list", `SELECT ` + pageColumns + ` FROM pages WHERE status = 'active' ORDER BY created_at DESC LIMIT ?`},
		{&s.expireDue, "expiry update", `UPDATE pages SET status = 'expired' WHERE status = 'active' AND expires_at IS NOT NULL AND expires_at <= ?`},
		{&s.unreclaimed, "unreclaimed query", `SELECT id FROM pages WHERE status IN ('expired', 'deleted') AND files_removed = 0`},
		{&s.activeVersions, "active versions query", `SELECT id, content_version FROM pages WHERE status = 'active'`},
	} {
		if *prepared.statement, err = db.Prepare(prepared.query); err != nil {
			db.Close()
			return nil, fmt.Errorf("prepare %s: %w", prepared.name, err)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.landingPage)
	mux.HandleFunc("GET /landing.js", s.landingScript)
	mux.HandleFunc("GET /logo.svg", serveBrandAsset("image/svg+xml", assets.LogoSVG))
	mux.HandleFunc("GET /favicon.svg", serveBrandAsset("image/svg+xml", assets.IconSVG))
	mux.HandleFunc("GET /favicon.ico", serveBrandAsset("image/x-icon", assets.FaviconICO))
	mux.HandleFunc("GET /health", s.health)
	mux.HandleFunc("POST /api/v1/pages", s.auth(s.limitUploadConcurrency(s.limitUploads(s.createPage))))
	mux.HandleFunc("GET /api/v1/pages", s.auth(s.listPages))
	mux.HandleFunc("GET /api/v1/stats", s.auth(s.getStats))
	mux.HandleFunc("GET /api/v1/pages/{id}", s.auth(s.getPage))
	mux.HandleFunc("PUT /api/v1/pages/{id}/content", s.auth(s.limitUploadConcurrency(s.limitUploads(s.replacePage))))
	mux.HandleFunc("PATCH /api/v1/pages/{id}", s.auth(s.updatePage))
	mux.HandleFunc("DELETE /api/v1/pages/{id}", s.auth(s.deletePage))
	mux.HandleFunc("GET /p/{id}/{path...}", s.servePage)
	s.httpServer = &http.Server{
		Addr: cfg.ListenAddr, Handler: securityHeaders(logging(mux)),
		ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 2 * time.Minute, IdleTimeout: 2 * time.Minute,
		MaxHeaderBytes: 1 << 20,
	}
	return s, nil
}

// closing the database also closes its prepared statements
func (s *Server) Close() error { return s.db.Close() }

// drain handlers before the caller can close their database
func (s *Server) Serve(ctx context.Context) error {
	log.SetOutput(redactingWriter{log.Writer()})
	go s.cleanupLoop(ctx)
	shutdown := make(chan error, 1)
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		shutdown <- s.httpServer.Shutdown(shutdownCtx)
	}()
	err := s.httpServer.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return <-shutdown
	}
	return err
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok || subtle.ConstantTimeCompare([]byte(got), s.uploadToken) != 1 {
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "A valid bearer token is required.")
			return
		}
		next(w, r)
	}
}

func publisherID(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:12])
}

func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	if err := s.db.PingContext(r.Context()); err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "error", "database": "error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "database": "ok", "version": version})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"code": code, "message": message}})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		w.Header().Set("X-Robots-Tag", "noindex, nofollow, noarchive")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}
