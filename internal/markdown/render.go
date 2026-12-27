package markdown

import (
	"bytes"
	"html"
	"net/url"
	"path"
	"strings"
	"sync"

	"github.com/semyonfox/seol/assets"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/renderer"
	gmhtml "github.com/yuin/goldmark/renderer/html"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

type Options struct {
	Title          string
	FallbackTitle  string
	DisableMermaid bool
}

type Result struct {
	HTML        []byte
	Title       string
	LocalAssets []string
	Warnings    []string
}

type tocItem struct {
	ID   string
	Text string
}

var getMarkdown = sync.OnceValue(func() goldmark.Markdown {
	return goldmark.New(
		goldmark.WithExtensions(
			extension.GFM,
			extension.Footnote,
		),
		goldmark.WithParserOptions(
			parser.WithAutoHeadingID(),
		),
		goldmark.WithRendererOptions(
			gmhtml.WithXHTML(),
			renderer.WithNodeRenderers(
				util.Prioritized(&codeBlockRenderer{}, 100),
				util.Prioritized(&safeHTMLRenderer{}, 150),
				util.Prioritized(&tableWrapRenderer{}, 150),
				util.Prioritized(&calloutRenderer{}, 150),
			),
		),
	)
})

func Render(source []byte, opts Options) (Result, error) {
	fm, body := parseFrontmatter(source)
	md := getMarkdown()

	reader := text.NewReader(body)
	doc := md.Parser().Parse(reader)

	firstH1, h1Node := extractLeadingH1(doc, body)
	if h1Node != nil {
		doc.RemoveChild(doc, h1Node)
	}

	toc := collectTOC(doc, body)
	localAssets := collectLocalImages(doc)
	warnings := preRenderCodeBlocks(doc, body, opts.DisableMermaid)

	title := firstNonEmpty(opts.Title, fm.Title, firstH1, opts.FallbackTitle, "Document")
	headerTitle := firstNonEmpty(firstH1, fm.Title, opts.Title)

	bodyHTML := bufPool.Get().(*bytes.Buffer)
	bodyHTML.Reset()
	defer bufPool.Put(bodyHTML)
	if err := md.Renderer().Render(bodyHTML, body, doc); err != nil {
		return Result{}, err
	}

	showTOC := shouldShowTOC(fm.TOC, len(toc))
	pageHTML := buildDocument(title, fm.Eyebrow, headerTitle, fm.Subtitle, toc, showTOC, bodyHTML.Bytes())

	return Result{
		HTML:        pageHTML,
		Title:       title,
		LocalAssets: localAssets,
		Warnings:    warnings,
	}, nil
}

func buildDocument(title, eyebrow, headerTitle, subtitle string, toc []tocItem, showTOC bool, body []byte) []byte {
	var out bytes.Buffer
	out.Grow(len(assets.MarkdownCSS) + len(body) + 1024)
	out.WriteString("<!doctype html>\n<html lang=\"en\" dir=\"ltr\">\n<head>\n")
	out.WriteString("<meta charset=\"utf-8\" />\n")
	out.WriteString("<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\" />\n")
	out.WriteString("<title>")
	out.WriteString(html.EscapeString(title))
	out.WriteString("</title>\n<style>\n")
	out.WriteString(assets.MarkdownCSS)
	out.WriteString("</style>\n</head>\n<body>\n<div class=\"page\">\n")

	if eyebrow != "" || headerTitle != "" || subtitle != "" || showTOC {
		out.WriteString("<header class=\"doc-header\">\n")
		if eyebrow != "" {
			out.WriteString("  <span class=\"eyebrow\">")
			out.WriteString(html.EscapeString(eyebrow))
			out.WriteString("</span>\n")
		}
		if headerTitle != "" {
			out.WriteString("  <h1>")
			out.WriteString(html.EscapeString(headerTitle))
			out.WriteString("</h1>\n")
		}
		if subtitle != "" {
			out.WriteString("  <p class=\"meta\">")
			out.WriteString(html.EscapeString(subtitle))
			out.WriteString("</p>\n")
		}
		if showTOC {
			out.WriteString("  <nav class=\"toc\" aria-label=\"Page sections\">\n")
			for _, item := range toc {
				out.WriteString("    <a href=\"#")
				out.WriteString(html.EscapeString(item.ID))
				out.WriteString("\">")
				out.WriteString(html.EscapeString(item.Text))
				out.WriteString("</a>\n")
			}
			out.WriteString("  </nav>\n")
		}
		out.WriteString("</header>\n")
	}

	out.WriteString("<main>\n")
	out.Write(body)
	out.WriteString("</main>\n</div>\n</body>\n</html>\n")
	return out.Bytes()
}

func extractLeadingH1(doc ast.Node, source []byte) (string, ast.Node) {
	first := doc.FirstChild()
	if first == nil {
		return "", nil
	}
	heading, ok := first.(*ast.Heading)
	if !ok || heading.Level != 1 {
		return "", nil
	}
	return strings.TrimSpace(plainText(heading, source)), heading
}

func collectTOC(doc ast.Node, source []byte) []tocItem {
	var items []tocItem
	for child := doc.FirstChild(); child != nil; child = child.NextSibling() {
		heading, ok := child.(*ast.Heading)
		if !ok || heading.Level != 2 {
			continue
		}
		rawID, ok := heading.AttributeString("id")
		if !ok {
			continue
		}
		idBytes, ok := rawID.([]byte)
		if !ok || len(idBytes) == 0 {
			continue
		}
		textVal := strings.TrimSpace(plainText(heading, source))
		if textVal == "" {
			continue
		}
		items = append(items, tocItem{ID: string(idBytes), Text: textVal})
	}
	return items
}

func shouldShowTOC(setting string, count int) bool {
	if count == 0 {
		return false
	}
	switch setting {
	case "false", "no", "off", "0":
		return false
	case "true", "yes", "on", "1":
		return true
	default:
		return count >= 3
	}
}

func collectLocalImages(doc ast.Node) []string {
	seen := make(map[string]struct{})
	var assetsList []string
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		img, ok := n.(*ast.Image)
		if !ok {
			return ast.WalkContinue, nil
		}
		ref := normalizeLocalAssetRef(string(util.URLEscape(img.Destination, true)))
		if ref == "" {
			return ast.WalkContinue, nil
		}
		if _, exists := seen[ref]; !exists {
			seen[ref] = struct{}{}
			assetsList = append(assetsList, ref)
		}
		return ast.WalkContinue, nil
	})
	return assetsList
}

func normalizeLocalAssetRef(dest string) string {
	dest = strings.TrimSpace(dest)
	if dest == "" || strings.HasPrefix(dest, "#") || strings.HasPrefix(dest, "/") {
		return ""
	}
	parsed, err := url.Parse(dest)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" || strings.Contains(parsed.Path, "\\") {
		return ""
	}
	cleaned := path.Clean(parsed.Path)
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "../") || cleaned == ".." || strings.HasPrefix(cleaned, "/") {
		return ""
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if strings.HasPrefix(seg, ".") {
			return ""
		}
	}
	return cleaned
}

func plainText(node ast.Node, source []byte) string {
	var buf bytes.Buffer
	_ = ast.Walk(node, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch v := n.(type) {
		case *ast.Text:
			buf.Write(v.Segment.Value(source))
			if v.SoftLineBreak() {
				buf.WriteByte(' ')
			}
		case *ast.CodeSpan:
			for c := v.FirstChild(); c != nil; c = c.NextSibling() {
				if t, ok := c.(*ast.Text); ok {
					buf.Write(t.Segment.Value(source))
				}
			}
			return ast.WalkSkipChildren, nil
		}
		return ast.WalkContinue, nil
	})
	return buf.String()
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
