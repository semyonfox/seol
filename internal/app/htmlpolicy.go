package app

import (
	"bufio"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/net/html"
)

var activeHTMLTags = map[string]bool{
	"base":     true,
	"embed":    true,
	"form":     true,
	"frame":    true,
	"frameset": true,
	"iframe":   true,
	"object":   true,
	"textarea": true,
}

var allowedInputTypes = map[string]bool{
	"button":   true,
	"checkbox": true,
	"color":    true,
	"radio":    true,
	"range":    true,
}

type treeDocFile struct {
	path    string
	kind    string
	isIndex bool
}

func validatePassiveHTMLTree(root string) error {
	_, err := validatePassiveHTMLTreeWithTitle(root, "")
	return err
}

func validatePassiveHTMLTreeWithTitle(root, indexPath string) (string, error) {
	var docs []treeDocFile
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		kind := documentKind(entry.Name())
		if kind == "" {
			return nil
		}
		docs = append(docs, treeDocFile{
			path:    path,
			kind:    kind,
			isIndex: indexPath != "" && path == indexPath,
		})
		return nil
	})
	if err != nil {
		return "", err
	}
	if len(docs) == 0 {
		return "", nil
	}
	if len(docs) == 1 {
		return validateTreeDoc(root, docs[0])
	}
	type docResult struct {
		title string
		err   error
	}
	results := make([]docResult, len(docs))
	workers := min(len(docs), runtime.GOMAXPROCS(0))
	jobs := make(chan int, len(docs))
	for i := range docs {
		jobs <- i
	}
	close(jobs)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for i := range jobs {
				title, err := validateTreeDoc(root, docs[i])
				results[i] = docResult{title: title, err: err}
			}
		}()
	}
	wg.Wait()
	var indexTitle string
	for i, res := range results {
		if res.err != nil {
			return "", res.err
		}
		if docs[i].isIndex {
			indexTitle = res.title
		}
	}
	return indexTitle, nil
}

func validateTreeDoc(root string, doc treeDocFile) (string, error) {
	var reason, title string
	var err error
	if doc.kind == "html" {
		reason, title, err = passiveHTMLViolationAndTitle(doc.path, doc.isIndex)
	} else {
		reason, err = passiveXMLViolation(doc.path)
	}
	if err != nil {
		return "", err
	}
	if reason != "" {
		relative, _ := filepath.Rel(root, doc.path)
		return "", uploadError{400, "ACTIVE_HTML", fmt.Sprintf("%s contains %s; Seol accepts contained HTML only.", filepath.ToSlash(relative), reason)}
	}
	return title, nil
}

func passiveHTMLViolation(path string) (string, error) {
	reason, _, err := passiveHTMLViolationAndTitle(path, false)
	return reason, err
}

var htmlBufReaders = sync.Pool{
	New: func() any { return bufio.NewReaderSize(nil, 32<<10) },
}

func passiveHTMLViolationAndTitle(path string, wantTitle bool) (string, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", "", err
	}
	defer file.Close()
	br := htmlBufReaders.Get().(*bufio.Reader)
	br.Reset(file)
	defer func() {
		br.Reset(nil)
		htmlBufReaders.Put(br)
	}()
	return passiveHTMLViolationReader(br, wantTitle)
}

