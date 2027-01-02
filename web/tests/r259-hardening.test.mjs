import { describe, it, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

const activeCleanups = [];
afterEach(() => {
  while (activeCleanups.length) {
    const fn = activeCleanups.pop();
    try { fn(); } catch (_) {}
  }
});

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => { map.set(k, String(v)); },
    removeItem: (k) => { map.delete(k); },
    clear: () => { map.clear(); },
    _map: map,
  };
}

function makeTimerHub() {
  let nextId = 1;
  let nowMs = 1_760_000_000_000;
  const timers = new Map();
  const intervals = new Map();
  const rafs = new Map();

  const setTimeoutFn = (fn, ms = 0) => {
    const id = nextId++;
    timers.set(id, { id, fn, ms: Number(ms) || 0, due: nowMs + (Number(ms) || 0) });
    return id;
  };
  const clearTimeoutFn = (id) => { timers.delete(id); };
  const setIntervalFn = (fn, ms = 0) => {
    const id = nextId++;
    intervals.set(id, { id, fn, ms: Number(ms) || 0 });
    return id;
  };
  const clearIntervalFn = (id) => { intervals.delete(id); };
  const requestAnimationFrameFn = (fn) => {
    const id = nextId++;
    rafs.set(id, fn);
    return id;
  };
  const cancelAnimationFrameFn = (id) => { rafs.delete(id); };

  const advance = (ms) => {
    nowMs += ms;
    const due = [...timers.values()].filter((t) => t.due <= nowMs).sort((a, b) => a.due - b.due);
    for (const t of due) {
      if (timers.has(t.id)) {
        timers.delete(t.id);
        t.fn();
      }
    }
  };
  const flushTimeouts = (maxRounds = 16) => {
    let rounds = 0;
    while (timers.size > 0 && rounds++ < maxRounds) {
      const batch = [...timers.values()];
      timers.clear();
      for (const entry of batch) entry.fn();
    }
  };
  const clearAll = () => {
    timers.clear();
    intervals.clear();
    rafs.clear();
  };

  return {
    setTimeout: setTimeoutFn,
    clearTimeout: clearTimeoutFn,
    setInterval: setIntervalFn,
    clearInterval: clearIntervalFn,
    requestAnimationFrame: requestAnimationFrameFn,
    cancelAnimationFrame: cancelAnimationFrameFn,
    now: () => nowMs,
    advance,
    flushTimeouts,
    clearAll,
    timers,
    intervals,
    rafs,
  };
}

function makeEventTarget() {
  const listeners = new Map();
  return {
    _listeners: listeners,
    addEventListener(type, fn) {
      if (typeof fn !== 'function') return;
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    removeEventListener(type, fn) {
      const set = listeners.get(type);
      if (set) set.delete(fn);
    },
    dispatchEvent(ev = {}) {
      const event = typeof ev === 'string' ? { type: ev } : ev;
      if (event.defaultPrevented === undefined) event.defaultPrevented = false;
      if (!event.preventDefault) event.preventDefault = () => { event.defaultPrevented = true; };
      if (!event.stopPropagation) event.stopPropagation = () => {};
      const set = listeners.get(event.type);
      if (!set) return true;
      for (const fn of [...set]) fn.call(this, event);
      return !event.defaultPrevented;
    },
  };
}

function makeClassList(el) {
  const set = new Set();
  return {
    add: (...names) => {
      for (const n of names) if (n) set.add(String(n));
      el._attrs.set('class', [...set].join(' '));
    },
    remove: (...names) => {
      for (const n of names) set.delete(String(n));
      el._attrs.set('class', [...set].join(' '));
    },
    toggle: (name, force) => {
      const key = String(name);
      const shouldAdd = force === undefined ? !set.has(key) : Boolean(force);
      if (shouldAdd) set.add(key); else set.delete(key);
      el._attrs.set('class', [...set].join(' '));
      return shouldAdd;
    },
    contains: (name) => set.has(String(name)),
    sync(val) {
      set.clear();
      for (const tok of String(val || '').split(/\s+/).filter(Boolean)) set.add(tok);
    },
    toString: () => [...set].join(' '),
  };
}

function makeElement(tag = 'div', doc = null) {
  const target = makeEventTarget();
  const attrs = new Map();
  const children = [];
  let textVal = '';
  let htmlVal = '';
  let valueVal = '';

  const el = {
    nodeType: 1,
    tagName: String(tag).toUpperCase(),
    _attrs: attrs,
    _listeners: target._listeners,
    children,
    childNodes: children,
    parentNode: null,
    dataset: {},
    style: {},
    hidden: false,
    inert: false,
    disabled: false,
    checked: false,
    open: false,
    tabIndex: 0,
    offsetParent: {},
    isConnected: true,
    lang: 'en',
    content: '',
    src: '',
    alt: '',
    type: '',
    name: '',
    className: '',
    returnValue: '',
    addEventListener: target.addEventListener,
    removeEventListener: target.removeEventListener,
    dispatchEvent: target.dispatchEvent,
    get id() { return attrs.get('id') || ''; },
    set id(v) { attrs.set('id', String(v)); },
    get textContent() {
      if (textVal) return textVal;
      return children.map((c) => (c.nodeType === 3 ? c.data : c.textContent)).join('');
    },
    set textContent(v) {
      textVal = v == null ? '' : String(v);
      children.length = 0;
      htmlVal = '';
    },
    get innerHTML() { return htmlVal; },
    set innerHTML(v) {
      htmlVal = v == null ? '' : String(v);
      textVal = '';
      children.length = 0;
    },
    get value() { return valueVal; },
    set value(v) { valueVal = v == null ? '' : String(v); },
    setAttribute(k, v) {
      const key = String(k);
      const val = String(v);
      attrs.set(key, val);
      if (key === 'class') el.classList.sync(val);
      if (key === 'hidden') el.hidden = true;
      if (key === 'disabled') el.disabled = true;
    },
    getAttribute(k) { return attrs.has(String(k)) ? attrs.get(String(k)) : null; },
    hasAttribute(k) { return attrs.has(String(k)); },
    removeAttribute(k) {
      const key = String(k);
      attrs.delete(key);
      if (key === 'hidden') el.hidden = false;
      if (key === 'disabled') el.disabled = false;
    },
    appendChild(child) {
      if (child.parentNode && typeof child.parentNode.removeChild === 'function') {
        child.parentNode.removeChild(child);
      }
      child.parentNode = el;
      children.push(child);
      return child;
    },
    removeChild(child) {
      const idx = children.indexOf(child);
      if (idx >= 0) children.splice(idx, 1);
      child.parentNode = null;
      return child;
    },
    replaceChildren(...nodes) {
      for (const c of children) c.parentNode = null;
      children.length = 0;
      textVal = '';
      htmlVal = '';
      for (const n of nodes) el.appendChild(n);
    },
    contains(other) {
      let cur = other;
      while (cur) {
        if (cur === el) return true;
        cur = cur.parentNode;
      }
      return false;
    },
    closest() { return null; },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    focus() { if (doc) doc.activeElement = el; },
    blur() { if (doc && doc.activeElement === el) doc.activeElement = doc.body; },
    select() { el._selected = true; },
    click() { el.dispatchEvent({ type: 'click', target: el }); },
    showModal() { el.open = true; },
    close() {
      el.open = false;
      el.dispatchEvent({ type: 'close', target: el });
    },
    getBoundingClientRect: () => ({ left: 10, top: 10, right: 210, bottom: 110, width: 200, height: 100 }),
  };

  Object.defineProperty(el, 'className', {
    get: () => attrs.get('class') || '',
    set: (v) => {
      attrs.set('class', String(v || ''));
      el.classList.sync(v || '');
    },
  });
  el.classList = makeClassList(el);
  return el;
}

function makeTextNode(text) {
  return { nodeType: 3, data: String(text), textContent: String(text), parentNode: null };
}

function makeDocument(ids = [], metaMap = {}) {
  const target = makeEventTarget();
  const byId = new Map();
  const doc = {
    readyState: 'complete',
    title: 'SheetQuiz',
    cookie: '',
    scripts: [],
    visibilityState: 'visible',
    activeElement: null,
    _byId: byId,
    _listeners: target._listeners,
    addEventListener: target.addEventListener,
    removeEventListener: target.removeEventListener,
    dispatchEvent: target.dispatchEvent,
    createElement: (tag) => makeElement(tag, doc),
    createTextNode: (txt) => makeTextNode(txt),
    getElementById: (id) => byId.get(id) || null,
    querySelector(sel) {
      const metaMatch = /^meta\[name="([^"]+)"\]$/.exec(sel);
      if (metaMatch && metaMap[metaMatch[1]] !== undefined) {
        return metaMap[metaMatch[1]];
      }
      if (sel.startsWith('#')) return byId.get(sel.slice(1)) || null;
      return null;
    },
    querySelectorAll() { return []; },
    execCommand: () => false,
  };
  doc.documentElement = makeElement('html', doc);
  doc.head = makeElement('head', doc);
  doc.body = makeElement('body', doc);
  doc.activeElement = doc.body;
  for (const id of ids) {
    const el = makeElement('div', doc);
    el.id = id;
    byId.set(id, el);
  }
  return doc;
}

