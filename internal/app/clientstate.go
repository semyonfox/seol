package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type clientConfig struct{ Server, Token string }

// defaultServer is the instance a client talks to when nothing else is
// configured. Forks and self-hosters can point their own builds elsewhere with
// -ldflags "-X github.com/semyonfox/seol/internal/app.defaultServer=https://host".
var defaultServer = "https://seol.semyon.ie"

func loadClientConfig() clientConfig {
	server := os.Getenv("SEOL_SERVER")
	if server == "" {
		server = readClientConfigFile().Server
	}
	// An explicitly configured server always wins; the default only applies
	// when the environment and the config file are both silent.
	if server == "" {
		server = defaultServer
	}
	return clientConfig{Server: server, Token: clientTokenFor(server)}
}

// clientTokenFor picks the token to send to server. SEOL_TOKEN is the user's
// explicit choice for this run. A stored token is only sent to the server it
// was stored with, so pointing a command at another host cannot leak it.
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

// serverOrDefault is the server a stored token was used with. A config that
// names no server used the default one.
func (c clientConfig) serverOrDefault() string {
	if c.Server == "" {
		return defaultServer
	}
	return c.Server
}

func sameServer(a, b string) bool {
	return strings.TrimRight(strings.TrimSpace(a), "/") == strings.TrimRight(strings.TrimSpace(b), "/")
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

// writePrivateFile replaces path with an owner-only file in one rename, so a
// crash or a concurrent reader never sees it half written.
func writePrivateFile(path string, content []byte) error {
	// replace the target of a symlinked file, such as a stow-managed config,
	// rather than the link itself.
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
}

// clientPageEntry is local convenience metadata. It deliberately never stores
// uploaded content, so Seol remains a temporary handoff service.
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

// loadClientPageState reads the source-to-page map. A missing file is an empty
// state, but an unreadable one is an error: treating it as empty would make
// the next publish create duplicate pages and forget the old ones.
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
		return state, fmt.Errorf("local page state %s is unreadable (%v); fix or remove it", path, err)
	}
	if state.Pages == nil {
		state.Pages = make(map[string]string)
	}
	if state.History == nil {
		state.History = make(map[string]clientPageEntry)
	}
	return state, nil
}

// updateClientPageState reloads the state just before writing, so another
// seol process that saved in the meantime keeps its entries.
func updateClientPageState(change func(*clientPageState)) error {
	path, err := clientPageStatePath()
	if err != nil {
		return err
	}
	unlock, err := lockFile(path + ".lock")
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

// lockFile serialises seol processes that save state at the same time. A lock
// older than staleLock was left by a process that died holding it.
func lockFile(path string) (func(), error) {
	const staleLock = 30 * time.Second
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			file.Close()
			return func() { _ = os.Remove(path) }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if info, statErr := os.Stat(path); statErr == nil && time.Since(info.ModTime()) > staleLock {
			_ = os.Remove(path)
			continue
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("another seol process is holding %s", path)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func sourceStateKey(server, source string) (string, error) {
	absolute, err := canonicalSourcePath(source)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(server, "/") + "\n" + absolute, nil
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
