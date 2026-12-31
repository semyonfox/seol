package markdown

import (
	"strings"
	"testing"
)

const sampleDoc = `---
eyebrow: CT3536 · Games Programming
subtitle: 2 hours · Answer 3 questions · Zero JS static review
---

# Exam Review

> [!NOTE]
> Aim for one concrete point per mark: **term + what it does + example**.

## Physics & Collisions

Use ` + "`FixedUpdate()`" + ` for rigidbody motion.

| Callback | Runs on | Use for |
| --- | --- | --- |
| ` + "`Update`" + ` | Every frame | Input |
| ` + "`FixedUpdate`" + ` | Fixed step | Forces |

` + "```csharp" + `
void FixedUpdate() {
    rb.AddForce(Vector3.forward * speed);
}
` + "```" + `

## Architecture Flow

` + "```mermaid" + `
flowchart TD
    A[Markdown] --> B[Goldmark + Chroma]
    B --> C[Passive HTML]
` + "```" + `

## Self-Test

<details>
<summary>Why multiply movement by Time.deltaTime?</summary>

To keep speed frame-rate independent across 60 Hz and 144 Hz displays.

</details>

![Diagram](./diagram.png)
![Remote](https://example.com/photo.png)
`

func TestRenderFullDocument(t *testing.T) {
	res, err := Render([]byte(sampleDoc), Options{FallbackTitle: "fallback"})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(res.Warnings) != 0 {
		t.Fatalf("unexpected warnings: %v", res.Warnings)
	}
	if res.Title != "Exam Review" {
		t.Fatalf("title = %q, want %q", res.Title, "Exam Review")
	}
	if len(res.LocalAssets) != 1 || res.LocalAssets[0] != "diagram.png" {
		t.Fatalf("local assets = %v, want [diagram.png]", res.LocalAssets)
	}
	out := string(res.HTML)
	for _, want := range []string{
		"<title>Exam Review</title>",
		`<span class="eyebrow">CT3536 · Games Programming</span>`,
		`<p class="meta">2 hours · Answer 3 questions · Zero JS static review</p>`,
		`<nav class="toc"`,
		`href="#physics--collisions"`,
		`href="#architecture-flow"`,
		`href="#self-test"`,
		`<blockquote class="callout-note"><span class="callout-label">Note</span>`,
		`<div class="table-wrap">`,
		`<span class="hl-`,
		`<figure class="diagram"><svg`,
		`<details>`,
		`<summary>Why multiply movement by Time.deltaTime?</summary>`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered HTML missing %q", want)
		}
	}
	for _, forbidden := range []string{
		"<script",
		"javascript:",
		"<iframe",
		"<form",
	} {
		if strings.Contains(strings.ToLower(out), forbidden) {
			t.Errorf("rendered HTML contains forbidden token %q", forbidden)
		}
	}
}

func TestRenderStripsUnsafeRawHTML(t *testing.T) {
	src := "# Unsafe\n\n<script>alert(1)</script>\n\n<form action=\"https://evil.example\"><input type=\"text\"></form>\n\n<details>\n<summary><script>x</script></summary>\n\nSafe body\n\n</details>\n"
	res, err := Render([]byte(src), Options{})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	out := strings.ToLower(string(res.HTML))
	if strings.Contains(out, "<script") || strings.Contains(out, "<form") || strings.Contains(out, "<input") {
		t.Fatalf("unsafe HTML leaked into output:\n%s", out)
	}
	if !strings.Contains(string(res.HTML), "<summary>&lt;script&gt;x&lt;/script&gt;</summary>") {
		t.Fatalf("summary inner HTML was not escaped:\n%s", string(res.HTML))
	}
}

func TestRenderMermaidFallback(t *testing.T) {
	src := "# Broken\n\n```mermaid\nnot a valid diagram at all\n```\n"
	res, err := Render([]byte(src), Options{})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if len(res.Warnings) == 0 {
		t.Fatal("expected fallback warning for invalid mermaid block")
	}
	if !strings.Contains(string(res.HTML), "<pre><code>not a valid diagram at all") {
		t.Fatalf("expected plain code block fallback, got:\n%s", string(res.HTML))
	}
}

