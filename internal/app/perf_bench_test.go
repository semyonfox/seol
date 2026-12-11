package app

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func newPipelineBenchServer(b *testing.B) *Server {
	b.Helper()
	s, err := New(Config{
		DataDir:          b.TempDir(),
		PublicBaseURL:    "https://pages.test",
		UploadToken:      strings.Repeat("t", 32),
		MaxUpload:        10 << 20,
		MaxExtracted:     50 << 20,
		MaxFiles:         100,
		UploadsPerMinute: 100000,
		MaxConcurrent:    32,
	})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	return s
}

func makeMultipartUpload(b *testing.B, filename string, content []byte) ([]byte, string) {
	b.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, err := w.CreateFormFile("file", filename)
	if err != nil {
		b.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		b.Fatal(err)
	}
	if err := w.Close(); err != nil {
		b.Fatal(err)
	}
	return buf.Bytes(), w.FormDataContentType()
}

func sampleBenchHTML(kb int) []byte {
	var sb strings.Builder
	sb.WriteString("<!doctype html><html><head><meta charset=\"utf-8\"><title>Bench Report</title><style>body{background:#000;color:#fff;font-family:sans-serif}</style></head><body><h1>Bench Report</h1>")
	chunk := "<p>Seol compiles Markdown and serves passive static HTML artifacts with zero client-side JavaScript and instant loads across devices.</p>\n"
	for sb.Len() < kb*1024 {
		sb.WriteString(chunk)
	}
	sb.WriteString("</body></html>")
	return []byte(sb.String())
}

func sampleBenchZIP(b *testing.B, numFiles int) []byte {
	b.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	htmlBody := sampleBenchHTML(8)
	w, err := zw.Create("index.html")
	if err != nil {
		b.Fatal(err)
	}
	_, _ = w.Write(htmlBody)
	for i := 1; i < numFiles; i++ {
		f, err := zw.Create(fmt.Sprintf("pages/section-%02d.html", i))
		if err != nil {
			b.Fatal(err)
		}
		_, _ = f.Write(htmlBody)
	}
	if err := zw.Close(); err != nil {
		b.Fatal(err)
	}
	return buf.Bytes()
}

func seedHistoryPages(b *testing.B, s *Server, active, historical int) string {
	b.Helper()
	now := time.Now().UTC()
	future := now.Add(24 * time.Hour).Format(time.RFC3339)
	past := now.Add(-24 * time.Hour).Format(time.RFC3339)
	tx, err := s.db.Begin()
	if err != nil {
		b.Fatal(err)
	}
	stmt, err := tx.Prepare(`INSERT INTO pages(id,title,status,created_at,updated_at,expires_at,size_bytes,file_count,content_version,ttl_seconds,files_removed,publisher_id) VALUES(?,?,?,?,?,?,?,?,1,86400,?,?)`)
	if err != nil {
		b.Fatal(err)
	}
	var firstActiveID string
	for i := 0; i < active; i++ {
		id := fmt.Sprintf("activepageid%010d", i)
		if i == 0 {
			firstActiveID = id
		}
		ts := now.Add(-time.Duration(i) * time.Second).Format(time.RFC3339)
		if _, err := stmt.Exec(id, "Active Page", "active", ts, ts, future, 16384, 1, 0, "pub"); err != nil {
			b.Fatal(err)
		}
		dir := s.versionPath(id, 1)
		if err := os.MkdirAll(dir, 0o750); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "index.html"), sampleBenchHTML(16), 0o640); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := tx.Exec(`DROP TRIGGER IF EXISTS pages_lifecycle_insert`); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < historical; i++ {
		id := fmt.Sprintf("oldpageid%013d", i)
		ts := now.Add(-time.Duration(i+1000) * time.Second).Format(time.RFC3339)
		if _, err := stmt.Exec(id, "Old Page", "expired", ts, ts, past, 4096, 1, 1, "pub"); err != nil {
			b.Fatal(err)
		}
	}
	for _, trigger := range pageLifecycleTriggers {
		if _, err := tx.Exec(trigger); err != nil {
			b.Fatal(err)
		}
	}
	_ = stmt.Close()
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	return firstActiveID
}

func BenchmarkServePageRaw(b *testing.B) {
	s := newPipelineBenchServer(b)
	id := seedHistoryPages(b, s, 10, 0)
	req := httptest.NewRequest(http.MethodGet, "/p/"+id+"/", nil)
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		s.httpServer.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}

func BenchmarkServePageGzip(b *testing.B) {
	s := newPipelineBenchServer(b)
	id := seedHistoryPages(b, s, 10, 0)
	req := httptest.NewRequest(http.MethodGet, "/p/"+id+"/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	var lastBytes int
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		s.httpServer.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
		lastBytes = rec.Body.Len()
	}
	b.ReportMetric(float64(lastBytes), "wire_B")
}

func BenchmarkListPagesWithHistory(b *testing.B) {
	s := newPipelineBenchServer(b)
	seedHistoryPages(b, s, 50, 2000)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/pages?limit=50", nil)
	req.Header.Set("Authorization", "Bearer "+s.cfg.UploadToken)
	b.ResetTimer()
	for b.Loop() {
		rec := httptest.NewRecorder()
		s.httpServer.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status = %d", rec.Code)
		}
	}
}

func BenchmarkCleanupExpiredWithHistory(b *testing.B) {
	s := newPipelineBenchServer(b)
	seedHistoryPages(b, s, 50, 2000)
	b.ResetTimer()
	for b.Loop() {
		s.cleanupExpired()
	}
}

func BenchmarkUploadHTML50KB(b *testing.B) {
	s := newPipelineBenchServer(b)
	body, ct := makeMultipartUpload(b, "report.html", sampleBenchHTML(50))
	b.ResetTimer()
	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/pages", bytes.NewReader(body))
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer "+s.cfg.UploadToken)
		rec := httptest.NewRecorder()
		s.httpServer.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			bodyBytes, _ := io.ReadAll(rec.Body)
			b.Fatalf("status = %d: %s", rec.Code, string(bodyBytes))
		}
	}
}

func BenchmarkUploadZIP20Files(b *testing.B) {
	s := newPipelineBenchServer(b)
	body, ct := makeMultipartUpload(b, "site.zip", sampleBenchZIP(b, 20))
	b.ResetTimer()
	for b.Loop() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/pages", bytes.NewReader(body))
		req.Header.Set("Content-Type", ct)
		req.Header.Set("Authorization", "Bearer "+s.cfg.UploadToken)
		rec := httptest.NewRecorder()
		s.httpServer.Handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			bodyBytes, _ := io.ReadAll(rec.Body)
			b.Fatalf("status = %d: %s", rec.Code, string(bodyBytes))
		}
	}
}

func BenchmarkCLIMarkdownUploadBody(b *testing.B) {
	dir := b.TempDir()
	src := filepath.Join(dir, "notes.md")
	md := "# Benchmark Notes\n\n```go\npackage main\nfunc main() { println(\"hi\") }\n```\n\n```mermaid\nflowchart TD\nA --> B\n```\n"
	if err := os.WriteFile(src, []byte(md), 0o600); err != nil {
		b.Fatal(err)
	}
	fields := map[string]string{"expires_in": "1d", "title": ""}
	b.ResetTimer()
	for b.Loop() {
		if _, _, err := uploadBody(src, fields); err != nil {
			b.Fatal(err)
		}
	}
}
