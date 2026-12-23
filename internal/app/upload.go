package app

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// override the default deadline for full-size uploads on slow links
const uploadReadTimeout = 10 * time.Minute

const maxFieldBytes = 4 << 10

type preparedUpload struct {
	dir       string
	size      int64
	files     int
	filename  string
	title     string
	expiresIn string
	digest    string
}

func (s *Server) createPage(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get(publishKeyHeader)
	if !validPublishKey(key) {
		writeError(w, http.StatusBadRequest, "INVALID_PUBLISH_KEY", "A publish key is at most 255 visible ASCII characters without spaces.")
		return
	}
	upload, err := s.receiveUpload(w, r)
	if err != nil {
		writeUploadError(w, err)
		return
	}
	defer os.RemoveAll(upload.dir)
	ttl, err := s.resolveExpiry(upload.expiresIn, s.cfg.DefaultExpiry)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_EXPIRY", err.Error())
		return
	}
	title := upload.title
	if title == "" {
		title = cleanTitle(strings.TrimSuffix(filepath.Base(upload.filename), filepath.Ext(upload.filename)))
	}
	id, err := randomID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not generate page ID.")
		return
	}

	s.contentMu.Lock()
	defer s.contentMu.Unlock()
	if key != "" && s.replayPublish(w, key, upload.digest) {
		return
	}
	root := filepath.Join(s.pagesDir, id)
	if err := os.Mkdir(root, 0o750); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not prepare page.")
		return
	}
	if err := os.Rename(upload.dir, s.versionPath(id, 1)); err != nil {
		_ = os.RemoveAll(root)
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not activate page.")
		return
	}
	now := time.Now().UTC()
	nowStr := now.Format(time.RFC3339)
	created, err := s.scanPage(s.db.QueryRow(`INSERT INTO pages(id,title,status,created_at,updated_at,expires_at,size_bytes,file_count,content_version,ttl_seconds,publisher_id,publish_key,publish_digest)
		VALUES(?,?,'active',?,?,?,?,?,1,?,?,NULLIF(?,''),NULLIF(?,'')) RETURNING `+pageColumns,
		id, title, nowStr, nowStr, expiresAt(ttl, now), upload.size, upload.files, ttlSeconds(ttl), s.publisherID, key, upload.digest))
	if err != nil {
		_ = os.RemoveAll(root)
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not record page.")
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) replacePage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// reject dead pages before reading the body, then recheck under the mutation lock
	if _, err := s.activePage(id); err != nil {
		writePageLookupError(w, err)
		return
	}
	upload, err := s.receiveUpload(w, r)
	if err != nil {
		writeUploadError(w, err)
		return
	}
	defer os.RemoveAll(upload.dir)

	s.contentMu.Lock()
	defer s.contentMu.Unlock()
	current, err := s.activePage(id)
	if err != nil {
		writePageLookupError(w, err)
		return
	}
	ttl, err := s.resolveExpiry(upload.expiresIn, ttlDuration(current.TTLSeconds))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_EXPIRY", err.Error())
		return
	}
	title := upload.title
	if title == "" {
		title = current.Title
	}
	final := s.versionPath(id, current.ContentVersion+1)
	// a crash between rename and update can leave this directory behind.
	// the row still points to the previous version, so removal is safe (ADR-0001)
	if err := os.RemoveAll(final); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not prepare replacement.")
		return
	}
	if err := os.Rename(upload.dir, final); err != nil {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not activate replacement.")
		return
	}
	now := time.Now().UTC()
	updated, err := s.scanPage(s.db.QueryRow(`UPDATE pages SET title=?,updated_at=?,expires_at=?,size_bytes=?,file_count=?,content_version=?,ttl_seconds=?
		WHERE id=? AND content_version=? AND status='active' RETURNING `+pageColumns,
		title, now.Format(time.RFC3339), expiresAt(ttl, now), upload.size, upload.files, current.ContentVersion+1, ttlSeconds(ttl), id, current.ContentVersion))
	if err != nil {
		_ = os.RemoveAll(final)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, http.StatusConflict, "CONFLICT", "Page changed during replacement; retry.")
			return
		}
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not record replacement.")
		return
	}
	s.pageCache.delete(id)
	_ = os.RemoveAll(s.versionPath(id, current.ContentVersion))
	writeJSON(w, http.StatusOK, updated)
}

