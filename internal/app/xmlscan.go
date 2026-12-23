package app

import (
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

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

const xlinkNamespace = "http://www.w3.org/1999/xlink"

// skip prefixed XML attributes, which a browser does not read as the plain name
func xmlStartViolation(element xml.StartElement) string {
	check := elementCheck{tag: strings.ToLower(element.Name.Local)}
	for _, attribute := range element.Attr {
		name := attribute.Name.Local
		switch attribute.Name.Space {
		case "":
		case xlinkNamespace:
			name = "xlink:" + name
		default:
			continue
		}
		check.attribute(name, []byte(attribute.Value))
	}
	return check.violation()
}
