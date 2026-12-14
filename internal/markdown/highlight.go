package markdown

import (
	"bytes"
	"fmt"
	"html"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	mermaid "github.com/f1sherb0y/mermaid-go"
	_ "github.com/f1sherb0y/mermaid-go/diagrams"
	mermaidtext "github.com/f1sherb0y/mermaid-go/text"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/renderer"
	"github.com/yuin/goldmark/util"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

var (
	lexerCache sync.Map
	bufPool    = sync.Pool{
		New: func() any { return new(bytes.Buffer) },
	}
	getMermaidFonts = sync.OnceValue(func() *mermaidtext.Fonts {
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
	mermaidThemeConfig = map[string]any{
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
)

type preRenderedBlock struct {
	html    []byte
	warning string
}

const preRenderedAttr = "seolPreRendered"

type codeBlockRenderer struct{}

func (r *codeBlockRenderer) RegisterFuncs(reg renderer.NodeRendererFuncRegisterer) {
	reg.Register(ast.KindFencedCodeBlock, r.renderFencedCodeBlock)
}

func (r *codeBlockRenderer) renderFencedCodeBlock(w util.BufWriter, _ []byte, node ast.Node, entering bool) (ast.WalkStatus, error) {
	if !entering {
		return ast.WalkContinue, nil
	}
	if v, ok := node.AttributeString(preRenderedAttr); ok {
		if out, ok := v.([]byte); ok {
			_, _ = w.Write(out)
		}
	}
	return ast.WalkSkipChildren, nil
}

func preRenderCodeBlocks(doc ast.Node, source []byte, disableMermaid bool) []string {
	var blocks []*ast.FencedCodeBlock
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if entering {
			if fb, ok := n.(*ast.FencedCodeBlock); ok {
				blocks = append(blocks, fb)
				return ast.WalkSkipChildren, nil
			}
		}
		return ast.WalkContinue, nil
	})
	if len(blocks) == 0 {
		return nil
	}

	mermaidIndex := make([]int, len(blocks))
	seq := 0
	for i, fb := range blocks {
		if strings.EqualFold(strings.TrimSpace(string(fb.Language(source))), "mermaid") {
			seq++
			mermaidIndex[i] = seq
		}
	}

	results := make([]preRenderedBlock, len(blocks))
	if len(blocks) == 1 {
		results[0] = renderSingleCodeBlock(blocks[0], source, mermaidIndex[0], disableMermaid)
	} else {
		workers := min(len(blocks), runtime.GOMAXPROCS(0))
		jobs := make(chan int, len(blocks))
		for i := range blocks {
			jobs <- i
		}
		close(jobs)
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for i := range jobs {
					results[i] = renderSingleCodeBlock(blocks[i], source, mermaidIndex[i], disableMermaid)
				}
			}()
		}
		wg.Wait()
	}

	var warnings []string
	for i, fb := range blocks {
		fb.SetAttributeString(preRenderedAttr, results[i].html)
		if results[i].warning != "" {
			warnings = append(warnings, results[i].warning)
		}
	}
	return warnings
}

func renderSingleCodeBlock(n *ast.FencedCodeBlock, source []byte, mermaidSeq int, disableMermaid bool) preRenderedBlock {
	lang := strings.ToLower(strings.TrimSpace(string(n.Language(source))))

	rawBuf := bufPool.Get().(*bytes.Buffer)
	rawBuf.Reset()
	lines := n.Lines()
	for i := 0; i < lines.Len(); i++ {
		seg := lines.At(i)
		rawBuf.Write(seg.Value(source))
	}
	code := rawBuf.String()
	bufPool.Put(rawBuf)

	var warning string
	if lang == "mermaid" && !disableMermaid {
		if svg, err := renderMermaid(code, mermaidSeq); err == nil {
			var b bytes.Buffer
			b.Grow(len(svg) + 40)
			b.WriteString(`<figure class="diagram">`)
			b.Write(svg)
			b.WriteString("</figure>\n")
			return preRenderedBlock{html: b.Bytes()}
		} else {
			warning = fmt.Sprintf("mermaid diagram fell back to code block: %v", err)
		}
	}

	if lang != "" {
		if b, ok := highlightCode(lang, code); ok {
			return preRenderedBlock{html: b, warning: warning}
		}
	}

	var b bytes.Buffer
	b.Grow(len(code) + 32)
	b.WriteString("<pre><code>")
	writeEscapedHTML(&b, code)
	b.WriteString("</code></pre>\n")
	return preRenderedBlock{html: b.Bytes(), warning: warning}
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
	return containsFoldASCII(svg, "<script") || containsFoldASCII(svg, "javascript:")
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
			if pos == 0 || svg[pos-1] == ' ' || svg[pos-1] == '\t' || svg[pos-1] == '\n' {
				out.Write(svg[i : pos+len(idNeedle)])
				out.WriteString(prefix)
				i = pos + len(idNeedle)
				continue
			}
			out.Write(svg[i : pos+len(idNeedle)])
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

func cachedLexer(lang string) chroma.Lexer {
	if v, ok := lexerCache.Load(lang); ok {
		if l, ok := v.(chroma.Lexer); ok {
			return l
		}
		return nil
	}
	l := lexers.Get(lang)
	lexerCache.Store(lang, l)
	return l
}

func highlightCode(lang, code string) ([]byte, bool) {
	lexer := cachedLexer(lang)
	if lexer == nil {
		return nil, false
	}
	it, err := lexer.Tokenise(nil, code)
	if err != nil {
		return nil, false
	}
	var out bytes.Buffer
	out.Grow(len(code)*2 + len(lang) + 48)
	out.WriteString(`<pre><code class="language-`)
	out.WriteString(html.EscapeString(lang))
	out.WriteString(`">`)
	openCls := ""
	for tok := it(); tok != chroma.EOF; tok = it() {
		if tok.Value == "" {
			continue
		}
		cls := chroma.StandardTypes[tok.Type]
		if cls == "w" || cls == "n" || cls == "nx" {
			cls = ""
		}
		if cls != openCls {
			if openCls != "" {
				out.WriteString("</span>")
			}
			if cls != "" {
				out.WriteString(`<span class="hl-`)
				out.WriteString(cls)
				out.WriteString(`">`)
			}
			openCls = cls
		}
		writeEscapedHTML(&out, tok.Value)
	}
	if openCls != "" {
		out.WriteString("</span>")
	}
	out.WriteString("</code></pre>\n")
	return out.Bytes(), true
}

func writeEscapedHTML(w *bytes.Buffer, s string) {
	last := 0
	for i := 0; i < len(s); i++ {
		var esc string
		switch s[i] {
		case '&':
			esc = "&amp;"
		case '<':
			esc = "&lt;"
		case '>':
			esc = "&gt;"
		case '"':
			esc = "&#34;"
		default:
			continue
		}
		w.WriteString(s[last:i])
		w.WriteString(esc)
		last = i + 1
	}
	w.WriteString(s[last:])
}
