# ADR-0003 Keep CLI state and downloads within their trust boundaries

A saved publisher token belongs to the server for which it was configured.
Switching servers must leave that token behind. An explicit `SEOL_TOKEN` is the
operator's choice for this run. The local source-to-page map stores link metadata
only. A state read failure must stop the update because assuming empty state can
create duplicate pages and lose the original links.

The npm launcher fetches the native binary and its checksum from the same
release. Both downloads must stay within the expected release hosts because the
checksum is only useful when it comes from a trusted source. For other download
hosts, only same-host redirects are allowed.
