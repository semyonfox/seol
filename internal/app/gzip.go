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
	mediaType = strings.TrimSpace(mediaType)
	for i := 0; i < len(mediaType); i++ {
		if mediaType[i] >= 'A' && mediaType[i] <= 'Z' {
			return strings.ToLower(mediaType)
		}
	}
	return mediaType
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

func isCompressibleType(contentType string) bool {
	return isCompressibleMediaType(baseMediaType(contentType))
}

func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	for header != "" {
		var part string
		part, header, _ = strings.Cut(header, ",")
		encoding, params, hasParams := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(encoding), "gzip") {
			continue
		}
		if hasParams {
			for params != "" {
				var param string
				param, params, _ = strings.Cut(params, ";")
				k, v, ok := strings.Cut(param, "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					qv := strings.TrimSpace(v)
					if qv == "0" || qv == "0.0" || qv == "0.00" || qv == "0.000" {
						return false
					}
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
