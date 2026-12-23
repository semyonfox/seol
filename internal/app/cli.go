package app

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
)

var managementHTTPClient = &http.Client{Timeout: 30 * time.Second}

// uploadHTTPClient allows for a full-size upload over a slow link, matching
// the server's upload read timeout.
var uploadHTTPClient = &http.Client{Timeout: uploadReadTimeout}

type commandFlags struct {
	*flag.FlagSet
	server, token *string
	json          *bool
}

func newCommandFlags(name string) commandFlags {
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	return commandFlags{
		FlagSet: flags,
		server:  flags.String("server", loadClientConfig().Server, "Seol server URL"),
		token:   flags.String("token", "", "publisher token (default: the token configured for --server)"),
		json:    flags.Bool("json", false, "print JSON"),
	}
}

func (f commandFlags) endpoint(path string) (string, error) {
	server, err := resolveServer(*f.server)
	if err != nil {
		return "", err
	}
	if *f.token == "" {
		*f.token = clientTokenFor(server)
	}
	if *f.token == "" {
		return "", errors.New("Seol token is not configured for " + server)
	}
	return server + path, nil
}

func ConfigureCLI(args []string) error {
	stored := readClientConfigFile()
	flags := flag.NewFlagSet("configure", flag.ContinueOnError)
	server := flags.String("server", stored.serverOrDefault(), "Seol server URL")
	token := flags.String("token", "", "publisher token")
	if err := flags.Parse(args); err != nil {
		return err
	}
	resolved, err := resolveServer(*server)
	if err != nil {
		return errors.New("usage: seol configure [--server URL] [--token TOKEN]")
	}
	next := clientConfig{Server: resolved, Token: *token}
	// carrying a saved token to a different server would disclose it to that host (ADR-0003)
	if next.Token == "" && stored.Token != "" {
		if sameServer(stored.serverOrDefault(), resolved) {
			next.Token = stored.Token
		} else {
			fmt.Fprintln(os.Stderr, "The server changed, so the stored token was not kept. Run seol configure --token TOKEN for the new server.")
		}
	}
	path, err := writeClientConfig(next)
	if err != nil {
		return err
	}
	fmt.Println("Saved configuration to", path)
	return nil
}

func resolveServer(server string) (string, error) {
	server = normalServer(server)
	if server == "" {
		return "", errors.New("no Seol server is configured; run: seol configure --server https://your-seol-host")
	}
	return server, nil
}

// reject arguments that could change the management route
func pathSafeID(id string) (string, error) {
	if !validID(id) {
		return "", fmt.Errorf("invalid page ID: %q", id)
	}
	return id, nil
}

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
		if status, responseBody, err = send(); err != nil {
			return err
		}
	}
	expected := http.StatusCreated
	if method == http.MethodPut {
		expected = http.StatusOK
	}
	if status != expected {
		return fmt.Errorf("request failed (%d %s): %s", status, http.StatusText(status), printable(strings.TrimSpace(string(responseBody))))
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
	return fmt.Errorf("the server may have created the page but its reply was lost. publish the same source again within a day to get it back. a server older than this CLI makes a second page, so check seol list there first: %w", err)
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
	root, err := os.OpenRoot(path)
	if err != nil {
		return "", 0, cleanup, err
	}
	defer root.Close()
	tmp, err := os.CreateTemp("", "seol-*.zip")
	if err != nil {
		return "", 0, cleanup, err
	}
	zw := zip.NewWriter(tmp)
	err = filepath.WalkDir(path, func(item string, entry os.DirEntry, walkErr error) error {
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
	if err = errors.Join(err, zw.Close(), tmp.Close()); err != nil {
		os.Remove(tmp.Name())
		return "", 0, cleanup, err
	}
	return tmp.Name(), skipped, func() { _ = os.Remove(tmp.Name()) }, nil
}

func ListCLI(args []string) error {
	flags := newCommandFlags("list")
	all := flags.Bool("all", false, "include expired and deleted pages")
	if err := flags.Parse(args); err != nil {
		return err
	}
	path := "/api/v1/pages"
	if *all {
		path += "?status=all"
	}
	body, err := flags.get(path)
	if err != nil || *flags.json {
		return err
	}
	var result struct {
		Pages []page `json:"pages"`
	}
	if err = json.Unmarshal(body, &result); err != nil {
		return err
	}
	for _, p := range result.Pages {
		printPage(p)
	}
	return nil
}

func InfoCLI(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: seol info PAGE_ID")
	}
	safeID, err := pathSafeID(args[0])
	if err != nil {
		return err
	}
	flags := newCommandFlags("info")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	body, err := flags.get("/api/v1/pages/" + safeID)
	if err != nil || *flags.json {
		return err
	}
	var p page
	if err = json.Unmarshal(body, &p); err != nil {
		return err
	}
	printPage(p)
	return nil
}

func StatsCLI(args []string) error {
	flags := newCommandFlags("stats")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: seol stats [--json]")
	}
	body, err := flags.get("/api/v1/stats")
	if err != nil || *flags.json {
		return err
	}
	var result stats
	if err := json.Unmarshal(body, &result); err != nil {
		return err
	}
	fmt.Print(formatStats(result))
	return nil
}

