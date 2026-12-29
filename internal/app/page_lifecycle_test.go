package app

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnlimitedExpirySurvivesDefaulting(t *testing.T) {
	t.Setenv("SEOL_TOKEN", strings.Repeat("t", 32))
	t.Setenv("SEOL_DEFAULT_EXPIRY", "never")
	t.Setenv("SEOL_MAX_EXPIRY", "never")
	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if got := configWithDefaults(cfg); got.MaxExpiry != expiryUnlimited || got.DefaultExpiry != expiryUnlimited {
		t.Fatalf("never was overwritten: default=%v max=%v", got.DefaultExpiry, got.MaxExpiry)
	}
}

func TestDefaultExpiryOfNeverRequiresUnlimitedMaximum(t *testing.T) {
	err := validateConfig(configWithDefaults(Config{DefaultExpiry: expiryUnlimited, MaxExpiry: 24 * time.Hour}))
	if err == nil {
		t.Fatal("expected never default with a bounded maximum to be rejected")
	}
}

func TestPublishNeverWhenMaximumIsUnlimited(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", MaxExpiry: expiryUnlimited})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>hello</h1>"), "never")
	if p.ExpiresAt != nil {
		t.Fatalf("expires_at = %v, want null", *p.ExpiresAt)
	}
	if p.TTLSeconds >= 0 {
		t.Fatalf("ttl_seconds = %d, want a negative unlimited marker", p.TTLSeconds)
	}

	replaced := replaceTestFile(t, web.URL, p.ID, []byte("<h1>second</h1>"))
	if replaced.ExpiresAt != nil {
		t.Fatalf("replacement expires_at = %v, want null", *replaced.ExpiresAt)
	}
}

