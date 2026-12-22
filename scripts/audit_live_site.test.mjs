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
  "Content-Security-Policy":
    "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; object-src 'none'; frame-ancestors 'none'",
};

test("parseArgs parses required and optional flags", () => {
  const opts = parseArgs([
    "--base-url",
    "https://quiz.netdev.be/",
    "--markdown",
    "--check-ws-origin",
    "--timeout-ms",
    "5000",
  ]);
  assert.equal(opts.baseUrl, "https://quiz.netdev.be");
  assert.equal(opts.format, "markdown");
  assert.equal(opts.checkWsOrigin, true);
  assert.equal(opts.timeoutMs, 5000);
});

test("parseArgs rejects missing or invalid base-url", () => {
  assert.throws(() => parseArgs([]), /--base-url is required/);
  assert.throws(() => parseArgs(["--base-url", "ftp://quiz.netdev.be"]), /http:\/\/ or https:\/\//);
  assert.throws(() => parseArgs(["--base-url", "https://quiz.netdev.be", "--unknown"]), /Unknown argument/);
});

test("parseCSP extracts directives case-insensitively", () => {
  const map = parseCSP("default-src 'self'; SCRIPT-SRC 'self' https://apis.google.com; object-src 'none'");
  assert.deepEqual(map.get("script-src"), ["'self'", "https://apis.google.com"]);
  assert.deepEqual(map.get("object-src"), ["'none'"]);
});

test("auditLiveSite passes when all checks and strict CSP succeed", async () => {
  const fetchImpl = async (url, init) => {
    if (url === "https://quiz.netdev.be/healthz") {
      return mockResponse(200, { status: "ok" }, { "Content-Type": "application/json; charset=utf-8" });
    }
    if (url === "https://quiz.netdev.be/") {
      return mockResponse(200, "<!doctype html>", STRICT_HEADERS);
    }
    if (url === "https://quiz.netdev.be/api/rooms" && init?.method === "POST") {
      return mockResponse(401, { error: "IAP authentication required" }, { "Content-Type": "application/json" });
    }
    throw new Error(`Unexpected URL: ${url}`);
  };

  const wsProbeImpl = async () => ({ status: 403, upgraded: false });

  const report = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    checkWsOrigin: true,
    fetchImpl,
    wsProbeImpl,
  });

  assert.equal(report.ok, true);
  assert.equal(report.summary.failed, 0);
  assert.equal(report.summary.total, 8);
  assert.match(formatMarkdown(report), /\| Check \| Status \| Detail \|/);
  assert.match(formatText(report), /Status: PASS/);
});

test("auditLiveSite flags unsafe-inline in script-src", async () => {
  const badHeaders = {
    ...STRICT_HEADERS,
    "Content-Security-Policy": "default-src 'self'; script-src 'self' 'unsafe-inline'; object-src 'none'",
  };
  const results = evaluateSecurityHeaders(new Headers(badHeaders), true);
  const cspCheck = results.find((r) => r.id === "header.csp");
  assert.ok(cspCheck);
  assert.equal(cspCheck.ok, false);
  assert.match(cspCheck.detail, /'unsafe-inline'/);
});

test("auditLiveSite fails when anonymous POST /api/rooms returns 200 or 201", async () => {
  const fetchImpl = async (url, init) => {
    if (url.endsWith("/healthz")) {
      return mockResponse(200, { status: "ok" }, { "Content-Type": "application/json" });
    }
    if (url.endsWith("/")) {
      return mockResponse(200, "<html></html>", STRICT_HEADERS);
    }
    if (url.endsWith("/api/rooms") && init?.method === "POST") {
      return mockResponse(201, { room_code: "ABC123" }, { "Content-Type": "application/json" });
    }
    throw new Error(`Unexpected URL: ${url}`);
  };

  const report = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    fetchImpl,
  });

  assert.equal(report.ok, false);
  const authCheck = report.checks.find((c) => c.id === "auth.anonymous_create_room");
  assert.ok(authCheck);
  assert.equal(authCheck.ok, false);
  assert.match(authCheck.detail, /SECURITY FAILURE/);
});

test("auditLiveSite fails when /healthz returns non-JSON or non-200", async () => {
  const fetchImpl = async (url) => {
    if (url.endsWith("/healthz")) {
      return mockResponse(503, "unavailable", { "Content-Type": "text/plain" });
    }
    if (url.endsWith("/")) {
      return mockResponse(200, "<html></html>", STRICT_HEADERS);
    }
    return mockResponse(403, { error: "forbidden" }, { "Content-Type": "application/json" });
  };

  const report = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    fetchImpl,
  });

  assert.equal(report.ok, false);
  const healthCheck = report.checks.find((c) => c.id === "endpoint.healthz");
  assert.equal(healthCheck.ok, false);
});

test("auditLiveSite fails when WS origin probe upgrades an untrusted Origin", async () => {
  const fetchImpl = async (url) => {
    if (url.endsWith("/healthz")) {
      return mockResponse(200, { status: "ok" }, { "Content-Type": "application/json" });
    }
    if (url.endsWith("/")) {
      return mockResponse(200, "<html></html>", STRICT_HEADERS);
    }
    return mockResponse(403, { error: "forbidden" }, { "Content-Type": "application/json" });
  };

  const report = await auditLiveSite({
    baseUrl: "https://quiz.netdev.be",
    checkWsOrigin: true,
    fetchImpl,
    wsProbeImpl: async () => ({ status: 101, upgraded: true }),
  });

  assert.equal(report.ok, false);
  const wsCheck = report.checks.find((c) => c.id === "ws.origin_rejection");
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
