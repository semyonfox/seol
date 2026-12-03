package app

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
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

func validatePassiveHTMLTree(root string) error {
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		var reason string
		var err error
		switch documentKind(entry.Name()) {
		case "":
			return nil
		case "html":
			reason, err = passiveHTMLViolation(path)
		default:
			reason, err = passiveXMLViolation(path)
		}
		if err != nil {
			return err
		}
		if reason != "" {
			relative, _ := filepath.Rel(root, path)
			return uploadError{400, "ACTIVE_HTML", fmt.Sprintf("%s contains %s; Seol accepts contained HTML only.", filepath.ToSlash(relative), reason)}
		}
		return nil
	})
}

func passiveHTMLViolation(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	tokenizer := html.NewTokenizer(file)
	for {
		tokenType := tokenizer.Next()
		if tokenType == html.ErrorToken {
			if errors.Is(tokenizer.Err(), io.EOF) {
				return "", nil
			}
			return "", tokenizer.Err()
		}
		if tokenType != html.StartTagToken && tokenType != html.SelfClosingTagToken {
			continue
		}
		// TagName and TagAttr give the same lowercased names and unescaped
		// values as Token, without copying every tag into strings.
		rawTag, moreAttr := tokenizer.TagName()
		tag := string(rawTag)
		if activeHTMLTags[tag] {
			return "<" + tag + ">", nil
		}
		metaRefresh := false
		inputType := ""
		scriptType := ""
		externalScript := false
		for moreAttr {
			var key, raw []byte
			key, raw, moreAttr = tokenizer.TagAttr()
			name := string(key)
			// only these attributes have their value inspected.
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
				return "a javascript: URL", nil
			}
			if name == "action" || name == "formaction" {
				return name + " submission target", nil
			}
			if tag == "meta" && name == "http-equiv" && value == "refresh" {
				metaRefresh = true
			}
		}
		if metaRefresh {
			return "a meta refresh", nil
		}
		if tag == "input" && !allowedInputTypes[inputType] {
			if inputType == "" {
				inputType = "text"
			}
			return fmt.Sprintf("<input type=%q>", inputType), nil
		}
		if tag == "script" {
			if externalScript {
				return "an external <script src>", nil
			}
			if !classicScriptType(scriptType) {
				return fmt.Sprintf("<script type=%q>", scriptType), nil
			}
		}
	}
}

// documentKind selects the parser that matches how the browser will read the
// file. XML types are not run through the HTML tokeniser: it hides markup
// inside raw-text elements and does not see a namespace prefix.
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

// cleanTitle collapses whitespace, drops control characters that would reach
// a terminal through seol list, and caps the length.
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
