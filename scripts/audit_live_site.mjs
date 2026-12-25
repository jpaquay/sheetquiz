#!/usr/bin/env node
/**
 * Zero-dependency read-only live smoke & security header auditor for SheetQuiz.
 *
 * Usage:
 *   node scripts/audit_live_site.mjs --base-url https://quiz.netdev.be [--json|--markdown] [--check-ws-origin]
 */

import crypto from "node:crypto";
import http from "node:http";
import https from "node:https";
import process from "node:process";
import { pathToFileURL } from "node:url";

const DEFAULT_TIMEOUT_MS = 10_000;
const DEFAULT_HEALTH_PATH = "/api/healthz";
const EVIL_ORIGIN = "https://evil-origin.invalid";

function normalizePath(rawPath) {
  if (!rawPath || typeof rawPath !== "string") return "/";
  return rawPath.startsWith("/") ? rawPath : `/${rawPath}`;
}

export function parseArgs(argv) {
  const opts = {
    baseUrl: "",
    format: "text", // "text" | "json" | "markdown"
    healthPath: DEFAULT_HEALTH_PATH,
    mode: "auto", // "auto" | "iap" | "public"
    checkWsOrigin: false,
    wsPath: "/ws?room=AUDIT0",
    timeoutMs: DEFAULT_TIMEOUT_MS,
    help: false,
  };

  for (let i = 0; i < argv.length; i += 1) {
    const arg = argv[i];
    if (arg === "--help" || arg === "-h") {
      opts.help = true;
    } else if (arg === "--base-url") {
      const next = argv[i + 1];
      if (!next || next.startsWith("--")) {
        throw new Error("--base-url requires a URL value");
      }
      opts.baseUrl = next;
      i += 1;
    } else if (arg.startsWith("--base-url=")) {
      opts.baseUrl = arg.slice("--base-url=".length);
    } else if (arg === "--health-path") {
      const next = argv[i + 1];
      if (!next || next.startsWith("--")) {
        throw new Error("--health-path requires a path value");
      }
      opts.healthPath = normalizePath(next);
      i += 1;
    } else if (arg.startsWith("--health-path=")) {
      opts.healthPath = normalizePath(arg.slice("--health-path=".length));
    } else if (arg === "--mode") {
      const next = argv[i + 1];
      if (!next || next.startsWith("--")) {
        throw new Error("--mode requires auto, iap, or public");
      }
      opts.mode = next.toLowerCase();
      i += 1;
    } else if (arg.startsWith("--mode=")) {
      opts.mode = arg.slice("--mode=".length).toLowerCase();
    } else if (arg === "--json") {
      opts.format = "json";
    } else if (arg === "--markdown") {
      opts.format = "markdown";
    } else if (arg === "--check-ws-origin") {
      opts.checkWsOrigin = true;
    } else if (arg === "--ws-path") {
      const next = argv[i + 1];
      if (!next || next.startsWith("--")) {
        throw new Error("--ws-path requires a path value");
      }
      opts.wsPath = normalizePath(next);
      i += 1;
    } else if (arg.startsWith("--ws-path=")) {
      opts.wsPath = normalizePath(arg.slice("--ws-path=".length));
    } else if (arg === "--timeout-ms") {
      const next = argv[i + 1];
      const parsed = Number.parseInt(next ?? "", 10);
      if (!Number.isFinite(parsed) || parsed <= 0) {
        throw new Error("--timeout-ms must be a positive integer");
      }
      opts.timeoutMs = parsed;
      i += 1;
    } else if (arg.startsWith("--timeout-ms=")) {
      const parsed = Number.parseInt(arg.slice("--timeout-ms=".length), 10);
      if (!Number.isFinite(parsed) || parsed <= 0) {
        throw new Error("--timeout-ms must be a positive integer");
      }
      opts.timeoutMs = parsed;
    } else {
      throw new Error(`Unknown argument: ${arg}`);
    }
  }

  if (opts.mode !== "auto" && opts.mode !== "iap" && opts.mode !== "public") {
    throw new Error(`Invalid --mode: ${opts.mode} (expected auto, iap, or public)`);
  }

  if (!opts.help) {
    if (!opts.baseUrl) {
      throw new Error("--base-url is required (e.g. --base-url https://quiz.netdev.be)");
    }
    let parsedUrl;
    try {
      parsedUrl = new URL(opts.baseUrl);
    } catch {
      throw new Error(`Invalid --base-url: ${opts.baseUrl}`);
    }
    if (parsedUrl.protocol !== "http:" && parsedUrl.protocol !== "https:") {
      throw new Error(`--base-url must use http:// or https:// (got ${parsedUrl.protocol})`);
    }
    opts.baseUrl = parsedUrl.toString().replace(/\/+$/, "");
  }

  return opts;
}

