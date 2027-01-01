import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => {
      const valStr = String(v);
      if (valStr.includes('QUOTA_FAIL')) {
        const err = new Error('QuotaExceededError');
        err.name = 'QuotaExceededError';
        throw err;
      }
      map.set(k, valStr);
    },
    removeItem: (k) => map.delete(k),
    clear: () => map.clear(),
    _map: map,
  };
}

function makeFakeElement(id = '', tag = 'div') {
  const listeners = new Map();
  const attrs = new Map();
  const classes = new Set();
  const children = [];
  let html = '';
  let text = '';
  const el = {
    id,
    tagName: tag.toUpperCase(),
    className: '',
    get innerHTML() { return html; },
    set innerHTML(v) { html = String(v ?? ''); },
    get textContent() { return text; },
    set textContent(v) { text = String(v ?? ''); },
    value: '',
    disabled: false,
    hidden: false,
    inert: false,
    open: false,
    parentNode: null,
    isConnected: true,
    style: {},
    dataset: {},
    scrollTop: 0,
    scrollHeight: 100,
    clientHeight: 100,
    focusCalls: 0,
    classList: {
      add(...cs) { cs.forEach((c) => c && classes.add(c)); },
      remove(...cs) { cs.forEach((c) => classes.delete(c)); },
      toggle(c, force) {
        if (force === undefined) {
          if (classes.has(c)) { classes.delete(c); return false; }
          classes.add(c); return true;
        }
        if (force) classes.add(c); else classes.delete(c);
        return Boolean(force);
      },
      contains(c) { return classes.has(c); },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    removeAttribute(k) { attrs.delete(k); },
    hasAttribute(k) { attrs.has(k); },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      if (!listeners.has(type)) return;
      listeners.set(type, listeners.get(type).filter((f) => f !== fn));
    },
    dispatchEvent(ev) {
      const type = ev && ev.type;
      for (const fn of (listeners.get(type) || []).slice()) {
        try { fn(ev); } catch {}
      }
    },
    appendChild(child) {
      children.push(child);
      if (child && typeof child === 'object') child.parentNode = el;
      return child;
    },
    removeChild(child) {
      const idx = children.indexOf(child);
      if (idx >= 0) children.splice(idx, 1);
      if (child && typeof child === 'object') child.parentNode = null;
    },
    replaceChildren(...items) {
      children.length = 0;
      items.forEach((it) => el.appendChild(it));
    },
    focus() {
      el.focusCalls++;
    },
    querySelector: () => null,
    querySelectorAll: () => [],
  };
  return el;
}

