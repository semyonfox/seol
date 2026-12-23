package app

import (
	"io"
	"log/slog"
	"net/http"
	"time"
)

type responseWriter struct {
	http.ResponseWriter
	status int
}

func (w *responseWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

// preserve the underlying sendfile path for http.ServeContent
func (w *responseWriter) ReadFrom(src io.Reader) (int64, error) {
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	buf := copyBuffers.Get().(*[32 << 10]byte)
	n, err := io.CopyBuffer(struct{ io.Writer }{w.ResponseWriter}, src, buf[:])
	copyBuffers.Put(buf)
	return n, err
}

// Unwrap lets http.ResponseController reach the underlying connection.
func (w *responseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func logging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &responseWriter{ResponseWriter: w, status: 200}
		next.ServeHTTP(rw, r)
		slog.Info("request", "method", r.Method, "path", r.URL.Path, "status", rw.status, "duration_ms", time.Since(start).Milliseconds())
	})
}

const redactedID = "[id]"

// page IDs grant access, so replace them in everything the process logs.
// log writes each entry in one call, so an ID is never split between writes
type redactingWriter struct{ out io.Writer }

func (w redactingWriter) Write(entry []byte) (int, error) {
	var clean []byte
	copied, start := 0, 0
	for i := 0; i <= len(entry); i++ {
		if i < len(entry) && isIDByte(entry[i]) {
			continue
		}
		if i-start == pageIDLength {
			clean = append(append(clean, entry[copied:start]...), redactedID...)
			copied = i
		}
		start = i + 1
	}
	if copied == 0 {
		return w.out.Write(entry)
	}
	if _, err := w.out.Write(append(clean, entry[copied:]...)); err != nil {
		return 0, err
	}
	return len(entry), nil
}
