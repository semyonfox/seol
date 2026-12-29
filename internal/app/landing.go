package app

import (
	"bytes"
	"fmt"
	"html/template"
	"net/http"
	"net/url"

	"github.com/semyonfox/seol/assets"
)

var landingPageTemplate = template.Must(template.New("landing").Parse(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <meta name="description" content="Seol gives static reports, demos and docs a temporary, shareable link. Publish from your terminal.">
  <link rel="icon" href="/favicon.svg" type="image/svg+xml">
  <title>Seol | temporary links for static sites</title>
  <style>
` + assets.LandingCSS + `  </style>
  <script src="/landing.js" defer></script>
</head>
<body>
<a class="skip-link" href="#main-content">Skip to content</a>
<header class="masthead">
  <a class="brand" href="/" aria-label="Seol home"><img src="/logo.svg" alt="" width="40" height="40">Seol</a>
  <nav aria-label="Main">
    <a href="#commands">Commands</a>
    <a href="#self-host">Self-host</a>
    <a href="https://github.com/semyonfox/seol">GitHub <svg aria-hidden="true" width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M3 13 13 3M4 3h9v9"/></svg></a>
  </nav>
</header>
<main id="main-content" tabindex="-1">
  <header class="hero">
    <div>
      <h1>Share a page<br><span id="headline-time">for a day</span></h1>
      <p class="intro">Turn a static report, demo or docs folder into a temporary public link from your terminal.</p>
      <div class="actions">
        <a class="button" href="#quick-start">Install and publish <svg aria-hidden="true" width="18" height="18" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.8"><path d="M10 2v15m-6-6 6 6 6-6"/></svg></a>
        <a href="#agent-handoff-title">For agents</a>
      </div>
      <p class="access">You need a publisher token. Anyone with the link can view the page. The server sets how long links can last.</p>
    </div>
` + assets.LandingStampSVG + `  </header>

  <section id="demo" aria-labelledby="demo-title" hidden>
    <div class="choices">
      <h2 id="demo-title">Try an example</h2>
      <p class="note">Build a command here. Nothing is uploaded, and this page does not check the server's expiry limits.</p>
      <div class="options">
        <div>
          <label for="source">Sample file</label>
          <select id="source">
            <option value="report.html">report.html</option>
            <option value="./report">./report/</option>
            <option value="notes.md">notes.md</option>
            <option value="site.zip">site.zip</option>
          </select>
        </div>
        <fieldset>
          <legend>Link lifetime</legend>
          <div class="durations">
            <label><input type="radio" name="expiry" value="1h" data-phrase="for an hour">1 hour</label>
            <label><input type="radio" name="expiry" value="1d" data-phrase="for a day" checked>1 day</label>
            <label><input type="radio" name="expiry" value="7d" data-phrase="for a week">7 days</label>
          </div>
        </fieldset>
      </div>
    </div>
    <div class="example">
      <div class="snippet">
        <div class="snippet-label">
          <span id="demo-label">Publish command</span>
          <button type="button" data-copy="demo-command" aria-label="Copy example command" hidden><svg aria-hidden="true" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5"><rect x="5.25" y="5.25" width="9" height="9" rx="1.5"/><path d="M2 10H1.5V3A1.5 1.5 0 0 1 3 1.5h7v1"/></svg>Copy</button>
        </div>
        <pre aria-labelledby="demo-label" aria-live="polite" aria-atomic="true"><code id="demo-command">seol publish --expires 1d report.html</code></pre>
      </div>
      <div class="receipt">
        <span>Example link</span>
        <code>https://pages.example.test/p/…/</code>
      </div>
    </div>
    <div class="preview">
      <p class="note" id="source-tip">Keep the HTML file self-contained.</p>
      <details>
        <summary>Preview the shared page</summary>
        <div class="reader">
          <div class="timeline">
            <span>Offline preview</span>
            <label><input type="checkbox" id="expired">After <span id="preview-time">1 day</span></label>
          </div>
          <div id="reader-view" aria-live="polite" aria-atomic="true">
            <div id="active-view">
              <h3>Book club, week 3</h3>
              <p>Read chapters 7 to 9 before Thursday. Bring one question and a page you would like to read aloud.</p>
            </div>
            <div id="expired-view" hidden>
              <h3>Link unavailable</h3>
              <p>The example has expired. Ask the person who shared the page for a new link.</p>
            </div>
          </div>
        </div>
      </details>
    </div>
  </section>

  <section aria-labelledby="quick-start">
    <div>
      <h2 id="quick-start" tabindex="-1">Install and publish</h2>
      <p>You need a publisher token from the person running this server. This page cannot issue one. You can also <a href="#self-host">run your own server</a>. Viewing a shared page needs no token.</p>
    </div>
    <div>
      <h3>1. Install the command</h3>
      <div class="snippet">
        <div class="snippet-label"><span id="install-label">Linux x64</span><button type="button" data-copy="install-command" aria-label="Copy Linux install commands" hidden>Copy</button></div>
        <pre tabindex="0" role="region" aria-labelledby="install-label"><code id="install-command">mkdir -p ~/.local/bin
curl -fL https://github.com/semyonfox/seol/releases/latest/download/seol_linux_x64 \
  -o ~/.local/bin/seol
chmod +x ~/.local/bin/seol
export PATH="$HOME/.local/bin:$PATH"</code></pre>
      </div>
      <p class="note">The PATH line applies to this terminal. In another terminal, add <code>~/.local/bin</code> to your PATH or run <code>~/.local/bin/seol</code> directly.</p>
      <p class="note">Other platforms are on <a href="https://github.com/semyonfox/seol/releases/latest">GitHub Releases</a>. With Go installed, use <code>go install github.com/semyonfox/seol/cmd/seol@latest</code>.</p>
      <h3>2. Configure once</h3>
      <p>Replace <code>TOKEN</code> with your publisher token locally. The command saves it on your device. Keep it out of shared pages.</p>
      <div class="snippet">
        <div class="snippet-label"><span id="configure-label">Connect to this server</span><button type="button" data-copy="configure-command" aria-label="Copy configuration command" hidden>Copy</button></div>
        <pre tabindex="0" role="region" aria-labelledby="configure-label"><code id="configure-command">seol configure --server {{.PublicBaseURL}} --token TOKEN</code></pre>
      </div>
      <h3>3. Publish your page</h3>
      <p>Replace <code>./report</code> with your HTML file, Markdown file, directory or ZIP archive. Directories and ZIPs need an <code>index.html</code> at their root.</p>
      <div class="snippet">
        <div class="snippet-label"><span id="publish-label">Publish from your terminal</span><button type="button" data-copy="publish-command" aria-label="Copy publish command" hidden>Copy</button></div>
        <pre tabindex="0" role="region" aria-labelledby="publish-label"><code id="publish-command">seol publish ./report</code></pre>
      </div>
      <p id="output-label">Example output. Share the printed URL:</p>
      <pre class="result" aria-labelledby="output-label"><code>Published: {{.PublicBaseURL}}/p/…/</code></pre>
      <p class="note">Anyone with this link can view and forward it. Do not upload credentials or private data.</p>
      <p class="note">Default upload limits are 10 MiB compressed, 50 MiB extracted and 100 archive entries. Self-hosted servers may set different limits.</p>
    </div>
  </section>

  <section aria-labelledby="how-it-works">
    <div>
      <h2 id="how-it-works">Prepare a page that works</h2>
    </div>
    <div class="facts">
      <h3>Contained scripts</h3>
      <p>Uploaded server-side code never runs. Contained inline JavaScript can power page-local interactions. External and module scripts, network requests, storage, forms and programmatic clipboard access are blocked.</p>
      <h3>Relative assets</h3>
      <p>Use paths such as <code>assets/chart.svg</code>. A path starting with <code>/</code> points to the server root, outside your published page.</p>
      <h3>Temporary</h3>
      <p>By default, pages expire after one day and can last up to seven days. This server may use different limits. A successful update restarts the selected lifetime, within the server's current maximum.</p>
      <p class="note">If publishing returns <code>ACTIVE_HTML</code>, remove the unsupported markup named in the error and try again. Keep scripts and their data inline. See <a href="https://github.com/semyonfox/seol#use">supported files and interactions</a> for the full rules.</p>
    </div>
  </section>

  <section aria-labelledby="commands">
    <div>
      <h2 id="commands" tabindex="-1">The commands</h2>
      <p>Publishing the same source path again updates its remembered active link on this configured client. Use <code>--new</code> for a separate link.</p>
    </div>
    <div>
      <pre tabindex="0" role="region" aria-label="Publishing and management commands"><code>seol publish ./report
seol publish --new ./report
seol publish --title "Report" --expires 7d ./report
seol publish --quiet ./report
seol publish --json ./report
seol history
seol list
seol stats
seol info PAGE_ID
seol replace PAGE_ID ./report
seol expiry PAGE_ID 3d
seol delete PAGE_ID</code></pre>
      <p class="note"><code>--quiet</code> prints only the URL. <code>--json</code> returns machine-readable output. Replace <code>PAGE_ID</code> with an ID from your publish output or page list.</p>
      <p class="note"><code>history</code> shows local publishing metadata and source paths. It does not restore expired content. <code>expiry PAGE_ID 3d</code> sets expiry to three days from now, if the server allows it. Use <code>info PAGE_ID</code> to see the time left, or add <code>--json</code> for the exact date.</p>
    </div>
  </section>

  <section id="agent-handoff" aria-labelledby="agent-handoff-title">
    <div class="handoff">
      <div>
        <h2 id="agent-handoff-title" tabindex="-1">Give this to your agent</h2>
        <p>Install and configure Seol first. Then use this request to create a page and return a shareable link.</p>
      </div>
      <div class="snippet">
        <div class="snippet-label"><span id="handoff-label">Request to copy</span><button type="button" data-copy="handoff-command" aria-label="Copy agent handoff request" hidden>Copy</button></div>
        <pre tabindex="0" role="region" aria-labelledby="handoff-label"><code id="handoff-command">Create a static site for the result.
Publish it with:

  seol publish --quiet DIRECTORY

Return the shareable URL.
Do not include private data.</code></pre>
      </div>
    </div>
    <p class="note">For repeated use, ask Codex to use <code>$skill-installer</code> to install the <a href="https://github.com/semyonfox/seol/tree/main/skills/seol">Seol skill</a>.</p>
  </section>

  <section aria-labelledby="self-host">
    <div>
      <h2 id="self-host" tabindex="-1">Run your own</h2>
      <p>Seol is one Go binary with SQLite metadata and filesystem storage. The included Compose setup can run it with an optional Cloudflare Tunnel sidecar.</p>
    </div>
    <div>
      <pre tabindex="0" role="region" aria-label="Self-hosting commands"><code>git clone https://github.com/semyonfox/seol.git
cd seol
cp .env.example .env
# Set SEOL_TOKEN in .env, then:
docker compose up --build -d</code></pre>
      <p class="note">See the <a href="https://github.com/semyonfox/seol#quick-start">server setup instructions</a> for configuration and tunnel setup.</p>
    </div>
  </section>
</main>
<footer>
  <p><a href="https://github.com/semyonfox/seol">Source on GitHub</a> · MIT licensed</p>
  <details id="privacy-settings" data-enabled="{{.TelemetryEnabled}}" data-endpoint="{{.TelemetryEndpoint}}">
    <summary>Privacy</summary>
    <p>Optional self-hosted statistics count landing-page views, command copies and fixed copy-error categories. They never include page content, links, IDs, error messages or visitor identifiers. Counts expire after 30 days and error counts after 14 days.</p>
    <p>Collection is off until the server owner configures it. Browser privacy signals are respected. Your opt-out preference stores only a boolean on this browser.</p>
    <label class="privacy-toggle"><input id="anonymous-counts" type="checkbox" disabled>Allow anonymous counts</label>
    <p id="privacy-status" role="status" aria-live="polite" aria-atomic="true">Anonymous counts are off.</p>
  </details>
</footer>
</body>
</html>`))

// only startup configuration affects this template
func renderLandingPage(cfg Config) ([]byte, error) {
	endpoint := ""
	if cfg.TelemetryEnabled {
		endpoint = cfg.TelemetryEndpoint
	}
	var page bytes.Buffer
	if err := landingPageTemplate.Execute(&page, struct {
		PublicBaseURL     string
		TelemetryEnabled  bool
		TelemetryEndpoint string
	}{cfg.PublicBaseURL, cfg.TelemetryEnabled, endpoint}); err != nil {
		return nil, fmt.Errorf("render landing page: %w", err)
	}
	return page.Bytes(), nil
}

// allow telemetry connections only when enabled. Configuration validation
// restricts the endpoint to HTTPS or a same-origin path
func landingCSP(cfg Config) string {
	connect := "'none'"
	if cfg.TelemetryEnabled {
		connect = "'self'"
		if parsed, err := url.Parse(cfg.TelemetryEndpoint); err == nil && parsed.Scheme == "https" {
			connect = "https://" + parsed.Host
		}
	}
	return "default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; img-src 'self'; connect-src " + connect + "; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"
}

func (s *Server) landingPage(w http.ResponseWriter, r *http.Request) {
	// allow indexing of the landing page while uploads keep noindex
	w.Header().Del("X-Robots-Tag")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", s.landingCSP)
	w.Header().Set("Cache-Control", "public, max-age=300")
	s.landing.write(w, r)
}

func serveBrandAsset(contentType string, data []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "public, max-age=3600")
		_, _ = w.Write(data)
	}
}

func (s *Server) landingScript(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	s.landingJS.write(w, r)
}