func TestRenderTitlePrecedenceAndTOCOverride(t *testing.T) {
	src := "---\ntitle: FM Title\ntoc: false\n---\n\n# H1 Title\n\n## A\n\n## B\n\n## C\n"
	res, err := Render([]byte(src), Options{Title: "CLI Title"})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	if res.Title != "CLI Title" {
		t.Fatalf("title = %q, want CLI Title", res.Title)
	}
	if strings.Contains(string(res.HTML), `<nav class="toc"`) {
		t.Fatal("toc: false should suppress nav.toc")
	}
}

func TestMultipleMermaidDiagramsScopeIDs(t *testing.T) {
	src := "```mermaid\nflowchart TD\nA --> B\n```\n\n```mermaid\nflowchart TD\nC --> D\n```\n"
	res, err := Render([]byte(src), Options{})
	if err != nil {
		t.Fatalf("Render failed: %v", err)
	}
	out := string(res.HTML)
	if !strings.Contains(out, `id="m1-`) || !strings.Contains(out, `id="m2-`) {
		t.Fatalf("expected scoped marker IDs m1- and m2-, got:\n%s", out)
	}
}

func BenchmarkRenderFullDocument(b *testing.B) {
	src := []byte(sampleDoc)
	for b.Loop() {
		if _, err := Render(src, Options{FallbackTitle: "bench"}); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenderHeavyDocument(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("# Heavy Study Guide\n\n")
	for i := 0; i < 4; i++ {
		sb.WriteString("## Section\n\n")
		sb.WriteString("```go\npackage main\nfunc main() { println(\"hello\") }\n```\n\n")
		sb.WriteString("```csharp\nvoid FixedUpdate() { rb.AddForce(Vector3.forward * speed); }\n```\n\n")
		sb.WriteString("```typescript\nexport function sum(xs: number[]): number { return xs.reduce((a, b) => a + b, 0); }\n```\n\n")
		sb.WriteString("```mermaid\nflowchart TD\nA[Input] --> B{Parse}\nB --> C[Render]\nB --> D[Fallback]\n```\n\n")
	}
	src := []byte(sb.String())
	for b.Loop() {
		if _, err := Render(src, Options{FallbackTitle: "heavy"}); err != nil {
			b.Fatal(err)
		}
	}
}

func TestRenderCollectsTheImagePathItEmits(t *testing.T) {
	res, err := Render([]byte("![a](day\\(1\\).png)\n\n![b](a&amp;b.png)\n\n![c](a&b.png)\n\n![d](dir%5Cfile.png)"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.LocalAssets) != 2 || res.LocalAssets[0] != "day(1).png" || res.LocalAssets[1] != "a&b.png" {
		t.Fatalf("local images = %q", res.LocalAssets)
	}
}

func TestRenderHeadingTextMatchesBody(t *testing.T) {
	heading := "![Logo](logo.png)Tea![Cup](cup.png),<br>`&lt;` &lt; \\*Caf&eacute;\\*  \n<https://example.org/a>"
	res, err := Render([]byte("---\ntoc: true\n---\n\n"+heading+"\n===\n\n"+heading+"\n---\n"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "images in the main heading use alt text only") {
		t.Fatalf("warnings = %v, want one warning about the omitted heading images", res.Warnings)
	}

	if want := "Logo Tea Cup, &lt; < *Café* https://example.org/a"; res.Title != want {
		t.Fatalf("title = %q, want %q", res.Title, want)
	}
	escaped := "Logo Tea Cup, &amp;lt; &lt; *Café* https://example.org/a</"
	for _, tag := range []string{"title>", "h1>", "a>"} {
		if !strings.Contains(string(res.HTML), escaped+tag) {
			t.Errorf("heading text missing before </%s", tag)
		}
	}
}
