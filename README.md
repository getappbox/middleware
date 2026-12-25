[![Sponsor on GitHub](https://img.shields.io/badge/Sponsor%20on%20GitHub-EA4AAA?style=for-the-badge&logo=github&logoColor=white)](https://github.com/sponsors/vineetchoudhary)
[![Buy me a coffee](https://img.shields.io/badge/Buy%20me%20a%20coffee-FFDD00?style=for-the-badge&logo=buy-me-a-coffee&logoColor=black)](https://buymeacoffee.com/vineetchoudhary)
[![Build status](https://img.shields.io/github/actions/workflow/status/getappbox/middleware/docker-image.yml?branch=main&style=for-the-badge&logo=githubactions&logoColor=white&label=build)](https://github.com/getappbox/middleware/actions/workflows/docker-image.yml)
[![Docker image](https://img.shields.io/badge/ghcr.io-middleware-2496ED?style=for-the-badge&logo=docker&logoColor=white)](https://github.com/getappbox/middleware/pkgs/container/middleware)

# AppBox Middleware

The AppBox middleware

| Hostname | Role | Routes |
|---|---|---|
| `api.getappbox.com` | AppBox client API | `/api/v1/*` |
| `install.getappbox.com` | Install / proxy layer | `/cors`, `/install/**`, `/appinfo/**` |

**Contents**: [Quick start](#quick-start) · [Configuration](#configuration) ·
[API reference](#api-reference) · [Operations](#operations) · [Support](#support)

---

## Quick start

Docker Compose uses the variables listed in its `environment` block. Set them in your shell or deployment environment. The Docker run and native examples below use a `.env` file:

```bash
cp .env.example .env
```

Fill in the values (see [Configuration](#configuration)).

### Option 1: Docker Compose

```bash
docker compose pull app
```

```bash
docker compose up -d app
```

```bash
curl http://localhost:2551/
```

### Option 2: Docker run

```bash
docker pull ghcr.io/getappbox/middleware:latest
```

```bash
docker run -d --name middleware --env-file .env -p 8080:8080 --restart unless-stopped ghcr.io/getappbox/middleware:latest
```

Pin a specific published version in production rather than tracking `latest` (replace `VERSION`):

```bash
docker run -d --name middleware --env-file .env -p 8080:8080 --restart unless-stopped ghcr.io/getappbox/middleware:VERSION
```

### Option 3: Build the image directly

```bash
docker build -t middleware:latest .
```

```bash
docker run -d --name middleware --env-file .env -p 8080:8080 middleware:latest
```

The image is a two-stage build (Go 1.27.5 builder → `scratch` runtime, statically linked executable), runs as the non-root user `65532:65532`, and ships a `HEALTHCHECK` that probes the HTTP server:

```bash
docker inspect --format '{{.State.Health.Status}}' middleware
```

### systemd (native install)

Install the unit file at `/etc/systemd/system/middleware.service` (`middleware.service` in this repo). It runs `/opt/appbox-middleware/bin/middleware` and loads secrets from `/opt/appbox-middleware/.env`.

```bash
sudo systemctl daemon-reload && sudo systemctl enable --now middleware
```

### Updating

**Docker Compose** (pulls the published GHCR image):

```bash
git pull && docker compose pull app && docker compose up -d app
```

**Prebuilt GHCR image:**

```bash
docker pull ghcr.io/getappbox/middleware:latest && docker compose up -d app
```

**Native** (do not run as root):

```bash
cd /opt/appbox-middleware
```

```bash
git fetch && git pull
```

```bash
go build -trimpath -ldflags="-s -w" -o bin/middleware ./cmd/middleware
```

```bash
sudo service middleware restart
```

---

## Configuration

All configuration is environment variables, loaded from `.env.<environment>` and `.env` or passed through the environment by Compose/systemd. `.env.example` is the annotated reference for these settings:

| Variable | Purpose | Default |
|---|---|---|
| `PORT` | HTTP listen port | `8080` (fallback) |
| `APPBOX_CLIENT_TOKEN` | Shared secret for `X-AppBox-Client-Token` | Required |
| `DROPBOX_APP_KEY` | Public OAuth client_id served by `/api/v1/config` | - |
| `DROPBOX_TOKEN_CACHE_TTL_SECONDS` | How long a verified Dropbox token stays cached | `600` |
| `MAILGUN_API_KEY` / `MAILGUN_DOMAIN` / `MAILGUN_FROM` | Build-email delivery | - |
| `MAIL_LINK_ALLOWED_HOSTS` | Hosts a build email may link to. See [email links](#email-links) | AppBox's own hosts, plus those of `YOURLS_API_URL`, `SHORTLINK_TARGET_BASE` and the short links |
| `MAIL_RECIPIENTS_PER_DAY` | Different email addresses per Dropbox account in 24 hours, `0` for no limit | `5000` |
| `YOURLS_API_URL` / `YOURLS_SIGNATURE_SECRET` | Short-link backend | - |
| `SHORTLINK_TARGET_BASE` | Installer page the short link points at. S3 targets must match it, so production uses `https://web.getappbox.com` | - |
| `CORS_PROXY_ALLOWED_HOSTS` | Host suffixes `/cors?url=` may proxy to | `dropbox.com,dropboxusercontent.com,getappbox.com` |
| `PROXY_MAX_BODY_BYTES` | Max bytes buffered from one proxied response | `4194304` (4 MiB) |
| `GITHUB_LATEST_RELEASE_URL` / `HOMEBREW_CASK_URL` | Update-check upstreams | - |
| `UPDATE_CACHE_TTL_SECONDS` | Update-check cache lifetime | `3600` |
| `NOTIFY_ALLOWED_HOSTS` | Host suffixes `/api/v1/notify` may POST to | Slack + Teams hosts |
| `TRUSTED_PROXY_COUNT` / `TRUSTED_PROXY_CIDRS` | Right-side forwarded-IP hops for rate limits and YOURLS, with an optional immediate-proxy IP/CIDR allowlist | `1` / empty |

A missing `/api/v1` secret is logged by name at boot but is **not** fatal. The install/appinfo/cors routes keep serving, and the affected `/api/v1` endpoints return errors per request.

---

## API reference

### Conventions

**Authentication.** Every `/api/v1` route requires the static client token header. Shortening, mail and notification endpoints additionally require the caller's Dropbox access token as `Authorization: Bearer <token>`, server verifies it against Dropbox and caches the verdict by token digest for `DROPBOX_TOKEN_CACHE_TTL_SECONDS`. Only real, logged-in AppBox users can use the short links, send mail, or fire notifications.

**Errors.** Most `/api/v1` failures return this envelope:

```json
{ "error": { "code": "snake_case_code", "message": "Human readable detail." } }
```

| Code | Status | Meaning |
|---|---|---|
| `invalid_client_token` | 401 | Missing/incorrect `X-AppBox-Client-Token` |
| `missing_dropbox_token` / `invalid_dropbox_token` | 401 | Bearer token absent or rejected by Dropbox |
| `invalid_body` | 400 | Body did not decode into the expected shape |
| `invalid_recipients` | 400 | Not 1–100 valid email addresses |
| `invalid_service` | 400 | `service` was not `slack` or `teams` |
| `invalid_url` | 400 | Malformed URL in the request body, or an email link to another host |
| `webhook_not_allowed` | 403 | Webhook host not on `NOTIFY_ALLOWED_HOSTS` |
| `rate_limited` | 429 | Bucket exhausted. See `Retry-After` |
| `misconfigured` | 500 | A required env var is unset |
| `verification_unavailable` | 503 | Dropbox verification outage (fails closed, uncached) |
| `shortener_unavailable` / `mail_provider_error` / `notify_failed` / `update_check_unavailable` | 502 | Upstream provider failed |

**Rate limits.** Fixed window, per client IP, in-memory (single instance). Exceeding a bucket returns `429` with a `Retry-After` header.

| Bucket | Limit |
|---|---|
| `/api/v1/config` | 120 / min |
| `/api/v1/latest-version` | 120 / min |
| `/api/v1/shorten` | 60 / min |
| `/api/v1/mail/send` | 20 / min |
| `/api/v1/notify` | 60 / min |
| Install / appinfo / cors routes | 300 / min |
| Dropbox tokens that Dropbox rejects | 30 / min |
| Different email addresses per Dropbox account | 5000 / day |

IPv6 clients are counted by their /64 network, and by their /48 network for Dropbox tokens.

Up to four new Dropbox tokens per client are checked at the same time, or two while other clients keep the service busy. Up to 16 more requests wait for their turn, for at most 20 seconds, so parallel CI jobs behind one address pass unless Dropbox is very slow. Tokens that Dropbox accepts do not count, and neither do outages of Dropbox.

Mailing the same testers again does not count towards the daily limit, however often a team builds.

### Email links

`installURL` in `POST /api/v1/mail/send` must link to an allowed host, so that the install button of an email never opens another site. The app name, version and personal message are text from the developer, which this rule does not cover. By default the allowed hosts are `appbox.me`, `web.getappbox.com`, `getappbox.com`, the hosts of `YOURLS_API_URL` and `SHORTLINK_TARGET_BASE`, and the host of the short links that YOURLS returns.

`MAIL_LINK_ALLOWED_HOSTS` replaces this list. An entry is a host such as `link.example.com`, which means HTTPS on port 443, or it names a port or scheme, such as `link.example.com:8443` or `http://link.example.com`. A subdomain needs its own entry. Include `getappbox.com`, because the test email of the app links there.

### S3 publication links

`POST /api/v1/shorten` also accepts `provider: "s3"` with `url` set to the complete install-page URL (`https://web.getappbox.com/?provider=s3&url=<encoded public HTTPS appinfo.json URL>`). The outer page must match `SHORTLINK_TARGET_BASE`; the inner metadata may use an AWS, Spaces or custom public domain. Unknown providers, duplicate parameters and credential-bearing or non-HTTPS sources are rejected before shortening. Requests still need the client token and the publisher's Dropbox bearer token. Omitting `provider` keeps the existing Dropbox request and target behavior.

S3 responses also include `provider: "s3"`. Publishers accept a short URL only with that confirmation, so an older service that ignores the request's provider cannot return a Dropbox target for an S3 link. Dropbox responses keep their existing shape. The middleware never fetches or proxies S3 metadata, manifests or IPAs; the install page and SDK download them anonymously from storage. Deploy matching readers before enabling S3 publishing.

---

## Operations

### Memory bounds

1. **`/cors` host allowlist**: restricts allowed upstream hosts.
2. **`PROXY_MAX_BODY_BYTES`**: caps proxied upstream bodies (default 4 MiB).
3. **Self-sweeping token cache**: removes expired, unread Dropbox token verdicts and caps cache entries.

## Support

If AppBox has been useful to you, consider supporting its continued development.

<a href="https://github.com/sponsors/vineetchoudhary">
  <img src="https://img.shields.io/badge/Sponsor%20on%20GitHub-EA4AAA?style=for-the-badge&logo=github&logoColor=white" alt="Sponsor on GitHub" height="50">
</a>
<a href="https://buymeacoffee.com/vineetchoudhary">
  <img src="https://img.shields.io/badge/Buy%20me%20a%20coffee-FFDD00?style=for-the-badge&logo=buy-me-a-coffee&logoColor=black" alt="Buy Me a Coffee" height="50">
</a>

Thank you for supporting open source! 🙏
