import assert from "node:assert/strict";
import http from "node:http";
import test from "node:test";

import {
  auditLiveSite,
  defaultWsOriginProbe,
  evaluateSecurityHeaders,
  formatMarkdown,
  formatText,
  parseArgs,
  parseCSP,
} from "./audit_live_site.mjs";

function mockResponse(status, body = "", headers = {}) {
  const hdrs = new Headers(headers);
  return {
    status,
    headers: hdrs,
    async text() {
      return typeof body === "string" ? body : JSON.stringify(body);
    },
  };
}

const STRICT_HEADERS = {
  "Strict-Transport-Security": "max-age=31536000; includeSubDomains",
  "X-Content-Type-Options": "nosniff",
  "X-Frame-Options": "DENY",
  "Referrer-Policy": "strict-origin-when-cross-origin",
  "Permissions-Policy": "camera=(), microphone=(), geolocation=()",
  "Content-Security-Policy":
    "default-src 'self'; script-src 'self'; style-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'",
  "Cache-Control": "no-store",
  "Content-Encoding": "gzip",
  Vary: "Accept-Encoding",
};

const VOICE_STATUS_BODY = {
  available_voices: ["Puck", "Aoede"],
  default_voice: "Puck",
  gemini_live_enabled: false,
  model: "gemini-4-live",
  sample_rate: 24000,
};

function createBaseFetch({
  iapRequired = true,
  healthPath = "/api/healthz",
  rootHtml = '<!doctype html><script defer src="./core.js?v=abc123def456"></script>',
  rootHeaders = STRICT_HEADERS,
  onCreateRoom = null,
} = {}) {
  return async (url, init = {}) => {
    if (url === `https://quiz.netdev.be${healthPath}`) {
      return mockResponse(200, { status: "ok" }, { "Content-Type": "application/json; charset=utf-8" });
    }
    if (url === "https://quiz.netdev.be/") {
      return mockResponse(200, rootHtml, rootHeaders);
    }
    if (url === "https://quiz.netdev.be/core.js?v=abc123def456") {
      return mockResponse(200, "// core", {
        "Content-Type": "application/javascript",
        "Cache-Control": "public, max-age=31536000, immutable",
      });
    }
    if (url === "https://quiz.netdev.be/api/auth/me") {
      return mockResponse(
        200,
        {
          iap_required: iapRequired,
          authenticated: false,
          is_admin: !iapRequired,
          oauth_configured: false,
          picker_configured: false,
        },
        {
          "Content-Type": "application/json; charset=utf-8",
          "Cache-Control": "no-store",
        }
      );
    }
    if (url === "https://quiz.netdev.be/api/voice/status") {
      return mockResponse(200, VOICE_STATUS_BODY, {
        "Content-Type": "application/json; charset=utf-8",
        "Cache-Control": "no-store",
      });
    }
    if (url === "https://quiz.netdev.be/api/rooms" && init?.method === "POST") {
      if (onCreateRoom) {
        return onCreateRoom(init);
      }
      if (iapRequired) {
        return mockResponse(401, { error: "IAP authentication required" }, { "Content-Type": "application/json" });
      }
      if (init.headers?.Origin === "https://evil-origin.invalid") {
        return mockResponse(403, { error: "cross-origin request blocked" }, { "Content-Type": "application/json" });
      }
      return mockResponse(201, { room_code: "ORPHAN" }, { "Content-Type": "application/json" });
    }
    throw new Error(`Unexpected URL: ${url}`);
  };
}

test("parseArgs parses required and optional flags with /api/healthz default", () => {
  const defaults = parseArgs(["--base-url", "https://quiz.netdev.be"]);
  assert.equal(defaults.healthPath, "/api/healthz");
  assert.equal(defaults.mode, "auto");

  const opts = parseArgs([
    "--base-url",
    "https://quiz.netdev.be/",
    "--health-path",
    "healthz",
    "--mode",
    "public",
    "--markdown",
    "--check-ws-origin",
    "--timeout-ms",
    "5000",
  ]);
  assert.equal(opts.baseUrl, "https://quiz.netdev.be");
  assert.equal(opts.healthPath, "/healthz");
  assert.equal(opts.mode, "public");
  assert.equal(opts.format, "markdown");
  assert.equal(opts.checkWsOrigin, true);
  assert.equal(opts.timeoutMs, 5000);
});

