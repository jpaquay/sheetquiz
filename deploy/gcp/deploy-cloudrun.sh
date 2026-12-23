#!/usr/bin/env bash
set -euo pipefail

# ==============================================================================
# SheetQuiz Cloud Run Deploy Script
# - Explicit --project / --region flags everywhere (never mutates global gcloud config).
# - Supports --dry-run to preview all commands safely.
# ==============================================================================

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "${SCRIPT_DIR}/../.." && pwd)"

RUN_PROJECT="${RUN_PROJECT:-}"
CICD_PROJECT="${CICD_PROJECT:-${RUN_PROJECT}}"
REGION="${REGION:-europe-west1}"
SERVICE_NAME="${SERVICE_NAME:-sheetquiz}"
GAR_REPO="${GAR_REPO:-sheetquiz}"
SERVICE_ACCOUNT="${SERVICE_ACCOUNT:-}"
PUBLIC_BASE_URL="${PUBLIC_BASE_URL:-}"
HOST_BASE_URL="${HOST_BASE_URL:-}"
HOST_PROXY_TARGET="${HOST_PROXY_TARGET:-}"
ALLOWED_ORIGINS="${ALLOWED_ORIGINS:-}"
ROOM_TTL="${ROOM_TTL:-30m}"
CONCURRENCY="${CONCURRENCY:-250}"
IAP_REQUIRED="${IAP_REQUIRED:-false}"
IAP_AUDIENCE="${IAP_AUDIENCE:-}"
IAP_ADMIN_EMAILS="${IAP_ADMIN_EMAILS:-}"
ENABLE_GOOGLE_OAUTH="${ENABLE_GOOGLE_OAUTH:-${IAP_REQUIRED}}"
GOOGLE_OAUTH_REDIRECT_URL="${GOOGLE_OAUTH_REDIRECT_URL:-}"
GEMINI_LIVE_MODEL="${GEMINI_LIVE_MODEL:-gemini-4-live}"
GEMINI_LIVE_VOICE="${GEMINI_LIVE_VOICE:-Puck}"
GA_MEASUREMENT_ID="${GA_MEASUREMENT_ID:-}"
GA_COOKIE_DOMAIN="${GA_COOKIE_DOMAIN:-}"
GOOGLE_PICKER_APP_ID="${GOOGLE_PICKER_APP_ID:-}"

SESSION_SECRET_NAME="${SESSION_SECRET_NAME:-sheetquiz-session-secret}"
GEMINI_SECRET_NAME="${GEMINI_SECRET_NAME:-sheetquiz-gemini-api-key}"
OAUTH_CLIENT_ID_SECRET_NAME="${OAUTH_CLIENT_ID_SECRET_NAME:-sheetquiz-google-oauth-client-id}"
OAUTH_CLIENT_SECRET_NAME="${OAUTH_CLIENT_SECRET_NAME:-sheetquiz-google-oauth-client-secret}"
PICKER_API_KEY_SECRET_NAME="${PICKER_API_KEY_SECRET_NAME:-sheetquiz-google-picker-api-key}"

TAG="${TAG:-$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || date +%Y%m%d%H%M)}"

DRY_RUN=false
SKIP_BUILD=false
SKIP_APIS=false
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=true ;;
    --skip-build) SKIP_BUILD=true ;;
    --skip-apis) SKIP_APIS=true ;;
    -h|--help)
      cat <<EOF
Usage: RUN_PROJECT=<gcp-project-id> $0 [--dry-run] [--skip-build] [--skip-apis]

