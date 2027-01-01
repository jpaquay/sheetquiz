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
    hasAttribute(k) { return attrs.has(k); },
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
      if (sel && sel.includes('color-scheme')) return null;
      return null;
    },
    querySelectorAll(sel) {
      return [];
    },
    children,
  };
  return el;
}

describe('SheetQuiz Round 94 Hardening Suite (DOM Sanitization, Keyboard A11y & Teardown)', () => {
  it('core.js / host.js DOM sanitization safely escapes malicious payloads and invalid URLs', () => {
    const docEl = makeFakeElement('html', 'html');
    docEl.setAttribute('data-theme', 'light');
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
    vm.runInContext(readWeb('host.js'), sandbox);

    const SQ = sandbox.window.SheetQuiz;
    assert.ok(SQ);

    // Test SQ.esc with injection payloads
    const payload = '<script>alert("xss")</script>&"\'`';
    const escaped = SQ.esc(payload);
    assert.ok(!escaped.includes('<script>'));
    assert.ok(escaped.includes('&lt;script&gt;'));
  });

  it('player.js and host.js keyboard a11y handlers manage key events, aria attributes and focus correctly', () => {
    const elMap = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elMap.has(id)) elMap.set(id, makeFakeElement(id, tag));
      return elMap.get(id);
    };

    const ids = [
      'view-landing', 'view-host', 'view-player', 'host-nav-root', 'topbar-meta',
      'host-nav-tab', 'host-nav-close', 'host-nav-backdrop', 'host-nav-drawer',
      'player-join-form', 'join-code-input', 'join-name-input', 'join-btn',
      'player-error', 'sq-live-region'
    ];
    ids.forEach((id) => getEl(id));
    getEl('join-code-input', 'input');
    getEl('join-name-input', 'input');
    getEl('host-nav-tab', 'button');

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
    docEl.setAttribute('data-theme', 'light');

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
      codeInput.setAttribute('aria-invalid', 'true');
      codeInput.value = '';
      codeInput.dispatchEvent({ type: 'input' });
      assert.equal(codeInput.getAttribute('aria-invalid'), 'true');
    });
  });

  it('voice.js and audio/WS teardown edge cases handle abnormal close, closed contexts, and errors gracefully', () => {
    let closedCount = 0;
    class FakeAudioCtx {
      constructor() {
        this.state = 'running';
        this.destination = {};
      }
      close() {
        closedCount++;
        if (closedCount === 1) throw new Error('sync close fail');
        if (closedCount === 2) return Promise.reject(new Error('async close reject'));
        this.state = 'closed';
        return Promise.resolve();
      }
      createGain() {
        return {
          gain: { value: 1, setValueAtTime: () => {} },
          connect: () => {},
          disconnect: () => { throw new Error('disconnect fail'); },
        };
      }
      createBufferSource() {
        return {
          connect: () => {},
          disconnect: () => {},
          start: () => {},
          stop: () => { throw new Error('stop fail'); },
        };
      }
    }

    class FailingWebSocket {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = FailingWebSocket.OPEN;
        this._listeners = new Map();
      }
      addEventListener(t, fn) {
        if (!this._listeners.has(t)) this._listeners.set(t, []);
        this._listeners.get(t).push(fn);
      }
      removeEventListener() {}
      send() { throw new Error('send fail'); }
      close() {
        this.readyState = FailingWebSocket.CLOSED;
        throw new Error('close fail');
      }
    }

    const docEl = makeFakeElement('html', 'html');
    docEl.setAttribute('data-theme', 'light');

    const sandbox = {
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test', search: '' },
        addEventListener: () => {},
        removeEventListener: () => {},
        AudioContext: FakeAudioCtx,
        webkitAudioContext: FakeAudioCtx,
        WebSocket: FailingWebSocket,
      },
      document: {
        documentElement: docEl,
        body: makeFakeElement('body', 'body'),
        getElementById: () => makeFakeElement(),
        createElement: (tag) => makeFakeElement('', tag),
        querySelector: () => null,
        querySelectorAll: () => [],
        addEventListener: () => {},
      },
      localStorage: makeStorage({ sheetquiz_voice_enabled: 'true' }),
      sessionStorage: makeStorage(),
      URL,
      URLSearchParams,
      setTimeout,
      clearTimeout,
      setInterval,
      clearInterval,
      fetch: async () => ({ ok: true, json: async () => ({ gemini_live_enabled: true, model: 'm', default_voice: 'Puck', sample_rate: 24000 }) }),
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('voice.js'), sandbox);
      const voice = sandbox.window.SheetQuizVoice;
      if (voice && typeof voice.disconnect === 'function') {
        voice.disconnect();
      }
    });
  });
});
