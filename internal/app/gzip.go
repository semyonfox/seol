package app

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"os"
	"strconv"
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

func baseMediaType(contentType string) string {
	mediaType, _, _ := strings.Cut(contentType, ";")
	return strings.ToLower(strings.TrimSpace(mediaType))
}

func isCompressibleMediaType(mediaType string) bool {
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
	for header != "" {
		var part string
		part, header, _ = strings.Cut(header, ",")
		encoding, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(encoding), "gzip") {
			continue
		}
		for params != "" {
			var param string
			param, params, _ = strings.Cut(params, ";")
			k, v, _ := strings.Cut(param, "=")
			if strings.EqualFold(strings.TrimSpace(k), "q") {
				switch strings.TrimSpace(v) {
				case "0", "0.0", "0.00", "0.000":
					return false
				}
			}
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
	for header != "" {
		var candidate string
		candidate, header, _ = strings.Cut(header, ",")
		c := strings.TrimSpace(candidate)
		c = strings.TrimPrefix(c, "W/")
		if c == etag {
			return true
		}
	}
	return false
}

type staticBody struct {
	raw, gz       []byte
	rawLen, gzLen string
}

func newStaticBody(raw []byte) staticBody {
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	_, _ = gz.Write(raw)
	_ = gz.Close()
	compressed := buf.Bytes()
	return staticBody{
		raw:    raw,
		gz:     compressed,
		rawLen: strconv.Itoa(len(raw)),
		gzLen:  strconv.Itoa(len(compressed)),
	}
}

func (b staticBody) write(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Vary", "Accept-Encoding")
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		w.Header().Set("Content-Length", b.gzLen)
		_, _ = w.Write(b.gz)
		return
	}
	w.Header().Set("Content-Length", b.rawLen)
	_, _ = w.Write(b.raw)
}
