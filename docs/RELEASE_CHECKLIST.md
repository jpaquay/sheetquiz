# SheetQuiz Release Checklist

Use this checklist before and after deploying **SheetQuiz** (`sheetquiz-public` for open public demos such as `https://quiz.netdev.be`, or `sheetquiz` + `sheetquiz-host` for IAP-restricted deployments) to Cloud Run.

---

## 1. Pre-Deploy Verification

Run the full local quality, security, and regression suite from the repository root:

```bash
# 1. Go 1.26 formatting & static analysis
gofmt -l cmd internal
go vet ./...

# 2. Go unit, concurrency stress (room/WebSocket), auth/QR/sheets hardening, and race-detector tests
go test -count=1 -race ./...

# 3. Offline Go micro-benchmarks (room actor/enqueue/normalization + sheets URL/CSV/image helpers)
go test -run=^$ -bench=. -benchtime=50ms ./internal/game ./internal/sheets

# 4. Short Go fuzz smoke checks (room sanitization + CSV/sheet loader)
go test -fuzz=FuzzSanitizeNickname -fuzztime=5s ./internal/game
go test -fuzz=FuzzParseCSV -fuzztime=5s ./internal/sheets

# 5. Frontend JS/MJS syntax & Node 22 unit tests (WCAG 2.1 AA, audio/speech fallbacks, i18n/analytics safety, live auditor)
for f in web/*.js web/tests/*.mjs scripts/*.mjs; do [ -f "$f" ] && node --check "$f"; done
node --test web/tests/frontend.test.mjs scripts/audit_live_site.test.mjs

# 6. Secret scan (must exit 0 with zero findings)
trivy fs --scanners secret --exit-code 1 .
```

### Pre-Deploy Sign-Off
- [ ] All Go tests pass with `-race` on Go 1.26 (zero data races, zero anti-spoiler violations, concurrency suites in `internal/game/concurrency_test.go` and `cmd/server/concurrency_test.go`, auth/IAP/OAuth/session/QR bounds, CSV/SSRF limits, and sanitized error responses).
- [ ] Offline Go benchmarks (`go test -run=^$ -bench=. -benchtime=50ms ./internal/game ./internal/sheets`) execute cleanly.
- [ ] All Node tests pass (`web/tests/frontend.test.mjs` and `scripts/audit_live_site.test.mjs`), covering WCAG 2.1 AA landmarks/`aria-live`/labels/`:focus-visible`, graceful audio/speech/WebSocket fallbacks, prototype-safe `i18n.js`/`analytics.js`, and fail-closed cookie/storage handling.
- [ ] `trivy fs --scanners secret --exit-code 1 .` reports zero leaked credentials or keys.
- [ ] No unintended `.env` or scratch files are included in the release commit/image (`.dockerignore` excludes `.env`, `.env.*`, `.github`, `scripts`).

---

## 2. Cloud Run Configuration Invariants

SheetQuiz stores active quiz rooms and WebSocket connections in-memory inside single-goroutine room actors (`internal/game/room.go`). Verify these manifest and live Cloud Run settings before and after deploying:

- [ ] **`autoscaling.knative.dev/maxScale: "1"`** on the service (NEVER `> 1`, which splits active rooms and WebSockets across instances).
- [ ] **`containerConcurrency: 250`** (supports `DefaultMaxPlayers = 200` + host/HTTP traffic on the single instance without premature queuing).
- [ ] **`run.googleapis.com/sessionAffinity: "true"`** enabled to keep HTTP and WebSocket upgrades pinned consistently.
- [ ] **`run.googleapis.com/cpu-throttling: "false"`** so room timers, ping keepalives, and WebSocket writers are not throttled between HTTP requests.
- [ ] **`run.googleapis.com/startup-cpu-boost: "true"`** (`--cpu-boost`) for fast cold starts.
- [ ] **`timeoutSeconds: 3600`** to allow long-lived WebSocket connections (up to 60 minutes).
- [ ] **`SESSION_SECRET`** injected from Google Secret Manager (e.g. `sheetquiz-public-session-secret` for `sheetquiz-public`, or shared `sheetquiz-session-secret` between `sheetquiz` and `sheetquiz-host`; never leave empty in production).
- [ ] **Mode-Specific Auth & Origin Settings**:
  - **Open Public (`sheetquiz-public` at `https://quiz.netdev.be`)**: `IAP_REQUIRED="false"`, `PUBLIC_BASE_URL="https://quiz.netdev.be"`, `ALLOWED_ORIGINS="quiz.netdev.be"`, `GOOGLE_OAUTH_CLIENT_SECRET` unset (Google Drive Picker `drive.file` only).
  - **IAP-Restricted (`sheetquiz` + `sheetquiz-host`)**: `IAP_REQUIRED="true"` on both services, `IAP_AUDIENCE` matches `/projects/<PROJECT_NUMBER>/locations/<REGION>/services/sheetquiz-host`, `IAP_ADMIN_EMAILS` lists only authorized quiz hosts, and `ALLOWED_ORIGINS` / `PUBLIC_BASE_URL` / `HOST_BASE_URL` match the production custom domains.

