package app

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLandingPage(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.example.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	recorder := httptest.NewRecorder()
	s.httpServer.Handler.ServeHTTP(recorder, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if got := recorder.Header().Get("X-Robots-Tag"); got != "" {
		t.Fatalf("landing page must be indexable, got X-Robots-Tag %q", got)
	}
	head := httptest.NewRecorder()
	s.httpServer.Handler.ServeHTTP(head, httptest.NewRequestWithContext(context.Background(), http.MethodHead, "/", nil))
	if head.Code != http.StatusOK || head.Header().Get("X-Robots-Tag") != "" {
		t.Fatalf("landing HEAD status=%d headers=%v", head.Code, head.Header())
	}
	body := recorder.Body.String()
	for _, want := range []string{"Give this to your agent", "seol publish --quiet DIRECTORY", "https://pages.example.test", "download/seol_linux_x64", "Contained inline JavaScript"} {
		if !bytes.Contains([]byte(body), []byte(want)) {
			t.Fatalf("landing page missing %q", want)
		}
	}
}

func TestTemporaryPublicDefaults(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.example.test", UploadToken: "admin-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	if s.cfg.DefaultExpiry != 24*time.Hour || s.cfg.MaxExpiry != 7*24*time.Hour {
		t.Fatalf("expiry defaults = %s / %s", s.cfg.DefaultExpiry, s.cfg.MaxExpiry)
	}
	if s.cfg.MaxUpload != 10<<20 || s.cfg.MaxExtracted != 50<<20 || s.cfg.MaxFiles != 100 || s.cfg.UploadsPerMinute != 5 {
		t.Fatalf("upload defaults = %d / %d / %d / %d", s.cfg.MaxUpload, s.cfg.MaxExtracted, s.cfg.MaxFiles, s.cfg.UploadsPerMinute)
	}
}

func TestRejectsIncompatibleExpiryConfiguration(t *testing.T) {
	_, err := New(Config{
		DataDir:       t.TempDir(),
		PublicBaseURL: "https://pages.test",
		UploadToken:   "admin-token",
		DefaultExpiry: 8 * 24 * time.Hour,
		MaxExpiry:     7 * 24 * time.Hour,
	})
	if err == nil || !strings.Contains(err.Error(), "default expiry") {
		t.Fatalf("error = %v", err)
	}
}

func TestNewRejectsInvalidUploadLimits(t *testing.T) {
	_, err := New(Config{
		DataDir:       t.TempDir(),
		PublicBaseURL: "https://pages.test",
		UploadToken:   "test-token",
		MaxConcurrent: -1,
	})
	if err == nil || !strings.Contains(err.Error(), "upload limits") {
		t.Fatalf("error = %v", err)
	}
}

func TestConfigFromEnvRejectsInvalidUploadLimits(t *testing.T) {
	t.Setenv("SEOL_TOKEN", strings.Repeat("a", 32))
	t.Setenv("SEOL_MAX_CONCURRENT_UPLOADS", "-1")
	_, err := ConfigFromEnv()
	if err == nil || !strings.Contains(err.Error(), "upload limits") {
		t.Fatalf("error = %v", err)
	}
}

func TestConfigFromEnvRejectsMalformedUploadLimits(t *testing.T) {
	t.Setenv("SEOL_TOKEN", strings.Repeat("a", 32))
	t.Setenv("SEOL_MAX_UPLOAD_BYTES", "ten-megabytes")
	_, err := ConfigFromEnv()
	if err == nil || !strings.Contains(err.Error(), "SEOL_MAX_UPLOAD_BYTES") {
		t.Fatalf("error = %v", err)
	}
}

func TestOpenDatabaseMigratesLegacyPagesSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seol.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`CREATE TABLE pages (id TEXT PRIMARY KEY, created_at TEXT NOT NULL, size_bytes INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := openDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, column := range []string{"title", "status", "updated_at", "expires_at", "file_count", "content_version", "ttl_seconds", "files_removed"} {
		var name string
		if err := db.QueryRow(`SELECT name FROM pragma_table_info('pages') WHERE name = ?`, column).Scan(&name); err != nil {
			t.Fatalf("column %q: %v", column, err)
		}
	}
}

func TestCleanupRetriesDeletedPageFileRemoval(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>hello</h1>"), "")
	if _, err := s.db.Exec(`UPDATE pages SET status = 'deleted' WHERE id = ?`, p.ID); err != nil {
		t.Fatal(err)
	}

	s.cleanupExpired()
	if _, err := os.Stat(filepath.Join(s.cfg.DataDir, "pages", p.ID)); !os.IsNotExist(err) {
		t.Fatalf("deleted page files remain: %v", err)
	}
}

func TestUploadRateLimitUsesTrustedCloudflareIP(t *testing.T) {
	s, err := New(Config{
		DataDir:           t.TempDir(),
		PublicBaseURL:     "https://pages.test",
		UploadToken:       "admin-token",
		MaxUpload:         1 << 20,
		UploadsPerMinute:  2,
		TrustProxyHeaders: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	upload := func(ip string) *http.Response {
		t.Helper()
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		part, _ := writer.CreateFormFile("file", "page.html")
		_, _ = part.Write([]byte("<h1>hello</h1>"))
		_ = writer.Close()
		req, _ := http.NewRequest(http.MethodPost, web.URL+"/api/v1/pages", &body)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		req.Header.Set("CF-Connecting-IP", ip)
		req.Header.Set("Authorization", "Bearer admin-token")
		resp, requestErr := http.DefaultClient.Do(req)
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		return resp
	}

	for i := 0; i < 2; i++ {
		resp := upload("203.0.113.10")
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("upload %d status = %d", i+1, resp.StatusCode)
		}
		resp.Body.Close()
	}
	resp := upload("203.0.113.10")
	if resp.StatusCode != http.StatusTooManyRequests || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("limited status=%d headers=%v", resp.StatusCode, resp.Header)
	}
	resp.Body.Close()

	resp = upload("203.0.113.11")
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("other client status = %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestUploadServeListDelete(t *testing.T) {
	s, err := New(Config{
		ListenAddr:    ":0",
		DataDir:       t.TempDir(),
		PublicBaseURL: "https://pages.example.test",
		UploadToken:   "test-token",
		MaxUpload:     1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, _ := writer.CreateFormFile("file", "report.html")
	_, _ = part.Write([]byte("<!doctype html><title>Hello</title><h1>Seol works</h1>"))
	_ = writer.Close()

	req, _ := http.NewRequest(http.MethodPost, web.URL+"/api/v1/pages", &body)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload status = %d", resp.StatusCode)
	}
	var created page
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if created.ID == "" || created.URL != "https://pages.example.test/p/"+created.ID+"/" {
		t.Fatalf("unexpected upload response: %+v", created)
	}
	resp, err = http.Get(web.URL + "/p/" + created.ID + "/")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("X-Robots-Tag") != "noindex, nofollow, noarchive" {
		t.Fatalf("serve response status=%d headers=%v", resp.StatusCode, resp.Header)
	}
	csp := resp.Header.Get("Content-Security-Policy")
	for _, directive := range []string{"sandbox allow-scripts", "script-src 'unsafe-inline'", "connect-src 'none'", "form-action 'none'", "worker-src 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, directive) {
			t.Fatalf("artifact CSP missing %q: %q", directive, csp)
		}
	}
	// Inline script may run, but only in an opaque origin with no same-origin
	// access, no external code, and no network.
	for _, forbidden := range []string{"allow-same-origin", "allow-forms", "script-src 'self'"} {
		if strings.Contains(csp, forbidden) {
			t.Fatalf("artifact CSP must not contain %q: %q", forbidden, csp)
		}
	}
	resp.Body.Close()

	req, _ = http.NewRequest(http.MethodDelete, web.URL+"/api/v1/pages/"+created.ID, nil)
	req.Header.Set("Authorization", "Bearer test-token")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete status = %d", resp.StatusCode)
	}
	resp.Body.Close()

	resp, _ = http.Get(web.URL + "/p/" + created.ID + "/")
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("deleted page status = %d", resp.StatusCode)
	}
	resp.Body.Close()
}

func TestStats(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", MaxUpload: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	_ = uploadTestFile(t, web.URL, "page.html", []byte("hello"), "1h")
	req, _ := http.NewRequest(http.MethodGet, web.URL+"/api/v1/stats", nil)
	req.Header.Set("Authorization", "Bearer test-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var result stats
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatal(err)
	}
	if result.ActivePages != 1 || result.StoredBytes != 5 || result.StoredFiles != 1 || result.NearestExpiry == nil {
		t.Fatalf("unexpected stats: %+v", result)
	}
	if got := formatStats(result); !strings.Contains(got, "Active pages:   1") || !strings.Contains(got, "Stored content: 5 B across 1 files") {
		t.Fatalf("unexpected text stats: %q", got)
	}
}

func TestZIPAssetsReplacementCachingAndExpiry(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", MaxUpload: 1 << 20, MaxExtracted: 2 << 20, MaxFiles: 10, DefaultExpiry: time.Hour, MaxExpiry: 24 * time.Hour, CleanupInterval: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	archive := zipBytes(t, map[string]string{"index.html": "<link rel=stylesheet href=assets/site.css><h1>v1</h1>", "assets/site.css": "body{color:blue}"})
	created := uploadTestFile(t, web.URL, "site.zip", archive, "1h")
	if created.TTLSeconds != 3600 {
		t.Fatalf("ttl = %d", created.TTLSeconds)
	}
	resp, err := http.Get(web.URL + "/p/" + created.ID + "/assets/site.css")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "body{color:blue}" {
		t.Fatalf("asset=%q", body)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag")
	}
	req, _ := http.NewRequest(http.MethodGet, web.URL+"/p/"+created.ID+"/assets/site.css", nil)
	req.Header.Set("If-None-Match", etag)
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional status=%d", resp.StatusCode)
	}
	resp.Body.Close()

	replacement := zipBytes(t, map[string]string{"index.html": "<h1>v2</h1>", "assets/site.css": "body{color:red}"})
	var upload bytes.Buffer
	writer := multipart.NewWriter(&upload)
	part, _ := writer.CreateFormFile("file", "site.zip")
	_, _ = part.Write(replacement)
	_ = writer.Close()
	req, _ = http.NewRequest(http.MethodPut, web.URL+"/api/v1/pages/"+created.ID+"/content", &upload)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("replace=%d %s", resp.StatusCode, data)
	}
	var replaced page
	if err := json.NewDecoder(resp.Body).Decode(&replaced); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if replaced.ExpiresAt == nil {
		t.Fatal("replacement has no expiry")
	}
	expires, parseErr := time.Parse(time.RFC3339, *replaced.ExpiresAt)
	if parseErr != nil || time.Until(expires) < 59*time.Minute {
		t.Fatalf("replacement did not refresh expiry: %v", replaced.ExpiresAt)
	}
	resp, _ = http.Get(web.URL + "/p/" + created.ID + "/assets/site.css")
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "body{color:red}" || resp.Header.Get("ETag") == etag {
		t.Fatal("replacement not visible or ETag unchanged")
	}
}

func TestArtifactPolicyFollowsContentType(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", MaxUpload: 1 << 20, MaxExtracted: 2 << 20, MaxFiles: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	archive := zipBytes(t, map[string]string{
		"index.html":  `<a href="plan.pdf">Read the plan</a>`,
		"plan.pdf":    "%PDF-1.4\n%%EOF",
		"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
		"feed.xml":    `<html xmlns="http://www.w3.org/1999/xhtml"><script>alert(1)</script></html>`,
		"data.bin":    "raw",
		"clip.wav":    "RIFF",
	})
	created := uploadTestFile(t, web.URL, "site.zip", archive, "")

	// browsers run script in XML documents too, so only types opened in a
	// built-in viewer go without the policy, which would break that viewer.
	for _, test := range []struct {
		path          string
		contentType   string
		expectsPolicy bool
	}{
		{"plan.pdf", "application/pdf", false},
		{"diagram.svg", "image/svg+xml", true},
		{"feed.xml", "text/xml", true},
		{"data.bin", "application/octet-stream", true},
		{"clip.wav", "audio/", false},
	} {
		t.Run(test.path, func(t *testing.T) {
			resp, err := http.Get(web.URL + "/p/" + created.ID + "/" + test.path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status = %d", resp.StatusCode)
			}
			if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, test.contentType) {
				t.Fatalf("content type = %q, want prefix %q", got, test.contentType)
			}
			if got := resp.Header.Get("Content-Security-Policy"); (got != "") != test.expectsPolicy {
				t.Fatalf("content policy = %q, expects policy = %t", got, test.expectsPolicy)
			}
		})
	}
}

func TestServiceWorkerScriptsAreRefused(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	created := uploadTestFile(t, web.URL, "site.zip", zipBytes(t, map[string]string{"index.html": "ok", "sw.js": "self.onfetch=()=>{}"}), "")

	req, _ := http.NewRequest(http.MethodGet, web.URL+"/p/"+created.ID+"/sw.js", nil)
	req.Header.Set("Service-Worker", "script")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("service worker script status = %d, want 403", resp.StatusCode)
	}
}

func TestConcurrentReplacesAllSucceed(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", UploadsPerMinute: 100, MaxConcurrent: 8})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	created := uploadTestFile(t, web.URL, "page.html", []byte("<h1>v1</h1>"), "")

	// a version directory left by a crash between rename and update must not
	// block the page.
	if err := os.MkdirAll(s.versionPath(created.ID, 2), 0o750); err != nil {
		t.Fatal(err)
	}
	statuses := make(chan int, 6)
	for i := 0; i < cap(statuses); i++ {
		go func() {
			resp := rawReplace(t, web.URL, created.ID, []byte("<h1>next</h1>"))
			resp.Body.Close()
			statuses <- resp.StatusCode
		}()
	}
	for i := 0; i < cap(statuses); i++ {
		if status := <-statuses; status != http.StatusOK {
			t.Fatalf("concurrent replace status = %d, want 200", status)
		}
	}
	p, err := s.getPageRecord(created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if p.ContentVersion != 1+cap(statuses) {
		t.Fatalf("content version = %d, want %d", p.ContentVersion, 1+cap(statuses))
	}
}

func TestRejectsUnsafeZIP(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://test", UploadToken: "test-token", MaxUpload: 1 << 20, MaxExtracted: 1 << 20, MaxFiles: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	archive := zipBytes(t, map[string]string{"index.html": "ok", "../escape.txt": "bad"})
	resp := rawUpload(t, web.URL, "unsafe.zip", archive, "")
	if resp.StatusCode != http.StatusBadRequest {
		data, _ := io.ReadAll(resp.Body)
		t.Fatalf("status=%d body=%s", resp.StatusCode, data)
	}
	resp.Body.Close()
}

func TestRejectsActiveHTML(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://test", UploadToken: "test-token", MaxUpload: 1 << 20, MaxExtracted: 1 << 20, MaxFiles: 10, UploadsPerMinute: 100})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	tests := map[string]string{
		"external script": `<script src="https://example.com/x.js"></script>`,
		"javascript":      `<a href=" javascript:alert(1)">click</a>`,
		"form action":     `<a formaction="/submit">go</a>`,
		"form":            `<form action="/submit"><input name="secret"></form>`,
		"meta refresh":    `<meta http-equiv="refresh" content="0;url=https://example.com">`,
		"iframe":          `<iframe src="https://example.com"></iframe>`,
		// the policy relies on the tokenizer to lowercase names and unescape
		// values, so a check against raw markup would miss these.
		"uppercase iframe":       `<IFRAME SRC="https://example.com"></IFRAME>`,
		"uppercase meta refresh": `<META HTTP-EQUIV="Refresh" CONTENT="0">`,
		"escaped javascript":     `<a HREF="&#106;ava&#x53;cript:alert(1)">click</a>`,
	}
	for name, document := range tests {
		t.Run(name, func(t *testing.T) {
			resp := rawUpload(t, web.URL, "page.html", []byte(document), "")
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status=%d body=%s", resp.StatusCode, body)
			}
			var result struct {
				Error struct {
					Code string `json:"code"`
				} `json:"error"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
				t.Fatal(err)
			}
			if result.Error.Code != "ACTIVE_HTML" {
				t.Fatalf("code=%q", result.Error.Code)
			}
		})
	}
}

