# Seol operations handoff

## Service

- Public URL: <https://seol.semyon.ie>
- Local origin: `http://127.0.0.1:8788`
- Application container: `seol`, image `seol:<short commit>`
- Persistent Docker volume: `seol-data`
- Restart policy: `unless-stopped`

Public traffic reaches `seol` through the shared ingress stack in the private
`server-stacks` repository: a Cloudflare Tunnel in front of an nginx container,
which reaches Seol over the internal `edge-seol` network. Seol has no tunnel
container of its own in production. Publishing and management requests require
`SEOL_TOKEN`. Keep it out of the repository and command output.

The checked-in `compose.yaml`, with its optional `tunnel` profile, is for a
standalone installation, not for the live service.

## Routine checks

```bash
curl --fail http://127.0.0.1:8788/health
curl --fail https://seol.semyon.ie/health
docker ps --filter name=seol
docker logs --tail 100 seol
```

With the CLI configured and the API token available:

```bash
seol stats --server https://seol.semyon.ie
seol list --server https://seol.semyon.ie
```

`seol stats --json` is suitable for scripts. It reports active, expired,
and deleted page counts, stored file and byte totals, and the nearest active
expiry.

## Deployment

Jenkins deploys every push to `main`. The job and its pipeline live in
`server-stacks` (`jenkins/seol/Jenkinsfile`). It waits for GitHub CI on the
commit, pulls the image CI built, tested and published to GHCR, tags it
`seol:<short commit>`, smoke-tests a disposable candidate,
then stops `seol`, renames it to `seol-previous` and starts the new image with
the same environment, port mapping and `seol-data` volume. If the new
container fails its health check, the job puts `seol-previous` back. Once the
public health check and homepage pass, `seol-previous` is removed.

Other branches get CI through their pull request but are not deployed.

For a clean standalone installation, copy `.env.example` to `.env`, set both
tokens and the public base URL, then use:

```bash
docker compose --profile tunnel up --build -d
```

## Rollback

Every deployed commit keeps its `seol:<short commit>` image. To roll back,
revert the change on `main` and let Jenkins deploy again. In an emergency,
start an earlier image by hand with the same environment,
`--restart unless-stopped`, `-p 127.0.0.1:8788:8080`, `-v seol-data:/data`, and `docker network connect
edge-seol seol`, then confirm `/health` locally and publicly. Do not delete
`seol-data`. Every release shares it.

## Backup

The `seol-data` volume contains both the SQLite database and uploaded page
files. Back up the complete volume consistently. The simplest safe procedure is
to stop `seol`, snapshot or copy the volume, and then restart it. The tunnel
may remain running during this short maintenance window.

## Management scope

There is deliberately no web admin dashboard. The authenticated CLI provides
the useful management surface without adding sessions, cookies, or another
privileged UI to secure.

## Abuse control

Authenticated publishing is protected by the application limits (10 MiB uploaded,
50 MiB extracted, 100 archive entries, one-day default expiry, seven-day
maximum), a two-upload concurrency cap, and a built-in upload rate limit. Production sets
`SEOL_UPLOADS_PER_MINUTE=5` and `SEOL_TRUST_PROXY_HEADERS=true`, so
Seol groups requests by Cloudflare's validated `CF-Connecting-IP` value.
Enable trusted proxy headers only while the origin remains private behind the
tunnel.

An equivalent Cloudflare rate-limiting rule for `POST /api/v1/pages` is useful
defense in depth when the zone plan supports method matching. Keep public page
reads and authenticated management requests outside that edge rule. The
application limit remains authoritative because Cloudflare rate-limit matching
capabilities vary by plan.
