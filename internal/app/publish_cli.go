package app

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// uploadHTTPClient allows for a full-size upload over a slow link, matching
// the server's upload read timeout.
var uploadHTTPClient = &http.Client{Timeout: uploadReadTimeout}

func UploadCLI(args []string) error { return uploadCommand(http.MethodPost, "", args) }

func ReplaceCLI(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: seol replace PAGE_ID [options] FILE_OR_DIRECTORY")
	}
	return uploadCommand(http.MethodPut, args[0], args[1:])
}

func uploadCommand(method, id string, args []string) error {
	flags := newCommandFlags(strings.ToLower(method))
	quiet := flags.Bool("quiet", false, "print only the URL")
	expires := flags.String("expires", "", "expiry such as 7d or never")
	title := flags.String("title", "", "page title")
	forceNew := flags.Bool("new", false, "create a new page instead of updating the page remembered for this source")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 1 {
		return errors.New("provide one HTML file, Markdown file, ZIP archive, or directory")
	}
	pagesEndpoint, err := flags.endpoint("/api/v1/pages")
	if err != nil {
		return err
	}
	server := strings.TrimSuffix(pagesEndpoint, "/api/v1/pages")
	source, err := canonicalSourcePath(flags.Arg(0))
	if err != nil {
		return err
	}
	stateKey := server + "\n" + source
	unlock, err := lockSource(stateKey)
	if err != nil {
		return fmt.Errorf("nothing was published because local source state cannot be written: %w", err)
	}
	defer unlock()
	state, err := loadClientPageState()
	if err != nil {
		return err
	}
	remembered := false
	if method == http.MethodPost && !*forceNew {
		if rememberedID := state.Pages[stateKey]; rememberedID != "" {
			method, id, remembered = http.MethodPut, rememberedID, true
		}
	}
	body, contentType, err := uploadBody(source, map[string]string{"expires_in": *expires, "title": *title})
	if err != nil {
		return err
	}
	if method == http.MethodPut {
		if id, err = pathSafeID(id); err != nil {
			return err
		}
	}
	send := func() (int, []byte, error) {
		if method == http.MethodPut {
			return sendUpload(method, pagesEndpoint+"/"+id+"/content", *flags.token, "", body, contentType)
		}
		key, err := pendingPublishKey(stateKey)
		if err != nil {
			return 0, nil, fmt.Errorf("nothing was published because local source state cannot be written: %w", err)
		}
		return sendUpload(method, pagesEndpoint, *flags.token, key, body, contentType)
	}
	status, responseBody, err := send()
	if err != nil {
		return err
	}
	if remembered && pageGone(status, responseBody) {
		// publishing a source should give it a working link again
		fmt.Fprintln(os.Stderr, "The page remembered for this source has expired or was deleted, so a new page was created.")
		method = http.MethodPost
		if status, responseBody, err = send(); err != nil {
			return err
		}
	}
	if created := earlierPublish(status, responseBody); method == http.MethodPost && created != "" {
		// the source changed after a publish whose reply was lost. remember that page
		// first, because replacing it spends the key
		if err := updateClientPageState(func(state *clientPageState) {
			state.Pages[stateKey] = created
			delete(state.PendingKeys, stateKey)
		}); err != nil {
			return err
		}
		method, id = http.MethodPut, created
		status, responseBody, err = send()
		if err == nil && status != http.StatusOK {
			err = uploadRefused(status, responseBody)
		}
		if err != nil {
			return fmt.Errorf("found page %s from the earlier publish, but updating it may have failed. publish the same source again without --new to finish. --new would make another page: %w", created, err)
		}
	}
	expected := http.StatusCreated
	if method == http.MethodPut {
		expected = http.StatusOK
	}
	if status != expected {
		return uploadRefused(status, responseBody)
	}
	var p page
	if err = json.Unmarshal(responseBody, &p); err != nil {
		return err
	}
	if !validID(p.ID) || p.URL == "" || (method == http.MethodPut && p.ID != id) {
		return errors.New("the server's reply does not describe the published page, so local source state was left as it was")
	}
	var unlinked []string
	err = updateClientPageState(func(state *clientPageState) {
		unlinked = state.unlinkPage(server, p.ID, stateKey)
		state.Pages[stateKey] = p.ID
		if method == http.MethodPost {
			delete(state.PendingKeys, stateKey)
		}
		state.History[stateKey] = clientPageEntry{
			ID:          p.ID,
			URL:         p.URL,
			Server:      server,
			Source:      source,
			Title:       p.Title,
			PublishedAt: time.Now().UTC().Format(time.RFC3339),
			ExpiresAt:   p.ExpiresAt,
		}
	})
	if err != nil {
		return fmt.Errorf("published %s but local source state could not be saved, so update it with seol replace %s: %w", printable(p.URL), p.ID, err)
	}
	for _, old := range unlinked {
		fmt.Fprintf(os.Stderr, "%s no longer updates this page. Publishing it again creates a new one.\n", printable(old))
	}
	switch {
	case *flags.json:
		fmt.Println(strings.TrimSpace(string(responseBody)))
	case *quiet:
		fmt.Println(p.URL)
	default:
		action := "Published"
		if method == http.MethodPut {
			action = "Updated"
		}
		fmt.Printf("%s: %s\nID: %s\nExpires: %s\n", action, p.URL, p.ID, expiryDisplay(p.ExpiresAt))
	}
	return nil
}

