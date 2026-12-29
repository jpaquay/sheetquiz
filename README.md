# SheetQuiz (`sheetquiz`)

[![CI](https://github.com/jpaquay/sheetquiz/actions/workflows/ci.yml/badge.svg)](https://github.com/jpaquay/sheetquiz/actions/workflows/ci.yml)
[![Live Demo: quiz.netdev.be](https://img.shields.io/badge/Live%20Demo-quiz.netdev.be-16A34A?logo=googlecloud&logoColor=white)](https://quiz.netdev.be)
[![License: CC BY-NC-SA 4.0](https://img.shields.io/badge/License-CC%20BY--NC--SA%204.0-lightgrey.svg)](https://creativecommons.org/licenses/by-nc-sa/4.0/)
[![Author: Jerome CG Paquay](https://img.shields.io/badge/Author-Jerome%20CG%20Paquay%20(%40jpaquay)-2563EB?logo=github&logoColor=white)](https://github.com/jpaquay)
[![Go 1.26](https://img.shields.io/badge/Go-1.26%20Single%20Binary-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Data: Google Sheets + Drive Picker](https://img.shields.io/badge/Data-Google%20Sheets%20%2B%20Drive%20Picker-34A853?logo=googlesheets&logoColor=white)](https://docs.google.com/spreadsheets/d/1AXxYWGHUJilOYuYwrY0fQiL3w2qCTSR2AfHJGr7Eo9Y/copy)
[![Voice: Gemini Live 24kHz PCM](https://img.shields.io/badge/Voice-Gemini%20Live%2024kHz%20PCM-8E75B2?logo=googlegemini&logoColor=white)](https://ai.google.dev/)
[![Security: SSRF Guard + IAP ES256](https://img.shields.io/badge/Security-SSRF%20Guard%20%2B%20IAP%20ES256-0D9488)](./SECURITY.md)

**SheetQuiz** is a lean, single-binary Go 1.26 Kahoot-style live quiz engine with an embedded zero-build frontend, zero-auth Google Sheets CSV + least-privilege Drive Picker (`drive.file`) or OAuth ingestion, a deterministic per-room WebSocket actor state machine, QR-code player onboarding, and optional **Gemini Live** 24kHz PCM AI voice narration.

> 🚀 **Live Demo:** [quiz.netdev.be](https://quiz.netdev.be) · 📋 **Starter Templates:** [Copier le modèle FR](https://docs.google.com/spreadsheets/d/1TVxBDtvx5xJ1eq-OB8CXi-aP7pm4umwuxCwnUrnAWV0/copy) ([aperçu](https://docs.google.com/spreadsheets/d/1TVxBDtvx5xJ1eq-OB8CXi-aP7pm4umwuxCwnUrnAWV0/edit?usp=sharing)) · [Copy EN template](https://docs.google.com/spreadsheets/d/1AXxYWGHUJilOYuYwrY0fQiL3w2qCTSR2AfHJGr7Eo9Y/copy) ([preview](https://docs.google.com/spreadsheets/d/1AXxYWGHUJilOYuYwrY0fQiL3w2qCTSR2AfHJGr7Eo9Y/edit?usp=sharing))

---

## 🖼️ Preview

| Host Landing (Holiday Edition) | Host Lobby & QR (Dark) |
|---|---|
| ![Host Landing](docs/screenshots/landing.png) | ![Host Lobby](docs/screenshots/host-lobby.png) |

| Active Question (Light) | Mobile Buzzer (Holiday) |
|---|---|
| ![Host Question](docs/screenshots/host-question.png) | <img src="docs/screenshots/player-mobile.png" alt="Player Mobile Buzzer" width="240"> |

---

## ⚡ First Quiz in 30 Seconds

1. Make a copy of a starter Google Sheet with pre-formatted `Meta` and `Questions` tabs (`Meta.lang` + 2 unscored dry-run warm-ups): **[Copier le modèle FR](https://docs.google.com/spreadsheets/d/1TVxBDtvx5xJ1eq-OB8CXi-aP7pm4umwuxCwnUrnAWV0/copy)** ([aperçu](https://docs.google.com/spreadsheets/d/1TVxBDtvx5xJ1eq-OB8CXi-aP7pm4umwuxCwnUrnAWV0/edit?usp=sharing)) or **[Copy EN template](https://docs.google.com/spreadsheets/d/1AXxYWGHUJilOYuYwrY0fQiL3w2qCTSR2AfHJGr7Eo9Y/copy)** ([preview](https://docs.google.com/spreadsheets/d/1AXxYWGHUJilOYuYwrY0fQiL3w2qCTSR2AfHJGr7Eo9Y/edit?usp=sharing)).
2. Edit your questions (`mcq`, `text`, or `number`) and set **Share → Anyone with the link (Viewer)** — or keep the Sheet private and use **Browse Google Drive** (`drive.file` Picker) or server-side Google OAuth.
3. Open **[quiz.netdev.be](https://quiz.netdev.be)** (or your self-hosted instance), paste the Sheet URL or pick it from Drive, and click **Launch Quiz Lobby** — or click **Try Demo Quiz** to test immediately.

---

## 🏗️ System Architecture

```mermaid
flowchart LR
    Host(["Host Browser (Projector / Controls)"])
    Players(["Mobile Players (QR Buzzer)"])
    subgraph Server["SheetQuiz Single-Binary Go Server"]
        UI["Embedded Zero-Build UI (//go:embed)"]
        Actor["Per-Room Actor (Room.Run)"]
        Guard["SSRF SafeDialContext & Optional IAP ES256"]
    end
    Sheets[("Google Sheets CSV / Drive Picker / OAuth")]
    Voice["Gemini Live (/ws/voice 24kHz PCM)"]

    Host -- "WS + Host Actions" --> Actor
    Players -- "WS Buzzer" --> Actor
    UI --> Host
    UI --> Players
    Actor -- "Fetch QuizSpec" --> Sheets
    Actor <-- "Audio Narration" --> Voice
    Actor -. "Egress & Proxy Auth" .-> Guard
```

- **Backend (`cmd/server`, `internal/game`, `internal/sheets`, `internal/auth`, `internal/voice`, `internal/qr`)**:
  - Single-goroutine actor per quiz room (`Room.Run`) driving phases (`LOBBY`, `QUESTION_ACTIVE`, `QUESTION_REVEAL`, `LEADERBOARD`, `PODIUM`) with non-blocking WebSocket fan-out, slow-client eviction (`DroppedFrames` metric), stale-unregister cleanup, and `sync.RWMutex`/`sync.Mutex` guards across `ClientConn.Enqueue`/`closeSend` and `Room.Start`/`Stop`/`ConfigureRoom` (`Hub.Close` waits for GC shutdown).
  - Bounded memory/connection caps: `DefaultMaxRooms = 200`, `DefaultMaxPlayers = 200`, `MaxConnsPerPlayer = 3`, `MaxConnsPerHost = 6`, and a 4 KiB join request body limit returning `413`.
  - Answer keys (`CorrectIndex`, `AcceptedAnswers`) are excluded from JSON serialization and only sent to clients after a round transitions to `QUESTION_REVEAL`.
  - Built-in SSRF and CSV hardening (`SafeDialContext`, HTTPS-only `docs.google.com`/`sheets.google.com` allowlist for `ExtractSheetID`, blocked `metadata`/`metadata.goog`/`instance-data`/`.svc` and trailing-dot obfuscated hosts, 5-redirect cap on OAuth fetches, bearer token header-injection checks, 2 MiB response limit, and `maxMetaCSVRows = 100` / `maxQuestionsCSVRows = 2000` row limits) for Google Sheets ingestion, optional question `image_url`, and post-game `webhook_url` callbacks.
  - Optional `HOST_PROXY_TARGET` reverse-proxy mode with double-verified ES256 Google Cloud IAP assertions (`maxIAPTokenLen = 8192`, `exp`/`iat`/`nbf` bounds, constant-time audience/email/room/HMAC checks, redirect-disabled JWK/OAuth HTTP clients, `maxOAuthSessionTTL = 24h`, `Cache-Control: no-store`, sanitized error responses), HMAC-SHA256 proxy attestation (`X-SheetQuiz-Proxy-Auth`), and bounded QR payloads (`maxPublicBaseURLLen = 512`, `maxQRPayloadBytes = 512`, `maxQRRoomCodeLen = 32`, `X-Content-Type-Options: nosniff`).
- **Embedded Frontend (`web/`)**:
  - Zero-build vanilla HTML/CSS/JS embedded via `//go:embed` (`web/embed.go`).
  - Mobile-first player buzzer and projector-ready host view with QR join codes.

### Least-Privilege Google Drive Picker Flow

```mermaid
sequenceDiagram
  participant Host as Host Browser
  participant GIS as Google Identity Services & Picker (drive.file)
  participant Server as SheetQuiz Server
  participant Sheets as Google Sheets API v4

  Host->>GIS: Click "Browse Google Drive" (lazy-loaded on click)
  GIS-->>Host: In-memory token for selected spreadsheet only
  Host->>Server: POST /api/rooms (sheet_url + google_access_token)
  Server->>Sheets: Fetch Meta & Questions once into room memory
  Sheets-->>Server: QuizSpec
  Server-->>Host: Room Code + QR (client clears token)
```

---

## ✨ Key Features

- 📊 **Flexible Google Sheets Ingestion**:
  - **Zero-Auth Public CSV**: Fetches via Google Visualization CSV (`/gviz/tq?tqx=out:csv`) for sheets shared as *Anyone with the link can view*.
  - **Browse Google Drive (`drive.file` scope)**: Lazy-loads Google Identity Services only on click, scopes access to the single picked spreadsheet, sends the ephemeral token once on `POST /api/rooms`, and clears it immediately with zero OAuth cookies.
  - **Google OAuth 2.0 (`spreadsheets.readonly`)**: Optional persistent server-side OAuth for authenticated hosts running private Sheets.
- 🎯 **Three Question Formats**:
  - **MCQ (`mcq`)**: 2–4 options (supports True/False with 2 options).
  - **Open Text (`text`)**: Accent- and case-insensitive matching with pipe-separated (`|`) accepted aliases.
  - **Open Number (`number`)**: Decimal-flexible matching with configurable numeric `tolerance`.
- 🧭 **Right-Side Question Navigation Drawer** (`N` shortcut or right-edge tab): Jump freely to any question (`HOST_GOTO`), step prev/next (`ArrowLeft`/`ArrowRight`), switch between Lobby/Leaderboard/Podium (`HOST_PHASE`), or replay a single question (`HOST_REOPEN`) while preserving scores and streaks for all other questions.
- ⏱️ **Start Timer After Reading** (`WaitForRead` toggle in Voice Bar): Hold the question countdown in a fair `Reading` phase until the voice host finishes reading the question (and optionally its MCQ choices) aloud, or trigger immediately with `Space` / the Start Timer button (includes a 45s safety watchdog).
- 🧪 **Unscored Dry-Run Warm-Up Questions (`0`, `1`, or `2`)**: Configure 0, 1, or 2 warm-up questions directly from the lobby (or tag rows with `practice = true` in your sheet) so every player can test tapping answers before points, streaks, and podium stats start counting.
- 🔄 **Seamless Reconnection & Host Duplicate Merge**: Players who refresh or accidentally close their tab automatically reclaim their seat, exact score, streak, and podium rank via `HttpOnly` session cookies + `localStorage` fallback (or offline nickname reclaim even while the room is locked), paired with a mobile-friendly leave guard and a host `Merge` modal for handling duplicate joins.
- 🎙️ **Gemini Live Voice Host** (`V` or `S` shortcut): Bridges host-only audio narration over `/ws/voice` (`24kHz` PCM streaming) to Gemini Live (`gemini-4-live` default) with 8 prebuilt voices (`Puck`, `Aoede`, `Sulafat`, `Kore`, `Fenrir`, `Charon`, `Zephyr`, `Leda`), `Meta.lang` / quiz language pronunciation locking (`fr-FR` / `en-US` + gender-aligned persona + automatic upstream turn rotation), a toggle for reading MCQ choices aloud, and resilient fallback to browser `speechSynthesis` (and silent no-op if `AudioContext`, `speechSynthesis`, or `WebSocket` are unavailable or throw) when `GEMINI_API_KEY` is unset.
- ♿ **WCAG 2.1 AA Accessibility & Safe Rendering**: Semantic landmarks and labeled views/regions, `aria-live="polite"` / `role="status"` live updates (WS pills, answer counts, standings, voice status, 5-second countdown announcement), explicit choice and navigation labels, 3px `:focus-visible` outlines, safe inline DOM rendering (`<strong>`/`<code>` only) and prototype-safe lookups in `web/i18n.js`/`web/analytics.js`, and fail-closed `localStorage`/cookie handling.
- 🎨 **Bilingual & Themeable UX**: **EN / FR** UI switcher, outline SVG **Dark / Light** theme switcher (system-aware), 1-click **Christmas Special** holiday mode (dark & light variants, auto-enabled **December 1 – January 15** or via `?theme=christmas`, respects `prefers-reduced-motion`), and synthesized **Web Audio API** sound cues with zero external audio assets and defensive guards around unavailable/closed audio contexts.
- 🎲 **1-Click Built-in Demo Mode**: Launch the bilingual General Knowledge demo quiz immediately without configuring a spreadsheet.

---

## 📋 Google Sheet Format

Create a Google Sheet with two tabs (`Meta` and `Questions`):

- **`Meta`** (Row 1 headers, Row 2 values):
  - `title`: Quiz title displayed in the lobby and podium.
  - `default_time_sec`: Default countdown per question (`5`–`300`, default `20`).
  - `scoring_mode`: `speed` (time-weighted + streak bonus) or `standard` (fixed points + streak bonus).
  - `webhook_url`: Optional `https://` URL notified with final standings when the quiz reaches `PODIUM`.
  - `lang`: Optional quiz narration language (`fr` or `en`; locks Gemini Live pronunciation and accent for the quiz).
- **`Questions`** (Row 1 headers, Rows 2..N questions):
  - `type`: `mcq`, `text`, or `number` (defaults to `mcq` if options exist, otherwise `text`).
  - `question`: Question prompt.
  - `option_a`, `option_b`, `option_c`, `option_d`: Choices for `mcq` (leave `option_c`/`option_d` blank for 2-option True/False).
  - `correct_option`: `A`..`D` for `mcq`.
  - `correct_answer`: Answer text (supports `|`-separated aliases) or number for `text`/`number`.
  - `tolerance`: Optional numeric tolerance (`±`) for `number` questions.
  - `time_sec`: Optional per-question timer override (`5`–`300`).
  - `image_url`: Optional `https://` image URL displayed with the question (automatically normalizes Google Drive `/file/d/...`, `/open`, `/uc`, `/thumbnail`, and `drive.usercontent.google.com` links, GCS `gs://` & `storage.cloud.google.com` URLs while preserving signed `storage.googleapis.com` URLs, Dropbox `/s/` & `/scl/fi/` share links, and `=IMAGE(...)` formulas).
  - `practice`: Optional `true`/`false` (`1`/`0`, `yes`/`oui`) flag marking the question as an unscored warm-up / dry-run item excluded from points, streaks, and podium statistics.

Start from a ready-to-copy Google Sheet or import one of the language-specific starter packs (each preloaded with **2 unscored dry-run warm-up questions**, `Meta.lang`, and `mcq`/`text`/`number` examples):
- **French starter (`lang=fr`)**: [Copier le modèle FR](https://docs.google.com/spreadsheets/d/1TVxBDtvx5xJ1eq-OB8CXi-aP7pm4umwuxCwnUrnAWV0/copy) ([aperçu](https://docs.google.com/spreadsheets/d/1TVxBDtvx5xJ1eq-OB8CXi-aP7pm4umwuxCwnUrnAWV0/edit?usp=sharing)), 2-tab workbook [`docs/sheetquiz-template-fr.xlsx`](./docs/sheetquiz-template-fr.xlsx) (one-step `Fichier → Importer` in Google Sheets), or CSVs [`docs/sample-meta-fr.csv`](./docs/sample-meta-fr.csv) & [`docs/sample-questions-fr.csv`](./docs/sample-questions-fr.csv).
- **English starter (`lang=en`)**: [Copy EN template](https://docs.google.com/spreadsheets/d/1AXxYWGHUJilOYuYwrY0fQiL3w2qCTSR2AfHJGr7Eo9Y/copy) ([preview](https://docs.google.com/spreadsheets/d/1AXxYWGHUJilOYuYwrY0fQiL3w2qCTSR2AfHJGr7Eo9Y/edit?usp=sharing)), 2-tab workbook [`docs/sheetquiz-template-en.xlsx`](./docs/sheetquiz-template-en.xlsx) (one-step `File → Import` in Google Sheets), or CSVs [`docs/sample-meta-en.csv`](./docs/sample-meta-en.csv) & [`docs/sample-questions-en.csv`](./docs/sample-questions-en.csv) (also synced with [`docs/sample-meta.csv`](./docs/sample-meta.csv) & [`docs/sample-questions.csv`](./docs/sample-questions.csv)).

---

## 🚀 Quickstart & Deployment

### Run Locally with Go

```bash
cp .env.example .env
# Optional: enable Gemini Live voice narration locally
export GEMINI_API_KEY="your-api-key"

go vet ./...
go test -race ./...
go test -run=^$ -bench=. -benchtime=50ms ./internal/game ./internal/sheets
go run ./cmd/server
```

Open `http://localhost:8080` to host a quiz or join as a player.

### Run with Docker / Podman

```bash
docker build -t sheetquiz:local .
docker run --rm -p 8080:8080 \
  -e PUBLIC_BASE_URL=http://localhost:8080 \
  -e GEMINI_API_KEY="your-api-key" \
  sheetquiz:local
```

### Cloud Run & Kubernetes

- **Google Cloud Run**: See [`deploy/gcp/SETUP_CLOUD_RUN.md`](./deploy/gcp/SETUP_CLOUD_RUN.md), [`deploy/gcp/cloudrun-sheetquiz.yaml`](./deploy/gcp/cloudrun-sheetquiz.yaml), and [`deploy/gcp/deploy-cloudrun.sh`](./deploy/gcp/deploy-cloudrun.sh). Keep `--max-instances=1`, `--concurrency=250`, `--cpu-boost`, `--no-cpu-throttling`, and `--session-affinity` so in-memory rooms never split-brain across instances, and probe `/api/healthz` (external `/healthz` is reserved by Cloud Run Google Frontend).
- **Release & Post-Deploy Smoke Audit**: Follow [`docs/RELEASE_CHECKLIST.md`](./docs/RELEASE_CHECKLIST.md) and run `node scripts/audit_live_site.mjs --base-url https://your-domain --check-ws-origin`.
- **Kubernetes**: See manifests under [`k8s/`](./k8s/).

<details>
<summary><strong>⚙️ Full Configuration Reference (21 environment variables)</strong></summary>

| Variable | Default | Description |
|---|---|---|
| `PORT` | `8080` | HTTP server listen port |
| `ROOM_TTL` | `30m` | Idle room expiration TTL |
| `PUBLIC_BASE_URL` | `""` | Canonical public URL used for QR codes and OAuth redirects |
| `HOST_BASE_URL` | `""` | Optional separate host origin URL (e.g. IAP-protected host proxy) |
| `ALLOWED_ORIGINS` | `""` | Comma-separated additional WebSocket allowed hostnames/URLs |
| `SESSION_SECRET` | random | HMAC signing & OAuth cookie encryption key (recommended in production) |
| `GEMINI_API_KEY` | `""` | Enables Gemini Live voice narration (falls back to browser TTS if unset) |
| `GEMINI_LIVE_MODEL` | `gemini-4-live` | Gemini Live model ID |
| `GEMINI_LIVE_VOICE` | `Puck` | Default prebuilt voice (`Puck`, `Aoede`, `Sulafat`, `Kore`, `Fenrir`, `Charon`, `Zephyr`, `Leda`) |
| `GOOGLE_OAUTH_CLIENT_ID` | `""` | Optional Google OAuth 2.0 Web Client ID for private Sheets (`spreadsheets.readonly`) |
| `GOOGLE_OAUTH_CLIENT_SECRET` | `""` | Optional Google OAuth 2.0 Web Client Secret |
| `GOOGLE_OAUTH_REDIRECT_URL` | `""` | Explicit OAuth callback URL override |
| `GOOGLE_PICKER_CLIENT_ID` | `GOOGLE_OAUTH_CLIENT_ID` | Optional OAuth Client ID for browser Google Picker (`drive.file` single-file scope) |
| `GOOGLE_PICKER_API_KEY` | `""` | Optional referrer-restricted Google Picker API Key |
| `GOOGLE_PICKER_APP_ID` | `""` | Optional GCP Project Number for `PickerBuilder.setAppId` |
| `IAP_REQUIRED` | `false` | Require ES256 Google Cloud IAP JWT on host endpoints (`/api/rooms`, `/api/oauth/google/*`) |
| `IAP_AUDIENCE` | `""` | Expected IAP JWT audience (comma-separated) |
| `IAP_ADMIN_EMAILS` | `""` | Comma-separated allowlist of authorized host emails (fails closed when `IAP_REQUIRED=true` and empty) |
| `HOST_PROXY_TARGET` | `""` | Upstream URL when running as an IAP-protected reverse proxy (`sheetquiz-host`) |
| `GA_MEASUREMENT_ID` | `""` | Optional Google Analytics 4 Measurement ID (`G-...`); disabled with zero external scripts when empty |
| `GA_COOKIE_DOMAIN` | `""` | Optional parent cookie domain (e.g. `example.com`) for shared consent and `nd_consent` / `nd_internal` flags |

</details>

---

## 🛡️ Security

SheetQuiz isolates answer keys server-side until `QUESTION_REVEAL`, enforces bounded WS/room concurrency and request/QR payload limits, hardens Google Sheets CSV/SSRF and `image_url`/`webhook_url` egress via `SafeDialContext`, clears ephemeral `drive.file` Google Picker tokens immediately after room creation, and verifies ES256 Google Cloud IAP + PKCE OAuth sessions + HMAC-SHA256 proxy attestation with constant-time checks and sanitized errors. See [`SECURITY.md`](./SECURITY.md) for the security baseline and private vulnerability reporting.

---

## 👏 Credits & Author

Designed, architected, and maintained by **Jerome CG Paquay (`@jpaquay`)** — [https://github.com/jpaquay](https://github.com/jpaquay).

---

## 📜 License

This project is licensed under the **Creative Commons Attribution-NonCommercial-ShareAlike 4.0 International License (`CC BY-NC-SA 4.0`)** — Copyright © 2026 **Jerome CG Paquay (`@jpaquay`)**. See [`LICENSE.md`](./LICENSE.md) for full legal terms.

<!-- BEGIN_FOOTER -->
---
*Built with ❤️ by the Agentic Platform Team at ⚡[web3.netdev.be](https://web3.netdev.be/)⚡*
<!-- END_FOOTER -->