// only small multipart fields are held in memory
func (s *Server) receiveUpload(w http.ResponseWriter, r *http.Request) (upload preparedUpload, err error) {
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(time.Now().Add(uploadReadTimeout))
	// the write deadline starts before body reads. It must outlast the upload
	// so the client can get a response after the page is stored
	_ = controller.SetWriteDeadline(time.Now().Add(uploadReadTimeout + time.Minute))
	r.Body = http.MaxBytesReader(w, r.Body, s.cfg.MaxUpload+(1<<20))
	reader, err := r.MultipartReader()
	if err != nil {
		return upload, uploadError{400, "INVALID_REQUEST", "Send the upload as multipart/form-data."}
	}
	staging := s.pagesDir
	upload.dir, err = os.MkdirTemp(staging, stagingPrefix)
	if err != nil {
		return upload, err
	}
	var archivePath string
	defer func() {
		if archivePath != "" {
			_ = os.Remove(archivePath)
		}
		if err != nil {
			_ = os.RemoveAll(upload.dir)
		}
	}()

	formTitle, haveFile := "", false
	keyed, fileSum := r.Header.Get(publishKeyHeader) != "", sha256.New()
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return upload, requestBodyError(err)
		}
		switch part.FormName() {
		case "file":
			if haveFile {
				return upload, uploadError{400, "INVALID_REQUEST", "Send exactly one file."}
			}
			haveFile = true
			upload.filename = part.FileName()
			var file io.Reader = part
			if keyed {
				file = io.TeeReader(part, fileSum)
			}
			switch strings.ToLower(filepath.Ext(upload.filename)) {
			case ".html", ".htm":
				if upload.size, err = copyLimited(filepath.Join(upload.dir, "index.html"), file, s.cfg.MaxUpload); err != nil {
					return upload, requestBodyError(err)
				}
				upload.files = 1
			case ".zip":
				// stage the ZIP beside the output directory so entries cannot collide with it
				staged, err := os.CreateTemp(staging, stagingPrefix+"*.zip")
				if err != nil {
					return upload, err
				}
				archivePath = staged.Name()
				if _, err := copyInto(staged, file, s.cfg.MaxUpload); err != nil {
					return upload, requestBodyError(err)
				}
			default:
				return upload, uploadError{400, "UNSUPPORTED_FILE", "Upload a standalone HTML file or ZIP archive."}
			}
		case "title":
			value, err := readField(part)
			if err != nil {
				return upload, err
			}
			formTitle = cleanTitle(value)
		case "expires_in":
			if upload.expiresIn, err = readField(part); err != nil {
				return upload, err
			}
		}
	}
	if !haveFile {
		return upload, uploadError{400, "FILE_REQUIRED", "An HTML or ZIP file is required."}
	}
	if keyed {
		request := fmt.Sprintf("%x %q %q %q", fileSum.Sum(nil), upload.filename, formTitle, upload.expiresIn)
		upload.digest = fmt.Sprintf("%x", sha256.Sum256([]byte(request)))
	}
	if archivePath != "" {
		archive, err := zip.OpenReader(archivePath)
		if err != nil {
			return upload, errInvalidArchive
		}
		upload.size, upload.files, err = s.extractZIP(&archive.Reader, upload.dir)
		archive.Close()
		if err != nil {
			return upload, err
		}
	}
	index := filepath.Join(upload.dir, "index.html")
	var extractedTitle string
	if archivePath != "" {
		if info, err := os.Lstat(index); err != nil || !info.Mode().IsRegular() {
			return upload, uploadError{400, "INDEX_REQUIRED", "Archive must contain an index.html file at its root."}
		}
		extractedTitle, err = validatePassiveHTMLTreeWithTitle(upload.dir, index)
	} else {
		extractedTitle, err = validateTreeDoc(upload.dir, treeDocFile{path: index, kind: "html", isIndex: true})
	}
	if err != nil {
		return upload, err
	}
	upload.title = formTitle
	if upload.title == "" {
		upload.title = extractedTitle
	}
	return upload, nil
}

func readField(part io.Reader) (string, error) {
	value, err := io.ReadAll(io.LimitReader(part, maxFieldBytes+1))
	if err != nil {
		return "", requestBodyError(err)
	}
	if len(value) > maxFieldBytes {
		return "", uploadError{400, "INVALID_REQUEST", "A form field is too long."}
	}
	return string(value), nil
}

// pass through local write failures so only malformed requests become 400s
func requestBodyError(err error) error {
	var known uploadError
	if errors.As(err, &known) {
		return err
	}
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return uploadError{413, "UPLOAD_TOO_LARGE", "Upload exceeds the configured limit."}
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		return err
	}
	return uploadError{400, "INVALID_REQUEST", "The upload body is malformed."}
}

func copyLimited(path string, source io.Reader, limit int64) (int64, error) {
	out, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o640)
	if err != nil {
		return 0, err
	}
	return copyInto(out, source, limit)
}

// multipart and ZIP readers have no sendfile path, so share their copy buffers
var copyBuffers = sync.Pool{New: func() any { return new([32 << 10]byte) }}

func copyInto(out *os.File, source io.Reader, limit int64) (int64, error) {
	buf := copyBuffers.Get().(*[32 << 10]byte)
	defer copyBuffers.Put(buf)
	// the struct hides out's ReadFrom so io.CopyBuffer uses buf.
	size, copyErr := io.CopyBuffer(struct{ io.Writer }{out}, io.LimitReader(source, limit+1), buf[:])
	closeErr := out.Close()
	if copyErr != nil || closeErr != nil {
		return size, errors.Join(copyErr, closeErr)
	}
	if size > limit {
		return size, uploadError{413, "UPLOAD_TOO_LARGE", "Upload exceeds the configured limit."}
	}
	return size, nil
}

type uploadError struct {
	status        int
	code, message string
}

func (e uploadError) Error() string { return e.message }

func writeUploadError(w http.ResponseWriter, err error) {
	var e uploadError
	if errors.As(err, &e) {
		writeError(w, e.status, e.code, e.message)
	} else {
		writeError(w, http.StatusInternalServerError, "INTERNAL", "Could not process upload.")
	}
}

func randomID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
