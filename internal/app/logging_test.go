package app

import (
	"bytes"
	"context"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Serve installs the redaction, so run it to stop with an already cancelled context
func captureServiceLog(t *testing.T, s *Server, logs *bytes.Buffer) {
	t.Helper()
	previous := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Serve(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestServiceLogRedactsPageIDsWithoutHelpFromTheCaller(t *testing.T) {
	s, err := New(Config{ListenAddr: "127.0.0.1:0", DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	var logs bytes.Buffer
	captureServiceLog(t, s, &logs)
	id := strings.Repeat("aB3_-", 5)[:22]
	slog.Error("clean up page files", "page_id", id, "error", &os.PathError{Op: "unlinkat", Path: "/data/pages/" + id, Err: os.ErrPermission})
	slog.Info("request", "path", "/p/"+id+"/assets/site.css")
	slog.Info("request", "path", "/p/not-an-id/")
	got := logs.String()
	if strings.Contains(got, id) {
		t.Fatalf("log leaked a page ID:\n%s", got)
	}
	for _, want := range []string{"page_id=" + redactedID, "/data/pages/" + redactedID + ": permission", "/p/" + redactedID + "/assets/site.css", "/p/not-an-id/"} {
		if !strings.Contains(got, want) {
			t.Fatalf("log is missing %q:\n%s", want, got)
		}
	}
}

func TestRequestLogNeverContainsALivePageID(t *testing.T) {
	s, err := New(Config{ListenAddr: "127.0.0.1:0", DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	var logs bytes.Buffer
	captureServiceLog(t, s, &logs)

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
	s, err := New(Config{ListenAddr: "127.0.0.1:0", DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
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
	captureServiceLog(t, s, &logs)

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
