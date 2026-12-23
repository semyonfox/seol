# ADR-0004 Make a first publish safe to repeat

Only the reply to a create carries the new page's ID. When that reply is lost,
the CLI cannot tell whether the page exists, and publishing again used to make a
second one. The CLI now saves a random key before the upload and sends it as
`Seol-Publish-Key`. The key stays in local state until the page it made is saved.

The key and a digest of the request live on the page row, so the page and its
key commit together. The columns are nullable and older servers ignore them,
which keeps a rollback safe. Keys are scoped to the publisher token, last 24
hours, and count only while the page is active on its first version. A replaced
page no longer holds what the key published, so the key is spent.

A repeat with the same content returns the existing page. A repeat with
different content is refused with that page's ID, and the CLI replaces the page.
It saves the ID before replacing, because the replacement spends the key.

The header is not called `Idempotency-Key` because Go's HTTP client resends a
POST that carries that name. A server without publish keys would store both.