func TestRejectsActiveHTMLAnywhereInZIP(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://test", UploadToken: "test-token", MaxUpload: 1 << 20, MaxExtracted: 1 << 20, MaxFiles: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	archive := zipBytes(t, map[string]string{
		"index.html":         `<h1>Passive index</h1>`,
		"details/report.htm": `<iframe src="https://example.com"></iframe>`,
	})
	resp := rawUpload(t, web.URL, "site.zip", archive, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}

func TestExpiredPageReturnsGone(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://test", UploadToken: "test-token", MaxUpload: 1 << 20, MaxExtracted: 1 << 20, MaxFiles: 10, DefaultExpiry: time.Hour, MaxExpiry: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	p := uploadTestFile(t, web.URL, "page.html", []byte("hello"), "1ms")
	deadline := time.Now().Add(time.Second)
	var resp *http.Response
	for {
		resp, _ = http.Get(web.URL + "/p/" + p.ID + "/")
		if resp.StatusCode == http.StatusGone || time.Now().After(deadline) {
			break
		}
		resp.Body.Close()
		time.Sleep(time.Millisecond)
	}
	if resp.StatusCode != http.StatusGone {
		resp.Body.Close()
		t.Fatalf("status=%d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("content type = %q", resp.Header.Get("Content-Type"))
	}
	resp.Body.Close()
}

func TestRejectsExpiryBeyondPublicMaximum(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	for _, expiry := range []string{"8d", "never"} {
		resp := rawUpload(t, web.URL, "page.html", []byte("hello"), expiry)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("expiry %q status=%d", expiry, resp.StatusCode)
		}
		resp.Body.Close()
	}
}

