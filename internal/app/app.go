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
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/semyonfox/seol/assets"
	_ "modernc.org/sqlite"
)

var version = "dev"

const (
	defaultMaxUpload        = 10 << 20
	defaultMaxExtracted     = 50 << 20
	defaultMaxFiles         = 100
	defaultUploadsPerMinute = 5
	defaultMaxConcurrent    = 2
	defaultExpiry           = 24 * time.Hour
	defaultMaxExpiry        = 7 * 24 * time.Hour
	defaultCleanupInterval  = time.Minute
)

type Config struct {
	ListenAddr        string
	DataDir           string
	PublicBaseURL     string
	UploadToken       string
	MaxUpload         int64
	MaxExtracted      int64
	MaxFiles          int
	UploadsPerMinute  int
	MaxConcurrent     int
	TrustProxyHeaders bool
	DefaultExpiry     time.Duration
	MaxExpiry         time.Duration
	CleanupInterval   time.Duration
	TelemetryEnabled  bool
	TelemetryEndpoint string
}

func Version() string { return version }

func ConfigFromEnv() (Config, error) {
	c := Config{
		ListenAddr:        env("SEOL_LISTEN_ADDR", ":8080"),
		DataDir:           env("SEOL_DATA_DIR", "./data"),
		PublicBaseURL:     strings.TrimRight(env("SEOL_PUBLIC_BASE_URL", "http://localhost:8080"), "/"),
		UploadToken:       os.Getenv("SEOL_TOKEN"),
		CleanupInterval:   defaultCleanupInterval,
		TelemetryEndpoint: os.Getenv("SEOL_TELEMETRY_ENDPOINT"),
	}
	var err error
	if c.TelemetryEnabled, err = envBool("SEOL_TELEMETRY_ENABLED", false); err != nil {
		return Config{}, err
	}
	if c.MaxUpload, err = envInt64("SEOL_MAX_UPLOAD_BYTES", defaultMaxUpload); err != nil {
		return Config{}, err
	}
	if c.MaxExtracted, err = envInt64("SEOL_MAX_EXTRACTED_BYTES", defaultMaxExtracted); err != nil {
		return Config{}, err
	}
	maxFiles, err := envInt64("SEOL_MAX_FILES", defaultMaxFiles)
	if err != nil {
		return Config{}, err
	}
	uploadsPerMinute, err := envInt64("SEOL_UPLOADS_PER_MINUTE", defaultUploadsPerMinute)
	if err != nil {
		return Config{}, err
	}
	maxConcurrent, err := envInt64("SEOL_MAX_CONCURRENT_UPLOADS", defaultMaxConcurrent)
	if err != nil {
		return Config{}, err
	}
	c.MaxFiles = int(maxFiles)
	c.UploadsPerMinute = int(uploadsPerMinute)
	c.MaxConcurrent = int(maxConcurrent)
	if c.TrustProxyHeaders, err = envBool("SEOL_TRUST_PROXY_HEADERS", false); err != nil {
		return Config{}, err
	}
	if c.DefaultExpiry, err = parseExpiry(env("SEOL_DEFAULT_EXPIRY", formatExpiry(defaultExpiry))); err != nil {
		return Config{}, fmt.Errorf("SEOL_DEFAULT_EXPIRY: %w", err)
	}
	if c.MaxExpiry, err = parseExpiry(env("SEOL_MAX_EXPIRY", formatExpiry(defaultMaxExpiry))); err != nil {
		return Config{}, fmt.Errorf("SEOL_MAX_EXPIRY: %w", err)
	}
	if c.UploadToken == "" {
		return Config{}, errors.New("SEOL_TOKEN is required")
	}
	if len(c.UploadToken) < 32 {
		return Config{}, errors.New("SEOL_TOKEN must be at least 32 characters")
	}
	if err := validateConfig(c); err != nil {
		return Config{}, err
	}
	return c, nil
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func envInt64(name string, fallback int64) (int64, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%s: use an integer", name)
	}
	return parsed, nil
}

