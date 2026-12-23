package app

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"sync"

	"golang.org/x/net/html"
)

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
		j := 1
		for k := i + 1; j < n && k < len(haystack); k++ {
			hc := haystack[k]
			if hc == '\t' || hc == '\n' || hc == '\r' {
				continue
			}
			if hc >= 'A' && hc <= 'Z' {
				hc += 'a' - 'A'
			}
			if hc != needleLower[j] {
				break
			}
			j++
		}
		if j == n {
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

func hasTagRule(name []byte) bool {
	var lower [32]byte
	if len(name) > len(lower) {
		return true
	}
	for i, c := range name {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		lower[i] = c
	}
	_, ok := tagRules[string(lower[:len(name)])]
	return ok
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
		// most tags cannot break a rule, so skip them on raw bytes. anything the raw
		// bytes could hide, such as an entity in an attribute, gets the full check
		if rawName, rawAttrs, ok := rawStartTagParts(tokenizer.Raw()); ok && !hasTagRule(rawName) && (gotTitle || !strings.EqualFold(string(rawName), "title")) {
			if bytes.IndexByte(rawAttrs, '&') < 0 && !containsFoldASCII(rawAttrs, "action") && !containsFoldASCII(rawAttrs, "javascript:") {
				continue
			}
		}
		rawTag, moreAttr := tokenizer.TagName()
		tag := string(rawTag)
		if !gotTitle && tag == "title" && tokenType == html.StartTagToken {
			inTitle = true
		}
		check := elementCheck{tag: tag}
		for moreAttr {
			var key, raw []byte
			key, raw, moreAttr = tokenizer.TagAttr()
			check.attribute(string(key), raw)
		}
		if reason := check.violation(); reason != "" {
			return reason, "", nil
		}
	}
}
