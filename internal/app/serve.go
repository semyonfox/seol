package app

import (
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const artifactCSP = "sandbox allow-scripts; default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline' 'self'; img-src 'self' data: blob:; font-src 'self' data:; media-src 'self' data: blob:; connect-src 'none'; form-action 'none'; frame-src 'none'; child-src 'none'; object-src 'none'; worker-src 'none'; manifest-src 'none'; base-uri 'none'; frame-ancestors 'none'"

func (s *Server) servePage(w http.ResponseWriter, r *http.Request) {
	setArtifactCommonHeaders(w)
	// a service worker could keep answering after a page is removed
	if r.Header.Get("Service-Worker") != "" {
		http.Error(w, "Seol pages cannot register service workers.", http.StatusForbidden)
		return
	}
	id := r.PathValue("id")
	if !validID(id) {
		writeNotFoundPage(w)
		return
	}
	meta, err := s.lookupServedPage(r.Context(), id)
	if err != nil {
		writeNotFoundPage(w)
		return
	}
	if meta.status != "active" {
		writeGonePage(w)
		return
	}
	if meta.isExpiredAt(time.Now().UTC()) {
		if expireHookForTest != nil {
			expireHookForTest()
		}
		if s.expireIfDue(id) {
			writeGonePage(w)
			return
		}
		meta, err = s.refreshServedPage(r.Context(), id)
		if err != nil || meta.status != "active" || meta.isExpiredAt(time.Now().UTC()) {
			writeGonePage(w)
			return
		}
	}
	requestPath := r.PathValue("path")
	clean := filepath.Clean(filepath.FromSlash(requestPath))
	if clean == "." {
		clean = "index.html"
	}
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		writeNotFoundPage(w)
		return
	}
	path := filepath.Join(s.versionPath(id, meta.version), clean)
	file, info, err := openRegular(path)
	if errors.Is(err, fs.ErrNotExist) {
		// a replace removes the version this request looked up, so follow the row once
		if latest, lookupErr := s.refreshServedPage(r.Context(), id); lookupErr == nil && latest.status == "active" && latest.version != meta.version {
			meta = latest
			path = filepath.Join(s.versionPath(id, meta.version), clean)
			file, info, err = openRegular(path)
		}
	}
	if errors.Is(err, errIsDirectory) {
		if requestPath != "" && !strings.HasSuffix(requestPath, "/") {
			// relative assets need a trailing slash, but a replacement can turn this into a file
			target := r.URL.EscapedPath() + "/"
			if r.URL.RawQuery != "" {
				target += "?" + r.URL.RawQuery
			}
			w.Header().Set("Cache-Control", "no-cache")
			http.Redirect(w, r, target, http.StatusFound)
			return
		}
		path = filepath.Join(path, "index.html")
		file, info, err = openRegular(path)
	}
	if err != nil {
		writeNotFoundPage(w)
		return
	}
	defer file.Close()
	w.Header().Set("Cache-Control", "public, no-cache")
	// Last-Modified can miss two versions written in the same second
	r.Header.Del("If-Modified-Since")
	contentType := contentTypeForPath(path)
	w.Header().Set("Content-Type", contentType)
	mediaType := baseMediaType(contentType)
	setArtifactContentPolicy(w, mediaType)
	compressible := info.Size() >= minGzipBytes && isCompressibleMediaType(mediaType)
	if compressible {
		w.Header().Add("Vary", "Accept-Encoding")
		if r.Method == http.MethodGet && r.Header.Get("Range") == "" && acceptsGzip(r.Header.Get("Accept-Encoding")) {
			serveGzipFile(w, r, file, formatETag(meta.version, info.Size(), info.ModTime().UnixNano(), true))
			return
		}
	}
	w.Header().Set("ETag", formatETag(meta.version, info.Size(), info.ModTime().UnixNano(), false))
	http.ServeContent(w, r, path, time.Time{}, file)
}

func formatETag(version int, size, modNano int64, gz bool) string {
	var buf [64]byte
	b := append(buf[:0], '"', 'v')
	b = strconv.AppendInt(b, int64(version), 10)
	b = append(b, '-')
	b = strconv.AppendInt(b, size, 16)
	b = append(b, '-')
	b = strconv.AppendInt(b, modNano, 16)
	if gz {
		b = append(b, '-', 'g', 'z')
	}
	b = append(b, '"')
	return string(b)
}

func contentTypeForPath(path string) string {
	if ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(path))); ct != "" {
		return ct
	}
	return "application/octet-stream"
}

var errIsDirectory = errors.New("is a directory")

func openRegular(path string) (*os.File, os.FileInfo, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, nil, err
	}
	if info.IsDir() {
		file.Close()
		return nil, nil, errIsDirectory
	}
	return file, info, nil
}

func setArtifactCommonHeaders(w http.ResponseWriter) {
	w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
	// a same-origin policy would block styles, images and fonts for the sandboxed
	// page's opaque origin. The unguessable URL still controls access (ADR-0002)
	w.Header().Set("Cross-Origin-Resource-Policy", "cross-origin")
	w.Header().Set("Permissions-Policy", "accelerometer=(), autoplay=(), camera=(), clipboard-read=(), clipboard-write=(), display-capture=(), encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), web-share=(), xr-spatial-tracking=()")
	w.Header().Set("Referrer-Policy", "no-referrer")
}

// browsers can execute scripts in XML as well as HTML and SVG, so sandbox by
// default. PDF, audio and video cannot run page script and need built-in
// viewers the sandbox breaks (ADR-0002)
func setArtifactContentPolicy(w http.ResponseWriter, mediaType string) {
	if mediaType == "application/pdf" || strings.HasPrefix(mediaType, "audio/") || strings.HasPrefix(mediaType, "video/") {
		return
	}
	w.Header().Set("Content-Security-Policy", artifactCSP)
}

// tests renew the page between the expiry read and update
var expireHookForTest func()

// pin the served types so MIME-dependent policy is consistent even in
// the Alpine image, which ships without host MIME tables
func registerContentTypes() {
	for extension, contentType := range map[string]string{
		".css":         "text/css; charset=utf-8",
		".js":          "text/javascript; charset=utf-8",
		".mjs":         "text/javascript; charset=utf-8",
		".json":        "application/json",
		".map":         "application/json",
		".webmanifest": "application/manifest+json",
		".md":          "text/markdown; charset=utf-8",
		".txt":         "text/plain; charset=utf-8",
		".csv":         "text/csv; charset=utf-8",
		".woff":        "font/woff",
		".woff2":       "font/woff2",
		".ttf":         "font/ttf",
		".otf":         "font/otf",
		".ico":         "image/x-icon",
		".mp4":         "video/mp4",
		".webm":        "video/webm",
		".mp3":         "audio/mpeg",
		".wav":         "audio/wav",
		".ogg":         "audio/ogg",
	} {
		_ = mime.AddExtensionType(extension, contentType)
	}
}