Environment variables:
  RUN_PROJECT                  Target GCP project ID for Cloud Run (required)
  CICD_PROJECT                 GCP project hosting Cloud Build & Artifact Registry (default: RUN_PROJECT)
  REGION                       GCP region (default: europe-west1)
  SERVICE_NAME                 Cloud Run service name (default: sheetquiz)
  GAR_REPO                     Artifact Registry Docker repository (default: sheetquiz)
  SERVICE_ACCOUNT              Optional runtime service account email
  PUBLIC_BASE_URL              Public player URL (e.g. https://quiz.example.com)
  HOST_BASE_URL                Optional IAP host URL (e.g. https://host.quiz.example.com)
  HOST_PROXY_TARGET            Optional upstream URL when deploying as an IAP host proxy
  ALLOWED_ORIGINS              Optional comma-separated WebSocket allowed origins
  ROOM_TTL                     Idle room expiration TTL (default: 30m)
  CONCURRENCY                  Cloud Run max concurrent requests per instance (default: 250)
  IAP_REQUIRED                 Enable Google IAP JWT enforcement (default: false)
  IAP_AUDIENCE                 Expected IAP JWT audience(s)
  IAP_ADMIN_EMAILS             Comma-separated allowlist of authorized host emails
  ENABLE_GOOGLE_OAUTH          Mount GOOGLE_OAUTH_CLIENT_SECRET if present (default: IAP_REQUIRED)
  GOOGLE_OAUTH_REDIRECT_URL    Optional explicit OAuth callback URL override
  GEMINI_LIVE_MODEL            Gemini Live model name (default: gemini-4-live)
  GEMINI_LIVE_VOICE            Default prebuilt voice (default: Puck)
  GA_MEASUREMENT_ID            Optional GA4 Measurement ID (e.g. G-XXXXXXXXXX)
  GA_COOKIE_DOMAIN             Optional parent cookie domain for shared consent (e.g. example.com)
  GOOGLE_PICKER_APP_ID         Optional GCP project number for Google Picker drive.file selection
  SESSION_SECRET_NAME          Secret Manager name for SESSION_SECRET (default: sheetquiz-session-secret)
  GEMINI_SECRET_NAME           Secret Manager name for GEMINI_API_KEY (default: sheetquiz-gemini-api-key)
  OAUTH_CLIENT_ID_SECRET_NAME  Secret Manager name for OAuth/Picker Client ID (default: sheetquiz-google-oauth-client-id)
  OAUTH_CLIENT_SECRET_NAME     Secret Manager name for OAuth Client Secret (default: sheetquiz-google-oauth-client-secret)
  PICKER_API_KEY_SECRET_NAME   Secret Manager name for Picker API Key (default: sheetquiz-google-picker-api-key)
  TAG                          Image tag (default: git short SHA)
EOF
      exit 0
      ;;
    *)
      echo "Unknown option: $arg" >&2
      exit 1
      ;;
  esac
done

if [[ -z "${RUN_PROJECT}" ]]; then
  echo "ERROR: RUN_PROJECT is required (e.g. RUN_PROJECT=my-gcp-project $0 --dry-run)." >&2
  exit 1
fi

if ! [[ "${CONCURRENCY}" =~ ^[1-9][0-9]*$ ]]; then
  echo "ERROR: CONCURRENCY must be a positive integer (got ${CONCURRENCY})." >&2
  exit 1
fi

CICD_PROJECT="${CICD_PROJECT:-${RUN_PROJECT}}"
IMAGE_URI="${REGION}-docker.pkg.dev/${CICD_PROJECT}/${GAR_REPO}/${SERVICE_NAME}:${TAG}"

run_cmd() {
  if [[ "$DRY_RUN" == "true" ]]; then
    printf '[dry-run]'
    printf ' %q' "$@"
    printf '\n'
  else
    "$@"
  fi
}

echo "==> Target: project=${RUN_PROJECT} cicd=${CICD_PROJECT} region=${REGION} service=${SERVICE_NAME} image=${IMAGE_URI}"

if [[ "$DRY_RUN" == "false" ]]; then
  ACTIVE_ACCOUNT="$(gcloud auth list --filter=status:ACTIVE --format='value(account)' | head -n1 || true)"
  if [[ -z "${ACTIVE_ACCOUNT}" ]]; then
    echo "ERROR: No active gcloud account. Run 'gcloud auth login' first." >&2
    exit 1
  fi
  echo "==> Authenticated as: ${ACTIVE_ACCOUNT}"
fi

if [[ "${SKIP_APIS}" == "false" ]]; then
  echo "==> Ensuring required runtime APIs on ${RUN_PROJECT}"
  run_cmd gcloud services enable \
    run.googleapis.com \
    secretmanager.googleapis.com \
    sheets.googleapis.com \
    picker.googleapis.com \
    --project="${RUN_PROJECT}"

  if [[ "${SKIP_BUILD}" == "false" ]]; then
    echo "==> Ensuring required build APIs on ${CICD_PROJECT}"
    run_cmd gcloud services enable \
      cloudbuild.googleapis.com \
      artifactregistry.googleapis.com \
      --project="${CICD_PROJECT}"
  fi
fi

if [[ "${SKIP_BUILD}" == "false" ]]; then
  echo "==> Building and pushing image via Cloud Build (${CICD_PROJECT})"
  run_cmd gcloud builds submit "${REPO_ROOT}" \
    --project="${CICD_PROJECT}" \
    --region="${REGION}" \
    --default-buckets-behavior=regional-user-owned-bucket \
    --config="${SCRIPT_DIR}/cloudbuild.yaml" \
    --substitutions="_TAG=${TAG},_REGION=${REGION},_GAR_REPO=${GAR_REPO},_IMAGE_NAME=${SERVICE_NAME}"
fi

SECRETS_ARG=""
check_secret() {
  local secret_name="$1"
  if [[ -z "${secret_name}" ]]; then
    return 1
  fi
  if [[ "${DRY_RUN}" == "true" ]]; then
    gcloud secrets describe "${secret_name}" --project="${RUN_PROJECT}" >/dev/null 2>&1
    return $?
  fi
  gcloud secrets describe "${secret_name}" --project="${RUN_PROJECT}" >/dev/null 2>&1
}

bind_secret_accessor() {
  local secret_name="$1"
  if [[ -z "${SERVICE_ACCOUNT}" ]]; then
    return 0
  fi
  run_cmd gcloud secrets add-iam-policy-binding "${secret_name}" \
    --project="${RUN_PROJECT}" \
    --member="serviceAccount:${SERVICE_ACCOUNT}" \
    --role="roles/secretmanager.secretAccessor" \
    --quiet
}

if check_secret "${SESSION_SECRET_NAME}"; then
  bind_secret_accessor "${SESSION_SECRET_NAME}"
  SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}SESSION_SECRET=${SESSION_SECRET_NAME}:latest"
