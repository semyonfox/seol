---
name: seol
description: Publish HTML files, Markdown files, ZIP archives, or static-site directories to temporary public URLs with Seol. Use when asked to host, publish, upload, deploy, or share generated reports, notes, dashboards, diagrams, documentation, demos, webpages, or other static artifacts.
---

# Seol

Publish only when requested; this is an external side effect.

1. Require `seol` on `PATH`.
2. Accept one `.md`/`.markdown` file, one `.html`/`.htm` file, or a directory/ZIP with root `index.html`. Markdown files compile locally to 100% passive, zero-JS dark-mode HTML with compile-time syntax highlighting, pre-rendered Mermaid SVGs, and automatic bundling of local relative images.
3. For framework source, inspect its scripts/docs; when useful, run its existing
   production build and upload the static output (`dist/`, `build/`, etc.). Never
   invent an unknown build command.
4. Check text for obvious credentials or sensitive data; stop and warn if found.
5. Preserve relative assets (`assets/app.js`, not `/assets/app.js`).
6. Publish and return the printed URL:

```bash
seol publish --quiet PATH
# Optional flags such as --expires 7d and --title "Title" go before PATH
# Local Markdown-to-HTML preview without uploading:
seol render -o notes.html notes.md
```

Omit `--expires` for the one-day default unless the user requests another
duration. Seven days is the usual maximum, but the server can change both limits.
Publishing requires the configured server token. If the server is not configured,
ask the user to run:

```bash
seol configure --server URL --token TOKEN
```

Never print the token or configuration. Manage only when requested:

```bash
seol list
seol stats
seol info PAGE_ID
seol replace PAGE_ID PATH
seol expiry PAGE_ID 3d
seol delete PAGE_ID
```
