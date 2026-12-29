package app

import (
	"archive/zip"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConfigureKeepsTokenOnlyForTheSameServer(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_SERVER", "")
	t.Setenv("SEOL_TOKEN", "")

	if err := ConfigureCLI([]string{"--server", "https://old.example", "--token", "stored-admin-token"}); err != nil {
		t.Fatal(err)
	}
	if err := ConfigureCLI([]string{"--server", "HTTPS://Old.Example:443/"}); err != nil {
		t.Fatal(err)
	}
	if cfg := loadClientConfig(); cfg.Token != "stored-admin-token" {
		t.Fatalf("reconfiguring the same server dropped the token: %+v", cfg)
	}
	if err := ConfigureCLI([]string{"--server", "https://new.example"}); err != nil {
		t.Fatal(err)
	}
	if cfg := loadClientConfig(); cfg.Server != "https://new.example" || cfg.Token != "" {
		t.Fatalf("token followed the server change: %+v", cfg)
	}

	if err := ConfigureCLI([]string{"--server", "https://new.example", "--token", "new-token"}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SEOL_SERVER", "https://elsewhere.example")
	if cfg := loadClientConfig(); cfg.Token != "" {
		t.Fatalf("stored token sent to a server override: %+v", cfg)
	}
}

func TestEmptyPageStateIsTreatedAsNew(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	path, err := clientPageStatePath()
	if err != nil {
		t.Fatal(err)
	}
	if err := writePrivateFile(path, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := loadClientPageState(); err != nil {
		t.Fatalf("empty state file: %v", err)
	}
	if err := writePrivateFile(path, []byte("{")); err != nil {
		t.Fatal(err)
	}
	if _, err := loadClientPageState(); err == nil {
		t.Fatal("corrupt state file was silently treated as empty")
	}
}

func TestConfigureRestrictsExistingFilePermissions(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir, err := clientConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("server = \"https://old.example\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := ConfigureCLI([]string{"--server", "https://new.example", "--token", "synthetic-token"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("config mode = %04o, want 0600", got)
	}
}

func TestSaveClientPageStateRestrictsExistingFilePermissions(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir, err := clientConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "pages.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := updateClientPageState(func(*clientPageState) {}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("state mode = %04o, want 0600", got)
	}
}

func TestClientPageStateRecoversAfterWriterExit(t *testing.T) {
	const child = "SEOL_TEST_EXIT_DURING_STATE_UPDATE"
	const interrupted = 42
	if os.Getenv(child) == "1" {
		err := updateClientPageState(func(*clientPageState) { os.Exit(interrupted) })
		t.Fatalf("child failed to enter the state update: %v", err)
	}
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("APPDATA", config)
	if dir, err := os.UserConfigDir(); err != nil || dir != config {
		t.Skip("this platform does not allow an isolated config directory through these variables")
	}

	if err := updateClientPageState(func(state *clientPageState) {
		state.Pages["existing"] = "first"
	}); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestClientPageStateRecoversAfterWriterExit$")
	cmd.Env = append(os.Environ(), child+"=1")
	output, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != interrupted {
		t.Fatalf("interrupted writer: %v\n%s", err, output)
	}

	start := time.Now()
	if err := updateClientPageState(func(state *clientPageState) {
		state.Pages["new"] = "second"
	}); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited > time.Second {
		t.Fatalf("next writer waited %v for a lock its dead holder could not release", waited)
	}
	state, err := loadClientPageState()
	if err != nil {
		t.Fatal(err)
	}
	if state.Pages["existing"] != "first" || state.Pages["new"] != "second" {
		t.Fatalf("saved pages = %v, want both entries", state.Pages)
	}
}

func TestClientRequestHasTimeout(t *testing.T) {
	originalClient := managementHTTPClient
	managementHTTPClient = &http.Client{Timeout: 20 * time.Millisecond}
	t.Cleanup(func() { managementHTTPClient = originalClient })

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()

	_, err := clientRequest(http.MethodGet, server.URL, "test-token", nil)
	if err == nil || !strings.Contains(err.Error(), "Client.Timeout") {
		t.Fatalf("error = %v", err)
	}
}

func TestPublishRemembersCanonicalSourceAndUpdates(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_TOKEN", "publisher-token")

	server, err := New(Config{
		DataDir:       t.TempDir(),
		PublicBaseURL: "https://pages.test",
		UploadToken:   "publisher-token",
		MaxUpload:     1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, server)
	web := httptest.NewServer(server.httpServer.Handler)
	defer web.Close()
	t.Setenv("SEOL_SERVER", web.URL)

	source := filepath.Join(t.TempDir(), "report.html")
	if err := os.WriteFile(source, []byte("<h1>one</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UploadCLI([]string{"--quiet", source}); err != nil {
		t.Fatal(err)
	}
	state := mustLoadClientPageState(t)
	key := pageStateKey(t, web.URL, source)
	id := state.Pages[key]
	if id == "" {
		t.Fatal("source page was not remembered")
	}

	if err := os.WriteFile(source, []byte("<h1>two</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UploadCLI([]string{"--quiet", source}); err != nil {
		t.Fatal(err)
	}
	page, err := server.getPageRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	if page.ContentVersion != 2 {
		t.Fatalf("content version = %d, want 2", page.ContentVersion)
	}

	if err := UploadCLI([]string{"--quiet", "--new", source}); err != nil {
		t.Fatal(err)
	}
	state = mustLoadClientPageState(t)
	if state.Pages[key] == id {
		t.Fatal("--new did not remember a new page")
	}
	entry, ok := state.History[key]
	if !ok {
		t.Fatal("source metadata was not remembered")
	}
	if entry.ID != state.Pages[key] || entry.URL == "" || entry.Source != source || entry.PublishedAt == "" {
		t.Fatalf("history entry = %+v", entry)
	}
	if entry.ExpiresAt == nil {
		t.Fatal("history entry did not record expiry")
	}
}

func TestOverlappingPublishesOfOneSourceShareAPage(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_TOKEN", "publisher-token")
	server, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "publisher-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, server)
	source := filepath.Join(t.TempDir(), "report.html")
	if err := os.WriteFile(source, []byte("<h1>one</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}

	var requests atomic.Int32
	second := make(chan error, 1)
	overlapped := make(chan struct{})
	web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			go func() { second <- UploadCLI([]string{"--quiet", source}) }()
			select {
			case <-overlapped:
			case <-time.After(300 * time.Millisecond):
			}
		} else {
			close(overlapped)
		}
		server.httpServer.Handler.ServeHTTP(w, r)
	}))
	defer web.Close()
	t.Setenv("SEOL_SERVER", web.URL)

	if err := UploadCLI([]string{"--quiet", source}); err != nil {
		t.Fatal(err)
	}
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	var pages, version int
	if err := server.db.QueryRow(`SELECT COUNT(*), MAX(content_version) FROM pages`).Scan(&pages, &version); err != nil {
		t.Fatal(err)
	}
	if pages != 1 || version != 2 {
		t.Fatalf("pages = %d, newest version = %d, want one page updated once", pages, version)
	}
}

func TestPublishKeepsItsEntryWhenAnotherServerReplies(t *testing.T) {
	const id = "AAAAAAAAAAAAAAAAAAAAAA"
	for name, reply := range map[string]struct {
		status int
		body   string
	}{
		"proxy 404": {http.StatusNotFound, "404 page not found"},
		"no page":   {http.StatusOK, "{}"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("XDG_CONFIG_HOME", t.TempDir())
			t.Setenv("SEOL_TOKEN", "publisher-token")
			web := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut {
					t.Errorf("sent %s, want only the update", r.Method)
				}
				w.WriteHeader(reply.status)
				_, _ = w.Write([]byte(reply.body))
			}))
			defer web.Close()
			t.Setenv("SEOL_SERVER", web.URL)
			source := filepath.Join(t.TempDir(), "report.html")
			if err := os.WriteFile(source, []byte("<h1>one</h1>"), 0o600); err != nil {
				t.Fatal(err)
			}
			key := pageStateKey(t, web.URL, source)
			if err := updateClientPageState(func(state *clientPageState) { state.Pages[key] = id }); err != nil {
				t.Fatal(err)
			}
			if err := UploadCLI([]string{"--quiet", source}); err == nil {
				t.Error("publish reported success")
			}
			if got := mustLoadClientPageState(t).Pages[key]; got != id {
				t.Errorf("remembered page = %q, want %q", got, id)
			}
		})
	}
}