---

## 3. Strict CSP & Security Header Verification

Confirm that production responses on `GET /` enforce all required headers from `securityHeadersMiddleware` (`cmd/server/main.go`):

| Header | Required Value / Constraint |
| --- | --- |
| `Strict-Transport-Security` | `max-age=31536000; includeSubDomains` (HTTPS) |
| `X-Content-Type-Options` | `nosniff` |
| `X-Frame-Options` | `DENY` |
| `Referrer-Policy` | `strict-origin-when-cross-origin` |
| `Permissions-Policy` | `camera=(), microphone=(), geolocation=()` |
| `Content-Security-Policy` | `script-src` MUST NOT contain `'unsafe-inline'` or `'unsafe-eval'`; `object-src 'none'`; `base-uri 'self'`; `form-action 'self'`; `frame-ancestors 'none'` |

- [ ] If Google Analytics (`GA_MEASUREMENT_ID`) or Google Drive Picker (`GOOGLE_PICKER_APP_ID`) is enabled, verify the matching env vars are configured on all serving services (`sheetquiz` and `sheetquiz-host` when using the IAP proxy) so the CSP allows the required Google script/frame origins without relaxing `script-src` to `'unsafe-inline'`.

---

## 4. Post-Deploy Smoke Audit

Run the zero-dependency read-only live smoke auditor against the deployed public URL immediately after traffic shifts to the new revision (note: external `/healthz` returns Google Frontend 404 on Cloud Run custom domains, so `audit_live_site.mjs` defaults to `/api/healthz`):

```bash
# Auto-detects IAP_REQUIRED via GET /api/auth/me (safe & read-only, zero orphan rooms)
node scripts/audit_live_site.mjs --base-url https://quiz.netdev.be --check-ws-origin

# Markdown report (for release notes / PR comments)
node scripts/audit_live_site.mjs --base-url https://quiz.netdev.be --check-ws-origin --markdown

# Machine-readable JSON (for CI / automation)
node scripts/audit_live_site.mjs --base-url https://quiz.netdev.be --check-ws-origin --json
```

### What the Smoke Auditor Verifies
1. **`GET /api/healthz`** (override via `--health-path`) returns `HTTP 200` with `application/json` (`{"status":"ok"}`).
2. **`GET /`** serves HSTS (`max-age >= 31536000`), `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy`, `Permissions-Policy`, `Cache-Control: no-store`, `Content-Encoding: gzip` + `Vary: Accept-Encoding`, and a strict `Content-Security-Policy` (`script-src` free of `'unsafe-inline'`/`'unsafe-eval'`, `object-src 'none'`, `base-uri 'self'`, `form-action 'self'`, `frame-ancestors 'none'`). Hashed assets (`?v=...`) are checked for `Cache-Control: ... immutable`.
3. **`GET /api/auth/me`** and **`GET /api/voice/status`** return `HTTP 200` JSON with `Cache-Control: no-store`.
4. **Room creation guard (`POST /api/rooms`)**:
   - When `iap_required=true` (`--mode iap`): anonymous same-origin `POST /api/rooms` returns `HTTP 401` or `HTTP 403`.
   - When `iap_required=false` (`--mode public`): cross-origin `POST /api/rooms` (`Origin: https://evil-origin.invalid`) returns `HTTP 403` (`csrfOriginGuard`) with **zero orphan rooms created**.
5. **WebSocket origin check (`--check-ws-origin`)** confirms an untrusted `Origin` header is rejected before room lookup with `HTTP 403` (or `HTTP 401` behind IAP) — never `101` or `404`.

### Post-Deploy Sign-Off
- [ ] `audit_live_site.mjs` exits `0` with all checks `PASS`.
- [ ] Host can launch a demo room, display QR code, and advance through `LOBBY -> QUESTION_ACTIVE -> QUESTION_REVEAL -> LEADERBOARD -> PODIUM` (with pause/extend/lock/kick/override controls working cleanly).
- [ ] Player on mobile can join via `https://quiz.netdev.be`, submit MCQ and open-ended answers, and reconnect cleanly without losing score.
- [ ] Cloud Run logs show zero unhandled panics and zero `SESSION_SECRET is empty` warnings.

---

## 5. Rollback Procedure

If any post-deploy check fails:

1. Immediately route 100% of traffic back to the previous known-good Cloud Run revision:
   ```bash
   gcloud run services update-traffic <SERVICE_NAME> \
     --project <RUN_PROJECT> \
     --region <REGION> \
     --to-revisions <PREVIOUS_REVISION>=100
   ```
2. Re-run `node scripts/audit_live_site.mjs --base-url <PUBLIC_BASE_URL> --check-ws-origin` to confirm recovery.
3. Capture failing revision logs before deleting or superseding the bad revision.