func uploadRefused(status int, body []byte) error {
	return fmt.Errorf("request failed (%d %s): %s", status, http.StatusText(status), printable(strings.TrimSpace(string(body))))
}

type errorReply struct {
	Error struct {
		Code   string `json:"code"`
		PageID string `json:"page_id"`
	} `json:"error"`
}

// a proxy answers its own 404 while Seol restarts, and the page is still there
func pageGone(status int, body []byte) bool {
	var reply errorReply
	return status == http.StatusNotFound && json.Unmarshal(body, &reply) == nil && reply.Error.Code == "NOT_FOUND"
}

func earlierPublish(status int, body []byte) string {
	var reply errorReply
	if status != http.StatusConflict || json.Unmarshal(body, &reply) != nil || reply.Error.Code != keyReusedCode || !validID(reply.Error.PageID) {
		return ""
	}
	return reply.Error.PageID
}

// uploadBody builds the multipart request once, so a retry can resend it.
func uploadBody(source string, fields map[string]string) ([]byte, string, error) {
	info, err := os.Stat(source)
	if err != nil {
		return nil, "", err
	}
	var path string
	var inMemory []byte
	var uploadName string
	var skipped int
	var cleanup func()
	if !info.IsDir() && isMarkdownPath(source) {
		path, inMemory, uploadName, cleanup, err = prepareMarkdownUpload(source, fields["title"])
	} else {
		path, skipped, cleanup, err = uploadPath(source)
		uploadName = filepath.Base(source)
		if path != source {
			uploadName += ".zip"
		}
	}
	if err != nil {
		return nil, "", err
	}
	defer cleanup()
	if skipped > 0 {
		fmt.Fprintf(os.Stderr, "Skipped %d hidden file(s) or folder(s) whose names start with a dot.\n", skipped)
	}
	var body bytes.Buffer
	if inMemory != nil {
		body.Grow(len(inMemory) + 512)
	}
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", uploadName)
	if err != nil {
		return nil, "", err
	}
	if inMemory != nil {
		if _, err = part.Write(inMemory); err != nil {
			return nil, "", err
		}
	} else {
		file, err := os.Open(path)
		if err != nil {
			return nil, "", err
		}
		defer file.Close()
		if _, err = io.Copy(part, file); err != nil {
			return nil, "", err
		}
	}
	for name, value := range fields {
		if value != "" {
			if err := writer.WriteField(name, value); err != nil {
				return nil, "", err
			}
		}
	}
	if err = writer.Close(); err != nil {
		return nil, "", err
	}
	return body.Bytes(), writer.FormDataContentType(), nil
}

func sendUpload(method, endpoint, token, publishKey string, body []byte, contentType string) (int, []byte, error) {
	req, err := http.NewRequest(method, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+token)
	if publishKey != "" {
		req.Header.Set(publishKeyHeader, publishKey)
	}
	resp, err := uploadHTTPClient.Do(req)
	if err != nil {
		return 0, nil, lostReply(method, err)
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(resp.Body)
	return resp.StatusCode, responseBody, lostReply(method, err)
}

// older servers ignore the publish key, so publishing again there makes a second page
func lostReply(method string, err error) error {
	var network *net.OpError
	if err == nil || method != http.MethodPost || (errors.As(err, &network) && network.Op == "dial") {
		return err
	}
	return fmt.Errorf("the server may have created the page but its reply was lost. run the same command again within a day to get it back, and keep --new if you used it. a server older than this CLI makes a second page, so check seol list there first: %w", err)
}

// omit hidden directory entries so .env files and Git metadata stay out of public uploads
func uploadPath(path string) (upload string, skipped int, cleanup func(), err error) {
	cleanup = func() {}
	info, err := os.Stat(path)
	if err != nil {
		return "", 0, cleanup, err
	}
	if !info.IsDir() {
		return path, 0, cleanup, nil
	}
	if _, err := os.Stat(filepath.Join(path, "index.html")); err != nil {
		return "", 0, cleanup, errors.New("directory must contain index.html at its root")
	}
	archive, err := writeTempZIP(path, func(zw *zip.Writer, root *os.Root) error {
		return filepath.WalkDir(path, func(item string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if item != path && strings.HasPrefix(entry.Name(), ".") {
				skipped++
				if entry.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if entry.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(path, item)
			if err != nil {
				return err
			}
			return addFileToZIP(zw, root, filepath.ToSlash(rel))
		})
	})
	if err != nil {
		return "", 0, cleanup, err
	}
	return archive, skipped, func() { _ = os.Remove(archive) }, nil
}
