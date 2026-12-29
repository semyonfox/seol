package app

import (
	"cmp"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode"
)

type tagRule struct {
	banned bool
	check  func(elementCheck) string
}

// the HTML prescreen skips any tag missing here, so list every rule in this table
var tagRules = map[string]tagRule{
	"base":     {banned: true},
	"embed":    {banned: true},
	"form":     {banned: true},
	"frame":    {banned: true},
	"frameset": {banned: true},
	"iframe":   {banned: true},
	"input":    {check: inputViolation},
	"meta":     {check: metaViolation},
	"object":   {banned: true},
	"script":   {check: scriptViolation},
	"textarea": {banned: true},
}

var allowedInputTypes = map[string]bool{
	"button":   true,
	"checkbox": true,
	"color":    true,
	"radio":    true,
	"range":    true,
}

// HTML and XML parse differently but feed the same check
type elementCheck struct {
	tag            string
	typeValue      string
	externalScript bool
	metaRefresh    bool
	badAttribute   string
}

func (e *elementCheck) attribute(name string, raw []byte) {
	reason := ""
	switch name {
	case "type":
		e.typeValue = normaliseValue(raw)
	case "http-equiv":
		e.metaRefresh = normaliseValue(raw) == "refresh"
	case "href", "src", "xlink:href":
		e.externalScript = true
		if isJavaScriptURL(raw) {
			reason = "a javascript: URL"
		}
	case "action", "formaction":
		reason = name + " submission target"
		if isJavaScriptURL(raw) {
			reason = "a javascript: URL"
		}
	}
	if e.badAttribute == "" {
		e.badAttribute = reason
	}
}

func (e elementCheck) violation() string {
	rule := tagRules[e.tag]
	switch {
	case rule.banned:
		return "<" + e.tag + ">"
	case e.badAttribute != "":
		return e.badAttribute
	case rule.check != nil:
		return rule.check(e)
	}
	return ""
}

func normaliseValue(raw []byte) string { return strings.TrimSpace(strings.ToLower(string(raw))) }

// URL parsers trim C0 controls and spaces in front and drop tab and newline anywhere, here and in the prescreen
func isJavaScriptURL(raw []byte) bool {
	const scheme = "javascript:"
	matched := 0
	for _, c := range raw {
		if c == '\t' || c == '\n' || c == '\r' || (matched == 0 && c <= ' ') {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != scheme[matched] {
			return false
		}
		matched++
		if matched == len(scheme) {
			return true
		}
	}
	return false
}

func metaViolation(e elementCheck) string {
	if e.metaRefresh {
		return "a meta refresh"
	}
	return ""
}

func inputViolation(e elementCheck) string {
	if allowedInputTypes[e.typeValue] {
		return ""
	}
	return fmt.Sprintf("<input type=%q>", cmp.Or(e.typeValue, "text"))
}

func scriptViolation(e elementCheck) string {
	if e.externalScript {
		return "an external <script src>"
	}
	if !classicScriptType(e.typeValue) {
		return fmt.Sprintf("<script type=%q>", e.typeValue)
	}
	return ""
}

type treeDocFile struct {
	path    string
	kind    string
	isIndex bool
}

func validatePassiveHTMLTree(root, indexPath string) (string, error) {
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
			isIndex: path == indexPath,
		})
		return nil
	})
	if err != nil {
		return "", err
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
	for range workers {
		wg.Go(func() {
			for i := range jobs {
				title, err := validateTreeDoc(root, docs[i])
				results[i] = docResult{title: title, err: err}
			}
		})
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

// strip control and text direction characters, so a title can't drive a terminal or read as something it isn't
func cleanTitle(value string) string {
	value = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Bidi_Control, r) {
			return -1
		}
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