func TestPatchNeverWhenMaximumIsUnlimited(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", MaxExpiry: expiryUnlimited})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>hello</h1>"), "1h")
	req, err := http.NewRequest(http.MethodPatch, web.URL+"/api/v1/pages/"+p.ID, strings.NewReader(`{"expires_in":"never"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer test-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d body = %s", resp.StatusCode, body)
	}
	var updated page
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		t.Fatal(err)
	}
	if updated.ExpiresAt != nil {
		t.Fatalf("expires_at = %v, want null", *updated.ExpiresAt)
	}
	if updated.TTLSeconds >= 0 {
		t.Fatalf("ttl_seconds = %d, want a negative unlimited marker", updated.TTLSeconds)
	}
}

func TestRestartKeepsStoredTTL(t *testing.T) {
	dir := t.TempDir()
	s, err := New(Config{DataDir: dir, PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("T", 22)
	// a one day page whose expiry a replace pushed to ten days after creation
	if _, err := s.db.Exec(`INSERT INTO pages(id,created_at,updated_at,expires_at,size_bytes,ttl_seconds) VALUES(?,'2026-01-01T00:00:00Z','2026-01-10T00:00:00Z','2026-01-11T00:00:00Z',1,86400)`, id); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = New(Config{DataDir: dir, PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	var ttl int64
	if err := s.db.QueryRow(`SELECT ttl_seconds FROM pages WHERE id=?`, id).Scan(&ttl); err != nil {
		t.Fatal(err)
	}
	if ttl != 86400 {
		t.Fatalf("ttl after restart = %d, want 86400", ttl)
	}
}

func TestReplaceRespectsALoweredMaximum(t *testing.T) {
	cfg := Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", MaxExpiry: expiryUnlimited}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(s.httpServer.Handler)
	week := uploadTestFile(t, web.URL, "page.html", []byte("<h1>week</h1>"), "7d")
	forever := uploadTestFile(t, web.URL, "page.html", []byte("<h1>forever</h1>"), "never")
	web.Close()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	cfg.DefaultExpiry, cfg.MaxExpiry = time.Minute, time.Hour
	s, err = New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web = httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	for _, p := range []page{week, forever} {
		replaced := replaceTestFile(t, web.URL, p.ID, []byte("<h1>second</h1>"))
		if replaced.TTLSeconds != 3600 || replaced.ExpiresAt == nil {
			t.Errorf("ttl %d after replacing a page published with ttl %d, want 3600", replaced.TTLSeconds, p.TTLSeconds)
		}
	}
}

func TestRenewedPageSurvivesAStaleExpiryRead(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>still here</h1>"), "1h")
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	if _, err := s.db.Exec(`UPDATE pages SET expires_at=? WHERE id=?`, past, p.ID); err != nil {
		t.Fatal(err)
	}
	expireHookForTest = func() {
		future := time.Now().Add(2 * time.Hour).UTC().Format(time.RFC3339)
		if _, err := s.db.Exec(`UPDATE pages SET expires_at=? WHERE id=?`, future, p.ID); err != nil {
			t.Errorf("renew: %v", err)
		}
	}
	t.Cleanup(func() { expireHookForTest = nil })

	resp, err := http.Get(web.URL + "/p/" + p.ID + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body = %s", resp.StatusCode, body)
	}
	if string(body) != "<h1>still here</h1>" {
		t.Fatalf("body = %q", body)
	}
	if _, err := os.Stat(filepath.Join(s.cfg.DataDir, "pages", p.ID, "v1", "index.html")); err != nil {
		t.Fatalf("renewed page files were removed: %v", err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM pages WHERE id=?`, p.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "active" {
		t.Fatalf("status = %s, want active", status)
	}
}

func TestReadHoldingAReplacedVersionServesTheNewOne(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>first</h1>"), "")
	get := func(path string) (int, string) {
		t.Helper()
		resp, err := http.Get(web.URL + "/p/" + p.ID + path)
		if err != nil {
			t.Fatal(err)
		}
		body, err := readBody(resp)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, body
	}
	get("/")

	if err := os.Rename(s.versionPath(p.ID, 1), s.versionPath(p.ID, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE pages SET content_version = 2 WHERE id = ?`, p.ID); err != nil {
		t.Fatal(err)
	}
	if status, body := get("/"); status != http.StatusOK || body != "<h1>first</h1>" {
		t.Fatalf("read during a replace: status = %d body = %q", status, body)
	}
	if status, _ := get("/missing.css"); status != http.StatusNotFound {
		t.Fatalf("missing asset status = %d, want 404", status)
	}
}

func TestPageLifecycleRejectsIllegalTransitions(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	insert := func(id, status string, filesRemoved int) error {
		_, err := s.db.Exec(`INSERT INTO pages(id,status,created_at,size_bytes,files_removed) VALUES(?,?,'2026-01-01T00:00:00Z',1,?)`, id, status, filesRemoved)
		return err
	}
	update := func(id, set string) error {
		_, err := s.db.Exec(`UPDATE pages SET `+set+` WHERE id = ?`, id)
		return err
	}
	mustAccept := func(what string, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s rejected: %v", what, err)
		}
	}
	mustReject := func(what string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "page lifecycle") {
			t.Fatalf("%s accepted, err=%v", what, err)
		}
	}

	mustReject("insert expired", insert("born-dead", "expired", 0))
	mustReject("insert with files removed", insert("born-empty", "active", 1))
	mustReject("insert unknown status", insert("born-odd", "archived", 0))

	mustAccept("insert active", insert("expires", "active", 0))
	mustReject("remove a live page's files", update("expires", "files_removed = 1"))
	mustReject("unknown status", update("expires", "status = 'Active'"))
	mustAccept("bump content", update("expires", "content_version = 2"))
	mustReject("roll content back", update("expires", "content_version = 1"))
	mustAccept("expire", update("expires", "status = 'expired'"))
	mustReject("revive an expired page", update("expires", "status = 'active'"))
	mustAccept("reclaim expired files", update("expires", "files_removed = 1"))
	mustReject("restore removed files", update("expires", "files_removed = 0"))
	mustAccept("delete an expired page", update("expires", "status = 'deleted'"))

	mustAccept("insert active", insert("deleted", "active", 0))
	mustAccept("delete", update("deleted", "status = 'deleted'"))
	mustReject("un-delete", update("deleted", "status = 'active'"))
	mustReject("expire a deleted page", update("deleted", "status = 'expired'"))
	mustReject("revive and reclaim at once", update("deleted", "status = 'active', files_removed = 1"))
}

func TestUpgradeFromSchemaWithoutFilesRemoved(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pages"), 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "seol.db")

	// an older database has a live page and a deleted page with files still on disk
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`CREATE TABLE pages (
		id TEXT PRIMARY KEY, title TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT 'active',
		created_at TEXT NOT NULL, updated_at TEXT NOT NULL DEFAULT '', expires_at TEXT,
		size_bytes INTEGER NOT NULL, file_count INTEGER NOT NULL DEFAULT 1,
		content_version INTEGER NOT NULL DEFAULT 1, ttl_seconds INTEGER NOT NULL DEFAULT 86400)`); err != nil {
		t.Fatal(err)
	}
	live, dead := strings.Repeat("L", 22), strings.Repeat("D", 22)
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	for _, row := range [][]any{
		{live, "Live page", "active", future},
		{dead, "Dead page", "deleted", future},
	} {
		if _, err := legacy.Exec(`INSERT INTO pages(id,title,status,created_at,updated_at,expires_at,size_bytes,file_count,content_version,ttl_seconds) VALUES(?,?,?,'2020-01-01T00:00:00Z','2020-01-01T00:00:00Z',?,10,1,1,3600)`, row...); err != nil {
			t.Fatal(err)
		}
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{live, dead} {
		if err := os.MkdirAll(filepath.Join(dir, "pages", id, "v1"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pages", id, "v1", "index.html"), []byte("<h1>kept</h1>"), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	orphan, err := os.MkdirTemp(filepath.Join(dir, "pages"), legacyStagingPrefix)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * stagingGrace)
	if err := os.Chtimes(orphan, old, old); err != nil {
		t.Fatal(err)
	}

	s, err := New(Config{DataDir: dir, PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatalf("upgrade failed to open the database: %v", err)
	}
	closeTestServer(t, s)

	var title, status string
	var ttl, removed int64
	if err := s.db.QueryRow(`SELECT title, status, ttl_seconds, files_removed FROM pages WHERE id = ?`, live).Scan(&title, &status, &ttl, &removed); err != nil {
		t.Fatal(err)
	}
	if title != "Live page" || status != "active" || ttl != 3600 || removed != 0 {
		t.Fatalf("live row = %q %q ttl=%d removed=%d", title, status, ttl, removed)
	}

	s.cleanupExpired()

	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	resp, err := http.Get(web.URL + "/p/" + live + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := readBody(resp)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, "kept") {
		t.Fatalf("live page after upgrade: status=%d body=%q", resp.StatusCode, body)
	}

	if _, err := os.Stat(filepath.Join(dir, "pages", dead)); !os.IsNotExist(err) {
		t.Fatalf("deleted page files survived the upgrade sweep: %v", err)
	}
	if err := s.db.QueryRow(`SELECT files_removed FROM pages WHERE id = ?`, dead).Scan(&removed); err != nil {
		t.Fatal(err)
	}
	if removed != 1 {
		t.Fatal("reclaimed page was not marked, so it would be swept again every tick")
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("staging directory from the previous version survived: %v", err)
	}
}

func TestCleanupDoesNotResweepReclaimedPages(t *testing.T) {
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

	var pending int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM pages WHERE status IN ('expired','deleted') AND files_removed = 0`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d rows would be re-swept on every tick", pending)
	}
}

func TestCleanupRetriesWhenFileRemovalFails(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)

	if _, err := s.db.Exec(`INSERT INTO pages(id,title,status,created_at,updated_at,size_bytes,file_count,content_version,ttl_seconds) VALUES('not-a-valid-page-id','','active','','',0,0,1,86400)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE pages SET status='deleted' WHERE id='not-a-valid-page-id'`); err != nil {
		t.Fatal(err)
	}
	s.cleanupExpired()
	var removed int
	if err := s.db.QueryRow(`SELECT files_removed FROM pages WHERE id = 'not-a-valid-page-id'`).Scan(&removed); err != nil {
		t.Fatal(err)
	}
	if removed != 0 {
		t.Fatal("a failed reclaim must not be marked as done")
	}
}

func TestSweepReclaimsOrphanedStagingEntries(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	pages := filepath.Join(s.cfg.DataDir, "pages")

	stale, err := os.MkdirTemp(pages, stagingPrefix)
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * stagingGrace)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	legacy, err := os.MkdirTemp(pages, legacyStagingPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(legacy, old, old); err != nil {
		t.Fatal(err)
	}
	fresh, err := os.MkdirTemp(pages, stagingPrefix)
	if err != nil {
		t.Fatal(err)
	}

	s.cleanupExpired()

	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("staging directory from an earlier version survived: %v", err)
	}

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("orphaned staging directory survived: %v", err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatalf("in-progress upload was reclaimed: %v", err)
	}
}

func TestReclaimLeavesLivePageFiles(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()
	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>hello</h1>"), "")
	s.reclaimPageFiles(p.ID)
	if _, err := os.Stat(s.versionPath(p.ID, p.ContentVersion)); err != nil {
		t.Fatalf("reclaim removed a live page's files: %v", err)
	}
}

func TestWriteDuringCacheFillIsNotOverwritten(t *testing.T) {
	var cache pageMetaCache
	for name, write := range map[string]func(){
		"replace": func() { cache.delete("page") },
		"sweep":   cache.clear,
	} {
		if _, err := cache.fill("page", func() (cachedPageMeta, error) {
			write()
			return cachedPageMeta{status: "active", version: 1}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if meta, ok := cache.get("page"); ok {
			t.Fatalf("%s: a row read before the write was cached: %+v", name, meta)
		}
	}
	if _, err := cache.fill("page", func() (cachedPageMeta, error) { return cachedPageMeta{version: 2}, nil }); err != nil {
		t.Fatal(err)
	}
	if meta, ok := cache.get("page"); !ok || meta.version != 2 {
		t.Fatalf("undisturbed fill was not cached: %+v %t", meta, ok)
	}
}