test("parseArgs rejects missing or invalid base-url and invalid mode", () => {
  assert.throws(() => parseArgs([]), /--base-url is required/);
  assert.throws(() => parseArgs(["--base-url", "ftp://quiz.netdev.be"]), /http:\/\/ or https:\/\//);
  assert.throws(() => parseArgs(["--base-url", "https://quiz.netdev.be", "--mode", "bogus"]), /Invalid --mode/);
  assert.throws(() => parseArgs(["--base-url", "https://quiz.netdev.be", "--unknown"]), /Unknown argument/);
});

test("parseCSP extracts directives case-insensitively", () => {
  const map = parseCSP("default-src 'self'; SCRIPT-SRC 'self' https://apis.google.com; object-src 'none'");
  assert.deepEqual(map.get("script-src"), ["'self'", "https://apis.google.com"]);
  assert.deepEqual(map.get("object-src"), ["'none'"]);
});

test("evaluateSecurityHeaders requires Permissions-Policy and strict CSP directives", () => {
  const missingPP = { ...STRICT_HEADERS };
  delete missingPP["Permissions-Policy"];
  const ppRes = evaluateSecurityHeaders(new Headers(missingPP), true).find((r) => r.id === "header.permissions_policy");
  assert.equal(ppRes.ok, false);

  const missingFrameAncestors = {
    ...STRICT_HEADERS,
    "Content-Security-Policy": "default-src 'self'; script-src 'self'; object-src 'none'; base-uri 'self'; form-action 'self'",
  };
  const cspRes = evaluateSecurityHeaders(new Headers(missingFrameAncestors), true).find((r) => r.id === "header.csp");
  assert.equal(cspRes.ok, false);
  assert.match(cspRes.detail, /frame-ancestors/);

  const unsafeInline = {
    ...STRICT_HEADERS,
    "Content-Security-Policy":
      "default-src 'self'; script-src 'self' 'unsafe-inline'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'",
  };
  const inlineRes = evaluateSecurityHeaders(new Headers(unsafeInline), true).find((r) => r.id === "header.csp");
  assert.equal(inlineRes.ok, false);
  assert.match(inlineRes.detail, /'unsafe-inline'/);

  const unsafeStyleElem = {
    ...STRICT_HEADERS,
    "Content-Security-Policy":
      "default-src 'self'; script-src 'self'; style-src-elem 'self' 'unsafe-inline'; style-src-attr 'unsafe-inline'; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'",
  };
  const styleElemRes = evaluateSecurityHeaders(new Headers(unsafeStyleElem), true).find((r) => r.id === "header.csp");
  assert.equal(styleElemRes.ok, false);
  assert.match(styleElemRes.detail, /style-src-elem/);
});

test("auditLiveSite auto-detects IAP mode and passes all checks", async () => {
  const report = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    checkWsOrigin: true,
    fetchImpl: createBaseFetch({ iapRequired: true }),
    wsProbeImpl: async () => ({ status: 403, upgraded: false }),
  });

  assert.equal(report.ok, true);
  assert.equal(report.mode, "iap");
  assert.equal(report.healthPath, "/api/healthz");
  assert.equal(report.summary.failed, 0);
  assert.ok(report.checks.some((c) => c.id === "auth.anonymous_create_room" && c.ok));
  assert.ok(report.checks.some((c) => c.id === "cache.hashed_asset_immutable" && c.ok));
  assert.match(formatMarkdown(report), /\| Check \| Status \| Detail \|/);
  assert.match(formatText(report), /Status: PASS/);
});