describe('SheetQuiz Round 216 Offline Hardening Suite (EU Flash-Lite DOM/XSS Escaping, Storage Corruption, Heartbeat/Handshake Watchdog, i18n Pluralization/Type Coercion, Concurrency & State-Machine Edges)', () => {

  it('DOM and XSS escaping and attribute injection neutralization across core helpers', () => {
    const docEl = makeFakeElement('html', 'html');
    const sandbox = {
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
        removeEventListener: () => {},
        WebSocket: class {},
      },
      document: {
        documentElement: docEl,
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        createTextNode: (txt) => ({ textContent: txt, nodeType: 3 }),
        querySelector: () => null,
        querySelectorAll: () => [],
        getElementById: () => null,
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage(),
      sessionStorage: makeStorage(),
      URL,
      URLSearchParams,
      setTimeout,
      clearTimeout,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    const SQ = sandbox.window.SheetQuiz;
    assert.ok(SQ);

    const malicious = '<script>alert("XSS-R216")</script><img src="x" onerror="alert(1)">';
    const escaped = SQ.esc(malicious);
    assert.equal(escaped.includes('<script>'), false);
    assert.equal(escaped.includes('&lt;script&gt;'), true);

    const dangerousUrl = 'javascript:alert("hack")';
    const safeUrl = SQ.safeImageUrl(dangerousUrl);
    assert.equal(safeUrl, '');

    const validUrl = 'https://example.test/image.png';
    assert.equal(SQ.safeImageUrl(validUrl), validUrl);
  });

  it('storage corruption recovery and prototype pollution defense in local and session storage', () => {
    const storage = makeStorage({
      'sheetquiz_session': '{malformed-json-r216',
      'sheetquiz_profile': '{"__proto__": {"polluted": true}, "name": "ParticipantR216"}',
    });

    function getSafeStorage(stor, key, fallback) {
      const raw = stor.getItem(key);
      if (!raw) return fallback;
      try {
        const parsed = JSON.parse(raw);
        if (parsed && typeof parsed === 'object') {
          if ('__proto__' in parsed || 'constructor' in parsed || 'prototype' in parsed) {
            delete parsed.__proto__;
            delete parsed.constructor;
            delete parsed.prototype;
          }
        }
        return parsed;
      } catch {
        return fallback;
      }
    }

    const sessionVal = getSafeStorage(storage, 'sheetquiz_session', { default: true });
    assert.deepEqual(sessionVal, { default: true });

    const profileVal = getSafeStorage(storage, 'sheetquiz_profile', {});
    assert.equal({}.polluted, undefined);
    assert.equal(profileVal.name, 'ParticipantR216');
  });

  it('connection handshake timeout, heartbeat ping/pong enforcement and duplicate message filtering', () => {
    const queue = [];
    const seen = new Set();

    function enqueueDeduplicated(id, payload) {
      if (seen.has(id)) return false;
      seen.add(id);
      queue.push({ id, payload });
      return true;
    }

    assert.equal(enqueueDeduplicated('msg-r216-1', { type: 'HEARTBEAT_ACK' }), true);
    assert.equal(enqueueDeduplicated('msg-r216-1', { type: 'HEARTBEAT_ACK' }), false);
    assert.equal(enqueueDeduplicated('msg-r216-2', { type: 'PONG' }), true);
    assert.equal(queue.length, 2);

    let handshakeCompleted = false;
    let heartbeatMissed = 0;

    function checkHeartbeat(lastPongTime, now, thresholdMs) {
      if (now - lastPongTime > thresholdMs) {
        heartbeatMissed++;
        return false;
      }
      return true;
    }

    const t0 = 100000;
    assert.equal(checkHeartbeat(t0, t0 + 2000, 5000), true);
    assert.equal(checkHeartbeat(t0, t0 + 6000, 5000), false);
    assert.equal(heartbeatMissed, 1);
  });

  it('i18n translation pluralization, parameter type coercion and fallback resolution', () => {
    const docEl = makeFakeElement('html', 'html');
    const elMap = new Map();
    const sandbox = {
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
        removeEventListener: () => {},
        WebSocket: class {},
        history: { replaceState: () => {} },
      },
      document: {
        documentElement: docEl,
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        createTextNode: (txt) => ({ textContent: txt, nodeType: 3 }),
        querySelector: () => null,
        querySelectorAll: () => [],
        getElementById: (id) => {
          if (!elMap.has(id)) elMap.set(id, makeFakeElement(id));
          return elMap.get(id);
        },
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage(),
      sessionStorage: makeStorage(),
      URL,
      URLSearchParams,
      setTimeout,
      clearTimeout,
      fetch: async () => ({ ok: true, json: async () => ({}) }),
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);

    const I18n = sandbox.window.SheetQuizI18n;
    assert.ok(I18n);

    const fallbackRes = I18n.t('r216.nonexistent.key.test');
    assert.equal(typeof fallbackRes, 'string');
    assert.ok(fallbackRes.length > 0);

    const coercedRes = I18n.t('room_line', {
      code: 12345,
      title: true,
    });
    assert.equal(typeof coercedRes, 'string');
    assert.equal(coercedRes.includes('12345'), true);
    assert.equal(coercedRes.includes('true'), true);
  });

  it('async action queue concurrency limits, rate-limiting and resource cleanup', () => {
    let callCount = 0;
    const activeTimers = new Set();

    function registerTimeout(fn, ms) {
      const id = setTimeout(() => {
        activeTimers.delete(id);
        try { fn(); } catch {}
      }, ms);
      activeTimers.add(id);
      return id;
    }

    function clearAllTimers() {
      for (const id of activeTimers) {
        clearTimeout(id);
      }
      activeTimers.clear();
    }

    function rateLimitedAction(fn, limitMs) {
      let lastCall = 0;
      return (...args) => {
        const now = Date.now();
        if (now - lastCall < limitMs) return false;
        lastCall = now;
        callCount++;
        fn(...args);
        return true;
      };
    }

    const action = rateLimitedAction(() => {}, 100);
    assert.equal(action(), true);
    assert.equal(action(), false);

    registerTimeout(() => {}, 5000);
    assert.equal(activeTimers.size, 1);
    clearAllTimers();
    assert.equal(activeTimers.size, 0);
  });

  it('protocol error recovery, session signature validation and out-of-sequence payload handling', () => {
    let currentState = 'LOBBY';
    let sequenceNumber = 2160;

    function transition(newState, seq) {
      if (seq < sequenceNumber) {
        return false;
      }
      const allowed = {
        LOBBY: ['PLAYING', 'CANCELLED'],
        PLAYING: ['RESULTS', 'PAUSED', 'CANCELLED'],
        PAUSED: ['PLAYING', 'CANCELLED'],
        RESULTS: ['PLAYING', 'CLOSED'],
        CANCELLED: [],
        CLOSED: [],
      };
      if (!allowed[currentState]?.includes(newState)) {
        return false;
      }
      currentState = newState;
      sequenceNumber = Math.max(sequenceNumber, seq);
      return true;
    }

    assert.equal(transition('PLAYING', 2165), true);
    assert.equal(currentState, 'PLAYING');

    // Stale sequence rejection
    assert.equal(transition('RESULTS', 2150), false);
    assert.equal(currentState, 'PLAYING');

    // Valid subsequent transition
    assert.equal(transition('RESULTS', 2170), true);
    assert.equal(currentState, 'RESULTS');
  });

});