func zipBytes(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var body bytes.Buffer
	writer := zip.NewWriter(&body)
	for name, content := range files {
		part, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte(content))
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func rawUpload(t *testing.T, server, name string, data []byte, expires string) *http.Response {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, _ := writer.CreateFormFile("file", name)
	_, _ = part.Write(data)
	if expires != "" {
		_ = writer.WriteField("expires_in", expires)
	}
	_ = writer.Close()
	req, _ := http.NewRequest(http.MethodPost, server+"/api/v1/pages", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer test-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func uploadTestFile(t *testing.T, server, name string, data []byte, expires string) page {
	t.Helper()
	resp := rawUpload(t, server, name, data, expires)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("upload=%d %s", resp.StatusCode, body)
	}
	var p page
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestManagementRequiresAuthentication(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://example.test", UploadToken: "secret", MaxUpload: 1024})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/pages", nil)
	recorder := httptest.NewRecorder()
	s.httpServer.Handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}
}

func TestPublishingRequiresAuthentication(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://example.test", UploadToken: "secret", MaxUpload: 1024})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/pages", nil)
	recorder := httptest.NewRecorder()
	s.httpServer.Handler.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}
}

func TestMutationsReturnInternalWhenDatabaseIsUnavailable(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://example.test", UploadToken: "secret", MaxUpload: 1024})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	for _, request := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPut, "/api/v1/pages/page/content", ""},
		{http.MethodPatch, "/api/v1/pages/page", `{"expires_in":"1d"}`},
	} {
		t.Run(request.method, func(t *testing.T) {
			req := httptest.NewRequest(request.method, request.path, strings.NewReader(request.body))
			req.Header.Set("Authorization", "Bearer secret")
			recorder := httptest.NewRecorder()
			s.httpServer.Handler.ServeHTTP(recorder, req)
			if recorder.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d", recorder.Code)
			}
		})
	}
}