test("auditLiveSite auto-detects public mode (iap_required=false) and verifies CSRF 403 without creating orphan rooms", async () => {
  let createAttempts = 0;
  let sawEvilOrigin = false;
  const report = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    checkWsOrigin: true,
    fetchImpl: createBaseFetch({
      iapRequired: false,
      onCreateRoom: (init) => {
        createAttempts += 1;
        const origin = init.headers?.Origin || init.headers?.origin;
        if (origin === "https://evil-origin.invalid") {
          sawEvilOrigin = true;
          return mockResponse(403, { error: "cross-origin request blocked" }, { "Content-Type": "application/json" });
        }
        return mockResponse(201, { room_code: "ORPHAN" }, { "Content-Type": "application/json" });
      },
    }),
    wsProbeImpl: async () => ({ status: 403, upgraded: false }),
  });

  assert.equal(report.ok, true);
  assert.equal(report.mode, "public");
  assert.equal(createAttempts, 1);
  assert.equal(sawEvilOrigin, true);
  assert.ok(report.checks.some((c) => c.id === "csrf.cross_origin_create_room" && c.ok));
});

test("auditLiveSite fails in public mode if cross-origin POST /api/rooms is not blocked", async () => {
  const report = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    fetchImpl: createBaseFetch({
      iapRequired: false,
      onCreateRoom: () => mockResponse(201, { room_code: "ORPHAN" }, { "Content-Type": "application/json" }),
    }),
  });

  assert.equal(report.ok, false);
  const csrfCheck = report.checks.find((c) => c.id === "csrf.cross_origin_create_room");
  assert.ok(csrfCheck);
  assert.equal(csrfCheck.ok, false);
  assert.match(csrfCheck.detail, /SECURITY FAILURE/);
});

test("auditLiveSite fails when anonymous POST /api/rooms returns 200 or 201 in IAP mode", async () => {
  const report = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    fetchImpl: createBaseFetch({
      iapRequired: true,
      onCreateRoom: () => mockResponse(201, { room_code: "ABC123" }, { "Content-Type": "application/json" }),
    }),
  });

  assert.equal(report.ok, false);
  const authCheck = report.checks.find((c) => c.id === "auth.anonymous_create_room");
  assert.ok(authCheck);
  assert.equal(authCheck.ok, false);
  assert.match(authCheck.detail, /SECURITY FAILURE/);
});

test("auditLiveSite fails when /api/healthz returns non-JSON or non-200", async () => {
  const baseFetch = createBaseFetch({ iapRequired: false });
  const report = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    fetchImpl: async (url, init) => {
      if (url.endsWith("/api/healthz")) {
        return mockResponse(503, "unavailable", { "Content-Type": "text/plain" });
      }
      return baseFetch(url, init);
    },
  });

  assert.equal(report.ok, false);
  const healthCheck = report.checks.find((c) => c.id === "endpoint.healthz");
  assert.equal(healthCheck.ok, false);
});

test("auditLiveSite rejects HTTP 404 and HTTP 101 on WS origin probe", async () => {
  const report404 = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    checkWsOrigin: true,
    fetchImpl: createBaseFetch({ iapRequired: false }),
    wsProbeImpl: async () => ({ status: 404, upgraded: false }),
  });
  assert.equal(report404.ok, false);
  assert.equal(report404.checks.find((c) => c.id === "ws.origin_rejection").ok, false);

  const report101 = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    checkWsOrigin: true,
    fetchImpl: createBaseFetch({ iapRequired: false }),
    wsProbeImpl: async () => ({ status: 101, upgraded: true }),
  });
  assert.equal(report101.ok, false);
  const wsCheck = report101.checks.find((c) => c.id === "ws.origin_rejection");
  assert.equal(wsCheck.ok, false);
  assert.match(wsCheck.detail, /HTTP 101/);
});

test("defaultWsOriginProbe detects HTTP 403 rejection against a local HTTP server", async () => {
  const server = http.createServer((req, res) => {
    if (req.headers.origin === "https://evil-origin.invalid") {
      res.writeHead(403, { "Content-Type": "text/plain" });
      res.end("origin rejected");
      return;
    }
    res.writeHead(200);
    res.end("ok");
  });

  await new Promise((resolve) => server.listen(0, "127.0.0.1", resolve));
  const { port } = server.address();

  try {
    const res = await defaultWsOriginProbe(`http://127.0.0.1:${port}/ws?room=AUDIT0`, "https://evil-origin.invalid", 2000);
    assert.equal(res.upgraded, false);
    assert.equal(res.status, 403);
  } finally {
    await new Promise((resolve) => server.close(resolve));
  }
});