/**
 * Parses a Content-Security-Policy header into a map of lowercase directive -> tokens[].
 */
export function parseCSP(rawHeader) {
  const directives = new Map();
  if (!rawHeader || typeof rawHeader !== "string") {
    return directives;
  }
  for (const part of rawHeader.split(";")) {
    const trimmed = part.trim();
    if (!trimmed) continue;
    const tokens = trimmed.split(/\s+/);
    const name = tokens[0].toLowerCase();
    if (!directives.has(name)) {
      directives.set(name, tokens.slice(1));
    }
  }
  return directives;
}

function getHeader(headers, name) {
  if (!headers) return "";
  if (typeof headers.get === "function") {
    return (headers.get(name) || "").trim();
  }
  const lower = name.toLowerCase();
  for (const [k, v] of Object.entries(headers)) {
    if (k.toLowerCase() === lower) {
      return String(v ?? "").trim();
    }
  }
  return "";
}

function hasToken(tokens, target) {
  return Array.isArray(tokens) && tokens.some((t) => t.toLowerCase() === target.toLowerCase());
}

/**
 * Evaluates required security headers on the root "/" response.
 */
export function evaluateSecurityHeaders(headers, isHttps = true) {
  const results = [];

  // 1. Strict-Transport-Security (HSTS)
  const hsts = getHeader(headers, "strict-transport-security");
  const maxAgeMatch = /max-age=(\d+)/i.exec(hsts);
  const maxAge = maxAgeMatch ? Number.parseInt(maxAgeMatch[1], 10) : 0;
  if (!isHttps) {
    results.push({
      id: "header.hsts",
      name: "Strict-Transport-Security (HSTS)",
      ok: true,
      detail: hsts ? `Present on HTTP (${hsts})` : "Skipped requirement for non-HTTPS base URL",
    });
  } else if (hsts && maxAge >= 31_536_000) {
    results.push({
      id: "header.hsts",
      name: "Strict-Transport-Security (HSTS)",
      ok: true,
      detail: hsts,
    });
  } else {
    results.push({
      id: "header.hsts",
      name: "Strict-Transport-Security (HSTS)",
      ok: false,
      detail: hsts ? `max-age too low or malformed: ${hsts}` : "Missing Strict-Transport-Security header",
    });
  }

  // 2. X-Content-Type-Options: nosniff
  const xcto = getHeader(headers, "x-content-type-options");
  results.push({
    id: "header.x_content_type_options",
    name: "X-Content-Type-Options",
    ok: xcto.toLowerCase() === "nosniff",
    detail: xcto || "Missing X-Content-Type-Options header (expected nosniff)",
  });

  // 3. X-Frame-Options: DENY
  const xfo = getHeader(headers, "x-frame-options");
  results.push({
    id: "header.x_frame_options",
    name: "X-Frame-Options",
    ok: xfo.toUpperCase() === "DENY",
    detail: xfo || "Missing X-Frame-Options header (expected DENY)",
  });

  // 4. Referrer-Policy
  const rp = getHeader(headers, "referrer-policy");
  results.push({
    id: "header.referrer_policy",
    name: "Referrer-Policy",
    ok: rp.length > 0,
    detail: rp || "Missing Referrer-Policy header",
  });

  // 5. Permissions-Policy
  const pp = getHeader(headers, "permissions-policy");
  const ppLower = pp.toLowerCase();
  const hasRestrictedDevices =
    ppLower.includes("camera=()") &&
    ppLower.includes("microphone=()") &&
    ppLower.includes("geolocation=()");
  results.push({
    id: "header.permissions_policy",
    name: "Permissions-Policy",
    ok: hasRestrictedDevices,
    detail: pp
      ? hasRestrictedDevices
        ? pp
        : `Missing expected restrictions (camera=(), microphone=(), geolocation=()): ${pp}`
      : "Missing Permissions-Policy header",
  });

  // 6. Content-Security-Policy (strict script-src + framing/object/form hardening)
  const cspRaw = getHeader(headers, "content-security-policy");
  if (!cspRaw) {
    results.push({
      id: "header.csp",
      name: "Content-Security-Policy (Strict)",
      ok: false,
      detail: "Missing Content-Security-Policy header",
    });
  } else {
    const directives = parseCSP(cspRaw);
    const scriptTokens = directives.get("script-src") ?? directives.get("default-src") ?? [];
    const hasUnsafeInline = hasToken(scriptTokens, "'unsafe-inline'");
    const hasUnsafeEval = hasToken(scriptTokens, "'unsafe-eval'");
    const hasScriptDirective = directives.has("script-src") || directives.has("default-src");

    const problems = [];
    if (!hasScriptDirective) {
      problems.push("missing script-src/default-src");
    } else if (hasUnsafeInline || hasUnsafeEval) {
      const bad = [
        hasUnsafeInline ? "'unsafe-inline'" : null,
        hasUnsafeEval ? "'unsafe-eval'" : null,
      ]
        .filter(Boolean)
        .join(", ");
      problems.push(`insecure script-src (${bad})`);
    }
    const styleElemTokens = directives.get("style-src-elem");
    if (styleElemTokens && hasToken(styleElemTokens, "'unsafe-inline'")) {
      problems.push("insecure style-src-elem ('unsafe-inline')");
    }
    if (!hasToken(directives.get("object-src"), "'none'")) {
      problems.push("missing object-src 'none'");
    }
    if (!hasToken(directives.get("frame-ancestors"), "'none'")) {
      problems.push("missing frame-ancestors 'none'");
    }
    if (!hasToken(directives.get("base-uri"), "'self'")) {
      problems.push("missing base-uri 'self'");
    }
    if (!hasToken(directives.get("form-action"), "'self'")) {
      problems.push("missing form-action 'self'");
    }

    results.push({
      id: "header.csp",
      name: "Content-Security-Policy (Strict)",
      ok: problems.length === 0,
      detail:
        problems.length === 0
          ? `script-src ${scriptTokens.join(" ")}; object-src 'none'; frame-ancestors 'none'; base-uri 'self'; form-action 'self'`
          : `CSP violations: ${problems.join("; ")}`,
    });
  }

  return results;
}

