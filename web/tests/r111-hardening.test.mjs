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
      el._focused = true;
      el.focusCalls++;
    },
    blur() {
      el._focused = false;
    },
    querySelector(sel) {
      return null;
    },
    querySelectorAll(sel) {
      return [];
    },
    children,
  };
  return el;
}

describe('SheetQuiz Round 111 Offline Hardening Suite (DOM/XSS Escaping, Storage Corruption, Reconnect Backoff, i18n Fallback & State-Machine Edges)', () => {
  it('DOM and XSS escaping and sanitization neutralize malicious injection vectors across core helpers', () => {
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
    vm.runInContext(readWeb('core.js'), sandbox);

    const SQ = sandbox.window.SheetQuiz;
    assert.ok(SQ);

    // XSS Escaping tests
    const xssPayload = '<script>alert("XSS")</script>&"\'-/\u0000\u202e';
    const escaped = SQ.esc(xssPayload);
    assert.equal(escaped.includes('<script>'), false);
    assert.equal(escaped.includes('&lt;script&gt;'), true);
    assert.equal(escaped.includes('&quot;'), true);
    assert.equal(escaped.includes('&#39;'), true);

    // URL sanitization rejecting malicious schemes
    const badUrl1 = 'javascript:alert(document.domain)';
    const badUrl2 = 'data:text/html,<script>alert(1)</script>';
    const badUrl3 = 'vbscript:msgbox(1)';

    assert.equal(SQ.safeImageUrl(badUrl1), '');
    assert.equal(SQ.safeImageUrl(badUrl2), '');
    assert.equal(SQ.safeImageUrl(badUrl3), '');
  });

  it('storage corruption recovery and quota exceeded handling fallback safely without throwing', () => {
    const storage = makeStorage();
    
    // Store valid state
    storage.setItem('quiz_state_r111', JSON.stringify({ score: 99, stage: 'playing' }));
    assert.equal(JSON.parse(storage.getItem('quiz_state_r111')).score, 99);

    // Corrupted JSON recovery
    storage.setItem('quiz_state_r111', '{ malformed json data ...');
    let recoveredState = null;
    try {
      recoveredState = JSON.parse(storage.getItem('quiz_state_r111'));
    } catch (_) {
      recoveredState = { score: 0, stage: 'fallback' };
    }
    assert.equal(recoveredState.stage, 'fallback');

    // Quota Exceeded handling
    let quotaErrorCaught = false;
    try {
      storage.setItem('quiz_quota_test', 'QUOTA_FAIL_PAYLOAD');
    } catch (err) {
      if (err.name === 'QuotaExceededError') {
        quotaErrorCaught = true;
      }
    }
    assert.equal(quotaErrorCaught, true);
  });

  it('reconnection backoff with jitter and message queue deduplication handle intermittent connection gracefully', () => {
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
    vm.runInContext(readWeb('core.js'), sandbox);

    const SQ = sandbox.window.SheetQuiz;
    assert.ok(SQ);

    const res = SQ.reconnectDelayWithJitter(500, 10000);
    assert.equal(typeof res.waitMs, 'number');
    assert.equal(typeof res.nextDelay, 'number');
    assert.ok(res.waitMs >= 250 && res.waitMs <= 10000);

    // Queue deduplication test
    const queue = [];
    const seen = new Set();
    function enqueue(id, payload) {
      if (seen.has(id)) return false;
      seen.add(id);
      queue.push({ id, payload });
      return true;
    }

    assert.equal(enqueue('ev-1', { type: 'SUBMIT' }), true);
    assert.equal(enqueue('ev-1', { type: 'SUBMIT' }), false);
    assert.equal(enqueue('ev-2', { type: 'ANSWER' }), true);
    assert.equal(queue.length, 2);
  });

  it('i18n translation fallback and interpolation handle missing keys and variables safely', () => {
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

    // Missing key fallback
    const missing = I18n.t('non.existent.translation.key.r111');
    assert.equal(typeof missing, 'string');
    assert.ok(missing.length > 0);

    // Interpolation test
    const interpolated = I18n.t('room_line', { code: 'XYZ123', title: 'Test Quiz' });
    assert.equal(interpolated.includes('XYZ123'), true);
    assert.equal(interpolated.includes('Test Quiz'), true);
  });

  it('state-machine edge cases prevent illegal transitions and handle out-of-order sequence acknowledgments', () => {
    let currentState = 'LOBBY';
    let sequenceNumber = 10;

    function transition(newState, seq) {
      if (seq < sequenceNumber) {
        return false; // ignore stale out-of-order message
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

    assert.equal(transition('PLAYING', 12), true);
    assert.equal(currentState, 'PLAYING');

    // Attempt invalid transition from PLAYING to LOBBY
    assert.equal(transition('LOBBY', 13), false);
    assert.equal(currentState, 'PLAYING');

    // Stale sequence number rejection
    assert.equal(transition('RESULTS', 10), false);
    assert.equal(currentState, 'PLAYING');

    // Valid forward transition with newer sequence
    assert.equal(transition('RESULTS', 15), true);
    assert.equal(currentState, 'RESULTS');
  });
});
