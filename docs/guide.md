# Using Seol

The [landing page](https://seol.semyon.ie) covers the first publish. This page has the rest.

## Install

You need a publisher token from whoever runs the server. The landing page can't issue one. You can also [run your own server](../README.md#quick-start). Viewing a shared page needs no token.

On Linux x64:

```bash
mkdir -p ~/.local/bin
curl -fL https://github.com/semyonfox/seol/releases/latest/download/seol_linux_x64 \
  -o ~/.local/bin/seol
chmod +x ~/.local/bin/seol
```

### Other systems

- [GitHub Releases](https://github.com/semyonfox/seol/releases/latest) has builds for Linux, macOS, Windows and FreeBSD.
- With Go installed, run `go install github.com/semyonfox/seol/cmd/seol@latest`.
- With Node.js or Bun, `npx @semyonfox/seol` and `bunx @semyonfox/seol` run it without installing. See the [README](../README.md#quick-start).

### If the terminal can't find `seol`

Add its folder to your PATH:

```bash
export PATH="$HOME/.local/bin:$PATH"
```

That applies to the current terminal only. For every terminal, add the line to your shell's startup file, or run `~/.local/bin/seol` directly.

## Connect

```bash
seol configure --server https://pages.example.com --token TOKEN
```

Replace `TOKEN` with your own token. The command saves it on your device, so you only do this once. Keep the token out of shared pages.

## Commands

```bash
seol publish ./report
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
seol delete PAGE_ID
```

- Publishing prints the page's URL, ID and expiry. Share the URL.
- Publishing the same source path again updates its link, as long as you use the same configured client. `--new` makes a separate link.
- `--quiet` prints only the URL. `--json` prints machine-readable output.
- `PAGE_ID` is in the publish output and in `seol list`.
- `history` shows what you published from this machine and where the files were. It can't bring back expired content.
- `expiry PAGE_ID 3d` sets the expiry to three days from now, if the server allows it.
- `info PAGE_ID` shows the time left. Add `--json` for the exact date.

The [README](../README.md#use) also covers `render`, pages that never expire and how replacing a page works.

## Page rules

You can publish an HTML file, a Markdown file, a folder or a ZIP. Folders and ZIPs need an `index.html` at their root. A single HTML file has to be self-contained. Seol turns Markdown into HTML on your device before uploading.

- **Sharing:** anyone with the link can view the page and forward it. Don't upload credentials or private data.
- **Expiry:** pages last one day by default and up to seven. A successful update restarts the chosen lifetime, within the server's current maximum.
- **Size:** the default limits are 10 MiB compressed, 50 MiB extracted and 100 archive entries.
- **Asset paths:** use relative paths such as `assets/chart.svg`. A path starting with `/` points to the server root, outside your page.
- **Scripts:** inline JavaScript can run buttons, filters and charts inside the page. Uploaded server-side code never runs. External and module scripts, network requests, storage, forms and programmatic clipboard access are blocked.

Each server can set its own expiry and size limits.

### `ACTIVE_HTML`

This error means the page contains something Seol blocks. Remove the markup named in the error, keep scripts and their data inline, and publish again. The [README](../README.md#use) lists what is allowed.

## Agents

Install and connect Seol first, then give your agent this request:

```text
Create a static site for the result.
Publish it with: seol publish --quiet DIRECTORY
Return the shareable URL.
Do not include private data.
```

For regular use, install the [Seol skill](../skills/seol). In Codex, ask it to use `$skill-installer`.