func (f commandFlags) get(path string) ([]byte, error) {
	endpoint, err := f.endpoint(path)
	if err != nil {
		return nil, err
	}
	body, err := clientRequest(http.MethodGet, endpoint, *f.token, nil)
	if err == nil && *f.json {
		fmt.Println(strings.TrimSpace(string(body)))
	}
	return body, err
}

func HistoryCLI(args []string) error {
	flags := flag.NewFlagSet("history", flag.ContinueOnError)
	jsonOutput := flags.Bool("json", false, "JSON output")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: seol history [--json]")
	}
	state, err := loadClientPageState()
	if err != nil {
		return err
	}
	entries := make([]clientPageEntry, 0, len(state.History))
	for _, entry := range state.History {
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].PublishedAt > entries[j].PublishedAt })
	if *jsonOutput {
		encoded, err := json.MarshalIndent(entries, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(encoded))
		return nil
	}
	for _, entry := range entries {
		fmt.Printf("%-22s  %-10s  %-20s  %s\n  %s\n", entry.ID, expiryDisplay(entry.ExpiresAt), displayTitle(entry.Title), entry.URL, printable(entry.Source))
	}
	return nil
}

func DeleteCLI(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: seol delete PAGE_ID")
	}
	safeID, err := pathSafeID(args[0])
	if err != nil {
		return err
	}
	flags := newCommandFlags("delete")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	endpoint, err := flags.endpoint("/api/v1/pages/" + safeID)
	if err != nil {
		return err
	}
	if _, err := clientRequest(http.MethodDelete, endpoint, *flags.token, nil); err != nil {
		return err
	}
	server := strings.TrimSuffix(endpoint, "/api/v1/pages/"+safeID)
	err = updateClientPageState(func(state *clientPageState) {
		state.unlinkPage(server, safeID, "")
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, "page deleted but local source state could not be updated:", err)
	}
	fmt.Println("Deleted:", safeID)
	return nil
}

func ExpiryCLI(args []string) error {
	if len(args) < 2 {
		return errors.New("usage: seol expiry PAGE_ID DURATION")
	}
	safeID, err := pathSafeID(args[0])
	if err != nil {
		return err
	}
	flags := newCommandFlags("expiry")
	if err := flags.Parse(args[2:]); err != nil {
		return err
	}
	endpoint, err := flags.endpoint("/api/v1/pages/" + safeID)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]string{"expires_in": args[1]})
	if err != nil {
		return err
	}
	body, err := clientRequest(http.MethodPatch, endpoint, *flags.token, payload)
	if err != nil {
		return err
	}
	if *flags.json {
		fmt.Println(strings.TrimSpace(string(body)))
		return nil
	}
	var p page
	if err := json.Unmarshal(body, &p); err != nil {
		return err
	}
	fmt.Printf("Expires: %s\n", expiryDisplay(p.ExpiresAt))
	return nil
}

func clientRequest(method, url, token string, body []byte) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := managementHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	responseBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("request failed (%s): %s", resp.Status, printable(strings.TrimSpace(string(responseBody))))
	}
	return responseBody, nil
}

// control characters in a server response can be interpreted by the terminal
func printable(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, value)
}

func displayTitle(title string) string {
	if title == "" {
		return "-"
	}
	return printable(title)
}

func printPage(p page) {
	fmt.Printf("%-22s  %-8s  %-10s  %-20s  %s\n", p.ID, printable(p.Status), expiryDisplay(p.ExpiresAt), displayTitle(p.Title), printable(p.URL))
}

func formatStats(result stats) string {
	nearest := "none"
	if result.NearestExpiry != nil {
		nearest = expiryDisplay(result.NearestExpiry)
	}
	return fmt.Sprintf("Active pages:   %d\nExpired pages:  %d\nDeleted pages:  %d\nStored content: %s across %d files\nNearest expiry: %s\n",
		result.ActivePages, result.ExpiredPages, result.DeletedPages, formatBytes(result.StoredBytes), result.StoredFiles, nearest)
}

func formatBytes(value int64) string {
	const unit = int64(1024)
	if value < unit {
		return fmt.Sprintf("%d B", value)
	}
	divisor, suffix := unit, "KiB"
	for _, next := range []string{"MiB", "GiB", "TiB"} {
		if value < divisor*unit {
			break
		}
		divisor *= unit
		suffix = next
	}
	return fmt.Sprintf("%.1f %s", float64(value)/float64(divisor), suffix)
}

func expiryDisplay(value *string) string {
	if value == nil {
		return "never"
	}
	expires, err := time.Parse(time.RFC3339, *value)
	if err != nil {
		return printable(*value)
	}
	remaining := time.Until(expires)
	if remaining <= 0 {
		return "expired"
	}
	if remaining >= 24*time.Hour {
		return fmt.Sprintf("%dd%dh", int(remaining/(24*time.Hour)), int((remaining%(24*time.Hour))/time.Hour))
	}
	if remaining >= time.Hour {
		return fmt.Sprintf("%dh%dm", int(remaining/time.Hour), int((remaining%time.Hour)/time.Minute))
	}
	return fmt.Sprintf("%dm", max(1, int(remaining/time.Minute)))
}