func envBool(name string, fallback bool) (bool, error) {
	value := os.Getenv(name)
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("%s: use true or false", name)
	}
	return parsed, nil
}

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
	servedPage, err := db.Prepare(`SELECT status, expires_at, content_version FROM pages WHERE id = ?`)
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("prepare page lookup: %w", err)
	}
	listActivePages, err := db.Prepare(`SELECT ` + pageColumns + ` FROM pages WHERE status = 'active' ORDER BY created_at DESC LIMIT ?`)
	if err != nil {
		_ = errors.Join(servedPage.Close(), db.Close())
		return nil, fmt.Errorf("prepare page list: %w", err)
	}
	expireDue, err := db.Prepare(`UPDATE pages SET status = 'expired' WHERE status = 'active' AND expires_at IS NOT NULL AND expires_at <= ?`)
	if err != nil {
		_ = errors.Join(listActivePages.Close(), servedPage.Close(), db.Close())
		return nil, fmt.Errorf("prepare expiry update: %w", err)
	}
	unreclaimed, err := db.Prepare(`SELECT id FROM pages WHERE status IN ('expired', 'deleted') AND files_removed = 0`)
	if err != nil {
		_ = errors.Join(expireDue.Close(), listActivePages.Close(), servedPage.Close(), db.Close())
		return nil, fmt.Errorf("prepare unreclaimed query: %w", err)
	}
	activeVersions, err := db.Prepare(`SELECT id, content_version FROM pages WHERE status = 'active'`)
	if err != nil {
		_ = errors.Join(unreclaimed.Close(), expireDue.Close(), listActivePages.Close(), servedPage.Close(), db.Close())
		return nil, fmt.Errorf("prepare active versions query: %w", err)
	}
	s := &Server{
		cfg:             cfg,
		db:              db,
		servedPage:      servedPage,
		listActivePages: listActivePages,
		expireDue:       expireDue,
		unreclaimed:     unreclaimed,
		activeVersions:  activeVersions,
		uploadLimiter:   newUploadRateLimiter(cfg.UploadsPerMinute, time.Minute),
		uploadSlots:     make(chan struct{}, cfg.MaxConcurrent),
		landing:         newStaticBody(landing),
		landingJS:       newStaticBody(assets.LandingJS),
		landingCSP:      landingCSP(cfg),
		uploadToken:     []byte(cfg.UploadToken),
		publisherID:     publisherID(cfg.UploadToken),
		pagesDir:        pagesDir,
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

func configWithDefaults(cfg Config) Config {
	if cfg.MaxUpload == 0 {
		cfg.MaxUpload = defaultMaxUpload
	}
	if cfg.MaxExtracted == 0 {
		cfg.MaxExtracted = defaultMaxExtracted
	}
	if cfg.MaxFiles == 0 {
		cfg.MaxFiles = defaultMaxFiles
	}
	if cfg.UploadsPerMinute == 0 {
		cfg.UploadsPerMinute = defaultUploadsPerMinute
	}
	if cfg.MaxConcurrent == 0 {
		cfg.MaxConcurrent = defaultMaxConcurrent
	}
	// preserve explicit unlimited expiry when defaulting an unset value
	if cfg.DefaultExpiry == 0 {
		cfg.DefaultExpiry = defaultExpiry
	}
	if cfg.MaxExpiry == 0 {
		cfg.MaxExpiry = defaultMaxExpiry
	}
	if cfg.CleanupInterval == 0 {
		cfg.CleanupInterval = defaultCleanupInterval
	}
	return cfg
}

func validateConfig(cfg Config) error {
	if err := validateTelemetryConfig(cfg); err != nil {
		return err
	}
	if cfg.UploadToken == "" {
		return errors.New("an upload token is required")
	}
	if cfg.MaxUpload <= 0 || cfg.MaxExtracted <= 0 || cfg.MaxFiles <= 0 || cfg.UploadsPerMinute <= 0 || cfg.MaxConcurrent <= 0 {
		return errors.New("upload limits must be positive")
	}
	if cfg.MaxExpiry != expiryUnlimited && cfg.MaxExpiry <= 0 {
		return errors.New("maximum expiry must be positive or never")
	}
	if cfg.DefaultExpiry == expiryUnlimited {
		if cfg.MaxExpiry != expiryUnlimited {
			return errors.New("default expiry of never requires a maximum expiry of never")
		}
		return nil
	}
	if cfg.DefaultExpiry <= 0 {
		return errors.New("default expiry must be positive or never")
	}
	if cfg.MaxExpiry != expiryUnlimited && cfg.DefaultExpiry > cfg.MaxExpiry {
		return errors.New("default expiry must not exceed maximum expiry")
	}
	return nil
}

func (s *Server) Close() error {
	return errors.Join(
		s.activeVersions.Close(),
		s.unreclaimed.Close(),
		s.expireDue.Close(),
		s.listActivePages.Close(),
		s.servedPage.Close(),
		s.db.Close(),
	)
}

// drain handlers before the caller can close their database
func (s *Server) Serve(ctx context.Context) error {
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
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			writeError(w, http.StatusUnauthorized, "UNAUTHORIZED", "A valid bearer token is required.")
			return
		}
		got := strings.TrimPrefix(auth, "Bearer ")
		if len(got) != len(s.uploadToken) || subtle.ConstantTimeCompare([]byte(got), s.uploadToken) != 1 {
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

type responseWriter struct {
	http.ResponseWriter
	status int
}

func (w *responseWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// preserve the underlying sendfile path for http.ServeContent
func (w *responseWriter) ReadFrom(src io.Reader) (int64, error) {
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	buf := copyBuffers.Get().(*[32 << 10]byte)
	n, err := io.CopyBuffer(struct{ io.Writer }{w.ResponseWriter}, src, buf[:])
	copyBuffers.Put(buf)
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying connection.
func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &responseWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, r)
		slog.Info("request", "method", r.Method, "path", redactPagePath(r.URL.Path), "status", rw.status, "duration_ms", time.Since(start).Milliseconds())
	})
}

const redactedID = "[id]"

// page IDs grant access, so log the route with its ID replaced
func redactPagePath(path string) string {
	if !strings.Contains(path, "/p/") && !strings.Contains(path, "/pages/") {
		return path
	}
	var out strings.Builder
	prev := ""
	start := 0
	for start <= len(path) {
		end := strings.IndexByte(path[start:], '/')
		if end < 0 {
			end = len(path)
		} else {
			end += start
		}
		seg := path[start:end]
		if (prev == "p" || prev == "pages") && validID(seg) {
			if out.Len() == 0 {
				out.Grow(len(path))
				out.WriteString(path[:start])
			}
			out.WriteString(redactedID)
		} else if out.Len() > 0 {
			out.WriteString(seg)
		}
		if end < len(path) && out.Len() > 0 {
			out.WriteByte('/')
		}
		prev = seg
		start = end + 1
	}
	if out.Len() == 0 {
		return path
	}
	return out.String()
}

// filesystem errors can contain the complete page path
func redactError(err error, id string) string {
	return strings.ReplaceAll(err.Error(), id, redactedID)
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