/**
 * Probes WebSocket upgrade rejection for an untrusted Origin header using raw HTTP(S).
 */
export function defaultWsOriginProbe(targetUrl, evilOrigin, timeoutMs = DEFAULT_TIMEOUT_MS) {
  return new Promise((resolve, reject) => {
    const parsed = new URL(targetUrl);
    const mod = parsed.protocol === "https:" ? https : http;
    const key = crypto.randomBytes(16).toString("base64");

    const req = mod.request(
      {
        protocol: parsed.protocol,
        hostname: parsed.hostname,
        port: parsed.port || (parsed.protocol === "https:" ? 443 : 80),
        path: `${parsed.pathname}${parsed.search}`,
        method: "GET",
        timeout: timeoutMs,
        headers: {
          Host: parsed.host,
          Connection: "Upgrade",
          Upgrade: "websocket",
          "Sec-WebSocket-Version": "13",
          "Sec-WebSocket-Key": key,
          Origin: evilOrigin,
        },
      },
      (res) => {
        res.resume();
        resolve({ status: res.statusCode ?? 0, upgraded: false });
      }
    );

    req.on("upgrade", (_res, socket) => {
      socket.destroy();
      resolve({ status: 101, upgraded: true });
    });

    req.on("timeout", () => {
      req.destroy(new Error(`WebSocket origin probe timed out after ${timeoutMs}ms`));
    });

    req.on("error", (err) => {
      reject(err);
    });

    req.end();
  });
}

async function fetchWithTimeout(fetchImpl, url, init, timeoutMs) {
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  try {
    return await fetchImpl(url, { ...init, signal: controller.signal });
  } finally {
    clearTimeout(timer);
  }
}

