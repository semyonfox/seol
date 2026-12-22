package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishMarkdownCompilesAndUpdatesInPlace(t *testing.T) {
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

	dir := t.TempDir()
	source := filepath.Join(dir, "notes.md")
	firstMD := "# Architecture Notes\n\n```go\npackage main\n```\n\n```mermaid\nflowchart TD\nA --> B\n```\n"
	if err := os.WriteFile(source, []byte(firstMD), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := UploadCLI([]string{"--quiet", source}); err != nil {
		t.Fatalf("publish markdown: %v", err)
	}
	state := mustLoadClientPageState(t)
	key, err := sourceStateKey(web.URL, source)
	if err != nil {
		t.Fatal(err)
	}
	id := state.Pages[key]
	if id == "" {
		t.Fatal("markdown source page was not remembered")
	}

	rec, err := server.getPageRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Title != "Architecture Notes" {
		t.Fatalf("title = %q, want Architecture Notes", rec.Title)
	}

	resp, err := http.Get(web.URL + "/p/" + id + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	htmlStr := string(body)
	for _, want := range []string{"<h1>Architecture Notes</h1>", `<span class="hl-`, `<figure class="diagram"><svg`} {
		if !strings.Contains(htmlStr, want) {
			t.Errorf("served HTML missing %q", want)
		}
	}
	if strings.Contains(strings.ToLower(htmlStr), "<script") {
		t.Error("served HTML should contain zero script tags")
	}

	secondMD := "# Architecture Notes v2\n\nUpdated body.\n"
	if err := os.WriteFile(source, []byte(secondMD), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := UploadCLI([]string{"--quiet", source}); err != nil {
		t.Fatalf("republish markdown: %v", err)
	}
	updated, err := server.getPageRecord(id)
	if err != nil {
		t.Fatal(err)
	}
	if updated.ContentVersion != 2 {
		t.Fatalf("content_version = %d, want 2", updated.ContentVersion)
	}
}

func TestPublishMarkdownBundlesLocalImages(t *testing.T) {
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

	dir := t.TempDir()
	imgPath := filepath.Join(dir, "img.png")
	pngBytes := []byte("\x89PNG\r\n\x1a\n")
	if err := os.WriteFile(imgPath, pngBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "with-image.md")
	if err := os.WriteFile(source, []byte("# With Image\n\n![Shot](./img.png)\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := UploadCLI([]string{"--quiet", source}); err != nil {
		t.Fatalf("publish markdown with image: %v", err)
	}
	state := mustLoadClientPageState(t)
	key, err := sourceStateKey(web.URL, source)
	if err != nil {
		t.Fatal(err)
	}
	id := state.Pages[key]

	resp, err := http.Get(web.URL + "/p/" + id + "/img.png")
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || string(got) != string(pngBytes) {
		t.Fatalf("bundled image status=%d len=%d, want 200 len=%d", resp.StatusCode, len(got), len(pngBytes))
	}
}

func TestRenderCLIWritesStandaloneHTML(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "doc.md")
	out := filepath.Join(dir, "doc.html")
	if err := os.WriteFile(src, []byte("# Local Render\n\nHello **world**.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RenderCLI([]string{"-o", out, src}); err != nil {
		t.Fatalf("RenderCLI: %v", err)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "<h1>Local Render</h1>") || !strings.Contains(string(data), "<strong>world</strong>") {
		t.Fatalf("unexpected rendered HTML:\n%s", string(data))
	}
}

func TestPublishRefusesFilesReachedThroughLinks(t *testing.T) {
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "img")); err != nil {
		t.Skip("symlinks unavailable:", err)
	}
	source := filepath.Join(dir, "notes.md")
	for path, content := range map[string]string{
		source:                           "![x](img/secret.txt)\n",
		filepath.Join(dir, "index.html"): "<h1>site</h1>",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, upload := range map[string]string{"markdown": source, "directory": dir} {
		if _, _, err := uploadBody(upload, nil); err == nil || !strings.Contains(err.Error(), "symbolic links") {
			t.Errorf("%s: published through a symlinked directory, err = %v", name, err)
		}
	}
}
