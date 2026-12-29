package app

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type clientConfig struct{ Server, Token string }

// self-hosted builds can override this with the linker -X flag
var defaultServer = "https://seol.semyon.ie"

func loadClientConfig() clientConfig {
	server := os.Getenv("SEOL_SERVER")
	if server == "" {
		server = readClientConfigFile().Server
	}
	if server == "" {
		server = defaultServer
	}
	return clientConfig{Server: server, Token: clientTokenFor(server)}
}

// SEOL_TOKEN is explicit for this run. Keep saved tokens bound to their
// configured server so a server override cannot disclose them (ADR-0003)
func clientTokenFor(server string) string {
	if token := os.Getenv("SEOL_TOKEN"); token != "" {
		return token
	}
	stored := readClientConfigFile()
	if sameServer(stored.serverOrDefault(), server) {
		return stored.Token
	}
	return ""
}

// a stored token without a server belongs to the default instance
func (c clientConfig) serverOrDefault() string {
	if c.Server == "" {
		return defaultServer
	}
	return c.Server
}

func sameServer(a, b string) bool {
	return normalServer(a) == normalServer(b)
}

// one spelling per server, because page entries and saved tokens are matched by it
func normalServer(server string) string {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	parsed, err := url.Parse(server)
	if err != nil || parsed.Host == "" {
		return server
	}
	parsed.Host = strings.ToLower(parsed.Host)
	switch parsed.Scheme {
	case "http":
		parsed.Host = strings.TrimSuffix(parsed.Host, ":80")
	case "https":
		parsed.Host = strings.TrimSuffix(parsed.Host, ":443")
	}
	return parsed.String()
}

func readClientConfigFile() clientConfig {
	var c clientConfig
	dir, err := clientConfigDir()
	if err != nil {
		return c
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		return c
	}
	for _, line := range strings.Split(string(data), "\n") {
		key, raw, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		value, err := strconv.Unquote(strings.TrimSpace(raw))
		if err != nil {
			continue
		}
		switch strings.TrimSpace(key) {
		case "server":
			c.Server = value
		case "token":
			c.Token = value
		}
	}
	return c
}

func writeClientConfig(c clientConfig) (string, error) {
	dir, err := clientConfigDir()
	if err != nil {
		return "", err
	}
	content := fmt.Sprintf("server = %s\n", strconv.Quote(c.Server))
	if c.Token != "" {
		content += fmt.Sprintf("token = %s\n", strconv.Quote(c.Token))
	}
	path := filepath.Join(dir, "config.toml")
	return path, writePrivateFile(path, []byte(content))
}

func clientConfigDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "seol"), nil
}

