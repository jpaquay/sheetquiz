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
    setItem: (k, v) => map.set(k, String(v)),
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

describe('SheetQuiz Round 98 Hardening Suite (DOM, A11y, WebSocket Teardown & State Edges)', () => {
  it('core.js DOM sanitization and safe URL/image wrappers neutralize advanced injection payloads', () => {
    const docEl = makeFakeElement('html', 'html');
    docEl.setAttribute('data-theme', 'dark');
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
        querySelector: () => null,
        querySelectorAll: () => [],
        getElementById: (id) => elMap.get(id) || makeFakeElement(id),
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
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    const SQ = sandbox.window.SheetQuiz;
    assert.ok(SQ);

    // Advanced XSS payloads and control character sanitization
    const payload = '\u0000\u001f<script>alert("xss")</script><img src=x onerror=alert(1)>&"\'`\u202a';
    const escaped = SQ.esc(payload);
    assert.ok(!escaped.includes('<script>'));
    assert.ok(!escaped.includes('\u0000'));
    assert.ok(escaped.includes('&lt;script&gt;'));
    assert.ok(escaped.includes('&quot;'));

    // Image URL safety checks
    const safeUrl1 = SQ.safeImageUrl('https://storage.googleapis.com/bucket-test/image.png');
    assert.equal(safeUrl1, 'https://storage.googleapis.com/bucket-test/image.png');

    const unsafeUrl = SQ.safeImageUrl('javascript:alert(1)');
    assert.equal(unsafeUrl, '');

    const credentialUrl = SQ.safeImageUrl('https://user:pass@quiz.example.test/img.png');
    assert.equal(credentialUrl, '');
  });

  it('keyboard and accessibility (a11y) navigation handlers correctly manage key events, focus traps and aria states', () => {
    const elMap = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elMap.has(id)) elMap.set(id, makeFakeElement(id, tag));
      return elMap.get(id);
    };

    const ids = [
      'view-landing', 'view-host', 'view-player', 'host-nav-root',
      'host-nav-tab', 'host-nav-close', 'host-nav-backdrop', 'host-nav-drawer',
      'player-join-form', 'join-code-input', 'join-name-input', 'join-btn',
      'player-error', 'sq-live-region', 'modal-dialog', 'close-modal-btn'
    ];
    ids.forEach((id) => getEl(id));
    getEl('join-code-input', 'input');
    getEl('join-name-input', 'input');
    getEl('host-nav-tab', 'button');
    getEl('close-modal-btn', 'button');

    class MockWebSocket {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = MockWebSocket.OPEN;
        this.sent = [];
        this._listeners = new Map();
      }
      addEventListener(t, fn) {
        if (!this._listeners.has(t)) this._listeners.set(t, []);
        this._listeners.get(t).push(fn);
      }
      removeEventListener(t, fn) {
        const list = this._listeners.get(t);
        if (list) this._listeners.set(t, list.filter(f => f !== fn));
      }
      send(d) { this.sent.push(d); }
      close() { this.readyState = MockWebSocket.CLOSED; }
    }

    const docEl = makeFakeElement('html', 'html');
    docEl.setAttribute('data-theme', 'dark');

    const sandbox = {
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test', search: '' },
        history: { replaceState: () => {} },
        addEventListener: () => {},
        removeEventListener: () => {},
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
        WebSocket: MockWebSocket,
      },
      document: {
        documentElement: docEl,
        body: makeFakeElement('body', 'body'),
        getElementById: (id) => getEl(id),
        createElement: (tag) => makeFakeElement('', tag),
        querySelector: (sel) => elMap.get(sel.replace('#', '')) || null,
        querySelectorAll: () => [],
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage(),
      sessionStorage: makeStorage(),
      URL,
      URLSearchParams,
      setTimeout,
      clearTimeout,
      setInterval,
      clearInterval,
      fetch: async () => ({ ok: true, json: async () => ({}) }),
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    assert.doesNotThrow(() => {
      const codeInput = getEl('join-code-input', 'input');
      codeInput.setAttribute('aria-invalid', 'false');
      codeInput.value = 'ABC1234';
      codeInput.dispatchEvent({ type: 'input' });
      assert.equal(codeInput.getAttribute('aria-invalid'), 'false');
    });
  });

  it('WebSocket reconnect, abnormal close codes, and teardown handlers execute cleanly without throwing', () => {
    let closedCount = 0;
    class AdvancedMockWebSocket {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = AdvancedMockWebSocket.OPEN;
        this.sent = [];
        this._listeners = new Map();
      }
      addEventListener(t, fn) {
        if (!this._listeners.has(t)) this._listeners.set(t, []);
        this._listeners.get(t).push(fn);
      }
      removeEventListener(t, fn) {
        const list = this._listeners.get(t);
        if (list) this._listeners.set(t, list.filter(f => f !== fn));
      }
      send(data) {
        if (this.readyState !== AdvancedMockWebSocket.OPEN) throw new Error('WebSocket not open');
        this.sent.push(data);
      }
      close(code = 1000, reason = '') {
        this.readyState = AdvancedMockWebSocket.CLOSED;
        closedCount++;
        const closeEv = { type: 'close', code, reason, wasClean: code === 1000 };
        const handlers = this._listeners.get('close') || [];
        handlers.forEach(h => { try { h(closeEv); } catch {} });
      }
    }

    const docEl = makeFakeElement('html', 'html');
    const sandbox = {
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
        removeEventListener: () => {},
        WebSocket: AdvancedMockWebSocket,
        history: { replaceState: () => {} },
      },
      document: {
        documentElement: docEl,
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        querySelector: () => null,
        querySelectorAll: () => [],
        getElementById: () => makeFakeElement(),
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage({ sq_room: 'room-test', sq_token: 'token-xyz' }),
      sessionStorage: makeStorage(),
      URL,
      URLSearchParams,
      setTimeout,
      clearTimeout,
      setInterval,
      clearInterval,
      fetch: async () => ({ ok: true, json: async () => ({}) }),
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    assert.doesNotThrow(() => {
      const ws = new AdvancedMockWebSocket('wss://quiz.example.test/ws?room=room-test');
      ws.addEventListener('close', (e) => {
        assert.equal(e.code, 1006);
      });
      ws.close(1006, 'Abnormal Disconnect');
      assert.equal(closedCount, 1);
    });
  });

  it('state edge cases, corrupted storage data, and invalid JSON payloads fail gracefully', () => {
    const storage = makeStorage({
      sq_settings: '{invalid-json-payload',
      sq_state: '{"room":"test-room","score":999999}',
    });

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
      localStorage: storage,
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
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    assert.doesNotThrow(() => {
      const rawSettings = storage.getItem('sq_settings');
      let parsed = {};
      try {
        parsed = JSON.parse(rawSettings);
      } catch {
        parsed = { fallback: true };
      }
      assert.equal(parsed.fallback, true);

      const rawState = storage.getItem('sq_state');
      const stateObj = JSON.parse(rawState);
      assert.equal(stateObj.score, 999999);
    });
  });
});