func TestExtractsAndUpdatesTitleAndExpiry(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://example.test", UploadToken: "test-token", DefaultExpiry: time.Hour, MaxExpiry: 7 * 24 * time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	p := uploadTestFile(t, web.URL, "report.html", []byte("<!doctype html><title>  Useful &amp; Small  </title>"), "1h")
	if p.Title != "Useful & Small" {
		t.Fatalf("title = %q", p.Title)
	}
	payload := strings.NewReader(`{"expires_in":"3d"}`)
	req, _ := http.NewRequest(http.MethodPatch, web.URL+"/api/v1/pages/"+p.ID, payload)
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("patch=%d %s", resp.StatusCode, body)
	}
	var updated page
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		t.Fatal(err)
	}
	if updated.TTLSeconds != int64((3*24*time.Hour)/time.Second) {
		t.Fatalf("ttl = %d", updated.TTLSeconds)
	}
}

func TestExpiryCanBeSetToNeverWhenAllowed(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://example.test", UploadToken: "test-token", MaxExpiry: expiryUnlimited})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	created := uploadTestFile(t, web.URL, "page.html", []byte("<h1>x</h1>"), "")

	req, _ := http.NewRequest(http.MethodPatch, web.URL+"/api/v1/pages/"+created.ID, strings.NewReader(`{"expires_in":"never"}`))
	req.Header.Set("Authorization", "Bearer test-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var updated page
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || updated.ExpiresAt != nil || updated.TTLSeconds != -1 {
		t.Fatalf("status = %d, page = %+v", resp.StatusCode, updated)
	}
}

func TestConfigDefaultExpiryIsOneDay(t *testing.T) {
	t.Setenv("SEOL_TOKEN", strings.Repeat("a", 32))
	t.Setenv("SEOL_DEFAULT_EXPIRY", "")
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultExpiry != 24*time.Hour {
		t.Fatalf("default expiry = %s", cfg.DefaultExpiry)
	}
}

func TestAllowsContainedPageInteractions(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "http://test", UploadToken: "test-token", MaxUpload: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	document := []byte(`<h1 id="result">Ready</h1>
		<button onclick="document.querySelector('#result').textContent='Done'">Run</button>
		<select onchange="document.querySelector('#result').textContent=this.value"><option>One</option></select>
		<input type="checkbox" onchange="document.body.dataset.checked=this.checked">
		<input type="range" oninput="document.body.dataset.value=this.value">
		<script>document.body.dataset.loaded = "yes"</script>`)
	resp := rawUpload(t, web.URL, "page.html", document, "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
}

func TestPDFUsesBrowserViewerAndMissingAssetExplainsFailure(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", MaxUpload: 1 << 20, MaxExtracted: 2 << 20, MaxFiles: 10})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	archive := zipBytes(t, map[string]string{
		"index.html":  `<a href="plan.pdf">Read the plan</a>`,
		"plan.pdf":    "%PDF-1.4\n%%EOF",
		"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg"></svg>`,
	})
	created := uploadTestFile(t, web.URL, "site.zip", archive, "")

	resp, err := http.Get(web.URL + "/p/" + created.ID + "/plan.pdf")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PDF status=%d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "application/pdf" {
		t.Fatalf("PDF content type=%q", got)
	}
	if got := resp.Header.Get("Content-Security-Policy"); got != "" {
		t.Fatalf("PDF must not inherit the HTML sandbox CSP: %q", got)
	}
	resp.Body.Close()

	resp, err = http.Get(web.URL + "/p/" + created.ID + "/diagram.svg")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("SVG status=%d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); got != "image/svg+xml" {
		t.Fatalf("SVG content type=%q", got)
	}
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "sandbox allow-scripts") {
		t.Fatalf("SVG must retain artifact CSP: %q", resp.Header.Get("Content-Security-Policy"))
	}
	resp.Body.Close()

	resp, err = http.Get(web.URL + "/p/" + created.ID + "/missing.pdf")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing asset status=%d", resp.StatusCode)
	}
	if got := resp.Header.Get("Content-Type"); !strings.Contains(got, "text/html") {
		t.Fatalf("missing asset content type=%q", got)
	}
	if !bytes.Contains(body, []byte("This page or file could not be found")) {
		t.Fatalf("missing asset response=%q", body)
	}
}

func newBenchServer(b *testing.B) *Server {
	b.Helper()
	s, err := New(Config{DataDir: b.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", UploadsPerMinute: 1 << 30})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	// the request log would interleave with benchmark output and time stderr.
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.DiscardHandler))
	b.Cleanup(func() { slog.SetDefault(logger) })
	return s
}

func benchUpload(b *testing.B, s *Server, body []byte, contentType string) *httptest.ResponseRecorder {
	b.Helper()
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/api/v1/pages", bytes.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer test-token")
	recorder := httptest.NewRecorder()
	s.httpServer.Handler.ServeHTTP(recorder, req)
	return recorder
}

func benchMultipart(b *testing.B, name string, data []byte) ([]byte, string) {
	b.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		b.Fatal(err)
	}
	_, _ = part.Write(data)
	if err := writer.Close(); err != nil {
		b.Fatal(err)
	}
	return body.Bytes(), writer.FormDataContentType()
}

// benchSite is a typical report: an index, a stylesheet, a script and some
// images, with enough markup for the HTML policy check to do real work.
func benchSite(b *testing.B) []byte {
	b.Helper()
	var buf bytes.Buffer
	writer := zip.NewWriter(&buf)
	add := func(name string, data []byte) {
		part, err := writer.Create(name)
		if err != nil {
			b.Fatal(err)
		}
		_, _ = part.Write(data)
	}
	row := `<tr><td class="name"><a href="details.html#row">Item</a></td><td data-value="42">42</td><td><span title="note">ok</span></td></tr>` + "\n"
	add("index.html", []byte(`<!doctype html><html><head><title>Bench report</title><link rel="stylesheet" href="app.css"></head><body><table>`+strings.Repeat(row, 4000)+`</table><script>document.title</script></body></html>`))
	add("app.css", bytes.Repeat([]byte("body { margin: 0 }\n"), 2000))
	for i := range 20 {
		add(filepath.Join("img", strings.Repeat("a", i+1)+".png"), bytes.Repeat([]byte{byte(i)}, 64<<10))
	}
	if err := writer.Close(); err != nil {
		b.Fatal(err)
	}
	return buf.Bytes()
}

func BenchmarkUploadZIP(b *testing.B) {
	s := newBenchServer(b)
	body, contentType := benchMultipart(b, "site.zip", benchSite(b))
	b.SetBytes(int64(len(body)))
	b.ReportAllocs()
	for b.Loop() {
		if recorder := benchUpload(b, s, body, contentType); recorder.Code != http.StatusCreated {
			b.Fatalf("upload = %d %s", recorder.Code, recorder.Body)
		}
	}
}

// discardWriter keeps the response body out of the serving benchmarks, which
// would otherwise mostly measure httptest.ResponseRecorder growing its buffer.
type discardWriter struct {
	header http.Header
	status int
}

func (w *discardWriter) Header() http.Header { return w.header }

func (w *discardWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return len(data), nil
}

func (w *discardWriter) WriteHeader(status int) { w.status = status }

// ReadFrom stands in for the connection's sendfile path, which copies a file
// without a user-space buffer.
func (w *discardWriter) ReadFrom(src io.Reader) (int64, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return io.Copy(io.Discard, src)
}

func BenchmarkServePage(b *testing.B) {
	s := newBenchServer(b)
	body, contentType := benchMultipart(b, "site.zip", benchSite(b))
	recorder := benchUpload(b, s, body, contentType)
	var p page
	if err := json.NewDecoder(recorder.Body).Decode(&p); err != nil {
		b.Fatal(err)
	}
	for _, bench := range []struct{ name, path, etag string }{
		{"index", "/p/" + p.ID + "/", ""},
		{"asset", "/p/" + p.ID + "/img/aaaa.png", ""},
	} {
		b.Run(bench.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				w := &discardWriter{header: make(http.Header)}
				s.httpServer.Handler.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, bench.path, nil))
				if w.status != http.StatusOK {
					b.Fatalf("status = %d", w.status)
				}
			}
		})
		b.Run(bench.name+"-not-modified", func(b *testing.B) {
			first := httptest.NewRecorder()
			s.httpServer.Handler.ServeHTTP(first, httptest.NewRequestWithContext(context.Background(), http.MethodGet, bench.path, nil))
			etag := first.Header().Get("ETag")
			b.ReportAllocs()
			for b.Loop() {
				w := &discardWriter{header: make(http.Header)}
				req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, bench.path, nil)
				req.Header.Set("If-None-Match", etag)
				s.httpServer.Handler.ServeHTTP(w, req)
				if w.status != http.StatusNotModified {
					b.Fatalf("status = %d", w.status)
				}
			}
		})
	}
}