// rename an owner-only file so a crash or concurrent reader cannot see a partial write
func writePrivateFile(path string, content []byte) error {
	// keep symlinks used by configuration managers such as Stow
	if target, err := filepath.EvalSymlinks(path); err == nil {
		path = target
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	_, writeErr := tmp.Write(content)
	syncErr := tmp.Sync()
	if err := errors.Join(writeErr, syncErr, tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

type clientPageState struct {
	Pages   map[string]string          `json:"pages"`
	History map[string]clientPageEntry `json:"history"`
	// one key per source whose first publish has no saved result yet
	PendingKeys map[string]string `json:"pending_keys,omitempty"`
}

// a page follows one source. the server matters because a restored copy knows the same IDs
func (s *clientPageState) unlinkPage(server, id, keepKey string) (sources []string) {
	for key, linked := range s.Pages {
		if source, ok := strings.CutPrefix(key, server+"\n"); ok && linked == id && key != keepKey {
			delete(s.Pages, key)
			delete(s.History, key)
			sources = append(sources, source)
		}
	}
	return sources
}

func (s *clientPageState) setExpiry(server, id string, expiresAt *string) {
	for key, entry := range s.History {
		onServer, stillLinked := strings.HasPrefix(key, server+"\n"), s.Pages[key] == id
		if onServer && stillLinked && entry.ID == id {
			entry.ExpiresAt = expiresAt
			s.History[key] = entry
		}
	}
}

// keep link metadata locally without retaining uploaded content (ADR-0003)
type clientPageEntry struct {
	ID          string  `json:"id"`
	URL         string  `json:"url"`
	Server      string  `json:"server"`
	Source      string  `json:"source"`
	Title       string  `json:"title,omitempty"`
	PublishedAt string  `json:"published_at"`
	ExpiresAt   *string `json:"expires_at,omitempty"`
}

func clientPageStatePath() (string, error) {
	dir, err := clientConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "pages.json"), nil
}

// treating unreadable state as empty would orphan the old links
func loadClientPageState() (clientPageState, error) {
	state := clientPageState{Pages: make(map[string]string), History: make(map[string]clientPageEntry)}
	path, err := clientPageStatePath()
	if err != nil {
		return state, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state, nil
	}
	if err != nil {
		return state, err
	}
	// an interrupted write by an older version leaves an empty file.
	if len(bytes.TrimSpace(data)) == 0 {
		return state, nil
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("local page state %s is unreadable, fix or remove it: %w", path, err)
	}
	if state.Pages == nil {
		state.Pages = make(map[string]string)
	}
	if state.History == nil {
		state.History = make(map[string]clientPageEntry)
	}
	// older versions stored the server exactly as it was typed
	for key, id := range state.Pages {
		server, source, ok := strings.Cut(key, "\n")
		normal := normalServer(server) + "\n" + source
		if _, taken := state.Pages[normal]; !ok || taken {
			continue
		}
		state.Pages[normal] = id
		delete(state.Pages, key)
		if entry, ok := state.History[key]; ok {
			state.History[normal] = entry
			delete(state.History, key)
		}
	}
	return state, nil
}

// saved before the upload, so a retry sends the same key after a lost reply or a kill
func pendingPublishKey(stateKey string) (key string, err error) {
	err = updateClientPageState(func(state *clientPageState) {
		if key = state.PendingKeys[stateKey]; key == "" {
			key = rand.Text()
			if state.PendingKeys == nil {
				state.PendingKeys = make(map[string]string)
			}
			state.PendingKeys[stateKey] = key
		}
	})
	return key, err
}

// reload under the lock so concurrent publishers keep each other's entries
func updateClientPageState(change func(*clientPageState)) error {
	path, err := clientPageStatePath()
	if err != nil {
		return err
	}
	// not .lock, which older clients unlink when it looks stale
	unlock, err := lockFile(path + ".flock")
	if err != nil {
		return err
	}
	defer unlock()
	state, err := loadClientPageState()
	if err != nil {
		return err
	}
	change(&state)
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(path, append(data, '\n'))
}

// hold this from reading the source until its page is saved. otherwise two
// first publishes create two pages, and a slow one can put old content back.
// lock files are never removed, so sources share 256 of them
func lockSource(stateKey string) (func(), error) {
	dir, err := clientConfigDir()
	if err != nil {
		return nil, err
	}
	slot := sha256.Sum256([]byte(stateKey))
	return lockFile(filepath.Join(dir, "locks", fmt.Sprintf("%02x.flock", slot[0])))
}

var errFileLocked = errors.New("file is locked")

// the OS drops the lock when its holder exits. never remove the file, or a later writer locks a fresh one beside the holder
func lockFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	// no deadline, a paused owner still owns the lock and giving up here loses the entry
	noticeAt, noticed := time.Now().Add(2*time.Second), false
	for {
		err := tryLockFile(file)
		if err == nil {
			return func() { _ = file.Close() }, nil
		}
		if !errors.Is(err, errFileLocked) {
			_ = file.Close()
			return nil, err
		}
		if !noticed && time.Now().After(noticeAt) {
			noticed = true
			fmt.Fprintln(os.Stderr, "Waiting for another seol process to release", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func canonicalSourcePath(source string) (string, error) {
	absolute, err := filepath.Abs(source)
	if err != nil {
		return "", err
	}
	absolute, err = filepath.EvalSymlinks(absolute)
	if err != nil {
		return "", err
	}
	return filepath.Clean(absolute), nil
}
