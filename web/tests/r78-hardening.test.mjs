import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const webDir = path.resolve(__dirname, '..');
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
    set innerHTML(v) { html = String(v ?? ''); },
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

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    _map: map,
  };
}

describe('SheetQuiz Round 78 Offline State-Transition & Malformed-Frame Hardening', () => {
  it('core.js reconnectDelayWithJitter handles extreme and edge backoff gracefully', () => {
    const docEl = makeFakeElement('html', 'html');
    const sandbox = {
      console,
      URL,
      URLSearchParams,
      window: {
        location: { href: 'https://quiz.example.test/' },
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      document: {
        documentElement: docEl,
        body: makeFakeElement('body', 'body'),
        head: makeFakeElement('head', 'head'),
        getElementById: () => null,
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => makeFakeElement('', tag),
        createTextNode: (t) => ({ textContent: String(t) }),
        addEventListener: () => {},
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    const { reconnectDelayWithJitter } = sandbox.window.SheetQuiz;

    const r1 = reconnectDelayWithJitter(0, 10000);
    assert.ok(r1.waitMs >= 0 && r1.nextDelay > 0);

    const r2 = reconnectDelayWithJitter(50000, 10000);
    assert.ok(r2.waitMs <= 10000);

    const r3 = reconnectDelayWithJitter(NaN, 10000);
    assert.ok(typeof r3.waitMs === 'number' && Number.isFinite(r3.waitMs));
  });

  it('host.js handles abrupt offline transitions, malformed WS messages, and throwing property getters', async () => {
    const elements = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elements.has(id)) elements.set(id, makeFakeElement(id, tag));
      return elements.get(id);
    };

    for (const id of [
      'view-landing', 'landing-grid', 'landing-host-card', 'landing-player-card',
      'guest-join-toggle-wrap', 'toggle-guest-join-btn', 'view-host', 'view-player',
      'host-nav-root', 'topbar-meta', 'iap-admin-badge', 'host-create-form',
      'sheet-url-input', 'drive-picker-row', 'drive-picker-btn', 'drive-picker-status',
      'demo-btn', 'launch-btn', 'host-error', 'host-auth-box', 'host-signin-compact',
      'host-desc', 'host-guide', 'host-card-title', 'toast-region', 'live-announcer',
      'host-nav-tab', 'host-nav-close', 'host-nav-backdrop', 'host-nav-drawer',
    ]) {
      getEl(id);
    }

    const sockets = [];
    class FakeWebSocket {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = FakeWebSocket.CONNECTING;
        this.sent = [];
        this._listeners = new Map();
        sockets.push(this);
      }
      addEventListener(type, fn) {
        const list = this._listeners.get(type) || [];
        list.push(fn);
        this._listeners.set(type, list);
      }
      send(data) { this.sent.push(data); }
      close() { this.readyState = FakeWebSocket.CLOSED; }
      emit(type, ev = {}) {
        if (type === 'open') this.readyState = FakeWebSocket.OPEN;
        if (type === 'close') this.readyState = FakeWebSocket.CLOSED;
        for (const fn of [...(this._listeners.get(type) || [])]) fn(ev);
      }
      emitMessage(data) {
        this.emit('message', { data });
      }
      emitJSON(obj) {
        this.emitMessage(JSON.stringify(obj));
      }
    }

    let onlineStatus = true;
    const docEl = makeFakeElement('html', 'html');
    const sandbox = {
      console,
      URL,
      URLSearchParams,
      navigator: { get onLine() { return onlineStatus; } },
      localStorage: makeStorage(),
      sessionStorage: makeStorage({ sheetquiz_session: JSON.stringify({ role: 'host', room: 'TEST01', token: 'test-token' }) }),
      fetch: async () => ({ ok: true, status: 200, json: async () => ({ authenticated: true, host_url: 'https://quiz.example.test' }) }),
      WebSocket: FakeWebSocket,
      setTimeout: (fn) => fn(),
      clearTimeout: () => {},
      setInterval: () => 1,
      clearInterval: () => {},
      requestAnimationFrame: (fn) => fn(),
      cancelAnimationFrame: () => {},
      window: {
        location: { href: 'https://quiz.example.test/host#host', origin: 'https://quiz.example.test', pathname: '/host', search: '?room=TEST01', hash: '#host' },
        history: { replaceState: () => {} },
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      document: {
        documentElement: docEl,
        body: makeFakeElement('body', 'body'),
        head: makeFakeElement('head', 'head'),
        getElementById: (id) => elements.get(id) || null,
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => makeFakeElement('', tag),
        createTextNode: (t) => ({ nodeType: 3, textContent: String(t) }),
        addEventListener: () => {},
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);

    vm.runInContext(readWeb('core.js'), sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('host.js'), sandbox);
    await Promise.resolve();
    await Promise.resolve();

    assert.equal(sockets.length, 1);
    const sock = sockets[0];
    sock.emit('open');

    // Test malformed frames, non-object json, and invalid phase types
    assert.doesNotThrow(() => {
      sock.emitMessage(null);
      sock.emitMessage(12345);
      sock.emitMessage('[1, 2, 3]');
      sock.emitMessage('invalid-json-string');
      sock.emitJSON({ type: 'STATE_SYNC', phase: null });
      sock.emitJSON({ type: 'STATE_SYNC', phase: 'QUESTION_ACTIVE', question_index: NaN, remaining_ms: -999 });
      sock.emitJSON({ type: 'STATE_SYNC', phase: { toString() { return {}; } } });
    });

    // Test fatal close codes and offline toggle transitions
    assert.doesNotThrow(() => {
      sock.emit('close', { code: 4001 }); // Auth / fatal close code
    });

    onlineStatus = false;
    assert.doesNotThrow(() => {
      sock.emit('close', { code: 1006 }); // Abnormal closure while offline
    });
  });

  it('player.js handles malformed state transitions, kick frames, and WS error conditions', async () => {
    const elements = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elements.has(id)) elements.set(id, makeFakeElement(id, tag));
      return elements.get(id);
    };

    for (const id of [
      'view-landing', 'landing-grid', 'landing-host-card', 'landing-player-card',
      'guest-join-toggle-wrap', 'toggle-guest-join-btn', 'view-host', 'view-player',
      'player-join-form', 'join-code-input', 'join-name-input', 'join-btn',
      'player-error', 'player-room-preview', 'toast-region', 'live-announcer',
    ]) {
      getEl(id);
    }

    const sockets = [];
    class FakeWebSocket {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = FakeWebSocket.CONNECTING;
        this.sent = [];
        this._listeners = new Map();
        sockets.push(this);
      }
      addEventListener(type, fn) {
        const list = this._listeners.get(type) || [];
        list.push(fn);
        this._listeners.set(type, list);
      }
      send(data) { this.sent.push(data); }
      close() { this.readyState = FakeWebSocket.CLOSED; }
      emit(type, ev = {}) {
        if (type === 'open') this.readyState = FakeWebSocket.OPEN;
        if (type === 'close') this.readyState = FakeWebSocket.CLOSED;
        for (const fn of [...(this._listeners.get(type) || [])]) fn(ev);
      }
      emitMessage(data) {
        this.emit('message', { data });
      }
      emitJSON(obj) {
        this.emitMessage(JSON.stringify(obj));
      }
    }

    const docEl = makeFakeElement('html', 'html');
    const sandbox = {
      console,
      URL,
      URLSearchParams,
      navigator: { onLine: true },
      localStorage: makeStorage(),
      sessionStorage: makeStorage({ sheetquiz_session: JSON.stringify({ role: 'player', room: 'TEST02', token: 'player-token', name: 'PlayerOne' }) }),
      fetch: async () => ({ ok: true, status: 200, json: async () => ({ room_code: 'TEST02', quiz_title: 'Test Quiz' }) }),
      WebSocket: FakeWebSocket,
      setTimeout: (fn) => fn(),
      clearTimeout: () => {},
      setInterval: () => 1,
      clearInterval: () => {},
      requestAnimationFrame: (fn) => fn(),
      cancelAnimationFrame: () => {},
      window: {
        location: { href: 'https://quiz.example.test/player#player', origin: 'https://quiz.example.test', pathname: '/player', search: '?room=TEST02', hash: '#player' },
        history: { replaceState: () => {} },
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      document: {
        documentElement: docEl,
        body: makeFakeElement('body', 'body'),
        head: makeFakeElement('head', 'head'),
        getElementById: (id) => elements.get(id) || null,
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => makeFakeElement('', tag),
        createTextNode: (t) => ({ nodeType: 3, textContent: String(t) }),
        addEventListener: () => {},
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);

    vm.runInContext(readWeb('core.js'), sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('player.js'), sandbox);
    await Promise.resolve();
    await Promise.resolve();

    assert.equal(sockets.length, 1);
    const sock = sockets[0];
    sock.emit('open');

    // Test malformed player messages & KICKED frame
    assert.doesNotThrow(() => {
      sock.emitJSON({ type: 'KICKED' });
      sock.emitJSON({ type: 'STATE_SYNC', phase: 'QUESTION_ACTIVE', question_index: 'invalid', self: 'not-object' });
      sock.emitMessage('{malformed-json}');
    });
  });

  it('voice.js handles malformed frames, error responses, and state transition faults', async () => {
    const sockets = [];
    class FakeWebSocket {
      constructor(url) {
        this.url = url;
        this.readyState = 1;
        this.sent = [];
        this._listeners = new Map();
        sockets.push(this);
      }
      addEventListener(type, fn) {
        const list = this._listeners.get(type) || [];
        list.push(fn);
        this._listeners.set(type, list);
      }
      send(data) { this.sent.push(data); }
      close() { this.readyState = 3; }
      emit(type, ev = {}) {
        for (const fn of [...(this._listeners.get(type) || [])]) fn(ev);
      }
    }

    const docEl = makeFakeElement('html', 'html');
    const sandbox = {
      console,
      URL,
      URLSearchParams,
      navigator: { onLine: true },
      fetch: async () => ({ ok: true, status: 200, json: async () => ({ gemini_live_enabled: true, default_voice: 'Puck' }) }),
      WebSocket: FakeWebSocket,
      setTimeout: (fn) => fn(),
      clearTimeout: () => {},
      setInterval: () => 1,
      clearInterval: () => {},
      AudioContext: class {
        constructor() {
          this.state = 'running';
          this.currentTime = 0;
          this.destination = {};
        }
        resume() { return Promise.resolve(); }
        close() { return Promise.resolve(); }
        createGain() { return { gain: { value: 1, setValueAtTime: () => {} }, connect: () => {}, disconnect: () => {} }; }
        createBuffer() { return { getChannelData: () => new Float32Array(100) }; }
        createBufferSource() { return { buffer: null, connect: () => {}, start: () => {}, stop: () => {}, disconnect: () => {} }; }
      },
      window: {
        location: { href: 'https://quiz.example.test/' },
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      document: {
        documentElement: docEl,
        body: makeFakeElement('body', 'body'),
        head: makeFakeElement('head', 'head'),
        getElementById: () => null,
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => makeFakeElement('', tag),
        createTextNode: (t) => ({ nodeType: 3, textContent: String(t) }),
        addEventListener: () => {},
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);

    vm.runInContext(readWeb('core.js'), sandbox);
    vm.runInContext(readWeb('voice.js'), sandbox);
    const voice = sandbox.window.SheetQuizVoice;

    voice.setEnabled(true);
    voice.setRoom('TEST03', 'tok');
    if (voice.init) await voice.init();
    const p = voice.speakQuestion({ type: 'mcq', prompt: 'Test', options: ['A', 'B'] }, 0, 1, 'en');
    await Promise.resolve();
    await Promise.resolve();
    await Promise.resolve();

    assert.equal(sockets.length, 1);
    const sock = sockets[0];

    assert.doesNotThrow(() => {
      sock.emit('message', { data: 'not-json' });
      sock.emit('message', { data: JSON.stringify({ type: 'error', message: null }) });
      sock.emit('message', { data: JSON.stringify({ type: 'transcript', text: '<script>alert(1)</script>' }) });
      sock.emit('message', { data: JSON.stringify({ type: 'unknown_type' }) });
    });

    voice.disconnect();
    try { await p; } catch (_) {}
  });
});