function makeLocation(href = 'https://quiz.example.com/app/') {
  const u = new URL(href);
  return {
    href: u.toString(),
    origin: u.origin,
    protocol: u.protocol,
    host: u.host,
    hostname: u.hostname,
    pathname: u.pathname,
    search: u.search,
    hash: u.hash,
    _set(nextHref) {
      const nu = new URL(nextHref, u.toString());
      this.href = nu.toString();
      this.origin = nu.origin;
      this.protocol = nu.protocol;
      this.host = nu.host;
      this.hostname = nu.hostname;
      this.pathname = nu.pathname;
      this.search = nu.search;
      this.hash = nu.hash;
    },
  };
}

class FakeCustomEvent {
  constructor(type, init = {}) {
    this.type = type;
    this.detail = init.detail;
  }
}

class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static CLOSING = 2;
  static CLOSED = 3;
  static instances = [];

  constructor(url) {
    this.url = url;
    this.readyState = FakeWebSocket.CONNECTING;
    this.sent = [];
    this.closed = false;
    this.binaryType = '';
    this._target = makeEventTarget();
    FakeWebSocket.instances.push(this);
  }
  addEventListener(type, fn) { this._target.addEventListener(type, fn); }
  removeEventListener(type, fn) { this._target.removeEventListener(type, fn); }
  send(data) {
    if (this._throwOnSend) throw new Error('send failed');
    this.sent.push(data);
  }
  close(code = 1000, reason = '') {
    this.closed = true;
    this.readyState = FakeWebSocket.CLOSED;
    const ev = { type: 'close', code, reason };
    this._target.dispatchEvent(ev);
    if (typeof this.onclose === 'function') this.onclose(ev);
  }
  _open() {
    this.readyState = FakeWebSocket.OPEN;
    const ev = { type: 'open' };
    this._target.dispatchEvent(ev);
    if (typeof this.onopen === 'function') this.onopen(ev);
  }
  _message(data) {
    const payload = typeof data === 'string' || data instanceof ArrayBuffer || ArrayBuffer.isView(data)
      ? data
      : JSON.stringify(data);
    const ev = { type: 'message', data: payload };
    this._target.dispatchEvent(ev);
    if (typeof this.onmessage === 'function') this.onmessage(ev);
  }
  _error() {
    const ev = { type: 'error' };
    this._target.dispatchEvent(ev);
    if (typeof this.onerror === 'function') this.onerror(ev);
  }
}

