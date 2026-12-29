package app

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func openKeyServer(t *testing.T, dir, token string) *Server {
	t.Helper()
	server, err := New(Config{DataDir: dir, PublicBaseURL: "https://pages.test", UploadToken: token, UploadsPerMinute: 1000, MaxConcurrent: 32})
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func publishWithKey(t *testing.T, server *Server, token, key, content string) (status int, id string) {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "page.html")
	if err != nil {
		t.Error(err)
		return 0, ""
	}
	if _, err := part.Write([]byte(content)); err != nil {
		t.Error(err)
		return 0, ""
	}
	if err := writer.Close(); err != nil {
		t.Error(err)
		return 0, ""
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/pages", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Seol-Publish-Key", key)
	recorder := httptest.NewRecorder()
	server.httpServer.Handler.ServeHTTP(recorder, req)
	var reply struct {
		ID    string `json:"id"`
		Error struct {
			PageID string `json:"page_id"`
		} `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &reply); err != nil {
		t.Errorf("status %d, body %q: %v", recorder.Code, recorder.Body, err)
		return recorder.Code, ""
	}
	if recorder.Code == http.StatusConflict {
		return recorder.Code, reply.Error.PageID
	}
	return recorder.Code, reply.ID
}

func TestPublishKeyReturnsThePageItMade(t *testing.T) {
	dir := t.TempDir()
	server := openKeyServer(t, dir, "first-token")
	status, id := publishWithKey(t, server, "first-token", "key", "<p>one</p>")
	if status != http.StatusCreated || id == "" {
		t.Fatalf("first publish: status %d page %q", status, id)
	}
	expect := func(label string, server *Server, token, key, content string, wantStatus int, wantSame bool) string {
		t.Helper()
		status, got := publishWithKey(t, server, token, key, content)
		if status != wantStatus || got == "" || (got == id) != wantSame {
			t.Fatalf("%s: status %d page %q, first page %q", label, status, got, id)
		}
		return got
	}
	expect("same content", server, "first-token", "key", "<p>one</p>", http.StatusCreated, true)
	expect("different content", server, "first-token", "key", "<p>two</p>", http.StatusConflict, true)
	expect("another key", server, "first-token", "other", "<p>one</p>", http.StatusCreated, false)

	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	server = openKeyServer(t, dir, "second-token")
	expect("another token", server, "second-token", "key", "<p>one</p>", http.StatusCreated, false)
	if err := server.Close(); err != nil {
		t.Fatal(err)
	}
	server = openKeyServer(t, dir, "first-token")
	closeTestServer(t, server)
	expect("after a restart", server, "first-token", "key", "<p>one</p>", http.StatusCreated, true)

	for label, spend := range map[string]string{
		"key expired":   `UPDATE pages SET created_at = '` + time.Now().UTC().Add(-publishKeyLifetime-time.Minute).Format(time.RFC3339) + `' WHERE id = ?`,
		"page expired":  `UPDATE pages SET expires_at = '2020-01-01T00:00:00Z' WHERE id = ?`,
		"page replaced": `UPDATE pages SET content_version = 2 WHERE id = ?`,
		"page deleted":  `UPDATE pages SET status = 'deleted' WHERE id = ?`,
	} {
		if _, err := server.db.Exec(spend, id); err != nil {
			t.Fatal(err)
		}
		id = expect(label, server, "first-token", "key", "<p>one</p>", http.StatusCreated, false)
		expect(label+", then repeated", server, "first-token", "key", "<p>one</p>", http.StatusCreated, true)
	}
}

func TestConcurrentPublishesWithOneKeyMakeOnePage(t *testing.T) {
	server := openKeyServer(t, t.TempDir(), "test-token")
	closeTestServer(t, server)
	var replies [8]struct {
		status int
		id     string
	}
	var wg sync.WaitGroup
	for i := range replies {
		wg.Go(func() {
			replies[i].status, replies[i].id = publishWithKey(t, server, "test-token", "key", "<p>one</p>")
		})
	}
	wg.Wait()
	for i, reply := range replies {
		if reply.status != http.StatusCreated || reply.id == "" || reply.id != replies[0].id {
			t.Errorf("publish %d: status %d page %q, first page %q", i+1, reply.status, reply.id, replies[0].id)
		}
	}
}

func TestPublishRecoversThePageAfterALostReply(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_TOKEN", "test-token")
	server := openKeyServer(t, t.TempDir(), "test-token")
	closeTestServer(t, server)
	dropped := false
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !dropped {
			dropped = true
			server.httpServer.Handler.ServeHTTP(httptest.NewRecorder(), r)
			panic(http.ErrAbortHandler)
		}
		server.httpServer.Handler.ServeHTTP(w, r)
	}))
	defer web.Close()
	t.Setenv("SEOL_SERVER", web.URL)
	source := filepath.Join(t.TempDir(), "report.html")
	for i, content := range []string{"<p>one</p>", "<p>two</p>"} {
		if err := os.WriteFile(source, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := UploadCLI([]string{"--quiet", source}); (err == nil) != (i == 1) {
			t.Fatalf("publish %d: %v", i+1, err)
		}
	}
	var pages, version int
	var id string
	if err := server.db.QueryRow(`SELECT COUNT(*), MAX(id), MAX(content_version) FROM pages`).Scan(&pages, &id, &version); err != nil {
		t.Fatal(err)
	}
	state := mustLoadClientPageState(t)
	if pages != 1 || version != 2 || state.Pages[pageStateKey(t, web.URL, source)] != id || len(state.PendingKeys) != 0 {
		t.Fatalf("pages = %d, version = %d, state = %+v, want the lost page %s updated", pages, version, state, id)
	}
	recorder := httptest.NewRecorder()
	server.httpServer.Handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/p/"+id+"/", nil))
	if recorder.Code != http.StatusOK || recorder.Body.String() != "<p>two</p>" {
		t.Fatalf("recovered page: status %d, body %q, want the changed source", recorder.Code, recorder.Body)
	}
}
