package markdown

import (
	"bytes"
	"strings"
)

type Frontmatter struct {
	Title    string
	Eyebrow  string
	Subtitle string
	TOC      string
}

func parseFrontmatter(src []byte) (Frontmatter, []byte) {
	var fm Frontmatter
	trimmed := bytes.TrimPrefix(src, []byte("\xef\xbb\xbf"))
	if !bytes.HasPrefix(trimmed, []byte("---\n")) && !bytes.HasPrefix(trimmed, []byte("---\r\n")) {
		return fm, trimmed
	}
	rest := trimmed[4:]
	if bytes.HasPrefix(trimmed, []byte("---\r\n")) {
		rest = trimmed[5:]
	}
	var block []byte
	var body []byte
	found := false
	for idx := 0; idx < len(rest); {
		nl := bytes.IndexByte(rest[idx:], '\n')
		var line []byte
		next := len(rest)
		if nl >= 0 {
			line = rest[idx : idx+nl]
			next = idx + nl + 1
		} else {
			line = rest[idx:]
		}
		clean := bytes.TrimSuffix(line, []byte("\r"))
		if bytes.Equal(bytes.TrimSpace(clean), []byte("---")) {
			block = rest[:idx]
			body = rest[next:]
			found = true
			break
		}
		idx = next
	}
	if !found {
		return fm, trimmed
	}
	for _, rawLine := range strings.Split(string(block), "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.ToLower(strings.TrimSpace(key))
		val = unquoteFrontmatter(strings.TrimSpace(val))
		switch key {
		case "title":
			fm.Title = val
		case "eyebrow", "kicker":
			fm.Eyebrow = val
		case "subtitle", "meta", "description":
			fm.Subtitle = val
		case "toc":
			fm.TOC = strings.ToLower(val)
		}
	}
	return fm, body
}

func unquoteFrontmatter(v string) string {
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return v[1 : len(v)-1]
		}
	}
	return v
}
