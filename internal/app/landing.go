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
  <meta name="description" content="Publish a page or folder from your terminal for a temporary public link.">
  <link rel="icon" href="/favicon.svg" type="image/svg+xml">
  <title>Seol | Temporary links from your terminal</title>
  <style>
` + assets.LandingCSS + `  </style>
  <script src="/landing.js" defer></script>
</head>
<body>
<a class="skip-link" href="#main-content">Skip to content</a>
<header class="masthead">
  <a class="brand" href="/" aria-label="Seol home"><img src="/logo.svg" alt="" width="40" height="40">Seol</a>
  <nav aria-label="Main">
    <a href="#quick-start">How to publish</a>
    <a href="#agent-handoff">For agents</a>
    <a href="https://github.com/semyonfox/seol">GitHub <svg aria-hidden="true" width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.7"><path d="M3 13 13 3M4 3h9v9"/></svg></a>
  </nav>
</header>
<main id="main-content" tabindex="-1">
  <header class="hero">
    <div>
      <h1>Share a page<br><span id="headline-time">for a day</span></h1>
      <p class="intro">Turn a report or folder into a temporary public link from your terminal.</p>
      <div class="example" id="demo">
        <div class="lifetime" hidden>
          <span id="lifetime-label">Expires in</span>
          <div class="durations" role="radiogroup" aria-labelledby="lifetime-label">
            <label><input type="radio" name="expiry" value="1h" data-phrase="for an hour">1 hour</label>
            <label><input type="radio" name="expiry" value="1d" data-phrase="for a day" checked>1 day</label>
            <label><input type="radio" name="expiry" value="7d" data-phrase="for a week">7 days</label>
          </div>
        </div>
        <div class="snippet"><pre aria-live="polite" aria-atomic="true"><code id="demo-command">seol publish <span>--expires <span id="demo-expiry">1d</span></span> report.html</code></pre><button type="button" data-copy="demo-command" aria-label="Copy publish command" hidden><svg aria-hidden="true" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5"><rect x="5.25" y="5.25" width="9" height="9" rx="1.5"/><path d="M2 10H1.5V3A1.5 1.5 0 0 1 3 1.5h7v1"/></svg>Copy</button></div>
      </div>
      <p class="warning">Anyone with the link can see it until it expires. Don't publish passwords or private data.</p>
    </div>
` + assets.LandingStampSVG + `  </header>

  <section aria-labelledby="quick-start">
    <h2 id="quick-start" tabindex="-1">How to publish</h2>
    <ol class="steps">
      <li>
        <div>
          <h3>Install Seol</h3>
          <p>For Linux x64. See <a href="https://github.com/semyonfox/seol/blob/main/docs/guide.md#install">other systems and PATH help</a>.</p>
        </div>
        <div class="snippet"><pre><code id="install-command">curl -fL <span>--create-dirs</span> -o ~/.local/bin/seol https://github.com/semyonfox/seol/releases/latest/download/seol_linux_x64 && chmod +x ~/.local/bin/seol</code></pre><button type="button" data-copy="install-command" aria-label="Copy install command" hidden><svg aria-hidden="true" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5"><rect x="5.25" y="5.25" width="9" height="9" rx="1.5"/><path d="M2 10H1.5V3A1.5 1.5 0 0 1 3 1.5h7v1"/></svg>Copy</button></div>
      </li>
      <li>
        <div>
          <h3>Save your token</h3>
          <p>Publishing needs one from whoever runs this server. Replace TOKEN, or <a id="self-host" href="https://github.com/semyonfox/seol#quick-start">run your own</a>.</p>
        </div>
        <div class="snippet"><pre><code id="configure-command">seol configure <span>--server</span> {{.PublicBaseURL}} <span>--token TOKEN</span></code></pre><button type="button" data-copy="configure-command" aria-label="Copy connect command" hidden><svg aria-hidden="true" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5"><rect x="5.25" y="5.25" width="9" height="9" rx="1.5"/><path d="M2 10H1.5V3A1.5 1.5 0 0 1 3 1.5h7v1"/></svg>Copy</button></div>
      </li>
      <li>
        <div>
          <h3>Publish a page</h3>
          <p>It takes HTML, Markdown, a ZIP or a folder with index.html. See <a id="how-it-works" href="https://github.com/semyonfox/seol/blob/main/docs/guide.md#page-rules">page rules</a> and <a id="commands" href="https://github.com/semyonfox/seol/blob/main/docs/guide.md#commands">all commands</a>.</p>
        </div>
        <div class="snippet"><pre><code id="publish-command">seol publish ./report</code></pre><button type="button" data-copy="publish-command" aria-label="Copy folder publish command" hidden><svg aria-hidden="true" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5"><rect x="5.25" y="5.25" width="9" height="9" rx="1.5"/><path d="M2 10H1.5V3A1.5 1.5 0 0 1 3 1.5h7v1"/></svg>Copy</button></div>
      </li>
    </ol>
  </section>

  <section id="agent-handoff" class="handoff" aria-labelledby="agent-handoff-title">
    <div>
      <h2 id="agent-handoff-title" tabindex="-1">Let your agent publish</h2>
      <p>Paste this after setup. For regular use, add the <a href="https://github.com/semyonfox/seol/blob/main/docs/guide.md#agents">Seol skill</a>.</p>
    </div>
    <div class="snippet"><pre><code id="handoff-command">Build a static site for the result.
Run: seol publish --quiet DIRECTORY
Reply with the link.
Do not include private data.</code></pre><button type="button" data-copy="handoff-command" aria-label="Copy agent request" hidden><svg aria-hidden="true" width="16" height="16" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5"><rect x="5.25" y="5.25" width="9" height="9" rx="1.5"/><path d="M2 10H1.5V3A1.5 1.5 0 0 1 3 1.5h7v1"/></svg>Copy</button></div>
  </section>
</main>
<footer>
  <p>MIT licence</p>
  <div id="privacy-settings" data-enabled="{{.TelemetryEnabled}}" data-endpoint="{{.TelemetryEndpoint}}">
    {{if .TelemetryEnabled}}<label class="privacy-toggle"><input id="anonymous-counts" type="checkbox" disabled>Allow anonymous counts</label>
    <p>Only visits, copies and failed copies, never your pages or links. <span id="privacy-status" role="status" aria-live="polite" aria-atomic="true">Anonymous counts are off.</span></p>{{else}}<p>Anonymous counts are off.</p>{{end}}
    <a href="https://github.com/semyonfox/seol/blob/main/docs/landing-counts.md">Privacy</a>
  </div>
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
