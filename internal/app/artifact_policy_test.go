package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArtifactSubresourcesAreNotBlockedByResourcePolicy(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	archive := zipBytes(t, map[string]string{
		"index.html": `<link rel="stylesheet" href="site.css">`,
		"site.css":   "body{color:red}",
	})
	p := uploadTestFile(t, web.URL, "site.zip", archive, "")

	for _, path := range []string{"", "site.css"} {
		resp, err := http.Get(web.URL + "/p/" + p.ID + "/" + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		// the sandbox makes the page an opaque origin, so same-origin would block its stylesheet
		if got := resp.Header.Get("Cross-Origin-Resource-Policy"); got != "cross-origin" {
			t.Fatalf("%q resource policy = %q, want cross-origin", path, got)
		}
	}
}

func TestExpiredAndMissingArtifactsKeepTheirPolicy(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	p := uploadTestFile(t, web.URL, "page.html", []byte("<h1>hi</h1>"), "")
	if _, err := s.db.Exec(`UPDATE pages SET status='deleted' WHERE id=?`, p.ID); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/p/" + p.ID + "/", "/p/" + strings.Repeat("z", 22) + "/"} {
		resp, err := http.Get(web.URL + target)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Content-Security-Policy"); got != artifactCSP {
			t.Fatalf("%s policy = %q", target, got)
		}
	}
}

func TestAcceptsPassiveChoiceInputs(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	choice := []byte(`<input type="radio" name="a" id="x" checked><input type="checkbox" id="y"><label for="x">A</label>`)
	resp := rawUpload(t, web.URL, "choice.html", choice, "")
	payload, _ := readBody(resp)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d body = %s", resp.StatusCode, payload)
	}
}

func TestRejectsSubmittableAndScriptableInputs(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", UploadsPerMinute: 50})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	for name, markup := range map[string]string{
		"text input":      `<input type="text" name="q">`,
		"untyped input":   `<input name="q">`,
		"submit input":    `<input type="submit" value="Go">`,
		"image input":     `<input type="image" src="x.png" formaction="https://evil.test">`,
		"form":            `<form action="https://evil.test"><input type="radio" id="a"></form>`,
		"external script": `<script src="https://evil.test/x.js"></script>`,
		"textarea":        `<textarea></textarea>`,
	} {
		resp := rawUpload(t, web.URL, "page.html", []byte(markup), "")
		payload, _ := readBody(resp)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d body = %s", name, resp.StatusCode, payload)
		}
	}
}

func TestChoiceExamplePublishesAndServes(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token"})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	markup, err := os.ReadFile(filepath.Join("..", "..", "examples", "choices", "index.html"))
	if err != nil {
		t.Fatal(err)
	}
	p := uploadTestFile(t, web.URL, "choices.html", markup, "")

	resp, err := http.Get(web.URL + "/p/" + p.ID + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := readBody(resp)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if !strings.Contains(body, `type="radio"`) {
		t.Fatal("served page lost its choice inputs")
	}
	// the choice page works without JavaScript and its inputs must stay non-submittable
	csp := resp.Header.Get("Content-Security-Policy")
	for _, required := range []string{"sandbox", "form-action 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, required) {
			t.Fatalf("CSP %q is missing %q", csp, required)
		}
	}
}

func TestRepeatedInputTypeUsesTheRenderedValue(t *testing.T) {
	// browsers use the first type attribute when an input declares it twice
	for markup, wantViolation := range map[string]bool{
		`<input type="radio" id="a">`:             false,
		`<input type="text" type="radio" id="a">`: true,
		`<input type="radio" type="text" id="a">`: false,
		`<input TYPE="RADIO" id="a">`:             false,
		`<input type=" checkbox " id="a">`:        false,
	} {
		reason, _, err := passiveHTMLViolationReader(strings.NewReader(markup), true)
		if err != nil {
			t.Fatal(err)
		}
		if (reason != "") != wantViolation {
			t.Fatalf("%s: violation = %q, want violation = %t", markup, reason, wantViolation)
		}
	}
}

