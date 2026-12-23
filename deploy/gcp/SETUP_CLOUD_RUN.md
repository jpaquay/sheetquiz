# Deploying SheetQuiz on Google Cloud Run

SheetQuiz compiles to a static single-binary Go server well suited to Google Cloud Run Gen2 with scale-to-zero.

## 1. Key Runtime Requirements

Because quiz rooms and WebSocket connections live in memory inside the room actor (`internal/game`):

- Set `--max-instances=1` and `--session-affinity` so all players and the host land on the same active container without split-brain room state.
- Set `--concurrency=250` (matching `DefaultMaxPlayers = 200` + host/HTTP requests) so a single instance does not saturate or queue connections at low concurrency limits.
- Set `--timeout=3600` to keep WebSocket connections open up to 60 minutes.
- Set `--cpu-boost`, `--no-cpu-throttling`, and `--memory=512Mi` for fast cold starts, deterministic question countdown timers, and Gemini Live audio bridging.
- Probe `GET /api/healthz` (Cloud Run Google Frontend reserves external `/healthz` and returns 404).
- Provide a persistent `SESSION_SECRET` via Secret Manager (`SESSION_SECRET_NAME`) so signed tokens and OAuth cookies survive container restarts.

## 2. Optional Dual-Service Direct Cloud Run IAP Topology

If you want public unauthenticated player access (`https://quiz.example.com`) while restricting quiz hosting (`https://host.quiz.example.com`) to approved Google accounts without paying for an External HTTPS Load Balancer:

1. Deploy `sheetquiz` publicly (`--allow-unauthenticated`) using [`cloudrun-sheetquiz.yaml`](cloudrun-sheetquiz.yaml) with `IAP_REQUIRED=true`, `IAP_ADMIN_EMAILS=host@example.com`, and `ALLOWED_ORIGINS=quiz.example.com,host.quiz.example.com`.
2. Deploy `sheetquiz-host` from the **same container image** with Direct Cloud Run IAP enabled (`--iap`) and `HOST_PROXY_TARGET` pointing to the `sheetquiz` Cloud Run URL (see [`cloudrun-sheetquiz-host.yaml`](cloudrun-sheetquiz-host.yaml)). Why two services for one protected app? Cloud Run Direct IAP applies to an entire service and cannot exempt player `/ws` or `/api/rooms/{code}/join` routes while gating `/host`, so `sheetquiz-host` acts as a €0/mo IAP proxy that verifies the user, signs `X-SheetQuiz-Proxy-Auth`, and forwards `X-Goog-IAP-JWT-Assertion` to `sheetquiz`. If you also operate an open community demo (like `sheetquiz-public` at `https://quiz.netdev.be`), run that as a separate service with `IAP_REQUIRED=false`.
3. Grant `roles/iap.httpsResourceAccessor` on `sheetquiz-host` only to your authorized hosts.
4. `sheetquiz-host` verifies the Google ES256 IAP JWT, signs an HMAC-SHA256 attestation (`X-SheetQuiz-Proxy-Auth`) using the shared `SESSION_SECRET`, and forwards both HTTP and WebSockets (`/ws`, `/ws/voice`) to `sheetquiz`, which independently re-verifies both the HMAC attestation and the ES256 IAP JWT.

```mermaid
flowchart LR
  Players["Players (quiz.example.com)"] --> SQ["Cloud Run: sheetquiz (IAP_REQUIRED=true, Room Actor + WS)"]
  Host["Authorized Hosts (host.quiz.example.com)"] --> IAP["Cloud Run Direct IAP (--iap Gate)"]
  IAP --> SQHost["Cloud Run: sheetquiz-host (HOST_PROXY_TARGET Proxy + HMAC)"]
  SQHost -->|"HTTP + WS + X-SheetQuiz-Proxy-Auth"| SQ
```

## 3. Secrets Setup & Google Drive Picker (Secret Manager)

```bash
# 1. Session & proxy attestation secret
openssl rand -hex 32 | tr -d '\n' | gcloud secrets create sheetquiz-session-secret \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-

# 2. Optional: Gemini Live Voice Host API key
printf '%s' 'YOUR_GEMINI_API_KEY' | gcloud secrets create sheetquiz-gemini-api-key \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-

# 3. Optional: Google Drive Picker (drive.file least-privilege scope, zero cookies)
#    Enable picker.googleapis.com + sheets.googleapis.com and restrict the API key to
#    picker.googleapis.com + your HTTP referrers; set GOOGLE_PICKER_APP_ID=<project-number>
printf '%s' 'YOUR_OAUTH_CLIENT_ID' | gcloud secrets create sheetquiz-google-oauth-client-id \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-
printf '%s' 'YOUR_PICKER_BROWSER_API_KEY' | gcloud secrets create sheetquiz-google-picker-api-key \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-

# 4. Optional: Server-side Google OAuth 2.0 Web Client for private Google Sheets
#    Authorized redirect URI: https://host.quiz.example.com/api/oauth/google/callback
#    Scope: https://www.googleapis.com/auth/spreadsheets.readonly
printf '%s' 'YOUR_OAUTH_CLIENT_SECRET' | gcloud secrets create sheetquiz-google-oauth-client-secret \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-
```

> **Note on OAuth Consent Screen:** For public users outside test-user allowlists, publish the OAuth Consent Screen from **Testing** to **In production** and add your deployment origins under **Authorized JavaScript origins** for the Web Client. Keep `GOOGLE_OAUTH_CLIENT_SECRET` unset on open public deployments (`IAP_REQUIRED=false`) so only single-file `drive.file` Picker selection is offered (`deploy-cloudrun.sh` skips mounting it automatically unless `ENABLE_GOOGLE_OAUTH=true`).

## 4. Deploy with `deploy-cloudrun.sh`

Ensure an Artifact Registry Docker repository exists in `CICD_PROJECT` (`RUN_PROJECT` by default), then preview or deploy:

```bash
# Preview commands safely (supports split CICD_PROJECT / RUN_PROJECT and custom secret names)
RUN_PROJECT=YOUR_GCP_PROJECT_ID \
CICD_PROJECT=YOUR_CICD_PROJECT_ID \
SERVICE_NAME=sheetquiz-public \
SESSION_SECRET_NAME=sheetquiz-public-session-secret \
PUBLIC_BASE_URL=https://quiz.example.com \
./deploy/gcp/deploy-cloudrun.sh --dry-run

# Build and deploy
RUN_PROJECT=YOUR_GCP_PROJECT_ID \
CICD_PROJECT=YOUR_CICD_PROJECT_ID \
SERVICE_NAME=sheetquiz-public \
SESSION_SECRET_NAME=sheetquiz-public-session-secret \
PUBLIC_BASE_URL=https://quiz.example.com \
./deploy/gcp/deploy-cloudrun.sh
```

Note: `deploy-cloudrun.sh` enables `cloudbuild.googleapis.com` and `artifactregistry.googleapis.com` only on `CICD_PROJECT` (and only when `--skip-build` is not set), passes `--project` and `--region` explicitly on every `gcloud` call, and never mutates your global `gcloud config`.