else
  echo "WARN: Secret '${SESSION_SECRET_NAME}' not found in ${RUN_PROJECT} (ephemeral signing key will be used per instance)."
fi

if [[ -z "${HOST_PROXY_TARGET}" ]]; then
  if check_secret "${GEMINI_SECRET_NAME}"; then
    bind_secret_accessor "${GEMINI_SECRET_NAME}"
    SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}GEMINI_API_KEY=${GEMINI_SECRET_NAME}:latest"
  else
    echo "WARN: Secret '${GEMINI_SECRET_NAME}' not found in ${RUN_PROJECT} (voice host will stay in browser fallback mode)."
  fi

  HAS_OAUTH_CLIENT_ID=false
  if [[ "${ENABLE_GOOGLE_OAUTH}" == "true" ]] && check_secret "${OAUTH_CLIENT_ID_SECRET_NAME}" && check_secret "${OAUTH_CLIENT_SECRET_NAME}"; then
    bind_secret_accessor "${OAUTH_CLIENT_ID_SECRET_NAME}"
    bind_secret_accessor "${OAUTH_CLIENT_SECRET_NAME}"
    SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}GOOGLE_OAUTH_CLIENT_ID=${OAUTH_CLIENT_ID_SECRET_NAME}:latest,GOOGLE_OAUTH_CLIENT_SECRET=${OAUTH_CLIENT_SECRET_NAME}:latest"
    HAS_OAUTH_CLIENT_ID=true
  elif [[ "${ENABLE_GOOGLE_OAUTH}" == "true" ]]; then
    echo "WARN: Google OAuth secrets ('${OAUTH_CLIENT_ID_SECRET_NAME}', '${OAUTH_CLIENT_SECRET_NAME}') not found in ${RUN_PROJECT} (only public sheets will load without Picker)."
  fi

  if check_secret "${PICKER_API_KEY_SECRET_NAME}"; then
    bind_secret_accessor "${PICKER_API_KEY_SECRET_NAME}"
    SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}GOOGLE_PICKER_API_KEY=${PICKER_API_KEY_SECRET_NAME}:latest"
    if [[ "${HAS_OAUTH_CLIENT_ID}" == "false" ]] && check_secret "${OAUTH_CLIENT_ID_SECRET_NAME}"; then
      bind_secret_accessor "${OAUTH_CLIENT_ID_SECRET_NAME}"
      SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}GOOGLE_PICKER_CLIENT_ID=${OAUTH_CLIENT_ID_SECRET_NAME}:latest"
    fi
  fi
fi

ENV_ITEMS=(
  "ROOM_TTL=${ROOM_TTL}"
  "GEMINI_LIVE_MODEL=${GEMINI_LIVE_MODEL}"
  "GEMINI_LIVE_VOICE=${GEMINI_LIVE_VOICE}"
  "IAP_REQUIRED=${IAP_REQUIRED}"
)
if [[ -n "${PUBLIC_BASE_URL}" ]]; then
  ENV_ITEMS+=("PUBLIC_BASE_URL=${PUBLIC_BASE_URL}")
