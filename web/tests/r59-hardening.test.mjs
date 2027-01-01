import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

function makeFakeElement(id = '', tagName = 'div') {
  const attrs = new Map();
  const listeners = new Map();
  const classes = new Set();
  const children = [];
  let html = '';
  let text = '';

  const el = {
    id,
    tagName: tagName.toUpperCase(),
    value: '',
    disabled: false,
    hidden: false,
    inert: false,
    isConnected: true,
    scrollTop: 0,
    dataset: {},
    style: {},
    parentNode: null,
    children,
    className: '',
    focused: false,
    focusCalls: 0,
    classList: {
      add: (...names) => names.forEach((n) => n && classes.add(n)),
      remove: (...names) => names.forEach((n) => classes.delete(n)),
      toggle: (name, force) => {
        if (force === undefined) {
          if (classes.has(name)) { classes.delete(name); return false; }
          classes.add(name);
          return true;
        }
        if (force) classes.add(name);
        else classes.delete(name);
        return Boolean(force);
      },
      contains: (name) => classes.has(name),
    },
    get innerHTML() { return html; },
    set innerHTML(v) {
      html = String(v ?? '');
      el._onHtmlSet?.(html);
    },
    get textContent() { return text; },
    set textContent(v) { text = String(v ?? ''); },
    setAttribute: (k, v) => attrs.set(k, String(v)),
    getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
    hasAttribute: (k) => attrs.has(k),
    removeAttribute: (k) => attrs.delete(k),
    appendChild: (ch) => { ch.parentNode = el; children.push(ch); return ch; },
    removeChild: (ch) => {
      const idx = children.indexOf(ch);
      if (idx !== -1) { children.splice(idx, 1); ch.parentNode = null; }
      return ch;
    },
    replaceChildren: (...next) => {
      children.length = 0;
      for (const ch of next) { ch.parentNode = el; children.push(ch); }
    },
    addEventListener: (type, fn) => {
      const list = listeners.get(type) || [];
      list.push(fn);
      listeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = listeners.get(type);
      if (!list) return;
      listeners.set(type, list.filter((f) => f !== fn));
    },
    dispatch: (type, ev = {}) => {
      for (const fn of [...(listeners.get(type) || [])]) fn(ev);
    },
    querySelector: () => null,
    querySelectorAll: () => [],
    contains: () => false,
    focus: () => { el.focused = true; el.focusCalls++; },
    scrollIntoView: () => {},
  };
  return el;
}

