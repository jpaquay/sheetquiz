# SheetQuiz Release Checklist

Use this checklist before and after deploying **SheetQuiz** (`sheetquiz` and `sheetquiz-host`) to Cloud Run.

---

## 1. Pre-Deploy Verification

Run the full local quality, security, and regression suite from the repository root:

```bash
# 1. Go formatting & static analysis
gofmt -l cmd internal
go vet ./...

# 2. Go unit, concurrency stress, and race-detector tests
go test -count=1 -race ./...

# 3. Short Go fuzz smoke checks (room sanitization + CSV/sheet loader)
go test -fuzz=FuzzSanitizeNickname -fuzztime=5s ./internal/game
go test -fuzz=FuzzParseCSV -fuzztime=5s ./internal/sheets

# 4. Frontend JS syntax & Node unit tests (including live smoke auditor tests)
for f in web/*.js; do [ -f "$f" ] && node --check "$f"; done
node --test web/tests/frontend.test.mjs scripts/audit_live_site.test.mjs

# 5. Secret scan (must exit 0 with zero findings)
trivy fs --scanners secret --exit-code 1 .
```

### Pre-Deploy Sign-Off
- [ ] All Go tests pass with `-race` (zero data races, zero anti-spoiler violations).
- [ ] All Node tests pass (`web/tests/frontend.test.mjs` and `scripts/audit_live_site.test.mjs`).
- [ ] `trivy fs --scanners secret --exit-code 1 .` reports zero leaked credentials or keys.
- [ ] No unintended `.env` or scratch files are included in the release commit/image.

---

## 2. Cloud Run Configuration Invariants

SheetQuiz stores active quiz rooms and WebSocket connections in-memory inside single-goroutine room actors (`internal/game/room.go`). Verify these manifest settings in `deploy/gcp/cloudrun-sheetquiz.yaml` and `deploy/gcp/cloudrun-sheetquiz-host.yaml` before deploying:

- [ ] **`autoscaling.knative.dev/maxScale: "1"`** on `sheetquiz` (and `sheetquiz-host`) so all players and the host connect to the same in-memory room hub.
- [ ] **`run.googleapis.com/sessionAffinity: "true"`** enabled to keep HTTP and WebSocket upgrades pinned consistently.
- [ ] **`run.googleapis.com/cpu-throttling: "false"`** so room timers, ping keepalives, and WebSocket writers are not throttled between HTTP requests.
- [ ] **`timeoutSeconds: 3600`** to allow long-lived WebSocket connections (up to 60 minutes).
- [ ] **`SESSION_SECRET`** injected from Google Secret Manager (shared identically between `sheetquiz` and `sheetquiz-host` so signed host cookies and proxy IAP assertions validate cleanly; never leave empty in production).
- [ ] **IAP & Host Auth**:
  - `IAP_REQUIRED="true"` on both `sheetquiz` and `sheetquiz-host`.
  - `IAP_AUDIENCE` matches `/projects/<PROJECT_NUMBER>/locations/<REGION>/services/sheetquiz-host`.
  - `IAP_ADMIN_EMAILS` lists only authorized quiz hosts.
  - `ALLOWED_ORIGINS`, `PUBLIC_BASE_URL`, and `HOST_BASE_URL` match the production custom domains (`quiz.netdev.be` / `host.quiz.netdev.be`).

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
| `Content-Security-Policy` | `script-src` MUST NOT contain `'unsafe-inline'` or `'unsafe-eval'`; `object-src 'none'`; `frame-ancestors 'none'` |

- [ ] If Google Analytics (`GA_MEASUREMENT_ID`) or Google Drive Picker (`GOOGLE_PICKER_APP_ID`) is enabled, verify the matching env vars are configured on **both** `sheetquiz` and `sheetquiz-host` so the proxy CSP allows the required Google script/frame origins without relaxing `script-src` to `'unsafe-inline'`.

---

## 4. Post-Deploy Smoke Audit

Run the zero-dependency read-only live smoke auditor against the deployed public URL immediately after traffic shifts to the new revision:

```bash
# Human-readable terminal summary (includes WebSocket untrusted-origin probe)
node scripts/audit_live_site.mjs --base-url https://quiz.netdev.be --check-ws-origin

# Markdown report (for release notes / PR comments)
node scripts/audit_live_site.mjs --base-url https://quiz.netdev.be --check-ws-origin --markdown

# Machine-readable JSON (for CI / automation)
node scripts/audit_live_site.mjs --base-url https://quiz.netdev.be --check-ws-origin --json
```

### What the Smoke Auditor Verifies
1. **`GET /healthz`** returns `HTTP 200` with `application/json` (`{"status":"ok"}`).
2. **`GET /`** serves HSTS (`max-age >= 31536000`), `X-Content-Type-Options: nosniff`, `X-Frame-Options: DENY`, `Referrer-Policy`, and a strict `Content-Security-Policy` with **no `'unsafe-inline'` or `'unsafe-eval'` in `script-src`**.
3. **Anonymous `POST /api/rooms`** returns `HTTP 401` or `HTTP 403` when `IAP_REQUIRED=true` (fails immediately on `200`/`201`).
4. **WebSocket origin check (`--check-ws-origin`)** confirms an untrusted `Origin` header is rejected (never upgraded to `HTTP 101`).

### Post-Deploy Sign-Off
- [ ] `audit_live_site.mjs` exits `0` with all checks `PASS`.
- [ ] Authenticated host on `https://host.quiz.netdev.be` can create a demo room, display QR code, and advance through `LOBBY -> QUESTION_ACTIVE -> QUESTION_REVEAL -> LEADERBOARD -> PODIUM`.
- [ ] Player on mobile can join via `https://quiz.netdev.be`, submit MCQ and open-ended answers, and reconnect cleanly without losing score.
- [ ] Cloud Run logs show zero unhandled panics, zero `SESSION_SECRET is empty` warnings, and expected `iap_required=true` startup line.

---

## 5. Rollback Procedure

If any post-deploy check fails:

1. Immediately route 100% of traffic back to the previous known-good Cloud Run revision:
   ```bash
   gcloud run services update-traffic sheetquiz \
     --region <REGION> \
     --to-revisions <PREVIOUS_REVISION>=100
   ```
2. Re-run `node scripts/audit_live_site.mjs --base-url https://quiz.netdev.be --check-ws-origin` to confirm recovery.
3. Capture failing revision logs before deleting or superseding the bad revision.
