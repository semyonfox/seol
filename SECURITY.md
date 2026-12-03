# Security

## Reporting vulnerabilities

Please report vulnerabilities privately through GitHub's security advisory
feature rather than opening a public issue.

## Security model

Seol treats every uploaded page and its inline JavaScript as untrusted content.
Anyone who possesses a public page URL can view it; unguessable URLs are not a
substitute for authentication.

- Publishing and management require an accountless bearer credential. The
  database stores only a SHA-256-derived publisher identifier for attribution.
- Artifact responses use `sandbox allow-scripts` without `allow-same-origin`.
  Inline CSS and classic inline JavaScript work, while storage, cookies,
  external scripts, fetch and XHR, forms, framing, workers, popups, active
  embeds, and programmatic clipboard access are blocked. CSP cannot stop a
  script from navigating its own tab, and browsers do not apply it to WebRTC,
  so a page can still send what it shows elsewhere.
- Artifacts are served with `Cross-Origin-Resource-Policy: cross-origin`. The
  sandbox gives each page an opaque origin, so a same-origin policy would block
  the page's own stylesheets and images. Artifacts are readable by anyone
  holding the unguessable URL, so this grants no additional access.
- The policy is sent on every artifact response except PDF, audio and video,
  whose built-in browser viewers the sandbox directive would otherwise block
  and which run no page script. Browsers run script in XML documents too, so
  the policy is not limited to HTML and SVG.
- Requests for a service worker script under `/p/` are refused, so a page
  cannot keep answering for its URL after it is deleted or expires.
- Request logs redact page identifiers. A page ID is the capability that grants
  access to the page and must not reach a log.
- Use a dedicated content hostname with no sensitive cookies.
- Never scope API or administration cookies to a parent domain shared with the
  content hostname.
- Keep the bearer token out of uploaded content.
- Do not upload secrets, credentials, or confidential personal information.
- Put the API behind HTTPS and keep the local origin bound to loopback or a
  private container network.

ZIP uploads reject absolute paths, traversal paths, backslashes, symbolic
links, special files, excessive file counts, and excessive extracted sizes.
All HTML files are parsed before activation, and XHTML, SVG and other XML
documents go through an XML parser with the same rules. Page-local event
handlers and classic inline scripts are allowed. External and module scripts,
forms, free-text and file inputs, embedding, redirecting markup, internal DTD
subsets and XML stylesheets are rejected. CSP is still
the browser enforcement boundary rather than the parser alone.

These controls contain what an artifact can do in a visitor's browser; they
cannot determine whether displayed text is truthful. A static page can still
show deceptive instructions, payment details, or impersonated content. Keep
creation private, expiry short, indexing disabled, and remove abusive content.
