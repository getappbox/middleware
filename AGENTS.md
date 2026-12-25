# Working in AppBox Middleware

Repository: https://github.com/getappbox/middleware. Go module: `github.com/getappbox/middleware`. The local checkout is `../AppBox-Middleware` relative to the macOS app checkout.

## Current stage

The Swift/Vapor backend has been rewritten in Go. Release `3.2.0` on `main` has the Go migration, validated uploader-IP forwarding, bounded rate state, request/worker recovery and optional YOURLS plugin. Work can be on another branch, so check `git status` first. Preserve the existing checkout and user-directed branch state. There is no Swift build or runtime requirement for this repository.

The service remains a backward-compatible replacement for the existing AppBox backend. Preserve existing clients and installed builds. Automated tests cover local behavior, including fake provider responses and executable startup. They do not establish production rollout, real provider delivery or iPhone OTA acceptance. Verify and record those separately before reporting the Go service as deployed or ready for release.

Do not commit, push, publish images, deploy or rewrite Git history unless asked. Preserve unrelated working-tree and staging changes.

## Source layout

| Path | Responsibility |
|---|---|
| `cmd/middleware/` | Executable, compatibility flags, environment loading, logging, health checks, TCP/Unix listeners and graceful shutdown |
| `internal/middleware/server.go` | HTTP routing, authentication order, error envelopes, rate limits and bounded upstream reads |
| `internal/middleware/recovery.go` | Request panic isolation, safe error responses, partial-response aborts and redacted recovery logging |
| `internal/middleware/config.go` | Environment settings, defaults and dotenv compatibility |
| `internal/middleware/services.go`, `links.go`, `email.go` | YOURLS shortening, install-link validation, Mailgun emails, Slack/Teams payloads and update checks |
| `internal/middleware/proxy.go`, `redirect.go`, `plist_validation.go` | Dropbox paths and query strings, proxy headers, redirect rules and bounded XML/binary manifest handling |
| `internal/middleware/request_body.go` | Compatible JSON and form decoding, request-size and decompression limits |
| `internal/middleware/cache.go`, `verification.go` | Bounded caches, client-IP resolution, concurrent Dropbox verification, its queue and cancellation |
| `internal/middleware/recipients.go` | Different email recipients per Dropbox account and day, kept as digests |
| `internal/middleware/testdata/` | Captured Swift HTTP/email behavior and shared storage-link fixtures |
| `tests/http/`, `tests/process/` | Public HTTP contracts and compiled-executable integration tests |
| `tests/runner/`, `tests/privacy/` | Test-script prerequisites and public-file privacy checks |
| `Scripts/test.sh`, `Scripts/README.md` | Test runner, parameters and examples |
| `Dockerfile`, `docker-compose.yml`, `middleware.service` | Container and native Linux operation |
| `plugins/yourls/` | Optional configurable uploader-IP plugin installed in YOURLS, with separate PHP regression checks and installation instructions |
| `.github/workflows/docker-image.yml` | Module verification, vet, race tests, image smoke checks and conditional GHCR publication |

Use the standard library for HTTP, crypto, logging and concurrency. The direct dependencies are `golang.org/x/net` for HTML parsing and `howett.net/plist` for Apple property lists. Keep dependencies small and review changes to `go.mod` and `go.sum` together.

## Compatibility rules

Both hostname groups are served by one process. Routing is host-agnostic, while clients use the existing public domains by convention.

| Interface | Consumers and required behavior |
|---|---|
| `GET /` | Health checks. Keep the exact legacy greeting `AppBox Install Service Helper`. |
| `/appinfo/s/**`, `/appinfo/scl/**`, `/install/**`, `/cors` on `install.getappbox.com` | Public install pages and iOS SDKs, including installed builds. Keep unauthenticated access, legacy Dropbox path/query handling, `dl=1`, manifest rewriting and the shared 300/minute per-IP bucket. |
| `/api/v1/config`, `/api/v1/latest-version` on `api.getappbox.com` | GUI and CLI startup. Require `X-AppBox-Client-Token` without requiring Dropbox login. |
| `/api/v1/shorten`, `/api/v1/mail/send`, `/api/v1/notify` | GUI and CLI services. Preserve POST requests, the client token and verified caller Dropbox bearer token. |
| S3 shortening | Accept the existing complete install-page target with `provider: "s3"` and echo the provider on success. Preserve the Dropbox request/response shape. Middleware does not fetch S3 publication data. |