async function drainBody(res) {
  try {
    if (typeof res.text === "function") {
      return await res.text();
    }
    if (res.body && typeof res.body.cancel === "function") {
      await res.body.cancel();
    }
  } catch {
    // Ignore body drain errors on already-classified responses.
  }
  return "";
}

function extractHashedAssetPath(html) {
  if (!html || typeof html !== "string") return "";
  const match = /(?:src|href)="(\.\/[^"?#]+\?v=[a-zA-Z0-9_-]+)"/i.exec(html);
  if (!match) return "";
  return `/${match[1].replace(/^\.\//, "")}`;
}

/**
 * Runs the full read-only live smoke audit against baseUrl.
 */
export async function auditLiveSite(options) {
  const {
    baseUrl,
    healthPath = DEFAULT_HEALTH_PATH,
    mode = "auto",
    checkWsOrigin = false,
    wsPath = "/ws?room=AUDIT0",
    timeoutMs = DEFAULT_TIMEOUT_MS,
    fetchImpl = globalThis.fetch,
    wsProbeImpl = defaultWsOriginProbe,
  } = options;

  const cleanBase = baseUrl.replace(/\/+$/, "");
  const cleanHealthPath = normalizePath(healthPath);
  const parsedBase = new URL(cleanBase);
  const isHttps = parsedBase.protocol === "https:";
  const checks = [];

  // 1. Health endpoint: GET /api/healthz (or --health-path) returns 200 JSON
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}${cleanHealthPath}`,
      { method: "GET", redirect: "manual" },
      timeoutMs
    );
    const ct = getHeader(res.headers, "content-type");
    const rawText = await drainBody(res);
    let parsedJson = null;
    try {
      parsedJson = JSON.parse(rawText);
    } catch {
      parsedJson = null;
    }
    const isJson =
      ct.toLowerCase().includes("application/json") &&
      parsedJson !== null &&
      typeof parsedJson === "object" &&
      !Array.isArray(parsedJson);
    const ok = res.status === 200 && isJson;
    checks.push({
      id: "endpoint.healthz",
      name: `GET ${cleanHealthPath} (200 JSON)`,
      ok,
      detail: ok
        ? `HTTP 200 JSON (${JSON.stringify(parsedJson)})`
        : `HTTP ${res.status}, content-type=${ct || "<none>"}, body=${rawText.slice(0, 120)}`,
    });
  } catch (err) {
    checks.push({
      id: "endpoint.healthz",
      name: `GET ${cleanHealthPath} (200 JSON)`,
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 2. Security headers, gzip, and cache-control on GET / (plus hashed asset immutable cache check if present)
  let rootHtml = "";
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/`,
      {
        method: "GET",
        redirect: "manual",
        headers: { "Accept-Encoding": "gzip" },
      },
      timeoutMs
    );
    rootHtml = await drainBody(res);
    if (res.status >= 200 && res.status < 400) {
      checks.push(...evaluateSecurityHeaders(res.headers, isHttps));

      const cacheControl = getHeader(res.headers, "cache-control").toLowerCase();
      const contentEncoding = getHeader(res.headers, "content-encoding").toLowerCase();
      const vary = getHeader(res.headers, "vary").toLowerCase();

      checks.push({
        id: "cache.root_no_store",
        name: "GET / Cache-Control (no-store)",
        ok: cacheControl.includes("no-store"),
        detail: cacheControl || "Missing Cache-Control header on /",
      });

      const gzipOk = contentEncoding.includes("gzip") && vary.includes("accept-encoding");
      checks.push({
        id: "compression.root_gzip",
        name: "GET / Gzip Compression & Vary",
        ok: gzipOk,
        detail: gzipOk
          ? `content-encoding=${contentEncoding}, vary=${getHeader(res.headers, "vary")}`
          : `Expected content-encoding=gzip and vary=Accept-Encoding, got content-encoding=${contentEncoding || "<none>"}, vary=${vary || "<none>"}`,
      });
    } else {
      checks.push({
        id: "endpoint.root",
        name: "GET / (Security Headers)",
        ok: false,
        detail: `Unexpected HTTP ${res.status} on /`,
      });
    }
  } catch (err) {
    checks.push({
      id: "endpoint.root",
      name: "GET / (Security Headers)",
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  const assetPath = extractHashedAssetPath(rootHtml);
  if (assetPath) {
    try {
      const res = await fetchWithTimeout(
        fetchImpl,
        `${cleanBase}${assetPath}`,
        {
          method: "GET",
          redirect: "manual",
          headers: { "Accept-Encoding": "gzip" },
        },
        timeoutMs
      );
      await drainBody(res);
      const cc = getHeader(res.headers, "cache-control").toLowerCase();
      const ok = res.status === 200 && cc.includes("immutable") && cc.includes("max-age=31536000");
      checks.push({
        id: "cache.hashed_asset_immutable",
        name: `Hashed Asset Cache-Control (${assetPath.split("?")[0]})`,
        ok,
        detail: ok
          ? `HTTP ${res.status}, ${getHeader(res.headers, "cache-control")}`
          : `HTTP ${res.status}, cache-control=${cc || "<none>"}`,
      });
    } catch (err) {
      checks.push({
        id: "cache.hashed_asset_immutable",
        name: `Hashed Asset Cache-Control (${assetPath.split("?")[0]})`,
        ok: false,
        detail: `Request failed: ${err.message}`,
      });
    }
  }

  // 3. Auth metadata endpoint: GET /api/auth/me (determines iap_required in auto mode)
  let detectedIapRequired = null;
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/api/auth/me`,
      { method: "GET", redirect: "manual" },
      timeoutMs
    );
    const ct = getHeader(res.headers, "content-type");
    const cc = getHeader(res.headers, "cache-control").toLowerCase();
    const rawText = await drainBody(res);
    let parsedJson = null;
    try {
      parsedJson = JSON.parse(rawText);
    } catch {
      parsedJson = null;
    }
    const validSchema =
      res.status === 200 &&
      ct.toLowerCase().includes("application/json") &&
      parsedJson !== null &&
      typeof parsedJson === "object" &&
      typeof parsedJson.iap_required === "boolean";

    if (validSchema) {
      detectedIapRequired = parsedJson.iap_required;
    }

    const modeMatches =
      mode === "auto" ||
      (mode === "iap" && detectedIapRequired === true) ||
      (mode === "public" && detectedIapRequired === false);
    const ok = validSchema && cc.includes("no-store") && modeMatches;
    checks.push({
      id: "endpoint.auth_me",
      name: "GET /api/auth/me (200 JSON, no-store)",
      ok,
      detail: !validSchema
        ? `HTTP ${res.status}, content-type=${ct || "<none>"}, body=${rawText.slice(0, 120)}`
        : !cc.includes("no-store")
          ? `Expected Cache-Control: no-store, got ${cc || "<none>"}`
          : !modeMatches
            ? `Mode mismatch: --mode ${mode} but server reported iap_required=${parsedJson.iap_required}`
            : `iap_required=${parsedJson.iap_required}, oauth_configured=${Boolean(parsedJson.oauth_configured)}, picker_configured=${Boolean(parsedJson.picker_configured)}`,
    });
  } catch (err) {
    checks.push({
      id: "endpoint.auth_me",
      name: "GET /api/auth/me (200 JSON, no-store)",
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 4. Voice status endpoint: GET /api/voice/status
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/api/voice/status`,
      { method: "GET", redirect: "manual" },
      timeoutMs
    );
    const ct = getHeader(res.headers, "content-type");
    const cc = getHeader(res.headers, "cache-control").toLowerCase();
    const rawText = await drainBody(res);
    let parsedJson = null;
    try {
      parsedJson = JSON.parse(rawText);
    } catch {
      parsedJson = null;
    }
    const validSchema =
      res.status === 200 &&
      ct.toLowerCase().includes("application/json") &&
      parsedJson !== null &&
      typeof parsedJson === "object" &&
      Array.isArray(parsedJson.available_voices) &&
      typeof parsedJson.default_voice === "string" &&
      typeof parsedJson.gemini_live_enabled === "boolean" &&
      typeof parsedJson.sample_rate === "number";
    const ok = validSchema && cc.includes("no-store");
    checks.push({
      id: "endpoint.voice_status",
      name: "GET /api/voice/status (200 JSON, no-store)",
      ok,
      detail: !validSchema
        ? `HTTP ${res.status}, content-type=${ct || "<none>"}, body=${rawText.slice(0, 120)}`
        : !cc.includes("no-store")
          ? `Expected Cache-Control: no-store, got ${cc || "<none>"}`
          : `gemini_live_enabled=${parsedJson.gemini_live_enabled}, model=${parsedJson.model || ""}, sample_rate=${parsedJson.sample_rate}`,
    });
  } catch (err) {
    checks.push({
      id: "endpoint.voice_status",
      name: "GET /api/voice/status (200 JSON, no-store)",
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 5. Room creation guard:
  // - In IAP mode: anonymous same-origin POST /api/rooms MUST return 401/403.
  // - In public mode (iap_required=false): NEVER send same-origin POST /api/rooms (avoids orphan rooms);
  //   instead verify cross-origin POST /api/rooms with evil Origin returns 403 (csrfOriginGuard).
  // If auto-detection failed, default safely to "public" cross-origin check? No: fail-safe to "iap" only when
  // mode === "iap"; in "auto" when /api/auth/me failed, use cross-origin CSRF check so we never create orphan rooms!
  const effectiveMode =
    mode !== "auto"
      ? mode
      : detectedIapRequired === true
        ? "iap"
        : "public";

  if (effectiveMode === "iap") {
    try {
      const res = await fetchWithTimeout(
        fetchImpl,
        `${cleanBase}/api/rooms`,
        {
          method: "POST",
          redirect: "manual",
          headers: {
            "Content-Type": "application/json",
            Origin: parsedBase.origin,
          },
          body: JSON.stringify({ demo: true }),
        },
        timeoutMs
      );
      await drainBody(res);
      const ok = res.status === 401 || res.status === 403;
      let detail = `HTTP ${res.status}`;
      if (res.status >= 200 && res.status < 300) {
        detail = `SECURITY FAILURE: anonymous POST /api/rooms returned HTTP ${res.status} without auth`;
      } else if (!ok) {
        detail = `Expected HTTP 401 or 403 when IAP is enabled, got HTTP ${res.status}`;
      }
      checks.push({
        id: "auth.anonymous_create_room",
        name: "Anonymous POST /api/rooms (IAP 401/403)",
        ok,
        detail,
      });
    } catch (err) {
      checks.push({
        id: "auth.anonymous_create_room",
        name: "Anonymous POST /api/rooms (IAP 401/403)",
        ok: false,
        detail: `Request failed: ${err.message}`,
      });
    }
  } else {
    try {
      const res = await fetchWithTimeout(
        fetchImpl,
        `${cleanBase}/api/rooms`,
        {
          method: "POST",
          redirect: "manual",
          headers: {
            "Content-Type": "application/json",
            Origin: EVIL_ORIGIN,
            "Sec-Fetch-Site": "cross-site",
          },
          body: JSON.stringify({ demo: true }),
        },
        timeoutMs
      );
      await drainBody(res);
      const ok = res.status === 403;
      let detail = ok
        ? `Blocked cross-origin POST /api/rooms (${EVIL_ORIGIN}) with HTTP 403 (0 orphan rooms created)`
        : res.status >= 200 && res.status < 300
          ? `SECURITY FAILURE: cross-origin POST /api/rooms accepted ${EVIL_ORIGIN} (HTTP ${res.status})`
          : `Expected HTTP 403 from csrfOriginGuard, got HTTP ${res.status}`;
      checks.push({
        id: "csrf.cross_origin_create_room",
        name: "Cross-Origin POST /api/rooms (CSRF 403, Zero Orphan Rooms)",
        ok,
        detail,
      });
    } catch (err) {
      checks.push({
        id: "csrf.cross_origin_create_room",
        name: "Cross-Origin POST /api/rooms (CSRF 403, Zero Orphan Rooms)",
        ok: false,
        detail: `Request failed: ${err.message}`,
      });
    }
  }

  // 6. Optional WebSocket origin rejection probe (Origin checked before room lookup -> 403, or 401 behind IAP)
  if (checkWsOrigin) {
    const cleanWsPath = normalizePath(wsPath);
    const wsUrl = new URL(cleanWsPath, `${cleanBase}/`).toString();
    try {
      const probe = await wsProbeImpl(wsUrl, EVIL_ORIGIN, timeoutMs);
      const ok = !probe.upgraded && probe.status !== 101 && (probe.status === 403 || probe.status === 401);
      checks.push({
        id: "ws.origin_rejection",
        name: "WebSocket Untrusted Origin Rejection",
        ok,
        detail:
          probe.upgraded || probe.status === 101
            ? `SECURITY FAILURE: WebSocket accepted untrusted Origin ${EVIL_ORIGIN} (HTTP 101)`
            : ok
              ? `Rejected untrusted Origin ${EVIL_ORIGIN} (HTTP ${probe.status})`
              : `Expected HTTP 403 (or 401 behind IAP) for untrusted Origin ${EVIL_ORIGIN}, got HTTP ${probe.status}`,
      });
    } catch (err) {
      checks.push({
        id: "ws.origin_rejection",
        name: "WebSocket Untrusted Origin Rejection",
        ok: false,
        detail: `Probe failed: ${err.message}`,
      });
    }
  }

  const passed = checks.filter((c) => c.ok).length;
  const failed = checks.length - passed;
  return {
    baseUrl: cleanBase,
    mode: effectiveMode,
    healthPath: cleanHealthPath,
    timestamp: new Date().toISOString(),
    ok: failed === 0,
    summary: { total: checks.length, passed, failed },
    checks,
  };
}

export function formatMarkdown(report) {
  const lines = [
    `# SheetQuiz Live Smoke Audit`,
    ``,
    `- **Target:** \`${report.baseUrl}\` (mode: \`${report.mode}\`, health: \`${report.healthPath}\`)`,
    `- **Status:** ${report.ok ? "PASS" : "FAIL"} (${report.summary.passed}/${report.summary.total} passed)`,
    `- **Timestamp:** ${report.timestamp}`,
    ``,
    `| Check | Status | Detail |`,
    `| --- | --- | --- |`,
  ];
  for (const c of report.checks) {
    const safeDetail = String(c.detail).replaceAll("|", "\\|").replaceAll("\n", " ");
    lines.push(`| ${c.name} | ${c.ok ? "PASS" : "FAIL"} | ${safeDetail} |`);
  }
  return lines.join("\n") + "\n";
}

export function formatText(report) {
  const lines = [
    `SheetQuiz Live Smoke Audit — ${report.baseUrl} (mode=${report.mode}, health=${report.healthPath})`,
    `Status: ${report.ok ? "PASS" : "FAIL"} (${report.summary.passed}/${report.summary.total} passed)`,
  ];
  for (const c of report.checks) {
    lines.push(`  [${c.ok ? "PASS" : "FAIL"}] ${c.name}: ${c.detail}`);
  }
  return lines.join("\n") + "\n";
}

function usage() {
  return [
    "Usage: node scripts/audit_live_site.mjs --base-url <url> [options]",
    "",
    "Options:",
    "  --base-url <url>       Base URL to audit (e.g. https://quiz.netdev.be)",
    "  --health-path <path>   Health check endpoint path (default: /api/healthz)",
    "  --mode <mode>          Auth mode: auto (via /api/auth/me), iap, or public (default: auto)",
    "  --json                 Output machine-readable JSON",
    "  --markdown             Output a Markdown summary table",
    "  --check-ws-origin      Probe WebSocket upgrade rejection for an untrusted Origin",
    "  --ws-path <path>       WebSocket path for --check-ws-origin (default: /ws?room=AUDIT0)",
    "  --timeout-ms <ms>      Per-request timeout in milliseconds (default: 10000)",
    "  -h, --help             Show this help message",
  ].join("\n");
}

async function main() {
  let opts;
  try {
    opts = parseArgs(process.argv.slice(2));
  } catch (err) {
    process.stderr.write(`Error: ${err.message}\n\n${usage()}\n`);
    process.exit(2);
  }

  if (opts.help) {
    process.stdout.write(`${usage()}\n`);
    process.exit(0);
  }

  const report = await auditLiveSite(opts);
  if (opts.format === "json") {
    process.stdout.write(`${JSON.stringify(report, null, 2)}\n`);
  } else if (opts.format === "markdown") {
    process.stdout.write(formatMarkdown(report));
  } else {
    process.stdout.write(formatText(report));
  }

  process.exit(report.ok ? 0 : 1);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  await main();
}