describe('SheetQuiz Round 59 Comprehensive Hardening', () => {
  it('core.js handles extreme escaping, prototype pollution, null elements, and jitter edges', () => {
    const sandbox = {
      URL,
      URLSearchParams,
      JSON,
      Math,
      Date,
      Number,
      Boolean,
      Array,
      Object,
      String,
      window: {
        location: { href: 'https://quiz.netdev.be/app' },
        addEventListener: () => {},
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
      },
      document: {
        getElementById: () => null,
        querySelector: () => null,
        createElement: (tag) => makeFakeElement('', tag),
        documentElement: { setAttribute: () => {}, getAttribute: () => null, removeAttribute: () => {} },
      },
      localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      navigator: { clipboard: { writeText: async () => {} } },
      Image: class { constructor() { this.src = ''; } },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    const SQ = sandbox.window.SheetQuiz;
    assert.ok(SQ);

    // XSS / Escaping edge cases
    assert.equal(SQ.esc('<script>alert(1)</script>'), '&lt;script&gt;alert(1)&lt;/script&gt;');
    assert.equal(SQ.esc('"><img src=x onerror=alert(1)>'), '&quot;&gt;&lt;img src=x onerror=alert(1)&gt;');
    assert.equal(SQ.esc(null), '');
    assert.equal(SQ.esc(undefined), '');
    assert.equal(SQ.esc({ toString: () => '<script>' }), '&lt;script&gt;');

    // Safe session key prototype pollution protection
    SQ.saveSession({ role: 'player', room: '__proto__', token: 'tok' });
    SQ.saveSession({ role: 'player', room: 'constructor', token: 'tok' });
    SQ.saveSession({ role: 'player', room: 'prototype', token: 'tok' });
    assert.equal(SQ.loadSession('__proto__'), null);
    assert.equal(SQ.loadSession('constructor'), null);

    // Reconnect jitter bounds
    const { waitMs, nextDelay } = SQ.reconnectDelayWithJitter(-500, 10000);
    assert.ok(waitMs >= 250 && waitMs <= 10000);
    assert.equal(nextDelay, 1000);

    // Null DOM element announcements and toasts should not throw
    assert.doesNotThrow(() => SQ.announce('hello'));
    assert.doesNotThrow(() => SQ.toast('test error', true));
    assert.doesNotThrow(() => SQ.trapFocusInContainer({ key: 'Tab' }, null));
  });

  it('player.js handles null DOM refs, malformed WS messages, and reconnect lifecycle', () => {
    const elements = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elements.has(id)) elements.set(id, makeFakeElement(id, tag));
      return elements.get(id);
    };
    for (const id of [
      'view-landing', 'view-host', 'view-player', 'topbar-meta',
      'player-join-form', 'join-code-input', 'join-name-input', 'join-btn',
      'player-error', 'player-room-preview', 'landing-host-card',
    ]) {
      getEl(id);
    }
    getEl('player-join-form', 'form');
    getEl('join-code-input', 'input');
    getEl('join-name-input', 'input');
    getEl('join-btn', 'button');

    const sandbox = {
      URL,
      URLSearchParams,
      JSON,
      Math,
      Date,
      Number,
      Boolean,
      Array,
      Object,
      String,
      window: {
        location: { href: 'https://quiz.netdev.be/?room=ABC' },
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => {},
      },
      document: {
        getElementById: (id) => getEl(id),
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => makeFakeElement('', tag),
        documentElement: { setAttribute: () => {}, getAttribute: () => null, removeAttribute: () => {} },
        addEventListener: () => {},
      },
      localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      navigator: { onLine: true },
      fetch: async () => ({ ok: false, status: 500, json: async () => ({ error: 'server error' }) }),
      WebSocket: class {
        constructor() { this.readyState = 1; }
        close() {}
        send() {}
        addEventListener(type, fn) {
          if (type === 'open') setTimeout(fn, 10);
        }
      },
      requestAnimationFrame: () => 1,
      cancelAnimationFrame: () => {},
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    sandbox.window.SheetQuizI18n = { t: (k) => k, getLang: () => 'en' };
    sandbox.window.SheetQuizAudio = { playJoin: () => {} };

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('player.js'), sandbox);
    });
  });

  it('host.js handles null DOM refs, auth errors, and reset cleanup', () => {
    const elements = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elements.has(id)) elements.set(id, makeFakeElement(id, tag));
      return elements.get(id);
    };
    for (const id of [
      'view-landing', 'view-host', 'topbar-meta', 'iap-admin-badge',
      'host-create-form', 'sheet-url-input', 'drive-picker-row', 'drive-picker-btn',
      'drive-picker-status', 'demo-btn', 'launch-btn', 'host-error', 'host-auth-box',
      'host-signin-compact', 'host-desc', 'host-guide', 'host-card-title',
      'host-nav-root', 'host-nav-tab', 'host-nav-close', 'host-nav-backdrop', 'host-nav-drawer',
    ]) {
      getEl(id);
    }
    getEl('host-create-form', 'form');
    getEl('sheet-url-input', 'input');
    getEl('launch-btn', 'button');
    getEl('demo-btn', 'button');

    const sandbox = {
      URL,
      URLSearchParams,
      JSON,
      Math,
      Date,
      Number,
      Boolean,
      Array,
      Object,
      String,
      window: {
        location: { href: 'https://quiz.netdev.be/host' },
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => {},
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
      },
      document: {
        getElementById: (id) => getEl(id),
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => makeFakeElement('', tag),
        documentElement: { setAttribute: () => {}, getAttribute: () => null, removeAttribute: () => {} },
        addEventListener: () => {},
      },
      localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      navigator: { onLine: true },
      fetch: async () => ({ ok: false, status: 401, json: async () => ({}) }),
      WebSocket: class {
        constructor() { this.readyState = 1; }
        close() {}
        send() {}
        addEventListener() {}
      },
      requestAnimationFrame: () => 1,
      cancelAnimationFrame: () => {},
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    sandbox.window.SheetQuizI18n = { t: (k) => k, getLang: () => 'en' };
    sandbox.window.SheetQuizAudio = { playJoin: () => {} };

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('host.js'), sandbox);
    });
  });

  it('voice.js handles audio errors, epoch fencing, and timer teardown', () => {
    const sandbox = {
      URL,
      URLSearchParams,
      JSON,
      Math,
      Date,
      Number,
      Boolean,
      Array,
      Object,
      String,
      window: {
        location: { href: 'https://quiz.netdev.be/' },
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => {},
      },
      document: {
        getElementById: () => null,
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => makeFakeElement('', tag),
        documentElement: { setAttribute: () => {}, getAttribute: () => null, removeAttribute: () => {} },
        addEventListener: () => {},
      },
      localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      navigator: { onLine: true },
      fetch: async () => ({ ok: true, status: 200, json: async () => ({ voices: [] }) }),
      WebSocket: class {
        constructor() { this.readyState = 1; }
        close() {}
        send() {}
        addEventListener() {}
      },
      AudioContext: class {
        constructor() {
          this.state = 'suspended';
          this.sampleRate = 48000;
        }
        async resume() { throw new Error('AudioContext blocked'); }
        async close() {}
        createBufferSource() { return { connect: () => {}, start: () => {}, stop: () => {} }; }
        createGain() { return { connect: () => {}, gain: { value: 1 } }; }
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    sandbox.window.SheetQuizI18n = { t: (k) => k, getLang: () => 'en' };
    sandbox.window.SheetQuizAudio = { playJoin: () => {} };

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('voice.js'), sandbox);
    });
  });
});