Preserve status codes, error-envelope differences, optional-field omission, authentication order, HEAD/OPTIONS behavior, request formats, rate buckets and `Retry-After`. Keep the existing 16 KiB request limit and compatible JSON, JSON API, URL-encoded and multipart inputs. Treat the captured Swift fixtures as compatibility evidence, alongside regression tests and current consumers.

Keep YOURLS signatures and retry behavior, Mailgun email content, Teams Adaptive Cards, update-check responses, XML and binary plist support and encoded Dropbox link handling compatible. Add a regression test for a reproduced bug before changing behavior where practical.

Emails may link only to `MAIL_LINK_ALLOWED_HOSTS`, which by default also covers the configured services and the host of the short links that YOURLS returns. `getappbox.com` has to stay on that list, because the app's test email links there. `MAIL_RECIPIENTS_PER_DAY` counts different addresses, so mailing the same testers after every build stays free. Only plain data keeps its type in the proxies, everything carries a sandbox policy, and only a manifest that the service rewrote is XML. One client can have four unknown Dropbox tokens checked at a time, two while others need the verifier, and 30 rejected per minute. Further requests wait up to 20 seconds instead of failing, because released apps never retry a refused short link or email. Everything except an accepted token and an outage of Dropbox counts, including a caller who left early. Token checks group IPv6 by /48 and route limits by /64. `internal/middleware/abuse_test.go` covers all of this.

Preserve body limits, plist allocation/depth/expansion guards, proxy response-header filtering, HTTPS/host redirect restrictions, bounded verification concurrency and cache cancellation behavior. Never remove these protections merely to simplify the rewrite.

## Cross-repository checks

Before changing a public contract, inspect the actual consumers in the related checkouts and report what you checked. Make a required matching change in the same pass or explicitly record the remaining work.

| Checkout | What to inspect |
|---|---|
| `../AppBox-iOSAppsWirelessInstallation` | GUI and CLI share `AppBoxCore` service clients, install-link generation and storage-link fixtures. |
| `../AppBox-iOS-SDK` | Install-link parsing, `/appinfo` requests, update metadata and shared fixtures. |
| `../WebApp-Dev` | Install-page source, manifest URLs, Dropbox/S3 readers and fixture tests. |
| `../WebApp` | Packaged reader assets. Local files do not prove what is deployed. |
| `../fastlane-plugin-appbox` | CLI invocation and exported upload results. Backend changes can affect it through the CLI. |
| `../AppBox-Home` | Website and download references when changing public names, URLs or release assets. |

The canonical storage-link JSON is `Fixtures/storage-links-v1.json` in the macOS repository. Its checker verifies the middleware, SDK and install-page copies:

```bash
python3 ../AppBox-iOSAppsWirelessInstallation/Scripts/check_storage_link_contract.py --web-source ../WebApp-Dev
```

Do not edit only the middleware copy at `internal/middleware/testdata/storage-links-v1.json`. Check coordinated fixtures whenever install-link validation changes.

## Build and test

`go.mod` declares Go 1.27.0. CI and the Docker builder pin Go 1.27.5. Use Go 1.27.5 or later locally and keep toolchain changes coordinated. Native race tests require CGO and a C compiler. See [test-script instructions](Scripts/README.md) for modes, compiler discovery and environment variables.

Run these checks from the repository root for relevant code changes:

```bash
go mod verify
go vet ./...
./Scripts/test.sh unit
go build -trimpath -o bin/middleware ./cmd/middleware
```

The `unit` mode runs every Go suite with `go test -race -count=1 ./...`, including the separate integration, runner and privacy tests. Keep `-count=1` so privacy checks inspect the current worktree and index each time.

Colocated `_test.go` files are standard Go and test package-private helpers. Keep them beside their packages. Broader HTTP, process, runner and privacy suites live under `tests/`. Do not expose private production helpers or copy production source into test builds just to relocate unit tests. Tests may use temporary files, local sockets and fake upstreams. They must not require real credentials, provider accounts or live notifications.

For changes affecting container behavior, run the offline smoke checks with Docker running. Leave all optional live fixtures unset:

```bash
unset E2E_DELETED_ID E2E_DELETED_RLKEY E2E_INSTALL_PATH E2E_APPINFO_PATH
E2E_SKIP_ONLINE=1 ./Scripts/test.sh e2e
```

`--no-build` reuses an existing image, so rebuild after source or Docker changes. `--keep` retains `middleware-e2e` for inspection. Each Docker run replaces any existing container with that name. `E2E_SKIP_ONLINE` skips the deleted-link group only, and does not suppress explicitly selected live manifest/app-info paths.

