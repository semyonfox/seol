---
name: delete-comment
description: Use when asked to audit, prune or delete code comments in Seol. Keep the rationale that maintainers need and update the CI baseline.
---

# Audit code comments

1. Inspect comments in Seol's own source, including tests and build scripts. Skip generated code, vendored code and fixtures. Leave licence headers, shebangs, tool directives and ADR pointers alone.
2. Count each standalone comment or block once. Delete tautologies and stale comments. Delete excuses for workarounds and, when issue filing is authorised, file one issue per underlying problem. Group trivial problems when they have the same fix.
3. Keep a decision inline if it fits in one or two lines and only matters there. Record longer or cross-file decisions in `docs/adr/` with at most a one-line `ADR-NNNN` pointer at each place that needs it.
4. Stage new source paths so the checker sees them. Run `go run ./scripts/commentlint -print` from the repo root to see current per-file counts. Lower or remove entries in `.comment-baseline` as counts fall. A new file starts at zero. Any net increase needs a baseline change in the same PR, with a reason the reviewer can check.
5. Run `go run ./scripts/commentlint` and the checks relevant to changed files. Report the four category counts, comment lines shed, remaining decision comments and any issue links.
