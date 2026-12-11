package app

import (
	"compress/gzip"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"sync"
)

const minGzipBytes = 512

var gzipWriterPool = sync.Pool{
	New: func() any {
		w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
		return w
	},
}

func isCompressibleType(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = contentType
	}
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/javascript",
		"application/json",
		"application/xml",
		"application/xhtml+xml",
		"application/manifest+json",
		"image/svg+xml":
		return true
	default:
		return false
	}
}

func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	for _, part := range strings.Split(header, ",") {
		encoding, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(encoding), "gzip") {
			continue
		}
		if strings.Contains(strings.ToLower(params), "q=0") && !strings.Contains(strings.ToLower(params), "q=0.") {
			return false
		}
		return true
	}
	return false
}

func serveGzipFile(w http.ResponseWriter, r *http.Request, file *os.File, etag string) {
	w.Header().Set("ETag", etag)
	if inm := r.Header.Get("If-None-Match"); inm != "" && etagMatches(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Encoding", "gzip")
	w.WriteHeader(http.StatusOK)
	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(w)
	buf := copyBuffers.Get().(*[32 << 10]byte)
	_, _ = io.CopyBuffer(gz, file, buf[:])
	_ = gz.Close()
	gz.Reset(io.Discard)
	copyBuffers.Put(buf)
	gzipWriterPool.Put(gz)
}

func etagMatches(header, etag string) bool {
	if strings.TrimSpace(header) == "*" {
		return true
	}
	for _, candidate := range strings.Split(header, ",") {
		c := strings.TrimSpace(candidate)
		c = strings.TrimPrefix(c, "W/")
		if c == etag {
			return true
		}
	}
	return false
}
