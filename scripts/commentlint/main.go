package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/scanner"
	"go/token"
	"log"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

const baselinePath = ".comment-baseline"

var (
	cssTokens = regexp.MustCompile(`"([^"\\]|\\.)*"|'([^'\\]|\\.)*'|/\*(?s:.*?)\*/`)
	jsTokens  = regexp.MustCompile(cssTokens.String() + "|\x60([^\x60\\\\]|\\\\(?s:.))*\x60" +
		`|//[^\n]*`)
	hashTokens = regexp.MustCompile(`(?m)"([^"\\]|\\.)*"|'[^']*'|(^|[ \t])#[^\n]*`)
	generated  = regexp.MustCompile(`(?i)^(@generated\b|code generated .*do not edit|auto-?generated\b)`)
	exempt     = regexp.MustCompile(`^(ADR-[0-9]{4}\b|go:\w|\+build\b|line |export |indirect$|eslint(?:-[\w-]+)?\b|@ts-(?:expect-error|ignore|check|nocheck)\b|nolint\b|pragma\b|SPDX-License-Identifier:|[Cc]opyright\b)`)
)

func main() {
	log.SetFlags(0)
	printCounts := flag.Bool("print", false, "print current comment counts without reading the baseline")
	flag.Parse()

	files, err := exec.Command("git", "ls-files", "-z", "--cached").Output()
	if err != nil {
		log.Fatal(err)
	}
	counts := make(map[string]int)
	for _, name := range strings.Split(string(files), "\x00") {
		kind := sourceKind(name)
		if kind == "" {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			log.Fatal(err)
		}
		if count := countComments(kind, data); count != 0 {
			counts[name] = count
		}
	}
	names := sortedPaths(counts)
	if *printCounts {
		for _, name := range names {
			fmt.Printf("%d %s\n", counts[name], name)
		}
		return
	}

	baseline, err := readBaseline()
	if err != nil {
		log.Fatal(err)
	}
	for name := range baseline {
		if counts[name] == 0 {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	failed := false
	for _, name := range names {
		actual, expected := counts[name], baseline[name]
		switch {
		case actual > expected:
			fmt.Fprintf(os.Stderr, "%s: %d comment lines (baseline %d). Remove the extra comments or explain a baseline increase in the PR.\n", name, actual, expected)
		case actual < expected:
			fmt.Fprintf(os.Stderr, "%s: %d comment lines (baseline %d). Lower or remove the entry in %s.\n", name, actual, expected, baselinePath)
		default:
			continue
		}
		failed = true
	}
	if failed {
		os.Exit(1)
	}
}

func sortedPaths(counts map[string]int) []string {
	names := make([]string, 0, len(counts))
	for name := range counts {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func readBaseline() (map[string]int, error) {
	data, err := os.ReadFile(baselinePath)
	if err != nil {
		return nil, err
	}
	counts := make(map[string]int)
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		number, name, _ := strings.Cut(line, " ")
		count, err := strconv.Atoi(number)
		if err != nil || count < 1 || name == "" || counts[name] != 0 {
			return nil, fmt.Errorf("%s: invalid or duplicate entry %q", baselinePath, line)
		}
		counts[name] = count
	}
	return counts, nil
}

func sourceKind(name string) string {
	for _, part := range strings.Split(name, "/") {
		switch part {
		case "vendor", "third_party", "node_modules", "testdata", "fixtures", "generated", "dist", "build":
			return ""
		}
	}
	for _, suffix := range []string{".pb.go", "_gen.go", ".min.js", ".min.css"} {
		if strings.HasSuffix(name, suffix) {
			return ""
		}
	}
	if strings.Contains(path.Base(name), ".gen.") || strings.Contains(path.Base(name), "_generated.") {
		return ""
	}
	switch path.Base(name) {
	case "go.mod":
		return "go"
	case "Makefile", "Dockerfile", ".env.example", ".dockerignore", ".gitignore", "token-baseline.txt":
		return "hash"
	}
	if strings.HasPrefix(name, ".githooks/") && path.Ext(name) == "" {
		return "hash"
	}
	switch path.Ext(name) {
	case ".go":
		return "go"
	case ".sh", ".bash", ".yaml", ".yml":
		return "hash"
	case ".html", ".svg":
		return "markup"
	case ".css":
		return "css"
	case ".js", ".cjs", ".mjs":
		return "js"
	}
	return ""
}

func countComments(kind string, data []byte) int {
	count := 0
	isGenerated := false
	add := func(offset int, raw string) {
		body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(strings.TrimLeft(raw, "/#*!<- "), "*/"), "-->"))
		if offset < 2048 && generated.MatchString(body) {
			isGenerated = true
		}
		if exempt.MatchString(body) || offset == 0 && strings.HasPrefix(raw, "#!") ||
			strings.HasPrefix(raw, "//go:") || strings.HasPrefix(raw, "# syntax=") {
			return
		}
		count += 1 + strings.Count(raw, "\n")
	}
	switch kind {
	case "go":
		var lexer scanner.Scanner
		file := token.NewFileSet().AddFile("", -1, len(data))
		lexer.Init(file, data, nil, scanner.ScanComments)
		for {
			pos, kind, value := lexer.Scan()
			if kind == token.EOF {
				break
			}
			if kind == token.COMMENT {
				add(file.Offset(pos), value)
			}
		}
	case "markup":
		markupComments(data, add)
	default:
		tokenComments(kind, data, add)
	}
	if isGenerated {
		return 0
	}
	return count
}

func tokenComments(kind string, data []byte, add func(int, string)) {
	tokens := cssTokens
	switch kind {
	case "hash":
		tokens = hashTokens
	case "js":
		tokens = jsTokens
	}
	for _, span := range tokens.FindAllIndex(data, -1) {
		raw := strings.TrimLeft(string(data[span[0]:span[1]]), " \t")
		if strings.HasPrefix(raw, "#") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "/*") {
			add(span[1]-len(raw), raw)
		}
	}
}

func markupComments(data []byte, add func(int, string)) {
	lexer := html.NewTokenizer(bytes.NewReader(data))
	offset := 0
	rawText := ""
	for {
		kind := lexer.Next()
		raw := lexer.Raw()
		switch kind {
		case html.ErrorToken:
			return
		case html.CommentToken:
			if bytes.HasPrefix(raw, []byte("<!--")) {
				add(offset, string(raw))
			}
		case html.StartTagToken:
			name, _ := lexer.TagName()
			switch string(name) {
			case "style":
				rawText = "css"
			case "script":
				rawText = "js"
			}
		case html.EndTagToken:
			rawText = ""
		case html.TextToken:
			if rawText != "" {
				tokenComments(rawText, raw, func(index int, comment string) {
					add(offset+index, comment)
				})
			}
		}
		offset += len(raw)
	}
}
