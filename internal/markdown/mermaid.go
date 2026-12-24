package markdown

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"

	mermaid "github.com/f1sherb0y/mermaid-go"
	_ "github.com/f1sherb0y/mermaid-go/diagrams"
	mermaidtext "github.com/f1sherb0y/mermaid-go/text"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

var getMermaidFonts = sync.OnceValue(func() *mermaidtext.Fonts {
	fs := mermaidtext.NewFonts()
	_ = fs.Add("sans-serif", goregular.TTF)
	_ = fs.Add("trebuchet ms", goregular.TTF)
	_ = fs.Add("verdana", goregular.TTF)
	_ = fs.Add("arial", goregular.TTF)
	_ = fs.Add("sans-serif bold", gobold.TTF)
	_ = fs.Add("monospace", gomono.TTF)
	fs.Fallback("sans-serif")
	return fs
})

var mermaidThemeConfig = map[string]any{
	"theme": "base",
	"themeVariables": map[string]any{
		"darkMode":             true,
		"background":           "#0b0b0d",
		"primaryColor":         "#141418",
		"primaryTextColor":     "#ffffff",
		"primaryBorderColor":   "#70b5ff",
		"secondaryColor":       "#18181f",
		"secondaryTextColor":   "#ffffff",
		"secondaryBorderColor": "#4ade80",
		"tertiaryColor":        "#111116",
		"tertiaryTextColor":    "#ffffff",
		"lineColor":            "#9ca3af",
		"textColor":            "#ffffff",
		"mainBkg":              "#141418",
		"nodeBorder":           "#70b5ff",
		"clusterBkg":           "#0f0f13",
		"clusterBorder":        "#3f3f46",
		"edgeLabelBackground":  "#0b0b0d",
		"actorBkg":             "#141418",
		"actorBorder":          "#70b5ff",
		"actorTextColor":       "#ffffff",
		"actorLineColor":       "#52525b",
		"signalColor":          "#d4d4d8",
		"signalTextColor":      "#ffffff",
		"labelBoxBkgColor":     "#141418",
		"labelBoxBorderColor":  "#70b5ff",
		"labelTextColor":       "#ffffff",
		"noteBkgColor":         "#18181f",
		"noteTextColor":        "#ffffff",
		"noteBorderColor":      "#f6c453",
		"fontFamily":           "sans-serif",
		"fontSize":             "14px",
	},
}

func renderMermaid(src string, seq int) ([]byte, error) {
	sc, err := mermaid.Render(src, mermaid.Options{
		Fonts:  getMermaidFonts(),
		Config: mermaidThemeConfig,
		ID:     "m" + strconv.Itoa(seq),
	})
	if err != nil {
		return nil, err
	}
	svg := []byte(sc.SVG())
	if containsDisallowedSVG(svg) {
		return nil, fmt.Errorf("rendered SVG contained disallowed active content")
	}
	prefix := "m" + strconv.Itoa(seq) + "-"
	return scopeSVGIDs(svg, prefix), nil
}

func containsDisallowedSVG(svg []byte) bool {
	if bytes.Contains(bytes.ToLower(svg), []byte("<script")) {
		return true
	}
	// a label may say "JavaScript:" as text, only an attribute can make it a link
	decoder := xml.NewDecoder(bytes.NewReader(svg))
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return false
		}
		if err != nil {
			return true
		}
		element, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		for _, attribute := range element.Attr {
			if strings.Contains(strings.ToLower(attribute.Value), "javascript:") {
				return true
			}
		}
	}
}

// every diagram shares the page's IDs, so without a prefix one reuses another's shadows
func scopeSVGIDs(svg []byte, prefix string) []byte {
	idNeedle := []byte(`id="`)
	urlNeedle := []byte(`url(#`)
	if !bytes.Contains(svg, idNeedle) {
		return svg
	}
	var out bytes.Buffer
	out.Grow(len(svg) + 64)
	i := 0
	for i < len(svg) {
		nextID := bytes.Index(svg[i:], idNeedle)
		nextURL := bytes.Index(svg[i:], urlNeedle)
		if nextID < 0 && nextURL < 0 {
			out.Write(svg[i:])
			break
		}
		if nextID >= 0 && (nextURL < 0 || nextID < nextURL) {
			pos := i + nextID
			out.Write(svg[i : pos+len(idNeedle)])
			if pos == 0 || svg[pos-1] == ' ' || svg[pos-1] == '\t' || svg[pos-1] == '\n' {
				out.WriteString(prefix)
			}
			i = pos + len(idNeedle)
			continue
		}
		pos := i + nextURL
		out.Write(svg[i : pos+len(urlNeedle)])
		out.WriteString(prefix)
		i = pos + len(urlNeedle)
	}
	return out.Bytes()
}
