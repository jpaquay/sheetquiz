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
ALLOWED_ORIGINS="${ALLOWED_ORIGINS:-}"
IAP_REQUIRED="${IAP_REQUIRED:-false}"
IAP_AUDIENCE="${IAP_AUDIENCE:-}"
IAP_ADMIN_EMAILS="${IAP_ADMIN_EMAILS:-}"
GEMINI_LIVE_MODEL="${GEMINI_LIVE_MODEL:-gemini-4-live}"
GEMINI_LIVE_VOICE="${GEMINI_LIVE_VOICE:-Puck}"
GA_MEASUREMENT_ID="${GA_MEASUREMENT_ID:-}"
GA_COOKIE_DOMAIN="${GA_COOKIE_DOMAIN:-}"
GOOGLE_PICKER_APP_ID="${GOOGLE_PICKER_APP_ID:-}"

TAG="${TAG:-$(git -C "${REPO_ROOT}" rev-parse --short HEAD 2>/dev/null || date +%Y%m%d%H%M)}"

DRY_RUN=false
SKIP_BUILD=false
for arg in "$@"; do
  case "$arg" in
    --dry-run) DRY_RUN=true ;;
    --skip-build) SKIP_BUILD=true ;;
    -h|--help)
      cat <<EOF
Usage: RUN_PROJECT=<gcp-project-id> $0 [--dry-run] [--skip-build]

Environment variables:
  RUN_PROJECT        Target GCP project ID for Cloud Run (required)
  CICD_PROJECT       GCP project hosting Cloud Build & Artifact Registry (default: RUN_PROJECT)
  REGION             GCP region (default: europe-west1)
  SERVICE_NAME       Cloud Run service name (default: sheetquiz)
  GAR_REPO           Artifact Registry Docker repository (default: sheetquiz)
  SERVICE_ACCOUNT    Optional runtime service account email
  PUBLIC_BASE_URL    Public player URL (e.g. https://quiz.example.com)
  HOST_BASE_URL      Optional IAP host URL (e.g. https://host.quiz.example.com)
  ALLOWED_ORIGINS    Optional comma-separated WebSocket allowed origins
  IAP_REQUIRED       Enable Google IAP JWT enforcement (default: false)
  IAP_AUDIENCE       Expected IAP JWT audience(s)
  IAP_ADMIN_EMAILS   Comma-separated allowlist of authorized host emails
  GEMINI_LIVE_MODEL  Gemini Live model name (default: gemini-4-live)
  GEMINI_LIVE_VOICE  Default prebuilt voice (default: Puck)
  GA_MEASUREMENT_ID     Optional GA4 Measurement ID (e.g. G-XXXXXXXXXX)
  GA_COOKIE_DOMAIN      Optional parent cookie domain for shared consent (e.g. example.com)
  GOOGLE_PICKER_APP_ID  Optional GCP project number for Google Picker drive.file selection
  TAG                   Image tag (default: git short SHA)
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

echo "==> Target: project=${RUN_PROJECT} region=${REGION} service=${SERVICE_NAME} image=${IMAGE_URI}"

if [[ "$DRY_RUN" == "false" ]]; then
  ACTIVE_ACCOUNT="$(gcloud auth list --filter=status:ACTIVE --format='value(account)' | head -n1 || true)"
  if [[ -z "${ACTIVE_ACCOUNT}" ]]; then
    echo "ERROR: No active gcloud account. Run 'gcloud auth login' first." >&2
    exit 1
  fi
  echo "==> Authenticated as: ${ACTIVE_ACCOUNT}"
fi

echo "==> Ensuring required APIs on ${RUN_PROJECT}"
run_cmd gcloud services enable \
  run.googleapis.com \
  secretmanager.googleapis.com \
  cloudbuild.googleapis.com \
  artifactregistry.googleapis.com \
  sheets.googleapis.com \
  picker.googleapis.com \
  --project="${RUN_PROJECT}"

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

if check_secret "sheetquiz-session-secret"; then
  bind_secret_accessor "sheetquiz-session-secret"
  SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}SESSION_SECRET=sheetquiz-session-secret:latest"
else
  echo "WARN: Secret 'sheetquiz-session-secret' not found in ${RUN_PROJECT} (ephemeral signing key will be used per instance)."
fi

if check_secret "sheetquiz-gemini-api-key"; then
  bind_secret_accessor "sheetquiz-gemini-api-key"
  SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}GEMINI_API_KEY=sheetquiz-gemini-api-key:latest"
else
  echo "WARN: Secret 'sheetquiz-gemini-api-key' not found in ${RUN_PROJECT} (voice host will stay in browser fallback mode)."
fi

HAS_OAUTH_CLIENT_ID=false
if check_secret "sheetquiz-google-oauth-client-id" && check_secret "sheetquiz-google-oauth-client-secret"; then
  bind_secret_accessor "sheetquiz-google-oauth-client-id"
  bind_secret_accessor "sheetquiz-google-oauth-client-secret"
  SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}GOOGLE_OAUTH_CLIENT_ID=sheetquiz-google-oauth-client-id:latest,GOOGLE_OAUTH_CLIENT_SECRET=sheetquiz-google-oauth-client-secret:latest"
  HAS_OAUTH_CLIENT_ID=true
else
  echo "WARN: Google OAuth secrets ('sheetquiz-google-oauth-client-id', 'sheetquiz-google-oauth-client-secret') not found in ${RUN_PROJECT} (only public sheets will load without Picker)."
fi

if check_secret "sheetquiz-google-picker-api-key"; then
  bind_secret_accessor "sheetquiz-google-picker-api-key"
  SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}GOOGLE_PICKER_API_KEY=sheetquiz-google-picker-api-key:latest"
  if [[ "${HAS_OAUTH_CLIENT_ID}" == "false" ]] && check_secret "sheetquiz-google-oauth-client-id"; then
    bind_secret_accessor "sheetquiz-google-oauth-client-id"
    SECRETS_ARG="${SECRETS_ARG:+${SECRETS_ARG},}GOOGLE_PICKER_CLIENT_ID=sheetquiz-google-oauth-client-id:latest"
  fi
fi

ENV_ITEMS=(
  "ROOM_TTL=60m"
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
if [[ -n "${ALLOWED_ORIGINS}" ]]; then
  ENV_ITEMS+=("ALLOWED_ORIGINS=${ALLOWED_ORIGINS}")
fi
if [[ -n "${IAP_ADMIN_EMAILS}" ]]; then
  ENV_ITEMS+=("IAP_ADMIN_EMAILS=${IAP_ADMIN_EMAILS}")
fi
if [[ -n "${IAP_AUDIENCE}" ]]; then
  ENV_ITEMS+=("IAP_AUDIENCE=${IAP_AUDIENCE}")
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
  --allow-unauthenticated
  --min-instances=0
  --max-instances=1
  --concurrency=80
  --timeout=3600
  --cpu=1
  --memory=512Mi
  --no-cpu-throttling
  --session-affinity
  --set-env-vars="^|^${ENV_VARS}"
)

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
  echo "==> Deployed URL: ${SERVICE_URL}"
  echo "==> Verify health & voice readiness:"
  echo "    curl -sf \"${SERVICE_URL}/healthz\""
  echo "    curl -sf \"${SERVICE_URL}/api/voice/status\""
fi