CI currently tests and builds Linux/amd64. Pull requests build and test without publishing. Configured pushes to `main` and tag pushes can publish to GHCR after checks, so pushing is a publication decision. An additional architecture requires its own validation before claiming support.

## Configuration and operation

Use `.env.example` as the setting reference. Process environment takes precedence over `.env.<environment>`, which takes precedence over `.env`. Preserve legacy `VAPOR_ENV`, the optional `serve` command and existing bind/environment/logging flags because native deployments can still use them.

Native startup defaults to `127.0.0.1:8080`. Docker explicitly binds `0.0.0.0:8080`, Compose maps host port `2551`, and the systemd unit sets `PORT=2550`. Keep these distinctions when changing packaging or health checks. Preserve graceful SIGTERM shutdown and the executable's local `--healthcheck` mode.

Missing API secrets are logged by variable name and do not prevent startup. Public install/proxy routes remain available, while affected client API requests retain their existing errors. Rate limits and caches are in memory per instance. Rate state is capped at 100,000 active IP-and-route windows. Expiry uses a bounded priority queue. At capacity, preserve existing budgets and reject new windows with the existing 429 envelope and a `Retry-After` until the earliest expiry. Preserve validated right-side trusted-proxy resolution and configure `TRUSTED_PROXY_COUNT` for the actual forwarding behavior. The optional `TRUSTED_PROXY_CIDRS` list binds header trust to the immediate socket peer for rate limits and shortening. Empty retains legacy count-only trust and requires network confinement. Invalid nonempty entries grant no trust.

The Docker image is a static Go executable in `scratch`, includes CA certificates and runs as `65532:65532`. Keep real environment files, key material, tests and test fixtures outside production images. Native service paths are under `/opt/appbox-middleware`.

## Public files and documentation

Keep secrets, personal checkout paths, account identifiers and real share-link fixtures out of public files, test output and staged content. Authentication values in `.env.example` remain blank. Keep actual `.env` files, `AGENTS.local.md` and private keys ignored and excluded from Docker. Read `AGENTS.local.md` if present, but never publish its contents. Use synthetic fixtures and relative checkout paths. Never discover ambient credentials or print secret values during checks.

Run the privacy suite for changes to public configuration or examples. Those regression checks do not replace a secret scan when preparing publication, and a clean worktree scan does not prove Git history is clean. Preserve existing history unless the user explicitly requests a rewrite.

Keep Markdown paragraphs and bullets on single lines. Use concise, self-documenting code with minimal comments, short API documentation and necessary tool directives. Do not use em dashes or semicolons in any README. Preserve the user-supplied root README format, badges, approved support links and section order. Update existing content only when it becomes invalid. The scripts README may document its instructions and parameters in tables.

Keep this guide current when architecture, commands, contracts or project stage change. Read the current source and Git status at the start of each session, and finish with an accurate report of changes, relevant checks and remaining limits. Do not carry forward stale test counts, removed-document links or deployment claims from earlier migration notes.

## Current verification and operations

The canonical YOURLS plugin is `plugins/yourls/appbox-middleware-ip/plugin.php`. WebApp-Dev contains private deployment settings and a harness that reads this source, not another implementation. Configure the plugin’s exact middleware peers separately from middleware’s trusted reverse proxies. Use the [plugin guide](plugins/yourls/README.md) for installation, stable `YOURLS_COOKIEKEY` and the separate middleware API signature. Keep Don’t Log Bots 1.3 disabled on affected YOURLS versions until corrected. The user confirmed deactivation restores live clicks while the AppBox plugin stays active.

Repeat IP/proxy/recovery checks with `npm run test:shortener-ip` in private `../WebApp-Dev`. Its optional `--restart-check` exercises only a disposable middleware container. Use `npm run test:deploy -- --docker` for the reader/browser/container checks and `npm run test:security -- --container --headers --sast --secrets --history` for the separate audit. Instructions and private evidence stay in that checkout. The incident-only database harness, diagnostic tool and optional third-party bot patch were removed after diagnosis.

Dated local verification covers Go race/vet/module checks, PHP ordinary/fault scenarios, Linux/amd64 smoke checks and Chromium/mobile WebKit compatibility. Reports do not prove deployment or physical-device OTA acceptance. The historical oldest manifest’s existing production 404 remains a fixture-specific warning. Browser-policy, egress and workflow hardening items remain in the private security assessment. Do not equate zero dependency CVEs with completed security acceptance.
