package markdown

import (
	"bytes"
	"html"
	"strings"

	"github.com/yuin/goldmark/ast"
	extast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
)

type tableWrapRenderer struct{}

func (r *tableWrapRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(extast.KindTable, r.renderTable)
}

func (r *tableWrapRenderer) renderTable(w util.BufWriter, _ []byte, _ ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString("<div class=\"table-wrap\">\n<table>\n")
	} else {
		_, _ = w.WriteString("</table>\n</div>\n")
	}
	return ast.WalkContinue, nil
}

type safeHTMLRenderer struct{}

var allowedExactTags = map[string]string{
	"<details>":      "<details>",
	"<details open>": "<details open>",
	"</details>":     "</details>",
	"<summary>":      "<summary>",
	"</summary>":     "</summary>",
	"<br>":           "<br />",
	"<br/>":          "<br />",
	"<br />":         "<br />",
	"<kbd>":          "<kbd>",
	"</kbd>":         "</kbd>",
	"<mark>":         "<mark>",
	"</mark>":        "</mark>",
	"<sub>":          "<sub>",
	"</sub>":         "</sub>",
	"<sup>":          "<sup>",
	"</sup>":         "</sup>",
}

func (r *safeHTMLRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindRawHTML, r.renderRawHTML)
	reg.Register(ast.KindHTMLBlock, r.renderHTMLBlock)
}

func allowedTag(n *ast.RawHTML, source []byte) string {
	var raw bytes.Buffer
	for i := 0; i < n.Segments.Len(); i++ {
		seg := n.Segments.At(i)
		raw.Write(seg.Value(source))
	}
	return allowedExactTags[strings.ToLower(strings.TrimSpace(raw.String()))]
}

func (r *safeHTMLRenderer) renderRawHTML(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if entering {
		_, _ = w.WriteString(allowedTag(node.(*ast.RawHTML), source))
	}
	return ast.WalkSkipChildren, nil
}

func (r *safeHTMLRenderer) renderHTMLBlock(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	n := node.(*ast.HTMLBlock)
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		raw := strings.TrimSpace(string(seg.Value(source)))
		lower := strings.ToLower(raw)
		if safe, ok := allowedExactTags[lower]; ok {
			_, _ = w.WriteString(safe)
			_ = w.WriteByte('\n')
			continue
		}
		if strings.HasPrefix(lower, "<summary>") && strings.HasSuffix(lower, "</summary>") {
			inner := raw[len("<summary>") : len(raw)-len("</summary>")]
			_, _ = w.WriteString("<summary>")
			_, _ = w.WriteString(html.EscapeString(inner))
			_, _ = w.WriteString("</summary>\n")
		}
	}
	return ast.WalkContinue, nil
}

type calloutRenderer struct{}

type calloutSpec struct {
	className string
	label     string
}

var calloutSpecs = map[string]calloutSpec{
	"[!NOTE]":      {className: "callout-note", label: "Note"},
	"[!TIP]":       {className: "callout-tip", label: "Tip"},
	"[!IMPORTANT]": {className: "callout-note", label: "Important"},
	"[!WARNING]":   {className: "callout-warn", label: "Warning"},
	"[!CAUTION]":   {className: "callout-danger", label: "Caution"},
}

func (r *calloutRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindBlockquote, r.renderBlockquote)
}

func (r *calloutRenderer) renderBlockquote(w util.BufWriter, source []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		_, _ = w.WriteString("</blockquote>\n")
		return ast.WalkContinue, nil
	}
	if spec, ok := consumeCalloutMarker(node, source); ok {
		_, _ = w.WriteString(`<blockquote class="`)
		_, _ = w.WriteString(spec.className)
		_, _ = w.WriteString(`"><span class="callout-label">`)
		_, _ = w.WriteString(spec.label)
		_, _ = w.WriteString("</span>\n")
		return ast.WalkContinue, nil
	}
	_, _ = w.WriteString("<blockquote>\n")
	return ast.WalkContinue, nil
}

func consumeCalloutMarker(bq ast.Node, source []byte) (calloutSpec, bool) {
	p, ok := bq.FirstChild().(*ast.Paragraph)
	if !ok {
		return calloutSpec{}, false
	}
	var line strings.Builder
	var toRemove []ast.Node
	for child := p.FirstChild(); child != nil; child = child.NextSibling() {
		txt, ok := child.(*ast.Text)
		if !ok {
			return calloutSpec{}, false
		}
		line.Write(txt.Segment.Value(source))
		toRemove = append(toRemove, child)
		if txt.SoftLineBreak() || txt.HardLineBreak() {
			break
		}
	}
	spec, ok := calloutSpecs[strings.ToUpper(strings.TrimSpace(line.String()))]
	if !ok {
		return calloutSpec{}, false
	}
	for _, n := range toRemove {
		p.RemoveChild(p, n)
	}
	if p.ChildCount() == 0 {
		bq.RemoveChild(bq, p)
	}
	return spec, true
}
