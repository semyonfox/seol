# Anonymous landing-page counts

Optional self-hosted statistics cover the public landing page only. Collection
requires both `SEOL_TELEMETRY_ENABLED=true` and an owner-configured
`SEOL_TELEMETRY_ENDPOINT`, an HTTPS ingestion URL or a relative same-origin
proxy path. No endpoint is preselected. Keep it off until the collector and its
proxy have been reviewed and separately deployed.

The browser sends only `version`, `app`, `kind`, `name`, `surface` and `route`.
Seol uses fixed landing-page view, successful copy and clipboard-permission
failure categories. It never sends command text, uploaded content, page IDs,
URLs, exception messages, stacks or visitor identifiers. Uploaded pages and
404/410 documents remain outside collection; their content policy is unchanged.

While collection is on, the landing page shows an "Allow anonymous counts" box.
Unticking it stops collection in that browser. Its local preference stores only a
disabled/enabled boolean. Global Privacy Control and Do Not Track
also disable sends. Transport omits credentials and referrers, rejects redirects,
aborts after two seconds and never retries. Each document is limited to 20
attempts per minute, 200 in its lifetime and one request at a time. Repeated
copy-error categories are limited to once per minute. Failed statistics requests
do not affect copying or navigation.

The collector contract permits daily aggregate counters only, with 30-day count
retention and 14-day error-count retention. The ingestion proxy must strip
request metadata and disable access logs on its dedicated path. These settings
belong to the collector deployment, not Seol's page retention. Existing
operational and security logs remain separate.