func equalFoldASCII(b []byte, lower string) bool {
	if len(b) != len(lower) {
		return false
	}
	for i := 0; i < len(b); i++ {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

func containsFoldASCII(haystack []byte, needleLower string) bool {
	n := len(needleLower)
	if n == 0 || len(haystack) < n {
		return false
	}
	first := needleLower[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	limit := len(haystack) - n
	for i := 0; i <= limit; i++ {
		c := haystack[i]
		if c != first && c != firstUpper {
			continue
		}
		match := true
		for j := 1; j < n; j++ {
			hc := haystack[i+j]
			if hc >= 'A' && hc <= 'Z' {
				hc += 'a' - 'A'
			}
			if hc != needleLower[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func rawStartTagParts(raw []byte) (name, attrs []byte, ok bool) {
	if len(raw) < 2 || raw[0] != '<' {
		return nil, nil, false
	}
	i := 1
	for i < len(raw) {
		c := raw[i]
		if c == 0 {
			return nil, nil, false
		}
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '/' || c == '>' {
			break
		}
		i++
	}
	if i == 1 {
		return nil, nil, false
	}
	return raw[1:i], raw[i:], true
}

func isSensitiveHTMLTag(name []byte, wantTitle bool) bool {
	switch len(name) {
	case 4:
		return equalFoldASCII(name, "base") || equalFoldASCII(name, "form") || equalFoldASCII(name, "meta")
	case 5:
		return equalFoldASCII(name, "embed") || equalFoldASCII(name, "frame") || equalFoldASCII(name, "input") || (wantTitle && equalFoldASCII(name, "title"))
	case 6:
		return equalFoldASCII(name, "iframe") || equalFoldASCII(name, "object") || equalFoldASCII(name, "script")
	case 8:
		return equalFoldASCII(name, "frameset") || equalFoldASCII(name, "textarea")
	default:
		return false
	}
}

func passiveHTMLViolationReader(r io.Reader, wantTitle bool) (string, string, error) {
	tokenizer := html.NewTokenizer(r)
	inTitle := false
	gotTitle := !wantTitle
	var titleBuf strings.Builder
	for {
		tokenType := tokenizer.Next()
		if tokenType == html.ErrorToken {
			if errors.Is(tokenizer.Err(), io.EOF) {
				return "", cleanTitle(titleBuf.String()), nil
			}
			return "", "", tokenizer.Err()
		}
		if !gotTitle {
			switch tokenType {
			case html.EndTagToken:
				if inTitle {
					rawEnd, _ := tokenizer.TagName()
					if string(rawEnd) == "title" {
						inTitle = false
						gotTitle = true
					}
				}
				continue
			case html.TextToken:
				if inTitle && titleBuf.Len() < 512 {
					titleBuf.Write(tokenizer.Text())
				}
				continue
			}
		}
		if tokenType != html.StartTagToken && tokenType != html.SelfClosingTagToken {
			continue
		}
		if rawName, rawAttrs, ok := rawStartTagParts(tokenizer.Raw()); ok && !isSensitiveHTMLTag(rawName, !gotTitle) {
			if bytes.IndexByte(rawAttrs, '&') < 0 && !containsFoldASCII(rawAttrs, "action") && !containsFoldASCII(rawAttrs, "javascript:") {
				continue
			}
		}
		// TagName and TagAttr normalise names and values without allocating strings per tag
		rawTag, moreAttr := tokenizer.TagName()
		tag := string(rawTag)
		if !gotTitle && tag == "title" && tokenType == html.StartTagToken {
			inTitle = true
		}
		if activeHTMLTags[tag] {
			return "<" + tag + ">", "", nil
		}
		metaRefresh := false
		inputType := ""
		scriptType := ""
		externalScript := false
		for moreAttr {
			var key, raw []byte
			key, raw, moreAttr = tokenizer.TagAttr()
			name := string(key)
			value := ""
			switch name {
			case "type", "href", "src", "xlink:href", "action", "formaction", "http-equiv":
				value = strings.TrimSpace(strings.ToLower(string(raw)))
			}
			if tag == "input" && name == "type" {
				inputType = value
			}
			if tag == "script" && name == "type" {
				scriptType = value
			}
			if tag == "script" && (name == "src" || name == "href" || name == "xlink:href") {
				externalScript = true
			}
			if (name == "href" || name == "src" || name == "xlink:href" || name == "action" || name == "formaction") && strings.HasPrefix(value, "javascript:") {
				return "a javascript: URL", "", nil
			}
			if name == "action" || name == "formaction" {
				return name + " submission target", "", nil
			}
			if tag == "meta" && name == "http-equiv" && value == "refresh" {
				metaRefresh = true
			}
		}
		if metaRefresh {
			return "a meta refresh", "", nil
		}
		if tag == "input" && !allowedInputTypes[inputType] {
			if inputType == "" {
				inputType = "text"
			}
			return fmt.Sprintf("<input type=%q>", inputType), "", nil
		}
		if tag == "script" {
			if externalScript {
				return "an external <script src>", "", nil
			}
			if !classicScriptType(scriptType) {
				return fmt.Sprintf("<script type=%q>", scriptType), "", nil
			}
		}
	}
}

// parse XML separately because the HTML tokeniser hides some markup in
// raw-text elements and does not resolve XML namespaces (ADR-0002)
func documentKind(name string) string {
	extension := strings.ToLower(filepath.Ext(name))
	switch extension {
	case ".html", ".htm":
		return "html"
	case ".xhtml", ".xht", ".svg", ".xml", ".xsl", ".xslt":
		return "xml"
	}
	mediaType := extensionMediaType(extension)
	switch {
	case mediaType == "text/html":
		return "html"
	case mediaType == "text/xml" || mediaType == "application/xml" || mediaType == "application/xhtml+xml" || mediaType == "image/svg+xml" || strings.HasSuffix(mediaType, "+xml"):
		return "xml"
	default:
		return ""
	}
}

func extensionMediaType(extension string) string {
	mediaType, _, err := mime.ParseMediaType(mime.TypeByExtension(extension))
	if err != nil {
		return mime.TypeByExtension(extension)
	}
	return mediaType
}

func classicScriptType(value string) bool {
	if value == "" {
		return true
	}
	if mediaType, _, err := mime.ParseMediaType(value); err == nil {
		value = mediaType
	}
	switch value {
	case "text/javascript", "application/javascript", "text/ecmascript", "application/ecmascript":
		return true
	default:
		return false
	}
}

func passiveXMLViolation(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	decoder := xml.NewDecoder(file)
	decoder.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) {
		switch strings.ToLower(charset) {
		case "utf-8", "utf8", "us-ascii":
			return input, nil
		default:
			return nil, fmt.Errorf("unsupported XML charset %s", charset)
		}
	}
	for {
		token, err := decoder.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return "", nil
			}
			return "", uploadError{400, "ACTIVE_HTML", "Document is not well-formed XML."}
		}
		switch element := token.(type) {
		case xml.Directive:
			directive := strings.ToLower(strings.TrimSpace(string(element)))
			if strings.HasPrefix(directive, "doctype") && strings.Contains(directive, "[") {
				return "a document type with an internal subset", nil
			}
		case xml.ProcInst:
			if strings.EqualFold(element.Target, "xml-stylesheet") {
				return "an XML stylesheet", nil
			}
		case xml.StartElement:
			if reason := xmlStartViolation(element); reason != "" {
				return reason, nil
			}
		}
	}
}

func xmlStartViolation(element xml.StartElement) string {
	tag := strings.ToLower(element.Name.Local)
	if activeHTMLTags[tag] {
		return "<" + tag + ">"
	}
	metaRefresh := false
	inputType := ""
	scriptType := ""
	externalScript := false
	for _, attribute := range element.Attr {
		name := strings.ToLower(attribute.Name.Local)
		value := strings.TrimSpace(strings.ToLower(attribute.Value))
		if tag == "input" && name == "type" {
			inputType = value
		}
		if tag == "script" && name == "type" {
			scriptType = value
		}
		if tag == "script" && (name == "src" || name == "href") {
			externalScript = true
		}
		if (name == "href" || name == "src" || name == "action" || name == "formaction") && strings.HasPrefix(value, "javascript:") {
			return "a javascript: URL"
		}
		if name == "action" || name == "formaction" {
			return name + " submission target"
		}
		if tag == "meta" && name == "http-equiv" && value == "refresh" {
			metaRefresh = true
		}
	}
	if metaRefresh {
		return "a meta refresh"
	}
	if tag == "input" && !allowedInputTypes[inputType] {
		if inputType == "" {
			inputType = "text"
		}
		return fmt.Sprintf("<input type=%q>", inputType)
	}
	if tag == "script" {
		if externalScript {
			return "an external <script src>"
		}
		if !classicScriptType(scriptType) {
			return fmt.Sprintf("<script type=%q>", scriptType)
		}
	}
	return ""
}

// strip control characters before titles reach terminals through seol list
func cleanTitle(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, value)
	value = strings.Join(strings.Fields(value), " ")
	runes := []rune(value)
	if len(runes) > 120 {
		value = string(runes[:120])
	}
	return value
}

func extractHTMLTitle(path string) string {
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	tokenizer := html.NewTokenizer(io.LimitReader(file, 128<<10))
	inTitle := false
	var title strings.Builder
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return cleanTitle(title.String())
		case html.StartTagToken:
			name, _ := tokenizer.TagName()
			if strings.EqualFold(string(name), "title") {
				inTitle = true
			}
		case html.EndTagToken:
			name, _ := tokenizer.TagName()
			if strings.EqualFold(string(name), "title") {
				return cleanTitle(title.String())
			}
		case html.TextToken:
			if inTitle {
				title.Write(tokenizer.Text())
			}
		}
	}
}
