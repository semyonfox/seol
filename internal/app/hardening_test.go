package app

import (
	"archive/zip"
	"bytes"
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

func newFilePart(t *testing.T, body *bytes.Buffer, name string, data []byte) string {
	t.Helper()
	writer := multipart.NewWriter(body)
	part, err := writer.CreateFormFile("file", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return writer.FormDataContentType()
}

func readBody(resp *http.Response) (string, error) {
	defer resp.Body.Close()
	var buf bytes.Buffer
	_, err := buf.ReadFrom(resp.Body)
	return buf.String(), err
}

func rawReplace(t *testing.T, server, id string, data []byte) *http.Response {
	t.Helper()
	var body bytes.Buffer
	writer := newFilePart(t, &body, "page.html", data)
	req, _ := http.NewRequest(http.MethodPut, server+"/api/v1/pages/"+id+"/content", &body)
	req.Header.Set("Content-Type", writer)
	req.Header.Set("Authorization", "Bearer test-token")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func replaceTestFile(t *testing.T, server, id string, data []byte) page {
	t.Helper()
	resp := rawReplace(t, server, id, data)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := readBody(resp)
		t.Fatalf("replace = %d %s", resp.StatusCode, body)
	}
	var p page
	if err := json.NewDecoder(resp.Body).Decode(&p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestArtifactSubresourcesAreNotBlockedByResourcePolicy(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	archive := zipBytes(t, map[string]string{
		"index.html": `<link rel="stylesheet" href="site.css">`,
		"site.css":   "body{color:red}",
	})
	p := uploadTestFile(t, web.URL, "site.zip", archive, "")

	for _, path := range []string{"", "site.css"} {
		resp, err := http.Get(web.URL + "/p/" + p.ID + "/" + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		// The CSP sandbox directive gives the page an opaque origin, so a
		// same-origin resource policy would block the page's own stylesheet.
		if got := resp.Header.Get("Cross-Origin-Resource-Policy"); got != "cross-origin" {
			t.Fatalf("%q resource policy = %q, want cross-origin", path, got)
		}
	}
}

func TestExpiredAndMissingArtifactsKeepTheirPolicy(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>hi</h1>"), "")
	if _, err := s.db.Exec(`UPDATE pages SET status='deleted' WHERE id=?`, p.ID); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/p/" + p.ID + "/", "/p/" + strings.Repeat("z", 22) + "/"} {
		resp, err := http.Get(web.URL + target)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		// Both the gone page and the broken-link page are HTML, so both carry
		// the artifact policy.
		if got := resp.Header.Get("Content-Security-Policy"); got != artifactCSP {
			t.Fatalf("%s policy = %q", target, got)
		}
	}
}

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

	// A replacement must inherit "never" rather than deriving a bogus expiry.
	replaced := replaceTestFile(t, web.URL, p.ID, []byte("<h1>second</h1>"))
	if replaced.ExpiresAt != nil {
		t.Fatalf("replacement expires_at = %v, want null", *replaced.ExpiresAt)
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

	// An unreclaimable row keeps its flag unset so a later sweep tries again.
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

	s.sweepStaging()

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

func TestUpgradeFromSchemaWithoutFilesRemoved(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pages"), 0o750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "seol.db")

	// A database written by a version that predates files_removed, holding one
	// live page and one already-deleted page whose files are still on disk.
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
	// An in-progress upload orphaned by the crash that ended the old process.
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

	// Existing metadata survives the migration untouched.
	var title, status string
	var ttl, removed int64
	if err := s.db.QueryRow(`SELECT title, status, ttl_seconds, files_removed FROM pages WHERE id = ?`, live).Scan(&title, &status, &ttl, &removed); err != nil {
		t.Fatal(err)
	}
	if title != "Live page" || status != "active" || ttl != 3600 || removed != 0 {
		t.Fatalf("live row = %q %q ttl=%d removed=%d", title, status, ttl, removed)
	}

	s.cleanupExpired()

	// The live page keeps its content and still serves.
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

	// The deleted page is reclaimed exactly once and then left alone.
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

func TestArchiveCollisionsAreClientErrors(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	for name, entries := range map[string][][2]string{
		"duplicate entry":            {{"index.html", "<h1>a</h1>"}, {"index.html", "<h1>b</h1>"}},
		"file shadowed by directory": {{"index.html", "<h1>a</h1>"}, {"a", "x"}, {"a/b", "y"}},
	} {
		var body bytes.Buffer
		writer := zip.NewWriter(&body)
		for _, entry := range entries {
			part, createErr := writer.CreateRaw(&zip.FileHeader{Name: entry[0], Method: zip.Store})
			if createErr != nil {
				t.Fatal(createErr)
			}
			if _, writeErr := part.Write([]byte(entry[1])); writeErr != nil {
				t.Fatal(writeErr)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		resp := rawUpload(t, web.URL, "site.zip", body.Bytes(), "")
		payload, _ := readBody(resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d body = %s", name, resp.StatusCode, payload)
		}
	}
}

func TestStagingArchiveDoesNotCollideWithArchiveEntry(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	data := zipBytes(t, map[string]string{"index.html": "<h1>hi</h1>", ".upload.zip": "not really an archive"})
	resp := rawUpload(t, web.URL, "site.zip", data, "")
	payload, _ := readBody(resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d body = %s", resp.StatusCode, payload)
	}
}

func TestReplaceIsRateLimited(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", UploadsPerMinute: 2})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>hello</h1>"), "")
	// The publish above consumed one of the two permits.
	replaceTestFile(t, web.URL, p.ID, []byte("<h1>second</h1>"))

	resp := rawReplace(t, web.URL, p.ID, []byte("<h1>third</h1>"))
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want 429", resp.StatusCode)
	}
}

func TestRequestLogsOmitPageIdentifiers(t *testing.T) {
	id := strings.Repeat("a", 22)
	for path, want := range map[string]string{
		"/p/" + id + "/":                   "/p/" + redactedID + "/",
		"/p/" + id + "/assets/site.css":    "/p/" + redactedID + "/assets/site.css",
		"/api/v1/pages/" + id:              "/api/v1/pages/" + redactedID,
		"/api/v1/pages/" + id + "/content": "/api/v1/pages/" + redactedID + "/content",
		"/api/v1/pages":                    "/api/v1/pages",
		"/health":                          "/health",
		"/p/not-an-id/":                    "/p/not-an-id/",
	} {
		if got := redactPagePath(path); got != want {
			t.Fatalf("redactPagePath(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestRequestLogNeverContainsALivePageID(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>hi</h1>"), "")
	resp, err := http.Get(web.URL + "/p/" + p.ID + "/")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	if strings.Contains(logs.String(), p.ID) {
		t.Fatalf("request log leaked page ID %s:\n%s", p.ID, logs.String())
	}
	if !strings.Contains(logs.String(), redactedID) {
		t.Fatalf("expected a redacted path in the log:\n%s", logs.String())
	}
}

func TestAcceptsPassiveChoiceInputs(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	choice := []byte(`<input type="radio" name="a" id="x" checked><input type="checkbox" id="y"><label for="x">A</label>`)
	resp := rawUpload(t, web.URL, "choice.html", choice, "")
	payload, _ := readBody(resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d body = %s", resp.StatusCode, payload)
	}
}

func TestRejectsSubmittableAndScriptableInputs(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", UploadsPerMinute: 50})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	for name, markup := range map[string]string{
		"text input":      `<input type="text" name="q">`,
		"untyped input":   `<input name="q">`,
		"submit input":    `<input type="submit" value="Go">`,
		"image input":     `<input type="image" src="x.png" formaction="https://evil.test">`,
		"form":            `<form action="https://evil.test"><input type="radio" id="a"></form>`,
		"external script": `<script src="https://evil.test/x.js"></script>`,
		"textarea":        `<textarea></textarea>`,
	} {
		resp := rawUpload(t, web.URL, "page.html", []byte(markup), "")
		payload, _ := readBody(resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d body = %s", name, resp.StatusCode, payload)
		}
	}
}

func TestChoiceExamplePublishesAndServes(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	markup, err := os.ReadFile(filepath.Join("..", "..", "examples", "choices", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	p := uploadTestFile(t, web.URL, "choices.html", markup, "")

	resp, err := http.Get(web.URL + "/p/" + p.ID + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := readBody(resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if !strings.Contains(body, `type="radio"`) {
		t.Fatal("served page lost its choice inputs")
	}
	csp := resp.Header.Get("Content-Security-Policy")
	// The choice page needs no JavaScript, so it works regardless of whether the
	// sandbox permits scripts. What matters is that it can never be submitted.
	for _, required := range []string{"sandbox", "form-action 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, required) {
			t.Fatalf("CSP %q is missing %q", csp, required)
		}
	}
}

func TestRepeatedInputTypeUsesTheRenderedValue(t *testing.T) {
	// A browser honours the first type attribute. Reading the last one would
	// let "<input type=text type=radio>" through as a rendered text box.
	for markup, wantViolation := range map[string]bool{
		`<input type="radio" id="a">`:             false,
		`<input type="text" type="radio" id="a">`: true,
		`<input type="radio" type="text" id="a">`: false,
		`<input TYPE="RADIO" id="a">`:             false,
		`<input type=" checkbox " id="a">`:        false,
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, "index.html")
		if err := os.WriteFile(path, []byte(markup), 0o600); err != nil {
			t.Fatal(err)
		}
		reason, err := passiveHTMLViolation(path)
		if err != nil {
			t.Fatal(err)
		}
		if (reason != "") != wantViolation {
			t.Fatalf("%s: violation = %q, want violation = %t", markup, reason, wantViolation)
		}
	}
}

func TestClientFallsBackToTheDefaultServer(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_SERVER", "")
	t.Setenv("SEOL_TOKEN", "")
	if got := loadClientConfig().Server; got != defaultServer {
		t.Fatalf("server = %q, want the default instance %q", got, defaultServer)
	}
}

func TestConfiguredServerOverridesTheDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("SEOL_SERVER", "")
	t.Setenv("SEOL_TOKEN", "")
	if err := ConfigureCLI([]string{"--server", "https://private.example", "--token", "stored"}); err != nil {
		t.Fatal(err)
	}
	if got := loadClientConfig().Server; got != "https://private.example" {
		t.Fatalf("stored server = %q, want the configured host to win", got)
	}
	t.Setenv("SEOL_SERVER", "https://env.example")
	if got := loadClientConfig().Server; got != "https://env.example" {
		t.Fatalf("env server = %q, want the environment to win", got)
	}
}

func TestBlankServerIsStillRejected(t *testing.T) {
	if _, err := resolveServer("   "); err == nil {
		t.Fatal("a blank --server must not fall through to a request against an empty host")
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

func TestCleanupLogOmitsPageIDWhenRemovalFails(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>secret</h1>"), "")
	// Reclaim only runs for a dead page. The directory is then made
	// unwritable so removal fails and the log can be checked.
	if _, err := s.db.Exec(`UPDATE pages SET status='deleted' WHERE id=?`, p.ID); err != nil {
		t.Fatal(err)
	}
	pagesDir := filepath.Join(s.cfg.DataDir, "pages")
	if err := os.Chmod(pagesDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(pagesDir, 0o750) })

	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	s.reclaimPageFiles(p.ID)
	if _, err := os.Stat(filepath.Join(pagesDir, p.ID)); err != nil {
		t.Fatalf("page directory should remain when removal fails: %v", err)
	}
	if strings.Contains(logs.String(), p.ID) {
		t.Fatalf("cleanup log leaked page ID %s:\n%s", p.ID, logs.String())
	}
	if !strings.Contains(logs.String(), "clean up page files") {
		t.Fatalf("expected a cleanup error, got %q", logs.String())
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

func TestRejectsActiveMarkupOutsideHTML(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", UploadsPerMinute: 40})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	cases := map[string]map[string]string{
		"xhtml iframe": {
			"index.html": `<h1>ok</h1>`,
			"page.xhtml": `<html xmlns="http://www.w3.org/1999/xhtml"><iframe src="https://example.com"></iframe></html>`,
		},
		"svg external script": {
			"index.html":  `<h1>ok</h1>`,
			"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg"><script src="https://example.com/x.js"></script></svg>`,
		},
		"xml form": {
			"index.html": `<h1>ok</h1>`,
			"note.xml":   `<html xmlns="http://www.w3.org/1999/xhtml"><form action="https://evil.test"><input type="password"/></form></html>`,
		},
		"prefixed form": {
			"index.html":  `<h1>ok</h1>`,
			"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg" xmlns:h="http://www.w3.org/1999/xhtml"><h:form><h:input type="password"/></h:form></svg>`,
		},
		"xml raw text": {
			"index.html": `<h1>ok</h1>`,
			"page.xhtml": `<html xmlns="http://www.w3.org/1999/xhtml"><plaintext><form><input type="password"/></form></plaintext></html>`,
		},
		"doctype entity": {
			"index.html": `<h1>ok</h1>`,
			"page.xhtml": `<!DOCTYPE html [<!ENTITY f "<input type='password'/>">]><html xmlns="http://www.w3.org/1999/xhtml">&f;</html>`,
		},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			resp := rawUpload(t, web.URL, "site.zip", zipBytes(t, files), "")
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d body = %s", resp.StatusCode, body)
			}
		})
	}

	plain := zipBytes(t, map[string]string{
		"index.html":  `<h1>ok</h1>`,
		"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg"><script type="text/ecmascript">/* local */</script></svg>`,
		"note.xml":    `<html xmlns="http://www.w3.org/1999/xhtml"><script>bad()</script></html>`,
	})
	created := uploadTestFile(t, web.URL, "site.zip", plain, "")
	resp, err := http.Get(web.URL + "/p/" + created.ID + "/note.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("xml status = %d", resp.StatusCode)
	}
	if resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatal("xml response missing content security policy")
	}
}

func TestClientRejectsMalformedPageIDs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_SERVER", "https://pages.test")
	t.Setenv("SEOL_TOKEN", "some-token")

	if err := DeleteCLI([]string{"../../api/v1/stats"}); err == nil || !strings.Contains(err.Error(), "invalid page ID") {
		t.Fatalf("error = %v", err)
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
