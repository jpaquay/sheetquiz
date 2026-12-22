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
const EVIL_ORIGIN = "https://evil-origin.invalid";

export function parseArgs(argv) {
  const opts = {
    baseUrl: "",
    format: "text", // "text" | "json" | "markdown"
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
      opts.wsPath = next;
      i += 1;
    } else if (arg.startsWith("--ws-path=")) {
      opts.wsPath = arg.slice("--ws-path=".length);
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

  // 5. Content-Security-Policy (strict script-src without 'unsafe-inline')
  const cspRaw = getHeader(headers, "content-security-policy");
  if (!cspRaw) {
    results.push({
      id: "header.csp",
      name: "Content-Security-Policy (Strict script-src)",
      ok: false,
      detail: "Missing Content-Security-Policy header",
    });
  } else {
    const directives = parseCSP(cspRaw);
    const scriptTokens = directives.get("script-src") ?? directives.get("default-src") ?? [];
    const lowerTokens = scriptTokens.map((t) => t.toLowerCase());
    const hasUnsafeInline = lowerTokens.includes("'unsafe-inline'");
    const hasUnsafeEval = lowerTokens.includes("'unsafe-eval'");
    const hasScriptDirective = directives.has("script-src") || directives.has("default-src");

    if (!hasScriptDirective) {
      results.push({
        id: "header.csp",
        name: "Content-Security-Policy (Strict script-src)",
        ok: false,
        detail: "CSP missing script-src and default-src directives",
      });
    } else if (hasUnsafeInline || hasUnsafeEval) {
      const bad = [
        hasUnsafeInline ? "'unsafe-inline'" : null,
        hasUnsafeEval ? "'unsafe-eval'" : null,
      ]
        .filter(Boolean)
        .join(", ");
      results.push({
        id: "header.csp",
        name: "Content-Security-Policy (Strict script-src)",
        ok: false,
        detail: `Insecure directive in script-src: ${bad} (${scriptTokens.join(" ")})`,
      });
    } else {
      results.push({
        id: "header.csp",
        name: "Content-Security-Policy (Strict script-src)",
        ok: true,
        detail: `script-src ${scriptTokens.join(" ")}`,
      });
    }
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

/**
 * Runs the full read-only live smoke audit against baseUrl.
 */
export async function auditLiveSite(options) {
  const {
    baseUrl,
    checkWsOrigin = false,
    wsPath = "/ws?room=AUDIT0",
    timeoutMs = DEFAULT_TIMEOUT_MS,
    fetchImpl = globalThis.fetch,
    wsProbeImpl = defaultWsOriginProbe,
  } = options;

  const cleanBase = baseUrl.replace(/\/+$/, "");
  const parsedBase = new URL(cleanBase);
  const isHttps = parsedBase.protocol === "https:";
  const checks = [];

  // 1. Health endpoint: GET /healthz returns 200 JSON
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/healthz`,
      { method: "GET", redirect: "manual" },
      timeoutMs
    );
    const ct = getHeader(res.headers, "content-type");
    const rawText = await res.text();
    let parsedJson = null;
    try {
      parsedJson = JSON.parse(rawText);
    } catch {
      parsedJson = null;
    }
    const isJson = ct.toLowerCase().includes("application/json") && parsedJson !== null && typeof parsedJson === "object";
    const ok = res.status === 200 && isJson;
    checks.push({
      id: "endpoint.healthz",
      name: "GET /healthz (200 JSON)",
      ok,
      detail: ok
        ? `HTTP 200 JSON (${JSON.stringify(parsedJson)})`
        : `HTTP ${res.status}, content-type=${ct || "<none>"}, body=${rawText.slice(0, 120)}`,
    });
  } catch (err) {
    checks.push({
      id: "endpoint.healthz",
      name: "GET /healthz (200 JSON)",
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 2. Security headers on GET /
  try {
    const res = await fetchWithTimeout(
      fetchImpl,
      `${cleanBase}/`,
      { method: "GET", redirect: "manual" },
      timeoutMs
    );
    if (res.status >= 200 && res.status < 400) {
      checks.push(...evaluateSecurityHeaders(res.headers, isHttps));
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

  // 3. Anonymous POST /api/rooms must return 401 or 403 (never 200/201 without auth)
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
    const ok = res.status === 401 || res.status === 403;
    let detail = `HTTP ${res.status}`;
    if (res.status >= 200 && res.status < 300) {
      detail = `SECURITY FAILURE: anonymous POST /api/rooms returned HTTP ${res.status} without auth`;
    } else if (!ok) {
      detail = `Expected HTTP 401 or 403 when IAP is enabled, got HTTP ${res.status}`;
    }
    checks.push({
      id: "auth.anonymous_create_room",
      name: "Anonymous POST /api/rooms (401/403)",
      ok,
      detail,
    });
  } catch (err) {
    checks.push({
      id: "auth.anonymous_create_room",
      name: "Anonymous POST /api/rooms (401/403)",
      ok: false,
      detail: `Request failed: ${err.message}`,
    });
  }

  // 4. Optional WebSocket origin rejection probe
  if (checkWsOrigin) {
    const wsUrl = new URL(wsPath.startsWith("/") ? wsPath : `/${wsPath}`, `${cleanBase}/`).toString();
    try {
      const probe = await wsProbeImpl(wsUrl, EVIL_ORIGIN, timeoutMs);
      const ok = !probe.upgraded && probe.status !== 101 && (probe.status === 403 || probe.status === 401 || probe.status === 404);
      checks.push({
        id: "ws.origin_rejection",
        name: "WebSocket Untrusted Origin Rejection",
        ok,
        detail: probe.upgraded || probe.status === 101
          ? `SECURITY FAILURE: WebSocket accepted untrusted Origin ${EVIL_ORIGIN} (HTTP 101)`
          : ok
            ? `Rejected untrusted Origin ${EVIL_ORIGIN} (HTTP ${probe.status})`
            : `Unexpected WebSocket probe status HTTP ${probe.status}`,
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
    `- **Target:** \`${report.baseUrl}\``,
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
    `SheetQuiz Live Smoke Audit — ${report.baseUrl}`,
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
    "  --base-url <url>     Base URL to audit (e.g. https://quiz.netdev.be)",
    "  --json               Output machine-readable JSON",
    "  --markdown           Output a Markdown summary table",
    "  --check-ws-origin    Probe WebSocket upgrade rejection for an untrusted Origin",
    "  --ws-path <path>     WebSocket path for --check-ws-origin (default: /ws?room=AUDIT0)",
    "  --timeout-ms <ms>    Per-request timeout in milliseconds (default: 10000)",
    "  -h, --help           Show this help message",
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