func TestRejectsActiveMarkupOutsideHTML(t *testing.T) {
	s, err := New(Config{DataDir: t.TempDir(), PublicBaseURL: "https://pages.test", UploadToken: "test-token", UploadsPerMinute: 40})
	if err != nil {
		t.Fatal(err)
	}
	closeTestServer(t, s)
	web := httptest.NewServer(s.httpServer.Handler)
	defer web.Close()

	cases := map[string]map[string]string{
		"xhtml iframe": {
			"index.html": `<h1>ok</h1>`,
			"page.xhtml": `<html xmlns="http://www.w3.org/1999/xhtml"><iframe src="https://example.com"></iframe></html>`,
		},
		"svg external script": {
			"index.html":  `<h1>ok</h1>`,
			"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg"><script src="https://example.com/x.js"></script></svg>`,
		},
		"xml form": {
			"index.html": `<h1>ok</h1>`,
			"note.xml":   `<html xmlns="http://www.w3.org/1999/xhtml"><form action="https://evil.test"><input type="password"/></form></html>`,
		},
		"prefixed form": {
			"index.html":  `<h1>ok</h1>`,
			"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg" xmlns:h="http://www.w3.org/1999/xhtml"><h:form><h:input type="password"/></h:form></svg>`,
		},
		"xml raw text": {
			"index.html": `<h1>ok</h1>`,
			"page.xhtml": `<html xmlns="http://www.w3.org/1999/xhtml"><plaintext><form><input type="password"/></form></plaintext></html>`,
		},
		"doctype entity": {
			"index.html": `<h1>ok</h1>`,
			"page.xhtml": `<!DOCTYPE html [<!ENTITY f "<input type='password'/>">]><html xmlns="http://www.w3.org/1999/xhtml">&f;</html>`,
		},
	}
	for name, files := range cases {
		t.Run(name, func(t *testing.T) {
			resp := rawUpload(t, web.URL, "site.zip", zipBytes(t, files), "")
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				body, _ := io.ReadAll(resp.Body)
				t.Fatalf("status = %d body = %s", resp.StatusCode, body)
			}
		})
	}

	plain := zipBytes(t, map[string]string{
		"index.html":  `<h1>ok</h1>`,
		"diagram.svg": `<svg xmlns="http://www.w3.org/2000/svg"><script type="text/ecmascript">/* local */</script></svg>`,
		"note.xml":    `<html xmlns="http://www.w3.org/1999/xhtml"><script>bad()</script></html>`,
	})
	created := uploadTestFile(t, web.URL, "site.zip", plain, "")
	resp, err := http.Get(web.URL + "/p/" + created.ID + "/note.xml")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("xml status = %d", resp.StatusCode)
	}
	if resp.Header.Get("Content-Security-Policy") == "" {
		t.Fatal("xml response missing content security policy")
	}
}

func TestPassiveHTMLPrescreenEdgeCases(t *testing.T) {
	disallowed := []string{
		`<a HREF="JavaScript:x">`,
		`<a href=" javascript:x">`,
		`<div ACTION=x>`,
		`<button FormAction="/x">`,
		`<a href="&#106;avascript:x">`,
		`<a href="javascript&colon;x">`,
		`<svg><a xlink:href="javascript:x"></a></svg>`,
		`<img src=JAVASCRIPT:x>`,
		`<p><a href='javascript:x'>`,
		`<FORM>`,
		`<Script src=x></script>`,
		`<META http-equiv=REFRESH content=1>`,
		`<INPUT>`,
		`<iframe>`,
		`<a/href="javascript:x">`,
		"<a\thref=javascript:x>",
		"<a href=\"java\tscript:x\">",
		"<a href=\"javas\ncript:x\">",
		"<a href=\"\x01javascript:x\">",
		`<a href="java&#9;script:x">`,
		`<x-y action=1>`,
	}
	for _, doc := range disallowed {
		reason, _, err := passiveHTMLViolationReader(strings.NewReader(doc), true)
		if err != nil || reason == "" {
			t.Errorf("not rejected: %s (%v)", doc, err)
		}
	}
	allowed := []string{
		`<a href="details.html#row">x</a>`,
		`<p class=javascript>`,
		`<input type=checkbox>`,
		`<title>Report</title><td data-x="actions">ok</td>`,
	}
	for _, doc := range allowed {
		reason, _, err := passiveHTMLViolationReader(strings.NewReader(doc), true)
		if err != nil || reason != "" {
			t.Errorf("wrongly rejected: %s (%q, %v)", doc, reason, err)
		}
	}
}

func TestHTMLAndXMLApplyTheSameMarkupRules(t *testing.T) {
	const open, end = `<html xmlns="http://www.w3.org/1999/xhtml" xmlns:x="urn:x" xmlns:xlink="http://www.w3.org/1999/xlink">`, `</html>`
	violation := func(name, markup string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(open+markup+end), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := validateTreeDoc(filepath.Dir(path), treeDocFile{path: path, kind: documentKind(name)})
		if err == nil {
			return ""
		}
		_, reason, _ := strings.Cut(err.Error(), " contains ")
		return reason
	}
	for _, markup := range []string{
		`<base/>`, `<embed/>`, `<form></form>`, `<frame/>`, `<frameset></frameset>`, `<iframe></iframe>`, `<object></object>`, `<textarea></textarea>`,
		`<input/>`,
		`<input type="password"/>`,
		`<input type="password" x:type="radio"/>`,
		`<input x:type="radio"/>`,
		`<script src="x.js"></script>`,
		`<script type="module"></script>`,
		`<script type="module" x:type="text/javascript"></script>`,
		`<meta http-equiv="refresh" content="1"/>`,
		`<a href=" JavaScript:x">x</a>`,
		`<a href="java&#9;script:x">x</a>`,
		`<a xlink:href="javascript:x">x</a>`,
		`<button formaction="/x">x</button>`,
	} {
		inHTML, inXML := violation("page.html", markup), violation("page.xhtml", markup)
		if inHTML == "" || inHTML != inXML {
			t.Errorf("%s: HTML says %q, XML says %q", markup, inHTML, inXML)
		}
	}
	for _, markup := range []string{`<input type="radio"/>`, `<script>x()</script>`, `<a href="x.html">x</a>`} {
		if inHTML, inXML := violation("page.html", markup), violation("page.xhtml", markup); inHTML != "" || inXML != "" {
			t.Errorf("%s: wrongly rejected, HTML says %q, XML says %q", markup, inHTML, inXML)
		}
	}
	if violation("page.xhtml", `<input type="password" TYPE="radio"/>`) == "" {
		t.Error("XML names are case sensitive, so TYPE must not hide the password type")
	}
}
