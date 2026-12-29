# Security Policy

We take the security of **`sheetquiz`** and its associated services seriously. This document outlines supported versions, baseline security practices, and how to report vulnerabilities responsibly.

---

## Supported Versions

| Branch / Version | Supported |
| :--- | :---: |
| `main` (latest) | ✅ Yes |
| Older commits / tags | ❌ No |

---

## Security Baseline & Guardrails

- **Zero Hardcoded Secrets:** API keys, tokens, service account keys, and credentials must never be committed to Git. Secrets are managed via environment variables or Google Cloud Secret Manager.
- **Least-Privilege Access:** IAM roles, OAuth scopes (`drive.file` in Drive Picker, `spreadsheets.readonly` for server-side OAuth), and workload identities follow least-privilege and keyless authentication (Workload Identity Federation where applicable).
- **Container & Supply-Chain Hygiene:** Container images use multi-stage builds, run as non-root users, and undergo routine dependency updates.

### Runtime Hardening Controls

- **Room & WebSocket Concurrency Safety (`internal/game`):**
  - `ClientConn.Enqueue` and `closeSend` are synchronized with `sync.RWMutex` (`sendMu`) to prevent closed-channel panics under concurrent slow-client eviction and writes; dropped frames are tracked via `ClientConn.DroppedFrames()`.
  - `Room.Start`, `Room.Stop`, and `Room.ConfigureRoom` are synchronized with `startMu` (`sync.Mutex`), stale-unregister events are ignored without affecting active replacement sockets, and `Hub.Close` waits for the TTL garbage-collection goroutine to exit cleanly.
  - Per-instance capacity is bounded (`DefaultMaxRooms = 200`, `DefaultMaxPlayers = 200`, `MaxConnsPerPlayer = 3`, `MaxConnsPerHost = 6`).
- **Auth, IAP, OAuth & Session Hardening (`internal/auth`, `cmd/server`):**
  - ES256 Google Cloud IAP JWT verification enforces `maxIAPTokenLen = 8192`, positive/bounded `exp`/`iat`/`nbf` claims (`exp > iat`, 30s clock skew), non-empty audience fail-closed matching via `subtle.ConstantTimeCompare`, and a redirect-disabled JWK HTTP client.
  - Session tokens reject empty or pipe-containing room/player IDs, verify room codes in constant time, and enforce exact SHA-256 HMAC digest length (`32` bytes).
  - Proxy attestation timestamps require `ts > 0` within the ±60s skew window.
  - Google OAuth handlers emit `Cache-Control: no-store`, disable redirects on token/userinfo requests, cap session TTL at `maxOAuthSessionTTL = 24h`, require non-empty `Email` on stored sessions, validate CSRF `state` before processing provider error parameters, enforce constant-time `ExpectedEmail` matching under IAP, reject control chars and >253-byte `Host` headers, and return sanitized IAP error messages without leaking internal details.
- **QR Code & HTTP Bounds (`internal/qr`, `cmd/server`):**
  - QR join URL generation sanitizes `PUBLIC_BASE_URL` (HTTP/HTTPS only, no userinfo/query/fragment/control chars, `maxPublicBaseURLLen = 512`), caps room codes (`maxQRRoomCodeLen = 32`) and encoded payloads (`maxQRPayloadBytes = 512`), and sets `X-Content-Type-Options: nosniff`.
  - `POST /api/rooms/{code}/join` enforces a 4 KiB `http.MaxBytesReader` limit returning `HTTP 413`.
  - Upstream sheet fetch failures and IAP errors are classified and sanitized in HTTP responses (`413`, `401`, `422`, `502`, `401`/`403`) rather than echoing raw transport internals.
- **Google Sheets CSV & SSRF Controls (`internal/sheets`):**
  - `ExtractSheetID` accepts raw spreadsheet IDs or `https://` URLs strictly on `docs.google.com` or `sheets.google.com` with no userinfo.
  - Bearer tokens are validated to reject control characters and whitespace (header-injection guard).
  - CSV ingestion caps response size at 2 MiB and row counts at `maxMetaCSVRows = 100` and `maxQuestionsCSVRows = 2000`.
  - Outbound HTTP clients enforce `SafeDialContext`, reject `localhost`, `ip6-localhost`, `metadata`, `metadata.goog`, `instance-data`, `.localhost`/`.local`/`.internal`/`.svc`, and trailing-dot obfuscated numeric hosts; the OAuth HTTP client caps redirects at 5 and validates every hop.
- **Frontend Safety & Resilience (`web/`):**
  - `safeImageUrl` rejects URLs containing embedded credentials (`username`/`password`).
  - `web/i18n.js` renders `[data-i18n-html]` strings via safe DOM construction limited to `<strong>` and `<code>` tags instead of `innerHTML`, and both `web/i18n.js` and `web/analytics.js` use own-property lookups (`Object.prototype.hasOwnProperty.call`) to prevent prototype pollution reads.
  - `web/analytics.js` safely handles malformed percent-encoded cookies and clamps non-positive cookie TTLs; `web/theme-init.js` fails closed if `localStorage` throws.
  - Audio, `speechSynthesis`, `WebSocket`, and `HTMLDialogElement` access degrade gracefully when APIs are unavailable or throw.

---

## Reporting a Vulnerability

If you discover a security vulnerability in this repository:

1. **Do NOT open a public GitHub issue.**
2. Report it privately using GitHub Private Vulnerability Reporting:  
   👉 **https://github.com/jpaquay/sheetquiz/security/advisories/new**
3. Alternatively, reach out directly to **Jerome CG Paquay (`@jpaquay`)** via the contact channels on [web3.netdev.be](https://web3.netdev.be/).
4. Please include:
   - Description of the vulnerability and potential impact.
   - Reproduction steps or minimal Proof-of-Concept (PoC).
   - Suggested remediation, if known.

---

## Response & Disclosure Policy

- **Acknowledgement:** We aim to acknowledge vulnerability reports within **48 hours**.
- **Remediation:** Confirmed vulnerabilities are prioritized and patched on `main` as quickly as possible.
- **Disclosure:** Please allow reasonable time for remediation before any public disclosure.
