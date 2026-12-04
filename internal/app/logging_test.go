package app

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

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