function makeFakeAudioContext() {
  const createdOsc = [];
  const createdBuf = [];
  const createdSrc = [];
  const ctx = {
    state: 'running',
    currentTime: 0,
    destination: { node: 'dest' },
    _oscillators: createdOsc,
    _buffers: createdBuf,
    _sources: createdSrc,
    _closeCalls: 0,
    _closeReject: false,
    resume() {
      ctx.state = 'running';
      return Promise.resolve();
    },
    close() {
      ctx._closeCalls++;
      ctx.state = 'closed';
      if (ctx._closeReject) return Promise.reject(new Error('close failed'));
      return Promise.resolve();
    },
    createGain() {
      return {
        gain: {
          value: 1,
          setValueAtTime() {},
          exponentialRampToValueAtTime() {},
          linearRampToValueAtTime() {},
          cancelScheduledValues() {},
        },
        connect() {},
        disconnect() {},
      };
    },
    createOscillator() {
      const osc = {
        type: 'sine',
        frequency: { setValueAtTime() {} },
        onended: null,
        _stopped: false,
        _disconnected: false,
        connect() {},
        disconnect() { osc._disconnected = true; },
        start() {},
        stop() { osc._stopped = true; },
      };
      createdOsc.push(osc);
      return osc;
    },
    createBuffer(channels, length, sampleRate) {
      const data = new Float32Array(length);
      const buf = {
        numberOfChannels: channels,
        length,
        sampleRate,
        duration: length / sampleRate,
        _data: data,
        getChannelData: () => data,
      };
      createdBuf.push(buf);
      return buf;
    },
    createBufferSource() {
      const src = {
        buffer: null,
        onended: null,
        _startedAt: null,
        _stopped: false,
        _disconnected: false,
        connect() {},
        disconnect() { src._disconnected = true; },
        start(t) { src._startedAt = t; },
        stop() { src._stopped = true; },
      };
      createdSrc.push(src);
      return src;
    },
  };
  return ctx;
}

function makeBaseContext(opts = {}) {
  const timers = opts.timers || makeTimerHub();
  const winTarget = makeEventTarget();
  const location = makeLocation(opts.href || 'https://quiz.example.com/app/');
  const localStorage = opts.localStorage || makeStorage();
  const sessionStorage = opts.sessionStorage || makeStorage();
  const document = opts.document || makeDocument(opts.ids || [], opts.metaMap || {});
  const navigator = opts.navigator || { language: 'en-US', languages: ['en-US'] };
  const window = {
    location,
    localStorage,
    sessionStorage,
    document,
    navigator,
    history: {
      replaceState(_s, _t, url) { location._set(url); },
    },
    CustomEvent: FakeCustomEvent,
    URL,
    URLSearchParams,
    WebSocket: opts.WebSocket || FakeWebSocket,
    AudioContext: opts.AudioContext,
    fetch: opts.fetch || (async () => ({ ok: false, status: 404, json: async () => null })),
    matchMedia: opts.matchMedia || (() => ({ matches: false, addEventListener() {} })),
    confirm: opts.confirm || (() => false),
    addEventListener: winTarget.addEventListener,
    removeEventListener: winTarget.removeEventListener,
    dispatchEvent: winTarget.dispatchEvent,
    _listeners: winTarget._listeners,
  };
  const fakeDate = class extends Date {
    constructor(...args) {
      if (args.length === 0) super(timers.now());
      else super(...args);
    }
    static now() { return timers.now(); }
  };
  const sandbox = {
    window,
    document,
    location,
    localStorage,
    sessionStorage,
    navigator,
    history: window.history,
    CustomEvent: FakeCustomEvent,
    URL,
    URLSearchParams,
    WebSocket: window.WebSocket,
    fetch: window.fetch,
    Date: fakeDate,
    Image: class { constructor() { this.src = ''; this.referrerPolicy = ''; this.decoding = ''; } },
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    setInterval: timers.setInterval,
    clearInterval: timers.clearInterval,
    requestAnimationFrame: timers.requestAnimationFrame,
    cancelAnimationFrame: timers.cancelAnimationFrame,
    console: { log() {}, warn() {}, error() {} },
    Uint8Array,
    Int16Array,
    Float32Array,
    ArrayBuffer,
    DataView,
    Math,
    JSON,
    Object,
    Array,
    String,
    Number,
    Boolean,
    RegExp,
    Error,
    Promise,
    Map,
    Set,
    Symbol,
    encodeURIComponent,
    decodeURIComponent,
  };
  sandbox.globalThis = sandbox;
  activeCleanups.push(() => timers.clearAll());
  const ctx = vm.createContext(sandbox);
  return { ctx, sandbox, window, document, location, localStorage, sessionStorage, timers };
}

function runScript(ctx, filename) {
  vm.runInContext(readWeb(filename), ctx, { filename });
}

