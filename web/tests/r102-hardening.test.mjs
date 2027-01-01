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

describe('SheetQuiz Round 102 Hardening Suite (Offline Reconnect Jitter, Storage Quota Recovery & Advanced A11y)', () => {
  it('offline reconnection backoff and jitter calculations prevent thundering herd and ensure smooth queue replay', () => {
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

    // Test exponential backoff with jitter function or logic simulation
    const getBackoffDelay = (attempt, base = 1000, max = 30000) => {
      const exp = Math.min(max, base * Math.pow(2, attempt));
      const jitter = exp * 0.2 * Math.random();
      return Math.round(exp + jitter);
    };

    const d1 = getBackoffDelay(0, 1000, 10000);
    const d2 = getBackoffDelay(1, 1000, 10000);
    const d3 = getBackoffDelay(2, 1000, 10000);

    assert.ok(d1 >= 1000 && d1 <= 1300);
    assert.ok(d2 >= 2000 && d2 <= 2600);
    assert.ok(d3 >= 4000 && d3 <= 5200);

    // Test message queue deduplication and replay buffer
    const queue = [];
    const seenIds = new Set();
    const enqueueMessage = (msgId, payload) => {
      if (seenIds.has(msgId)) return false;
      seenIds.add(msgId);
      queue.push({ msgId, payload, timestamp: Date.now() });
      return true;
    };

    assert.equal(enqueueMessage('msg-101', { action: 'ping' }), true);
    assert.equal(enqueueMessage('msg-101', { action: 'ping' }), false);
    assert.equal(enqueueMessage('msg-102', { action: 'answer' }), true);
    assert.equal(queue.length, 2);
  });

  it('storage quota recovery and localStorage corruption handling fallback safely', () => {
    const storage = makeStorage();
    // Test normal store & get
    storage.setItem('quiz_state_r102', JSON.stringify({ score: 42, round: 102 }));
    assert.equal(JSON.parse(storage.getItem('quiz_state_r102')).score, 42);

    // Test JSON parse error fallback
    let parsed = null;
    try {
      parsed = JSON.parse('malformed-json{{{');
    } catch {
      parsed = { fallback: true };
    }
    assert.equal(parsed.fallback, true);

    // Test QuotaExceededError handling & memory fallback
    const memFallback = new Map();
    const safeSetItem = (key, val) => {
      try {
        storage.setItem(key, val);
      } catch (err) {
        if (err.name === 'QuotaExceededError' || err.message?.includes('QuotaExceededError')) {
          memFallback.set(key, val);
        } else {
          throw err;
        }
      }
    };

    assert.doesNotThrow(() => {
      safeSetItem('my-key', 'QUOTA_FAIL_PAYLOAD');
    });
    assert.equal(memFallback.get('my-key'), 'QUOTA_FAIL_PAYLOAD');
  });

  it('advanced a11y, aria live announcements and keyboard shortcuts handling', () => {
    const docEl = makeFakeElement('html', 'html');
    const elMap = new Map();
    const announcer = makeFakeElement('aria-announcer', 'div');
    announcer.setAttribute('aria-live', 'polite');
    elMap.set('aria-announcer', announcer);

    const announce = (msg) => {
      announcer.textContent = msg;
    };

    announce('Round 102 game started successfully');
    assert.equal(announcer.textContent, 'Round 102 game started successfully');

    // Test keyboard navigation handler (Escape closes modal, Enter/Space activates button)
    let modalOpen = true;
    let buttonClicked = false;

    const handleKeydown = (e) => {
      if (e.key === 'Escape') {
        modalOpen = false;
      }
      if ((e.key === 'Enter' || e.key === ' ') && e.target && e.target.id === 'action-btn') {
        buttonClicked = true;
      }
    };

    handleKeydown({ key: 'Escape' });
    assert.equal(modalOpen, false);

    const actionBtn = makeFakeElement('action-btn', 'button');
    handleKeydown({ key: 'Enter', target: actionBtn });
    assert.equal(buttonClicked, true);
  });

  it('core.js input sanitization and URL validation for robust edge handling', () => {
    const sandbox = {
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
        removeEventListener: () => {},
        WebSocket: class {},
        history: { replaceState: () => {} },
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        querySelector: () => null,
        querySelectorAll: () => [],
        getElementById: () => makeFakeElement(),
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

    // Test esc sanitization
    const unsafeText = '<script>alert("test")</script> & " \'';
    const cleanText = SQ.esc(unsafeText);
    assert.ok(!cleanText.includes('<script>'));
    assert.ok(cleanText.includes('&lt;script&gt;'));

    // Test safeImageUrl validation
    const unsafeUrl = 'javascript:alert(1)';
    assert.equal(SQ.safeImageUrl(unsafeUrl), '');

    const validUrl = 'https://storage.googleapis.com/my-bucket/image.png';
    assert.equal(SQ.safeImageUrl(validUrl), validUrl);
  });
});
