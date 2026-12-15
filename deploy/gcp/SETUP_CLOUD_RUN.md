# Deploying SheetQuiz on Google Cloud Run

SheetQuiz compiles to a static single-binary Go server well suited to Google Cloud Run Gen2 with scale-to-zero.

## 1. Key Runtime Requirements

Because quiz rooms and WebSocket connections live in memory inside the room actor (`internal/game`):

- Set `--max-instances=1` and `--session-affinity` so all players and the host land on the same active container.
- Set `--timeout=3600` to keep WebSocket connections open up to 60 minutes.
- Set `--no-cpu-throttling` and `--memory=512Mi` for deterministic question countdown timers and Gemini Live audio bridging.
- Provide a persistent `SESSION_SECRET` via Secret Manager so signed tokens and OAuth cookies survive container restarts.

## 2. Optional Dual-Service Direct Cloud Run IAP Topology

If you want public unauthenticated player access (`https://quiz.example.com`) while restricting quiz hosting (`https://host.quiz.example.com`) to approved Google accounts without paying for an External HTTPS Load Balancer:

1. Deploy `sheetquiz` publicly (`--allow-unauthenticated`) using [`cloudrun-sheetquiz.yaml`](cloudrun-sheetquiz.yaml) with `IAP_REQUIRED=true`, `IAP_ADMIN_EMAILS=host@example.com`, and `ALLOWED_ORIGINS=quiz.example.com,host.quiz.example.com`.
2. Deploy `sheetquiz-host` from the **same container image** with Direct Cloud Run IAP enabled (`--iap`) and `HOST_PROXY_TARGET` pointing to the `sheetquiz` Cloud Run URL (see [`cloudrun-sheetquiz-host.yaml`](cloudrun-sheetquiz-host.yaml)).
3. Grant `roles/iap.httpsResourceAccessor` on `sheetquiz-host` only to your authorized hosts.
4. `sheetquiz-host` verifies the Google ES256 IAP JWT, signs an HMAC-SHA256 attestation (`X-SheetQuiz-Proxy-Auth`) using the shared `SESSION_SECRET`, and forwards both HTTP and WebSockets (`/ws`, `/ws/voice`) to `sheetquiz`, which independently re-verifies both the HMAC attestation and the ES256 IAP JWT.

## 3. Secrets Setup (Secret Manager)

```bash
# 1. Session & proxy attestation secret
openssl rand -hex 32 | tr -d '\n' | gcloud secrets create sheetquiz-session-secret \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-

# 2. Optional: Gemini Live Voice Host API key
printf '%s' 'YOUR_GEMINI_API_KEY' | gcloud secrets create sheetquiz-gemini-api-key \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-

# 3. Optional: Google OAuth 2.0 Web Client for private Google Sheets
#    Authorized redirect URI: https://host.quiz.example.com/api/oauth/google/callback
#    Enable sheets.googleapis.com and scope: https://www.googleapis.com/auth/spreadsheets.readonly
printf '%s' 'YOUR_OAUTH_CLIENT_ID' | gcloud secrets create sheetquiz-google-oauth-client-id \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-
printf '%s' 'YOUR_OAUTH_CLIENT_SECRET' | gcloud secrets create sheetquiz-google-oauth-client-secret \
  --project=YOUR_GCP_PROJECT_ID --replication-policy=automatic --data-file=-
```

## 4. Deploy with `deploy-cloudrun.sh`

Ensure an Artifact Registry Docker repository exists in your project/region, then preview or deploy:

```bash
# Preview commands safely
RUN_PROJECT=YOUR_GCP_PROJECT_ID \
PUBLIC_BASE_URL=https://quiz.example.com \
./deploy/gcp/deploy-cloudrun.sh --dry-run

# Build and deploy
RUN_PROJECT=YOUR_GCP_PROJECT_ID \
PUBLIC_BASE_URL=https://quiz.example.com \
./deploy/gcp/deploy-cloudrun.sh
```

Note: `deploy-cloudrun.sh` passes `--project` and `--region` explicitly on every `gcloud` call and never mutates your global `gcloud config`.