fi
if [[ -n "${HOST_BASE_URL}" ]]; then
  ENV_ITEMS+=("HOST_BASE_URL=${HOST_BASE_URL}")
fi
if [[ -n "${HOST_PROXY_TARGET}" ]]; then
  ENV_ITEMS+=("HOST_PROXY_TARGET=${HOST_PROXY_TARGET}")
fi
if [[ -n "${ALLOWED_ORIGINS}" ]]; then
  ENV_ITEMS+=("ALLOWED_ORIGINS=${ALLOWED_ORIGINS}")
fi
if [[ -n "${IAP_ADMIN_EMAILS}" ]]; then
  ENV_ITEMS+=("IAP_ADMIN_EMAILS=${IAP_ADMIN_EMAILS}")
fi
if [[ -n "${IAP_AUDIENCE}" ]]; then
  ENV_ITEMS+=("IAP_AUDIENCE=${IAP_AUDIENCE}")
fi
if [[ -n "${GOOGLE_OAUTH_REDIRECT_URL}" ]]; then
  ENV_ITEMS+=("GOOGLE_OAUTH_REDIRECT_URL=${GOOGLE_OAUTH_REDIRECT_URL}")
fi
if [[ -n "${GA_MEASUREMENT_ID}" ]]; then
  ENV_ITEMS+=("GA_MEASUREMENT_ID=${GA_MEASUREMENT_ID}")
fi
if [[ -n "${GA_COOKIE_DOMAIN}" ]]; then
  ENV_ITEMS+=("GA_COOKIE_DOMAIN=${GA_COOKIE_DOMAIN}")
fi
if [[ -n "${GOOGLE_PICKER_APP_ID}" ]]; then
  ENV_ITEMS+=("GOOGLE_PICKER_APP_ID=${GOOGLE_PICKER_APP_ID}")
fi

# Use '|' as gcloud custom delimiter so comma-separated values (ALLOWED_ORIGINS,
# IAP_ADMIN_EMAILS, IAP_AUDIENCE) and '@' in email addresses are preserved intact.
ENV_VARS=""
for item in "${ENV_ITEMS[@]}"; do
  if [[ "${item}" == *"|"* ]]; then
    echo "ERROR: Environment entry contains unsupported '|' delimiter: ${item%%=*}" >&2
    exit 1
  fi
  ENV_VARS="${ENV_VARS:+${ENV_VARS}|}${item}"
done

DEPLOY_ARGS=(
  gcloud run deploy "${SERVICE_NAME}"
  --project="${RUN_PROJECT}"
  --region="${REGION}"
  --image="${IMAGE_URI}"
  --execution-environment=gen2
  --min-instances=0
  --max-instances=1
  --concurrency="${CONCURRENCY}"
  --timeout=3600
  --cpu=1
  --memory=512Mi
  --cpu-boost
  --no-cpu-throttling
  --session-affinity
  --set-env-vars="^|^${ENV_VARS}"
)

if [[ -n "${HOST_PROXY_TARGET}" ]]; then
  DEPLOY_ARGS+=(--no-allow-unauthenticated --iap)
else
  DEPLOY_ARGS+=(--allow-unauthenticated)
fi

if [[ -n "${SERVICE_ACCOUNT}" ]]; then
  DEPLOY_ARGS+=(--service-account="${SERVICE_ACCOUNT}")
fi
if [[ -n "${SECRETS_ARG}" ]]; then
  DEPLOY_ARGS+=(--set-secrets="${SECRETS_ARG}")
fi

echo "==> Deploying ${SERVICE_NAME} to Cloud Run (${RUN_PROJECT}/${REGION})"
run_cmd "${DEPLOY_ARGS[@]}"

if [[ "$DRY_RUN" == "false" ]]; then
  SERVICE_URL="$(gcloud run services describe "${SERVICE_NAME}" --project="${RUN_PROJECT}" --region="${REGION}" --format='value(status.url)')"
  AUDIT_URL="${PUBLIC_BASE_URL:-${SERVICE_URL}}"
  echo "==> Deployed URL: ${SERVICE_URL}"
  echo "==> Verify health, voice readiness, and live security smoke:"
  echo "    curl -sf \"${AUDIT_URL}/api/healthz\""
  echo "    curl -sf \"${AUDIT_URL}/api/voice/status\""
  echo "    node scripts/audit_live_site.mjs --base-url \"${AUDIT_URL}\" --check-ws-origin"
fi
