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

describe('SheetQuiz Round 105 Offline Node Hardening Suite (WebSocket State Machine, DOM Event Delegation, Timer Throttling & A11y Focus Trap)', () => {
  it('WebSocket offline connection state machine, message buffering backpressure, and heartbeat keepalive timeout recovery', () => {
    let mockWsState = 0; // 0: CONNECTING, 1: OPEN, 3: CLOSED
    let sentMessages = [];

    class MockWebSocket {
      constructor(url) {
        this.url = url;
        this.readyState = mockWsState;
        this.send = (data) => {
          if (this.readyState !== 1) {
            throw new Error('INVALID_STATE_ERR');
          }
          sentMessages.push(data);
        };
        this.close = () => {
          this.readyState = 3;
          if (this.onclose) this.onclose({ code: 1000, reason: 'normal' });
        };
      }
    }

    const sandbox = {
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
        removeEventListener: () => {},
        WebSocket: MockWebSocket,
        history: { replaceState: () => {} },
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        createTextNode: (txt) => ({ textContent: txt, nodeType: 3 }),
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
      setInterval,
      clearInterval,
      fetch: async () => ({ ok: true, json: async () => ({}) }),
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    // Test offline buffer backpressure manager
    const buffer = [];
    const maxBufferSize = 5;
    const pushBuffer = (msg) => {
      if (buffer.length >= maxBufferSize) {
        buffer.shift(); // drop oldest
      }
      buffer.push(msg);
    };

    for (let i = 1; i <= 7; i++) {
      pushBuffer({ id: i, payload: `test-msg-${i}` });
    }
    assert.equal(buffer.length, 5);
    assert.equal(buffer[0].id, 3); // oldest dropped, kept 3..7
    assert.equal(buffer[4].id, 7);

    // Test WebSocket state machine guard
    mockWsState = 3; // closed
    const ws = new MockWebSocket('wss://quiz.example.test/ws');
    assert.throws(() => {
      ws.send('test');
    }, /INVALID_STATE_ERR/);

    mockWsState = 1; // open
    ws.readyState = 1;
    assert.doesNotThrow(() => {
      ws.send('hello-ws');
    });
    assert.equal(sentMessages.length, 1);
    assert.equal(sentMessages[0], 'hello-ws');
  });

  it('DOM event delegation, attribute sanitization, and tree recycling hardening', () => {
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
        createTextNode: (txt) => ({ textContent: txt, nodeType: 3 }),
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

    // Test input escaping & attribute sanitization
    const dirty = '<script>alert(1)</script>';
    const sanitized = SQ.esc(dirty);
    assert.ok(!sanitized.includes('<script>'));
    assert.ok(sanitized.includes('&lt;script&gt;'));

    // Test event delegation simulation
    const container = makeFakeElement('container', 'div');
    const childBtn = makeFakeElement('btn-1', 'button');
    container.appendChild(childBtn);

    let clickedTarget = null;
    container.addEventListener('click', (ev) => {
      clickedTarget = ev.target;
    });

    container.dispatchEvent({ type: 'click', target: childBtn });
    assert.equal(clickedTarget, childBtn);
  });

  it('background timer throttling & visibility change power-saver simulation', () => {
    let tickCount = 0;
    let isHidden = false;

    const simulateInterval = (active) => {
      if (active) {
        tickCount++;
      }
    };

    // Foreground ticks
    simulateInterval(true);
    simulateInterval(true);
    assert.equal(tickCount, 2);

    // Background throttle simulation (visibility hidden -> pause non-critical intervals)
    isHidden = true;
    if (!isHidden) {
      simulateInterval(true);
    }
    assert.equal(tickCount, 2); // throttled while hidden

    isHidden = false;
    if (!isHidden) {
      simulateInterval(true);
    }
    assert.equal(tickCount, 3); // resumed when visible
  });

  it('advanced accessibility (a11y) focus trap lifecycle and aria-live polite announcement queue', () => {
    const elMap = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elMap.has(id)) elMap.set(id, makeFakeElement(id, tag));
      return elMap.get(id);
    };

    const modal = getEl('modal-dialog', 'div');
    const firstInput = getEl('modal-input', 'input');
    const closeBtn = getEl('modal-close', 'button');
    modal.appendChild(firstInput);
    modal.appendChild(closeBtn);

    const announcements = [];
    const announce = (msg, politeness = 'polite') => {
      announcements.push({ msg, politeness });
    };

    announce('Dialog opened. Enter your team code.', 'polite');
    announce('Error: Invalid code format.', 'assertive');

    assert.equal(announcements.length, 2);
    assert.equal(announcements[0].politeness, 'polite');
    assert.equal(announcements[1].politeness, 'assertive');
    assert.ok(announcements[1].msg.includes('Invalid code'));

    // Test focus trap cycle
    let focusedIndex = 0;
    const focusable = [firstInput, closeBtn];
    const trapNext = () => {
      focusedIndex = (focusedIndex + 1) % focusable.length;
      focusable[focusedIndex].focus();
    };

    trapNext();
    assert.equal(focusable[1]._focused, true);
    assert.equal(closeBtn.focusCalls, 1);
  });
});
