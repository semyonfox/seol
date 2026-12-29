package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"
)

var managementHTTPClient = &http.Client{Timeout: 30 * time.Second}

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
	var result struct {
		Pages []page `json:"pages"`
	}
	return flags.show(path, &result, func() {
		for _, p := range result.Pages {
			printPage(p)
		}
	})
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
	var p page
	return flags.show("/api/v1/pages/"+safeID, &p, func() { printPage(p) })
}

func StatsCLI(args []string) error {
	flags := newCommandFlags("stats")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("usage: seol stats [--json]")
	}
	var result stats
	return flags.show("/api/v1/stats", &result, func() { fmt.Print(formatStats(result)) })
}

// display runs once result is filled in, and not at all with --json
func (f commandFlags) show(path string, result any, display func()) error {
	endpoint, err := f.endpoint(path)
	if err != nil {
		return err
	}
	body, err := clientRequest(http.MethodGet, endpoint, *f.token, nil)
	if err != nil {
		return err
	}
	if *f.json {
		fmt.Println(strings.TrimSpace(string(body)))
		return nil
	}
	if err := json.Unmarshal(body, result); err != nil {
		return err
	}
	display()
	return nil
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
	var p page
	replyErr := json.Unmarshal(body, &p)
	if replyErr == nil && p.ID == safeID && confirmsExpiry(p) {
		server := strings.TrimSuffix(endpoint, "/api/v1/pages/"+safeID)
		err = updateClientPageState(func(state *clientPageState) {
			state.setExpiry(server, safeID, p.ExpiresAt)
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "expiry changed but local history could not be updated:", err)
		}
	} else {
		fmt.Fprintln(os.Stderr, "The server accepted the change, but its reply does not confirm the new expiry, so local history was left as it was. Check it with: seol info", safeID)
	}
	if *flags.json {
		fmt.Println(strings.TrimSpace(string(body)))
		return nil
	}
	if replyErr != nil {
		return replyErr
	}
	fmt.Printf("Expires: %s\n", expiryDisplay(p.ExpiresAt))
	return nil
}

func confirmsExpiry(p page) bool {
	if p.ExpiresAt == nil {
		neverExpires := p.TTLSeconds < 0
		return neverExpires
	}
	_, err := time.Parse(time.RFC3339, *p.ExpiresAt)
	return err == nil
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
