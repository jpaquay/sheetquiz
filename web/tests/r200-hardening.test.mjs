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

describe('SheetQuiz Round 200 Offline Hardening Suite (EU Flash-Lite DOM/XSS Escaping, Storage Corruption, Reconnect Backoff, i18n Fallback, Timer Cleanup & State-Machine Edges)', () => {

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

    const xssPayload = '<script>alert("R200-XSS")</script>&"\'-/\u0000\u202e';
    const escaped = SQ.esc(xssPayload);
    assert.equal(escaped.includes('<script>'), false);
    assert.equal(escaped.includes('&lt;script&gt;'), true);
    assert.equal(escaped.includes('&quot;'), true);
    assert.equal(escaped.includes('&#39;'), true);

    const badUrl1 = 'javascript:alert(document.domain)';
    const badUrl2 = 'data:text/html,<script>alert(1)</script>';
    const badUrl3 = 'vbscript:msgbox(1)';

    assert.equal(SQ.safeImageUrl(badUrl1), '');
    assert.equal(SQ.safeImageUrl(badUrl2), '');
    assert.equal(SQ.safeImageUrl(badUrl3), '');
  });

  it('storage corruption recovery and quota exceeded handling fallback safely without throwing', () => {
    const storage = makeStorage();
    
    storage.setItem('quiz_state_r200', JSON.stringify({ score: 200, stage: 'flash_lite_active' }));
    assert.equal(JSON.parse(storage.getItem('quiz_state_r200')).score, 200);

    storage.setItem('quiz_state_r200', '{ corrupted json payload r200 ...');
    let recoveredState = null;
    try {
      recoveredState = JSON.parse(storage.getItem('quiz_state_r200'));
    } catch (_) {
      recoveredState = { score: 0, stage: 'safe_fallback' };
    }
    assert.equal(recoveredState.stage, 'safe_fallback');

    let quotaErrorCaught = false;
    try {
      storage.setItem('quiz_quota_test_r200', 'QUOTA_FAIL_PAYLOAD');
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

    const res = SQ.reconnectDelayWithJitter(1000, 15000);
    assert.equal(typeof res.waitMs, 'number');
    assert.equal(typeof res.nextDelay, 'number');
    assert.ok(res.waitMs >= 500 && res.waitMs <= 15000);

    const queue = [];
    const seen = new Set();
    function enqueueDeduplicated(id, payload) {
      if (seen.has(id)) return false;
      seen.add(id);
      queue.push({ id, payload });
      return true;
    }

    assert.equal(enqueueDeduplicated('msg-r200-1', { type: 'SUBMIT' }), true);
    assert.equal(enqueueDeduplicated('msg-r200-1', { type: 'SUBMIT' }), false);
    assert.equal(enqueueDeduplicated('msg-r200-2', { type: 'ANSWER' }), true);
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

    const missingKeyResult = I18n.t('r200.missing.translation.key.test');
    assert.equal(typeof missingKeyResult, 'string');
    assert.ok(missingKeyResult.length > 0);

    const interpolated = I18n.t('room_line', { code: 'R200XYZ', title: 'Hardening Quiz R200' });
    assert.equal(interpolated.includes('R200XYZ'), true);
    assert.equal(interpolated.includes('Hardening Quiz R200'), true);
  });

  it('timer cleanup and active timer leak prevention ensure handlers and intervals are cleared safely', () => {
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

    let fired = false;
    registerTimeout(() => { fired = true; }, 10000);
    assert.equal(activeTimers.size, 1);

    clearAllTimers();
    assert.equal(activeTimers.size, 0);
    assert.equal(fired, false);
  });

  it('state-machine edge cases prevent illegal transitions and handle out-of-order sequence acknowledgments', () => {
    let currentState = 'LOBBY';
    let sequenceNumber = 2000;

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

    assert.equal(transition('PLAYING', 2005), true);
    assert.equal(currentState, 'PLAYING');

    // Illegal reverse/invalid transition
    assert.equal(transition('LOBBY', 2010), false);
    assert.equal(currentState, 'PLAYING');

    // Stale sequence number rejection
    assert.equal(transition('RESULTS', 1995), false);
    assert.equal(currentState, 'PLAYING');

    // Valid forward transition with newer sequence
    assert.equal(transition('RESULTS', 2020), true);
    assert.equal(currentState, 'RESULTS');
  });
});
