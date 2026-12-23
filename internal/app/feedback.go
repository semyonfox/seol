package app

import (
	"net/http"
)

const feedbackPageStyle = `
    :root { color-scheme:light; }
    * { box-sizing:border-box; }
    body { margin:0; min-height:100svh; display:grid; place-items:center; padding:2rem 0; background:#faf7f2; color:#201d19; font:1.125rem/1.6 system-ui,sans-serif; }
    main { width:min(34rem,calc(100% - 2rem)); }
    h1 { font-size:clamp(2rem,8vw,4rem); letter-spacing:-.035em; line-height:1.25; margin:0 0 1rem; text-wrap:balance; overflow-wrap:anywhere; }
    p { color:#6d655c; text-wrap:pretty; }
    .eyebrow { font-size:.85rem; color:#b84c20; }
    a { display:inline-flex; align-items:center; min-height:44px; padding:.5rem 0; color:#b84c20; text-underline-offset:.18em; }
    a:focus-visible { outline:3px solid #b84c20; outline-offset:4px; }
`

func writeNotFoundPage(w http.ResponseWriter) {
	writeFeedbackPage(w, http.StatusNotFound, "no-store", "Link not found", "This link could not be found",
		"This page or file could not be found. Check that you copied the full link.",
		"Ask the person who shared it for the correct link, or ask the publisher to check that the file was included.")
}

func writeGonePage(w http.ResponseWriter) {
	writeFeedbackPage(w, http.StatusGone, "public, max-age=300", "Link unavailable", "This page is no longer available",
		"Seol pages are temporary. This page has expired or been removed.",
		"Ask the person who shared this page for a new link.")
}

func writeFeedbackPage(w http.ResponseWriter, status int, cacheControl, title, heading, reason, advice string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", artifactCSP)
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <title>` + title + ` | Seol</title>
  <style>` + feedbackPageStyle + `</style>
</head>
<body>
<main>
  <p class="eyebrow">Seol · temporary static hosting</p>
  <h1>` + heading + `</h1>
  <p>` + reason + `</p>
  <p>` + advice + `</p>
  <a href="/">About Seol</a>
</main>
</body>
</html>`))
}