func TestReplaceLinksThePageToItsNewSource(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_TOKEN", "publisher-token")
	server, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "publisher-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, server)
	web := httptest.NewServer(server.httpServer.Handler)
	defer web.Close()
	t.Setenv("SEOL_SERVER", web.URL)
	first := filepath.Join(t.TempDir(), "a.html")
	second := filepath.Join(t.TempDir(), "b.html")
	for _, source := range []string{first, second} {
		if err := os.WriteFile(source, []byte("<h1>page</h1>"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := UploadCLI([]string{"--quiet", first}); err != nil {
		t.Fatal(err)
	}
	firstKey, secondKey := pageStateKey(t, web.URL, first), pageStateKey(t, web.URL, second)
	id := mustLoadClientPageState(t).Pages[firstKey]
	if err := ReplaceCLI([]string{id, "--quiet", second}); err != nil {
		t.Fatal(err)
	}
	if err := UploadCLI([]string{"--quiet", first}); err != nil {
		t.Fatal(err)
	}
	pages := mustLoadClientPageState(t).Pages
	if pages[secondKey] != id || pages[firstKey] == id || pages[firstKey] == "" {
		t.Fatalf("pages = %v, want %s kept by the replacement and a new page for the old source", pages, id)
	}
}

func TestPublishAfterDeletionCreatesANewPage(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_TOKEN", "publisher-token")
	server, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "publisher-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, server)
	web := httptest.NewServer(server.httpServer.Handler)
	defer web.Close()
	t.Setenv("SEOL_SERVER", web.URL)

	source := filepath.Join(t.TempDir(), "report.html")
	if err := os.WriteFile(source, []byte("<h1>one</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UploadCLI([]string{"--quiet", source}); err != nil {
		t.Fatal(err)
	}
	key := pageStateKey(t, web.URL, source)
	first := mustLoadClientPageState(t).Pages[key]
	// deleted on the server only, as happens when a page expires
	if _, err := server.db.Exec(`UPDATE pages SET status='deleted' WHERE id=?`, first); err != nil {
		t.Fatal(err)
	}
	if err := UploadCLI([]string{"--quiet", source}); err != nil {
		t.Fatalf("publish after the remembered page was deleted: %v", err)
	}
	second := mustLoadClientPageState(t).Pages[key]
	if second == "" || second == first {
		t.Fatalf("remembered page = %q, want a new page instead of %q", second, first)
	}
}

func TestExpiryChangeReachesLocalHistory(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_TOKEN", "publisher-token")
	server, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "publisher-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, server)
	web := httptest.NewServer(server.httpServer.Handler)
	defer web.Close()
	t.Setenv("SEOL_SERVER", web.URL)
	source := filepath.Join(t.TempDir(), "report.html")
	if err := os.WriteFile(source, []byte("<h1>one</h1>"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UploadCLI([]string{"--quiet", "--expires", "1h", source}); err != nil {
		t.Fatal(err)
	}
	key, otherKey := pageStateKey(t, web.URL, source), pageStateKey(t, "https://other.example", source)
	published := mustLoadClientPageState(t).History[key]
	if err := updateClientPageState(func(state *clientPageState) {
		state.Pages[otherKey], state.History[otherKey] = published.ID, published
	}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"3d"}, {"2d", "--json"}} {
		if err := ExpiryCLI(append([]string{published.ID}, args...)); err != nil {
			t.Fatal(err)
		}
		page, err := server.getPageRecord(published.ID)
		if err != nil {
			t.Fatal(err)
		}
		history := mustLoadClientPageState(t).History
		if got := history[key].ExpiresAt; *got != *page.ExpiresAt {
			t.Errorf("%v: history says %s, server says %s", args, *got, *page.ExpiresAt)
		}
		if got := history[otherKey].ExpiresAt; *got != *published.ExpiresAt {
			t.Errorf("%v: another server's entry changed to %s", args, *got)
		}
	}
}

func TestDirectoryPublishSkipsHiddenFiles(t *testing.T) {
	dir := t.TempDir()
	for name, content := range map[string]string{
		"index.html":  "<h1>site</h1>",
		".env":        "API_KEY=secret",
		".git/config": "url = https://user:token@example.test",
		"css/app.css": "body{}",
	} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	archive, skipped, cleanup, err := uploadPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	reader, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var names []string
	for _, file := range reader.File {
		names = append(names, file.Name)
	}
	sort.Strings(names)
	if strings.Join(names, ",") != "css/app.css,index.html" || skipped != 2 {
		t.Fatalf("archive = %v, skipped = %d", names, skipped)
	}
}

func TestClientPageStateReadsLegacySourceMappings(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	dir, err := clientConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pages.json"), []byte(`{"pages":{"key":"page-id","HTTPS://Pages.Test:443\n/report.html":"typed-id"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	state := mustLoadClientPageState(t)
	if state.Pages["key"] != "page-id" || state.Pages["https://pages.test\n/report.html"] != "typed-id" || state.History == nil {
		t.Fatalf("state = %+v", state)
	}
}

func pageStateKey(t *testing.T, server, source string) string {
	t.Helper()
	canonical, err := canonicalSourcePath(source)
	if err != nil {
		t.Fatal(err)
	}
	return server + "\n" + canonical
}

func mustLoadClientPageState(t *testing.T) clientPageState {
	t.Helper()
	state, err := loadClientPageState()
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func closeTestServer(t *testing.T, server *Server) {
	t.Helper()
	t.Cleanup(func() {
		if err := server.Close(); err != nil {
			t.Errorf("close server: %v", err)
		}
	})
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

func TestClientRejectsMalformedPageIDs(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("SEOL_SERVER", "https://pages.test")
	t.Setenv("SEOL_TOKEN", "some-token")

	if err := DeleteCLI([]string{"../../api/v1/stats"}); err == nil || !strings.Contains(err.Error(), "invalid page ID") {
		t.Fatalf("error = %v", err)
	}
}