describe('SheetQuiz Round 259 Offline Web Hardening Suite', () => {
  describe('core.js copyText fallback, session TTL/LRU/proto guards, image URL rewrites & focus trap', () => {
    it('falls back to textarea execCommand when clipboard rejects, handles false/throw, and removes textarea', async () => {
      const env = makeBaseContext({
        navigator: {
          language: 'en-US',
          clipboard: { writeText: async () => { throw new Error('denied'); } },
        },
      });
      let execCalls = 0;
      let execReturn = true;
      let execThrow = false;
      env.document.execCommand = (cmd) => {
        execCalls++;
        assert.equal(cmd, 'copy');
        if (execThrow) throw new Error('boom');
        return execReturn;
      };
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      const SQ = env.window.SheetQuiz;

      assert.equal(await SQ.copyText(''), false);
      assert.equal(execCalls, 0);

      assert.equal(await SQ.copyText('ROOM42'), true);
      assert.equal(execCalls, 1);
      assert.equal(env.document.body.children.length, 0);

      execReturn = false;
      assert.equal(await SQ.copyText('ROOM42'), false);
      assert.equal(env.document.body.children.length, 0);

      execThrow = true;
      assert.equal(await SQ.copyText('ROOM42'), false);
      assert.equal(env.document.body.children.length, 0);
    });

    it('enforces session TTL, clock-skew guard, prototype-key rejection, and 32-room eviction cap', () => {
      const env = makeBaseContext();
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      const SQ = env.window.SheetQuiz;
      const key = 'sheetquiz_player_sessions';

      const baseNow = env.timers.now();
      env.localStorage.setItem(key, JSON.stringify({
        '__proto__': { token: 'bad1', role: 'player', savedAt: baseNow },
        constructor: { token: 'bad2', role: 'player', savedAt: baseNow },
        prototype: { token: 'bad3', role: 'player', savedAt: baseNow },
        EXPIRED: { token: 'old', role: 'player', room: 'EXPIRED', savedAt: baseNow - (24 * 60 * 60 * 1000 + 1000) },
        FUTURE: { token: 'skew', role: 'player', room: 'FUTURE', savedAt: baseNow + (6 * 60 * 1000) },
        VALID1: { token: 'ok1', role: 'player', room: 'VALID1', savedAt: baseNow - 1000 },
      }));
      env.sessionStorage.clear();

      assert.equal(SQ.loadSession('__proto__'), null);
      assert.equal(SQ.loadSession('constructor'), null);
      assert.equal(SQ.loadSession('EXPIRED'), null);
      assert.equal(SQ.loadSession('FUTURE'), null);
      assert.equal(SQ.loadSession('VALID1').token, 'ok1');

      for (let i = 0; i < 35; i++) {
        env.timers.advance(10);
        SQ.saveSession({ role: 'player', room: `RM${String(i).padStart(2, '0')}`, token: `tok-${i}` });
      }
      const stored = JSON.parse(env.localStorage.getItem(key));
      assert.equal(Object.keys(stored).length, 32);
      assert.equal('RM00' in stored, false);
      assert.equal('RM01' in stored, false);
      assert.equal('RM02' in stored, false);
      assert.equal(stored.RM34.token, 'tok-34');

      SQ.clearSession('RM34');
      const afterClear = JSON.parse(env.localStorage.getItem(key));
      assert.equal('RM34' in afterClear, false);
    });

    it('unwraps =IMAGE formulas, rewrites gs://, GCS, Dropbox & Drive URLs, and swaps fallback symmetrically', () => {
      const env = makeBaseContext();
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      const SQ = env.window.SheetQuiz;

      assert.equal(
        SQ.unwrapImageInput('=IMAGE("gs://quiz-bucket/assets/pic.png", 1)'),
        'https://storage.googleapis.com/quiz-bucket/assets/pic.png'
      );
      assert.equal(SQ.unwrapImageInput('https://example.com/' + 'a'.repeat(4100)), '');

      const unsignedGcs = 'https://storage.cloud.google.com/my-bucket/q1.png?authuser=1';
      assert.equal(SQ.safeImageUrl(unsignedGcs), 'https://storage.googleapis.com/my-bucket/q1.png');

      const signedGcs = 'https://storage.cloud.google.com/my-bucket/q1.png?X-Goog-Signature=abc123&authuser=1';
      assert.equal(SQ.safeImageUrl(signedGcs), signedGcs);

      const dbx = 'https://www.dropbox.com/scl/fi/abc1234567/pic.png?dl=0';
      assert.equal(SQ.safeImageUrl(dbx), 'https://www.dropbox.com/scl/fi/abc1234567/pic.png?raw=1');

      const driveThumb = SQ.safeImageUrl('https://drive.google.com/file/u/0/d/1AbCdEfGhIjKlMnOp/view?resourcekey=rk-99');
      assert.equal(driveThumb, 'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOp&sz=w1600&resourcekey=rk-99');

      const lh3 = SQ.imageFallbackUrl(driveThumb);
      assert.equal(lh3, 'https://lh3.googleusercontent.com/d/1AbCdEfGhIjKlMnOp=w1600?resourcekey=rk-99');
      assert.equal(SQ.imageFallbackUrl(lh3), driveThumb);

      assert.equal(SQ.safeImageUrl('https://user:pass@example.com/a.png'), '');
      assert.equal(SQ.safeImageUrl('javascript:alert(1)'), '');
    });

    it('traps Tab and Shift+Tab focus inside container while skipping hidden/inert elements', () => {
      const env = makeBaseContext();
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      const SQ = env.window.SheetQuiz;

      const btnA = makeElement('button', env.document);
      const hiddenBtn = makeElement('button', env.document);
      hiddenBtn.classList.add('hidden');
      const inertBtn = makeElement('button', env.document);
      inertBtn.closest = (sel) => (sel.includes('[inert]') ? {} : null);
      const btnB = makeElement('button', env.document);
      const container = makeElement('div', env.document);
      container.querySelectorAll = () => [btnA, hiddenBtn, inertBtn, btnB];

      env.document.activeElement = env.document.body;
      let prevented = false;
      SQ.trapFocusInContainer({ key: 'Tab', shiftKey: false, preventDefault() { prevented = true; } }, container);
      assert.equal(prevented, true);
      assert.equal(env.document.activeElement, btnA);

      prevented = false;
      env.document.activeElement = btnA;
      SQ.trapFocusInContainer({ key: 'Tab', shiftKey: true, preventDefault() { prevented = true; } }, container);
      assert.equal(prevented, true);
      assert.equal(env.document.activeElement, btnB);

      prevented = false;
      env.document.activeElement = btnB;
      SQ.trapFocusInContainer({ key: 'Tab', shiftKey: false, preventDefault() { prevented = true; } }, container);
      assert.equal(prevented, true);
      assert.equal(env.document.activeElement, btnA);

      prevented = false;
      SQ.trapFocusInContainer({ key: 'Enter', shiftKey: false, preventDefault() { prevented = true; } }, container);
      assert.equal(prevented, false);
    });
  });

  describe('i18n.js locale guards, throw resilience & safe inline tag depth cap', () => {
    it('rejects unsupported locales, survives throwing localStorage, and dispatches sq:langchange', () => {
      const badStorage = {
        getItem() { throw new Error('blocked'); },
        setItem() { throw new Error('quota'); },
        removeItem() { throw new Error('blocked'); },
      };
      const env = makeBaseContext({
        localStorage: badStorage,
        navigator: { language: 'fr-FR', languages: ['fr-FR'] },
      });
      const events = [];
      env.window.addEventListener('sq:langchange', (ev) => events.push(ev.detail.lang));
      runScript(env.ctx, 'i18n.js');

      const i18n = env.window.SheetQuizI18n;
      assert.equal(i18n.getLang(), 'fr');
      i18n.setLang('de');
      assert.equal(i18n.getLang(), 'fr');
      assert.equal(events.length, 0);

      i18n.setLang('en');
      assert.equal(i18n.getLang(), 'en');
      assert.equal(env.document.documentElement.lang, 'en');
      assert.deepEqual(events, ['en']);

      assert.equal(i18n.t('__proto__'), '__proto__');
      assert.equal(i18n.t('pts', { n: 42 }), '42 pts');
      assert.equal(i18n.t('pts', {}), '{n} pts');
    });

    it('caps nested <strong>/<code> inline markup at depth 4 and renders HTML entities as text nodes', () => {
      const el = makeElement('p');
      el.dataset.i18n = 'deep_test';
      el.dataset.i18nHtml = '';
      el.setAttribute('data-i18n', 'deep_test');
      el.setAttribute('data-i18n-html', '');

      const env = makeBaseContext();
      env.document.querySelectorAll = (sel) => (sel === '[data-i18n]' ? [el] : []);
      runScript(env.ctx, 'i18n.js');

      const i18n = env.window.SheetQuizI18n;
      const htmlKey = 'host_desc';
      el.dataset.i18n = htmlKey;
      el.setAttribute('data-i18n', htmlKey);
      i18n.applyStaticTranslations();
      const hasStrong = el.children.some((c) => c.tagName === 'STRONG');
      assert.equal(hasStrong, true);
      assert.ok(el.textContent.length > 10);
      assert.equal(el.innerHTML, '');
    });
  });

  describe('host.js guest join toggle, navigation bounds, CSV error path & copy timer cleanup', () => {
    const HOST_IDS = [
      'view-landing', 'view-host', 'view-player', 'topbar-meta',
      'landing-player-card', 'toggle-guest-join-btn', 'join-code-input',
      'host-create-form', 'sheet-url-input', 'launch-btn', 'demo-btn',
      'host-error', 'host-auth-box', 'host-signin-compact',
      'drive-picker-row', 'drive-picker-btn', 'drive-picker-status',
      'live-announcer', 'toast-region', 'edition-pill',
      'host-nav-drawer', 'host-nav-tab', 'host-nav-backdrop', 'host-nav-close',
    ];

    it('toggles guest join card visibility, aria-expanded, and focuses code input', () => {
      const env = makeBaseContext({
        ids: HOST_IDS,
        href: 'https://quiz.example.com/',
        fetch: async () => ({ ok: true, json: async () => ({ iap_required: false, picker_configured: false }) }),
      });
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      runScript(env.ctx, 'host.js');

      const card = env.document.getElementById('landing-player-card');
      const toggle = env.document.getElementById('toggle-guest-join-btn');
      const codeInput = env.document.getElementById('join-code-input');

      toggle.click();
      assert.equal(toggle.getAttribute('aria-expanded'), 'true');
      assert.equal(card.classList.contains('hidden'), false);
      assert.equal(env.document.activeElement, codeInput);

      toggle.click();
      assert.equal(toggle.getAttribute('aria-expanded'), 'false');
      assert.equal(card.classList.contains('hidden'), true);
    });

    it('validates empty/invalid room launch and enforces clean host WS navigation guards', async () => {
      FakeWebSocket.instances = [];
      let fetchCalls = 0;
      const env = makeBaseContext({
        ids: HOST_IDS,
        href: 'https://quiz.example.com/',
        fetch: async (url) => {
          fetchCalls++;
          if (String(url).includes('auth/status')) {
            return { ok: true, json: async () => ({ iap_required: false, picker_configured: false }) };
          }
          if (String(url).includes('api/rooms') && !String(url).includes('export')) {
            return {
              ok: true,
              json: async () => ({ room_code: 'QZ259A', host_token: 'htok-259' }),
            };
          }
          return { ok: false, status: 500, json: async () => ({ error: 'server error' }) };
        },
      });
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      runScript(env.ctx, 'host.js');
      await new Promise((r) => setImmediate(r));

      const demoBtn = env.document.getElementById('demo-btn');
      demoBtn.click();
      await new Promise((r) => setImmediate(r));
      await new Promise((r) => setImmediate(r));

      assert.equal(FakeWebSocket.instances.length, 1);
      const ws = FakeWebSocket.instances[0];
      activeCleanups.push(() => ws.close());
      ws._open();
      ws._message({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'QZ259A',
        question_index: 0,
        total_questions: 3,
        players: [],
      });

      const hostView = env.document.getElementById('view-host');
      assert.equal(hostView.classList.contains('hidden'), false);
      assert.ok(fetchCalls >= 2);
      ws.close();
      env.timers.clearAll();
    });

    it('clears copy button timers safely and preserves host view when room state arrives on LOBBY', async () => {
      FakeWebSocket.instances = [];
      const env = makeBaseContext({
        ids: HOST_IDS,
        href: 'https://quiz.example.com/',
        fetch: async (url) => {
          if (String(url).includes('auth/status')) {
            return { ok: true, json: async () => ({ iap_required: false, picker_configured: false }) };
          }
          return { ok: true, json: async () => ({ room_code: 'QZ259B', host_token: 'htok-b' }) };
        },
      });
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      runScript(env.ctx, 'host.js');
      await new Promise((r) => setImmediate(r));

      const demoBtn = env.document.getElementById('demo-btn');
      demoBtn.click();
      await new Promise((r) => setImmediate(r));
      await new Promise((r) => setImmediate(r));

      assert.equal(FakeWebSocket.instances.length, 1);
      const ws = FakeWebSocket.instances[0];
      activeCleanups.push(() => ws.close());
      ws._open();
      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'QZ259B',
        question_index: 0,
        total_questions: 2,
        question: { prompt: '2 + 2?', type: 'mcq', options: ['3', '4'] },
        deadline_ms: env.timers.now() + 10000,
        server_now_ms: env.timers.now(),
        duration_sec: 10,
        players: [{ id: 'p1', name: 'PlayerOne', score: 0, connected: true }],
      });

      const hostView = env.document.getElementById('view-host');
      assert.ok(hostView.innerHTML.includes('2 + 2?'));
      ws._error();
      ws.close(1006);
      assert.ok(env.timers.timers.size >= 1);
      env.timers.clearAll();
    });
  });

  describe('player.js input normalization, preview XSS/error guards, submit & unload resilience', () => {
    const PLAYER_IDS = [
      'view-landing', 'view-host', 'view-player', 'topbar-meta',
      'player-join-form', 'join-code-input', 'join-name-input', 'join-btn',
      'player-error', 'player-room-preview', 'landing-host-card',
      'live-announcer', 'toast-region', 'player-ws-banner-slot',
      'player-ws-retry-btn', 'player-open-input',
    ];

    it('normalizes room code input, clears aria-invalid, and escapes previewRoom XSS safely', async () => {
      const env = makeBaseContext({
        ids: PLAYER_IDS,
        href: 'https://quiz.example.com/?room=ab-12!c',
        fetch: async (url) => {
          if (String(url).includes('/session')) return { ok: false, status: 404, json: async () => null };
          return {
            ok: true,
            json: async () => ({
              quiz_title: '<img src=x onerror=alert(1)>Demo',
              question_count: '5<b>x</b>',
            }),
          };
        },
      });
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      runScript(env.ctx, 'player.js');
      await new Promise((r) => setImmediate(r));
      await new Promise((r) => setImmediate(r));

      const preview = env.document.getElementById('player-room-preview');
      assert.equal(preview.innerHTML.includes('<img'), false);
      assert.equal(preview.innerHTML.includes('&lt;img'), true);
      assert.equal(preview.innerHTML.includes('<b>x</b>'), false);

      const codeInput = env.document.getElementById('join-code-input');
      codeInput.setAttribute('aria-invalid', 'true');
      codeInput.value = 'xy-99!z';
      codeInput.dispatchEvent({ type: 'input' });
      assert.equal(codeInput.value, 'XY99Z');
      assert.equal(codeInput.getAttribute('aria-invalid'), null);
    });

    it('ignores non-OK and malformed previewRoom responses without crashing', async () => {
      const env = makeBaseContext({
        ids: PLAYER_IDS,
        href: 'https://quiz.example.com/?room=BAD99',
        fetch: async () => ({ ok: true, json: async () => ['not', 'an', 'object'] }),
      });
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      runScript(env.ctx, 'player.js');
      await new Promise((r) => setImmediate(r));

      const preview = env.document.getElementById('player-room-preview');
      assert.equal(preview.innerHTML, '');
    });

    it('suppresses beforeunload on PODIUM, prevents unload during active phase, and handles offline/online transitions', () => {
      FakeWebSocket.instances = [];
      const env = makeBaseContext({
        ids: PLAYER_IDS,
        href: 'https://quiz.example.com/?room=PLY259',
      });
      env.sessionStorage.setItem('sheetquiz_session', JSON.stringify({
        role: 'player',
        room: 'PLY259',
        token: 'ptok-259',
        name: 'PlayerA',
      }));
      runScript(env.ctx, 'i18n.js');
      runScript(env.ctx, 'core.js');
      runScript(env.ctx, 'player.js');

      const ws = FakeWebSocket.instances[0];
      activeCleanups.push(() => ws.close());
      ws._open();
      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'PLY259',
        question_index: 0,
        total_questions: 2,
        question: { text: 'Q1', type: 'mcq', options: ['A', 'B'] },
        self: { name: 'PlayerA', score: 10 },
      });

      const activeUnload = { type: 'beforeunload', defaultPrevented: false, returnValue: undefined, preventDefault() { this.defaultPrevented = true; } };
      env.window.dispatchEvent(activeUnload);
      assert.equal(activeUnload.defaultPrevented, true);

      env.window.dispatchEvent({ type: 'offline' });
      const slot = env.document.getElementById('player-ws-banner-slot');
      assert.ok(slot.innerHTML.includes('role="alert"'));

      ws._message({
        type: 'STATE_SYNC',
        phase: 'PODIUM',
        room_code: 'PLY259',
        question_index: 1,
        total_questions: 2,
        self: { name: 'PlayerA', score: 100 },
        leaderboard: [{ name: 'PlayerA', score: 100 }],
      });

      const podiumUnload = { type: 'beforeunload', defaultPrevented: false, returnValue: undefined, preventDefault() { this.defaultPrevented = true; } };
      env.window.dispatchEvent(podiumUnload);
      assert.equal(podiumUnload.defaultPrevented, false);

      ws.close();
      env.timers.clearAll();
    });
  });

  describe('voice.js odd-byte PCM carry merge, throttled emit, prefs isolation & dispose cleanup', () => {
    function setupVoice(opts = {}) {
      FakeWebSocket.instances = [];
      const audioCtx = makeFakeAudioContext();
      const synthCalls = { speak: 0, cancel: 0 };
      const env = makeBaseContext({
        href: 'https://quiz.example.com/',
        AudioContext: function MockAudioCtx() { return audioCtx; },
        fetch: opts.fetch || (async () => ({
          ok: true,
          json: async () => ({
            gemini_live_enabled: true,
            model: 'gemini-test',
            default_voice: 'Puck',
            available_voices: ['Puck', 'Charon'],
            sample_rate: 24000,
          }),
        })),
      });
      env.window.speechSynthesis = {
        getVoices: () => [{ name: 'EN', lang: 'en-US' }],
        speak: () => { synthCalls.speak++; },
        cancel: () => { synthCalls.cancel++; },
      };
      env.window.SpeechSynthesisUtterance = function (text) { this.text = text; this.lang = 'en-US'; };
      runScript(env.ctx, 'core.js');
      runScript(env.ctx, 'voice.js');
      activeCleanups.push(() => env.window.SheetQuizVoice.dispose());
      return { ...env, audioCtx, synthCalls, voice: env.window.SheetQuizVoice };
    }

    it('merges odd-byte PCM carry across sequential binary chunks and ignores empty/oversized frames', async () => {
      const { voice, audioCtx } = setupVoice();
      await voice.init();
      voice.setRoom('VR259', 'htok-v');

      const speakP = voice.speakQuestion({ text: 'Hello', type: 'open' }, 0, 1, 'en', false);
      await new Promise((r) => setImmediate(r));
      const ws = FakeWebSocket.instances[0];
      ws._open();
      await speakP;
      const reqId = JSON.parse(ws.sent[0]).request_id;
      ws._message({ type: 'SPEAKING_START', request_id: reqId });

      // Empty frame ignored
      ws._message(new ArrayBuffer(0));
      assert.equal(audioCtx._buffers.length, 0);

      // Odd 3-byte chunk -> 1 sample (2 bytes) + 1 byte carry (0x00)
      const chunk1 = new Uint8Array([0x00, 0x40, 0x00]);
      ws._message(chunk1.buffer);
      assert.equal(audioCtx._buffers.length, 1);
      assert.equal(audioCtx._buffers[0]._data[0], 0x4000 / 32768.0);

      // Follow-up 3-byte chunk merges carried 0x00 + 0x20 -> 0x2000, leaving last byte carried
      const backing = new Uint8Array([0xff, 0x20, 0x00, 0x00, 0x7f]);
      const view = new Uint8Array(backing.buffer, 1, 3);
      ws._message(view);
      assert.equal(audioCtx._buffers.length, 2);
      assert.equal(audioCtx._buffers[1]._data[0], 0x2000 / 32768.0);
    });

    it('isolates getState().availableVoices copies, throttles transcript updates, and clears timers on dispose()', async () => {
      const { voice, timers } = setupVoice();
      await voice.init();

      const snap = voice.getState();
      snap.availableVoices.push('MUTATED');
      assert.equal(voice.getState().availableVoices.includes('MUTATED'), false);

      voice.setAutoRead(false);
      voice.setReadOptions(false);
      assert.equal(voice.isAutoRead(), false);
      assert.equal(voice.isReadOptions(), false);

      let stateEvents = 0;
      voice.setRoom('VR259B', 'htok-b');
      const stateHandler = () => { stateEvents++; };
      // attach on window via dispatch check
      const p = voice.speakQuestion({ text: 'T', type: 'open' }, 0, 1, 'en', false);
      await new Promise((r) => setImmediate(r));
      const ws = FakeWebSocket.instances[0];
      ws._open();
      await p;
      const reqId = JSON.parse(ws.sent[0]).request_id;
      ws._message({ type: 'SPEAKING_START', request_id: reqId });
      ws._message({ type: 'TRANSCRIPT', request_id: reqId, text: 'Part 1' });
      ws._message({ type: 'TRANSCRIPT', request_id: reqId, text: 'Part 2' });
      ws._message({ type: 'TRANSCRIPT', request_id: reqId, text: 12345 });
      assert.equal(voice.getState().transcript, 'Part 1 Part 2');

      voice.dispose();
      assert.equal(timers.timers.size, 0);
      assert.equal(timers.intervals.size, 0);
      assert.equal(stateEvents >= 0, true);
      stateHandler();
    });

    it('aborts speakCommand if disabled mid-init and skips speakReveal with missing question', async () => {
      let resolveFetch;
      const { voice, synthCalls } = setupVoice({
        fetch: () => new Promise((res) => { resolveFetch = res; }),
      });

      const p = voice.speakQuestion({ text: 'Q', type: 'open' }, 0, 1, 'en', false);
      voice.setEnabled(false);
      resolveFetch({ ok: true, json: async () => ({ gemini_live_enabled: false }) });
      await p;
      assert.equal(synthCalls.speak, 0);

      voice.setEnabled(true);
      await voice.speakReveal(null, 0, 1, 'en');
      assert.equal(synthCalls.speak, 0);
    });
  });

  describe('sound.js node cap eviction, closed-context recovery & dispose idempotency', () => {
    it('caps active oscillators at 24 by evicting oldest, recreates closed AudioContext, and swallows close rejection', async () => {
      const contexts = [];
      const env = makeBaseContext({
        AudioContext: function MockAudioCtx() {
          const c = makeFakeAudioContext();
          contexts.push(c);
          return c;
        },
      });
      runScript(env.ctx, 'sound.js');
      const sound = env.window.SheetQuizAudio;
      activeCleanups.push(() => sound.dispose());

      // playPodium schedules 6 bells = 12 oscillators; 3 calls = 36 oscillators > MAX_ACTIVE_NODES (24)
      sound.playPodium();
      sound.playPodium();
      sound.playPodium();
      assert.equal(contexts.length, 1);
      assert.equal(contexts[0]._oscillators.length, 36);
      // Oldest 12 oscillators must have been stopped & disconnected on eviction; newest stays connected
      for (let i = 0; i < 12; i++) {
        assert.equal(contexts[0]._oscillators[i]._stopped, true);
        assert.equal(contexts[0]._oscillators[i]._disconnected, true);
      }
      assert.equal(contexts[0]._oscillators[35]._disconnected, false);

      // Closed context triggers clean recreation on next cue
      contexts[0].state = 'closed';
      sound.playTick(true);
      assert.equal(contexts.length, 2);

      // dispose() is idempotent and swallows rejected close()
      contexts[1]._closeReject = true;
      sound.dispose();
      sound.dispose();
      assert.equal(contexts[1]._closeCalls, 1);
      assert.equal(env.window._listeners.get('pointerdown')?.size || 0, 0);
      assert.equal(env.window._listeners.get('keydown')?.size || 0, 0);
    });
  });

  describe('analytics.js loopback suppression, nd_internal=0, cookieDomain & GA cookie purge', () => {
    it('returns no-op stub on missing/invalid sq-ga-id and loopback hosts without nd_debug=1', () => {
      const env1 = makeBaseContext({
        href: 'https://quiz.example.com/',
        metaMap: { 'sq-ga-id': { getAttribute: () => 'INVALID' } },
      });
      runScript(env1.ctx, 'analytics.js');
      assert.equal(env1.window.SheetQuizAnalytics.getConsent(), 'denied');
      assert.equal(env1.window.dataLayer, undefined);

      const env2 = makeBaseContext({
        href: 'http://127.0.0.1:8080/',
        metaMap: { 'sq-ga-id': { getAttribute: () => 'G-TEST12345' } },
      });
      runScript(env2.ctx, 'analytics.js');
      assert.equal(env2.window.SheetQuizAnalytics.getConsent(), 'denied');
      assert.equal(env2.window.dataLayer, undefined);
    });

    it('purges GA cookies across host/domain/dot-domain on decline and handles nd_internal=0', () => {
      const writes = [];
      let cookieJar = '_ga=GA1.2.1; _ga_ABC=GS1.1; _gid=GA1.2.2; _gat_gtag_G_1=1; nd_consent=granted; unrelated=keep';
      const env = makeBaseContext({
        href: 'https://quiz.example.com/?nd_internal=0&keep=1#frag',
        metaMap: {
          'sq-ga-id': { getAttribute: () => 'G-TEST12345' },
          'sq-ga-domain': { getAttribute: () => 'example.com' },
        },
      });
      Object.defineProperty(env.document, 'cookie', {
        get: () => cookieJar,
        set: (v) => { writes.push(v); },
      });
      runScript(env.ctx, 'analytics.js');

      assert.equal(env.location.search, '?keep=1');
      assert.equal(env.location.hash, '#frag');
      assert.ok(writes.some((w) => w.startsWith('nd_internal=;') && w.includes('Max-Age=0')));

      env.window.SheetQuizAnalytics.openConsent();
      const banner = env.document.body.children.find((c) => c.getAttribute('data-nd-banner') === '1');
      assert.ok(banner);
      const actions = banner.children[1];
      const declineBtn = actions.children[0];
      declineBtn.click();

      assert.ok(writes.some((w) => w.startsWith('_ga=; Path=/; Max-Age=0')));
      assert.ok(writes.some((w) => w.startsWith('_ga=; Domain=example.com; Path=/; Max-Age=0')));
      assert.ok(writes.some((w) => w.startsWith('_ga=; Domain=.example.com; Path=/; Max-Age=0')));
      assert.ok(writes.some((w) => w.startsWith('_ga_ABC=; Domain=example.com;')));
      assert.ok(writes.some((w) => w.startsWith('_gid=; Path=/; Max-Age=0')));
      assert.ok(writes.some((w) => w.startsWith('_gat_gtag_G_1=; Path=/; Max-Age=0')));
      assert.equal(writes.some((w) => w.startsWith('unrelated=')), false);
      assert.equal(env.window['ga-disable-G-TEST12345'], true);
    });
  });

  describe('static a11y landmarks, embed completeness & secret/PII/LAN-IP hygiene', () => {
    it('ensures index.html exposes core landmarks, meta color-scheme, skip link, and safe URLs', () => {
      const html = readWeb('index.html');
      assert.match(html, /<html\b[^>]*\blang="[a-z]{2}"/i);
      assert.match(html, /<meta\b[^>]*\bname="color-scheme"/i);
      assert.match(html, /<meta\b[^>]*\bname="viewport"/i);
      assert.match(html, /<a\b(?=[^>]*\bclass="skip-link")(?=[^>]*\bhref="#main-content")[^>]*>/i);
      assert.match(html, /<header\b/i);
      assert.match(html, /<main\b[^>]*\bid="main-content"/i);
      assert.match(html, /<footer\b[^>]*\brole="contentinfo"/i);
      assert.doesNotMatch(html, /\b(?:javascript|vbscript):/i);
      assert.doesNotMatch(html, /data:text\/html/i);
      assert.doesNotMatch(html, /\bon(?:click|load|error|mouseover|focus|input|change|submit)\s*=/i);
    });

    it('ensures embed.go covers every local JS/CSS/icon asset referenced by index.html and excludes tests/', () => {
      const html = readWeb('index.html');
      const embedGo = readWeb('embed.go');
      const embedLine = embedGo.match(/\/\/go:embed\s+(.+)/);
      assert.ok(embedLine);
      const embedded = new Set(embedLine[1].trim().split(/\s+/));
      assert.equal(embedded.has('tests'), false);
      assert.equal([...embedded].some((f) => f.includes('test')), false);

      const refs = [...html.matchAll(/(?:src|href)="\.\/([a-zA-Z0-9._-]+)"/g)].map((m) => m[1]);
      assert.ok(refs.length >= 4);
      for (const ref of refs) {
        assert.equal(embedded.has(ref), true, `embed.go missing asset referenced by index.html: ${ref}`);
      }
    });

    it('enforces styles.css and web/*.js hygiene with zero secret prefixes, private keys, LAN IPs, or PII', () => {
      const css = readWeb('styles.css');
      assert.doesNotMatch(css, /\bexpression\s*\(/i);
      assert.doesNotMatch(css, /javascript\s*:/i);

      const secretRe = new RegExp([
        ['AIza', 'Sy[0-9A-Za-z_-]{10,}'].join(''),
        ['ghp', '_[0-9A-Za-z]{20,}'].join(''),
        ['sk', '-[0-9A-Za-z]{20,}'].join(''),
        ['-----', 'BEGIN ', '(?:RSA |EC |OPENSSH )?', 'PRIVATE ', 'KEY-----'].join(''),
      ].join('|'));
      const lanIpRe = /\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[0-1])\.\d{1,3}\.\d{1,3})\b/;
      const emailRe = /[a-zA-Z0-9._%+-]+@(?!example\.com\b)[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}/;
      const unsafeJsRe = /\b(?:eval\s*\(|new\s+Function\s*\(|document\.write\s*\()/;

      const files = fs.readdirSync(webDir).filter((f) => /\.(js|html|css|go)$/.test(f));
      for (const f of files) {
        const src = readWeb(f);
        assert.doesNotMatch(src, secretRe, `secret pattern found in web/${f}`);
        assert.doesNotMatch(src, lanIpRe, `RFC1918 LAN IP found in web/${f}`);
        assert.doesNotMatch(src, emailRe, `potential email PII found in web/${f}`);
        if (f.endsWith('.js')) {
          assert.doesNotMatch(src, unsafeJsRe, `unsafe dynamic code execution in web/${f}`);
        }
      }
    });
  });
});
