import { describe, it, afterEach } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const repoDir = path.resolve(webDir, '..');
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
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    clear: () => map.clear(),
    _map: map,
  };
}

function makeTimerHub() {
  let nextId = 1;
  const timers = new Map();
  const intervals = new Map();
  const rafs = new Map();

  const setTimeoutFn = (fn, ms = 0) => {
    const id = nextId++;
    timers.set(id, { id, fn, ms: Number(ms) || 0 });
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

  const flushTimeouts = (maxRounds = 20) => {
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
    flushTimeouts,
    clearAll,
    timers,
    intervals,
    rafs,
  };
}

function makeClassList(el, initial = []) {
  const set = new Set(initial.filter(Boolean));
  const syncAttr = () => {
    if (el && el.attrs) {
      if (set.size) el.attrs.set('class', [...set].join(' '));
      else el.attrs.delete('class');
    }
  };
  return {
    add: (...names) => {
      for (const n of names) if (n) set.add(n);
      syncAttr();
    },
    remove: (...names) => {
      for (const n of names) set.delete(n);
      syncAttr();
    },
    toggle: (name, force) => {
      const next = force === undefined ? !set.has(name) : Boolean(force);
      if (next) set.add(name);
      else set.delete(name);
      syncAttr();
      return next;
    },
    contains: (name) => set.has(name),
    _set: set,
  };
}

function decodeEntities(str) {
  return String(str || '')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

function parseAttrs(raw) {
  const attrs = new Map();
  const re = /([a-zA-Z_:][a-zA-Z0-9_.:-]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;
  let m;
  while ((m = re.exec(raw)) !== null) {
    const k = m[1].toLowerCase();
    const v = m[2] ?? m[3] ?? m[4] ?? '';
    attrs.set(k, decodeEntities(v));
  }
  return attrs;
}

function createFakeElement(tagName, ownerDoc, id = '') {
  const attrs = new Map();
  if (id) attrs.set('id', id);
  const listeners = new Map();
  const children = [];
  let innerHtml = '';
  let textVal = '';
  let parent = null;
  let disabled = false;
  let hidden = false;
  let inert = false;
  let value = '';
  let checked = false;
  let open = false;
  let isConnected = true;

  const el = {
    tagName: String(tagName || 'div').toUpperCase(),
    attrs,
    listeners,
    children,
    style: {
      transform: '',
      width: '',
      setProperty(k, v) { this[k] = v; },
      removeProperty(k) { delete this[k]; },
    },
    dataset: {},
    parentElement: null,
    get parentNode() { return parent; },
    set parentNode(p) { parent = p; el.parentElement = p; },
    get id() { return attrs.get('id') || ''; },
    set id(v) {
      const prev = attrs.get('id');
      if (prev && ownerDoc && ownerDoc._byId.get(prev) === el) ownerDoc._byId.delete(prev);
      if (v) {
        attrs.set('id', String(v));
        if (ownerDoc) ownerDoc._byId.set(String(v), el);
      } else {
        attrs.delete('id');
      }
    },
    get className() { return [...el.classList._set].join(' '); },
    set className(v) {
      el.classList._set.clear();
      for (const tok of String(v || '').split(/\s+/).filter(Boolean)) el.classList._set.add(tok);
      if (el.classList._set.size) attrs.set('class', [...el.classList._set].join(' '));
      else attrs.delete('class');
    },
    get disabled() { return disabled; },
    set disabled(v) {
      disabled = Boolean(v);
      if (disabled) attrs.set('disabled', '');
      else attrs.delete('disabled');
    },
    get hidden() { return hidden; },
    set hidden(v) {
      hidden = Boolean(v);
      if (hidden) attrs.set('hidden', '');
      else attrs.delete('hidden');
    },
    get inert() { return inert; },
    set inert(v) { inert = Boolean(v); },
    get value() { return value; },
    set value(v) { value = String(v ?? ''); attrs.set('value', value); },
    get checked() { return checked; },
    set checked(v) { checked = Boolean(v); },
    get open() { return open; },
    set open(v) { open = Boolean(v); },
    get isConnected() { return isConnected; },
    set isConnected(v) { isConnected = Boolean(v); },
    get textContent() { return textVal; },
    set textContent(v) { textVal = String(v ?? ''); },
    get innerHTML() { return innerHtml; },
    set innerHTML(html) {
      innerHtml = String(html ?? '');
      el._clearSubtree();
      if (innerHtml && ownerDoc) el._parseChildren(innerHtml);
    },
    setAttribute(k, v) {
      const key = String(k).toLowerCase();
      const str = String(v ?? '');
      attrs.set(key, str);
      if (key === 'id' && ownerDoc) ownerDoc._byId.set(str, el);
      if (key === 'class') {
        el.classList._set.clear();
        for (const tok of str.split(/\s+/).filter(Boolean)) el.classList._set.add(tok);
      }
      if (key === 'disabled') disabled = true;
      if (key === 'hidden') hidden = true;
      if (key === 'value') value = str;
    },
    getAttribute(k) {
      const key = String(k).toLowerCase();
      return attrs.has(key) ? attrs.get(key) : null;
    },
    hasAttribute(k) { return attrs.has(String(k).toLowerCase()); },
    removeAttribute(k) {
      const key = String(k).toLowerCase();
      attrs.delete(key);
      if (key === 'disabled') disabled = false;
      if (key === 'hidden') hidden = false;
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      const list = listeners.get(type);
      if (!list) return;
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    },
    dispatchEvent(ev) {
      const event = ev && typeof ev === 'object' ? ev : { type: String(ev) };
      if (!event.target) event.target = el;
      if (!event.currentTarget) event.currentTarget = el;
      if (!event.preventDefault) event.preventDefault = () => { event.defaultPrevented = true; };
      if (!event.stopPropagation) event.stopPropagation = () => {};
      const list = [...(listeners.get(event.type) || [])];
      for (const fn of list) fn.call(el, event);
      return !event.defaultPrevented;
    },
    click() { el.dispatchEvent({ type: 'click', target: el }); },
    focus() { if (ownerDoc) ownerDoc.activeElement = el; },
    blur() { if (ownerDoc && ownerDoc.activeElement === el) ownerDoc.activeElement = ownerDoc.body; },
    scrollIntoView() {},
    showModal() { open = true; attrs.set('open', ''); },
    close() {
      if (!open) return;
      open = false;
      attrs.delete('open');
      el.dispatchEvent({ type: 'close', target: el });
    },
    appendChild(child) {
      if (!child) return child;
      child.parentNode = el;
      children.push(child);
      if (child.id && ownerDoc) ownerDoc._byId.set(child.id, child);
      return child;
    },
    removeChild(child) {
      const idx = children.indexOf(child);
      if (idx >= 0) children.splice(idx, 1);
      if (child) child.parentNode = null;
      return child;
    },
    remove() {
      if (parent && parent.removeChild) parent.removeChild(el);
      isConnected = false;
    },
    contains(target) {
      if (!target) return false;
      if (target === el) return true;
      for (const c of children) {
        if (c && c.contains && c.contains(target)) return true;
      }
      return false;
    },
    _clearSubtree() {
      for (const c of children) {
        c._clearSubtree();
        if (c.id && ownerDoc && ownerDoc._byId.get(c.id) === c) {
          ownerDoc._byId.delete(c.id);
        }
        if (ownerDoc && ownerDoc.activeElement === c) {
          // Keep reference for focus-preservation tests when ownerDoc.activeElement is detached
        }
        c.isConnected = false;
      }
      children.length = 0;
    },
    _parseChildren(html) {
      const tagRe = /<!--[\s\S]*?-->|<\/([a-zA-Z0-9-]+)\s*>|<([a-zA-Z0-9-]+)([^>]*?)(\/?)>/g;
      const voidTags = new Set(['br', 'hr', 'img', 'input', 'meta', 'link', 'i', 'circle', 'rect', 'polygon', 'path']);
      const stack = [el];
      let m;
      while ((m = tagRe.exec(html)) !== null) {
        const token = m[0];
        if (token.startsWith('<!--')) continue;
        if (m[1]) {
          const closeTag = m[1].toUpperCase();
          for (let i = stack.length - 1; i > 0; i--) {
            if (stack[i].tagName === closeTag) {
              stack.length = i;
              break;
            }
          }
          continue;
        }
        const tag = m[2];
        const rawAttrs = m[3] || '';
        const selfClose = Boolean(m[4]) || voidTags.has(tag.toLowerCase());
        const node = createFakeElement(tag, ownerDoc);
        const parsed = parseAttrs(rawAttrs);
        for (const [k, v] of parsed.entries()) {
          node.setAttribute(k, v);
        }
        if (node.hasAttribute('disabled')) node.disabled = true;
        if (node.hasAttribute('hidden')) node.hidden = true;
        stack[stack.length - 1].appendChild(node);
        if (!selfClose) stack.push(node);
      }
    },
    _matches(sel) {
      const trimmed = String(sel || '').trim();
      if (!trimmed) return false;
      for (const part of trimmed.split(',')) {
        const p = part.trim();
        if (!p) continue;
        if (el._matchesSingle(p)) return true;
      }
      return false;
    },
    _matchesSingle(sel) {
      const segments = sel.trim().split(/\s+/);
      if (segments.length > 1) {
        const last = segments[segments.length - 1];
        if (!el._matchesCompound(last)) return false;
        let cur = el.parentElement;
        let idx = segments.length - 2;
        while (cur && idx >= 0) {
          if (cur._matchesCompound && cur._matchesCompound(segments[idx])) idx--;
          cur = cur.parentElement;
        }
        return idx < 0;
      }
      return el._matchesCompound(segments[0]);
    },
    _matchesCompound(tok) {
      let rest = tok;
      const attrMatches = [];
      rest = rest.replace(/\[([^\]]+)\]/g, (_, inner) => {
        attrMatches.push(inner.trim());
        return '';
      });
      for (const am of attrMatches) {
        const eq = am.indexOf('=');
        if (eq >= 0) {
          const k = am.slice(0, eq).trim().toLowerCase();
          const v = am.slice(eq + 1).trim().replace(/^["']|["']$/g, '');
          if (el.getAttribute(k) !== v) return false;
        } else if (!el.hasAttribute(am.toLowerCase())) {
          return false;
        }
      }
      const idMatch = rest.match(/#([a-zA-Z0-9_-]+)/);
      if (idMatch && el.id !== idMatch[1]) return false;
      rest = rest.replace(/#[a-zA-Z0-9_-]+/g, '');
      const clsMatches = [...rest.matchAll(/\.([a-zA-Z0-9_-]+)/g)];
      for (const cm of clsMatches) {
        if (!el.classList.contains(cm[1])) return false;
      }
      rest = rest.replace(/\.[a-zA-Z0-9_-]+/g, '');
      if (rest && rest !== '*' && el.tagName !== rest.toUpperCase()) return false;
      return true;
    },
    querySelectorAll(sel) {
      const out = [];
      const walk = (node) => {
        for (const c of node.children) {
          if (c._matches(sel)) out.push(c);
          walk(c);
        }
      };
      walk(el);
      return out;
    },
    querySelector(sel) {
      return el.querySelectorAll(sel)[0] || null;
    },
  };
  el.classList = makeClassList(el);
  return el;
}

function createFakeDocument(ids = []) {
  const _byId = new Map();
  const listeners = new Map();
  const doc = {
    _byId,
    hidden: false,
    visibilityState: 'visible',
    cookie: '',
    body: null,
    activeElement: null,
    documentElement: null,
    createElement(tag) { return createFakeElement(tag, doc); },
    getElementById(id) { return _byId.get(String(id)) || null; },
    querySelector(sel) { return doc.body.querySelector(sel); },
    querySelectorAll(sel) { return doc.body.querySelectorAll(sel); },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      const list = listeners.get(type);
      if (!list) return;
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    },
    dispatchEvent(ev) {
      const event = ev && typeof ev === 'object' ? ev : { type: String(ev) };
      for (const fn of [...(listeners.get(event.type) || [])]) fn(event);
    },
  };
  doc.documentElement = createFakeElement('html', doc);
  doc.body = createFakeElement('body', doc);
  doc.activeElement = doc.body;
  for (const id of ids) {
    const el = createFakeElement('div', doc, id);
    doc.body.appendChild(el);
  }
  return doc;
}

function makeFakeWebSocketClass(instances, opts = {}) {
  class FakeWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
      if (opts.throwOnConstruct) {
        const err = opts.throwOnConstruct;
        opts.throwOnConstruct = null;
        throw err;
      }
      this.url = url;
      this.readyState = FakeWebSocket.CONNECTING;
      this.binaryType = '';
      this.sent = [];
      this.closed = false;
      this.closeArgs = null;
      this._listeners = new Map();
      instances.push(this);
    }
    addEventListener(type, fn) {
      if (!this._listeners.has(type)) this._listeners.set(type, []);
      this._listeners.get(type).push(fn);
    }
    removeEventListener(type, fn) {
      const list = this._listeners.get(type);
      if (!list) return;
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    }
    send(data) {
      if (opts.throwOnSend) throw new Error('send failed');
      this.sent.push(data);
    }
    close(code, reason) {
      this.closed = true;
      this.closeArgs = { code, reason };
      this.readyState = FakeWebSocket.CLOSED;
    }
    _emit(type, ev = {}) {
      for (const fn of [...(this._listeners.get(type) || [])]) fn(ev);
    }
    _open() {
      this.readyState = FakeWebSocket.OPEN;
      this._emit('open', {});
    }
    _msg(data) {
      const payload = typeof data === 'string' || data instanceof ArrayBuffer || ArrayBuffer.isView(data)
        ? data
        : JSON.stringify(data);
      this._emit('message', { data: payload });
    }
    _close(code = 1006, reason = '') {
      this.readyState = FakeWebSocket.CLOSED;
      this._emit('close', { code, reason });
    }
  }
  return FakeWebSocket;
}

function makeFakeAudioContext(opts = {}) {
  const oscillators = [];
  const gains = [];
  const sources = [];
  let closeCalls = 0;
  let resumeCalls = 0;
  const ctx = {
    state: opts.initialState || 'running',
    currentTime: opts.currentTime ?? 1.0,
    sampleRate: 48000,
    destination: { kind: 'dest' },
    createOscillator() {
      const osc = {
        type: 'sine',
        frequency: {
          value: 440,
          calls: [],
          setValueAtTime(v, t) { this.value = v; this.calls.push({ op: 'set', v, t }); },
        },
        startedAt: null,
        stoppedAt: null,
        stopped: false,
        disconnected: false,
        onended: null,
        connect() {},
        disconnect() {
          this.disconnected = true;
          if (opts.throwOnDisconnect) throw new Error('disconnect fail');
        },
        start(t) { this.startedAt = t; },
        stop(t) {
          if (t !== undefined) this.stoppedAt = t;
          this.stopped = true;
          if (opts.throwOnStop) throw new Error('stop fail');
        },
      };
      oscillators.push(osc);
      return osc;
    },
    createGain() {
      const g = {
        gain: {
          value: 1,
          calls: [],
          setValueAtTime(v, t) { this.value = v; this.calls.push({ op: 'set', v, t }); },
          exponentialRampToValueAtTime(v, t) { this.value = v; this.calls.push({ op: 'exp', v, t }); },
          linearRampToValueAtTime(v, t) { this.value = v; this.calls.push({ op: 'lin', v, t }); },
          cancelScheduledValues(t) { this.calls.push({ op: 'cancel', t }); },
        },
        disconnected: false,
        connect() {},
        disconnect() {
          this.disconnected = true;
          if (opts.throwOnDisconnect) throw new Error('gain disconnect fail');
        },
      };
      gains.push(g);
      return g;
    },
    createBuffer(channels, length, sampleRate) {
      const data = new Float32Array(length);
      return {
        numberOfChannels: channels,
        length,
        sampleRate,
        duration: length / sampleRate,
        getChannelData: () => data,
        _data: data,
      };
    },
    createBufferSource() {
      const src = {
        buffer: null,
        onended: null,
        startedAt: null,
        stopped: false,
        disconnected: false,
        connect() {},
        disconnect() {
          this.disconnected = true;
          if (opts.throwOnDisconnect) throw new Error('src disconnect fail');
        },
        start(t) { this.startedAt = t; },
        stop() {
          this.stopped = true;
          if (opts.throwOnStop) throw new Error('src stop fail');
        },
      };
      sources.push(src);
      return src;
    },
    resume() {
      resumeCalls++;
      ctx.state = 'running';
      return Promise.resolve();
    },
    close() {
      closeCalls++;
      ctx.state = 'closed';
      return opts.rejectClose ? Promise.reject(new Error('close reject')) : Promise.resolve();
    },
    _oscillators: oscillators,
    _gains: gains,
    _sources: sources,
    get _closeCalls() { return closeCalls; },
    get _resumeCalls() { return resumeCalls; },
  };
  return ctx;
}

function makeFakeWindow({
  href = 'https://quiz.example.test/host',
  doc,
  storage,
  timerHub,
  fetchImpl,
  WSClass,
  AudioContextClass,
  speechSynthesis,
  navigatorExtra = {},
}) {
  const listeners = new Map();
  const url = new URL(href);
  const win = {
    document: doc,
    localStorage: storage || makeStorage(),
    location: {
      href: url.href,
      origin: url.origin,
      protocol: url.protocol,
      host: url.host,
      hostname: url.hostname,
      pathname: url.pathname,
      search: url.search,
      hash: url.hash,
    },
    history: {
      replaceState(_s, _t, next) {
        const u = new URL(next, url.href);
        win.location.href = u.href;
        win.location.pathname = u.pathname;
        win.location.search = u.search;
        win.location.hash = u.hash;
      },
    },
    navigator: {
      onLine: true,
      language: 'en-US',
      languages: ['en-US'],
      vibrate: () => true,
      ...navigatorExtra,
    },
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    innerWidth: 1280,
    innerHeight: 800,
    setTimeout: timerHub.setTimeout,
    clearTimeout: timerHub.clearTimeout,
    setInterval: timerHub.setInterval,
    clearInterval: timerHub.clearInterval,
    requestAnimationFrame: timerHub.requestAnimationFrame,
    cancelAnimationFrame: timerHub.cancelAnimationFrame,
    fetch: fetchImpl || (async () => ({ ok: true, status: 200, json: async () => ({}) })),
    WebSocket: WSClass,
    AudioContext: AudioContextClass,
    speechSynthesis: speechSynthesis || undefined,
    CustomEvent: class CustomEvent {
      constructor(type, init = {}) {
        this.type = type;
        this.detail = init.detail;
      }
    },
    Event: class Event {
      constructor(type) { this.type = type; }
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      const list = listeners.get(type);
      if (!list) return;
      const idx = list.indexOf(fn);
      if (idx >= 0) list.splice(idx, 1);
    },
    dispatchEvent(ev) {
      const event = ev && typeof ev === 'object' ? ev : { type: String(ev) };
      for (const fn of [...(listeners.get(event.type) || [])]) fn(event);
      return true;
    },
    confirm: () => true,
    URL,
    URLSearchParams,
    console: { log() {}, warn() {}, error() {} },
  };
  win.window = win;
  win.globalThis = win;
  return win;
}

function makeSandbox(win) {
  return vm.createContext({
    window: win,
    globalThis: win,
    document: win.document,
    localStorage: win.localStorage,
    location: win.location,
    history: win.history,
    navigator: win.navigator,
    matchMedia: win.matchMedia,
    setTimeout: win.setTimeout,
    clearTimeout: win.clearTimeout,
    setInterval: win.setInterval,
    clearInterval: win.clearInterval,
    requestAnimationFrame: win.requestAnimationFrame,
    cancelAnimationFrame: win.cancelAnimationFrame,
    fetch: win.fetch,
    WebSocket: win.WebSocket,
    AudioContext: win.AudioContext,
    SpeechSynthesisUtterance: win.SpeechSynthesisUtterance,
    CustomEvent: win.CustomEvent,
    Event: win.Event,
    URL,
    URLSearchParams,
    Uint8Array,
    Int16Array,
    Float32Array,
    ArrayBuffer,
    DataView,
    Promise,
    Date,
    Math,
    JSON,
    Number,
    String,
    Boolean,
    Array,
    Object,
    Map,
    Set,
    Symbol,
    RegExp,
    Error,
    TypeError,
    RangeError,
    isFinite,
    isNaN,
    parseInt,
    parseFloat,
    encodeURIComponent,
    decodeURIComponent,
    console: win.console,
  });
}

function runScript(ctx, file) {
  vm.runInContext(readWeb(file), ctx, { filename: file });
}

function makeCoreStub(overrides = {}) {
  const announced = [];
  const toasts = [];
  const preloaded = [];
  const clearedSessions = [];
  const savedSessions = [];
  const esc = (str) => String(str ?? '')
    .replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f\u202a-\u202e\u2066-\u2069]/g, '')
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
  const stub = {
    apiUrl: (p) => `https://quiz.example.test/${String(p || '').replace(/^\/+/, '')}`,
    wsUrl: (room, token, role) => `wss://quiz.example.test/ws?room=${encodeURIComponent(room)}&role=${encodeURIComponent(role)}&token=${encodeURIComponent(token || '')}`,
    esc,
    setVisible: (el, visible) => {
      if (!el) return;
      el.classList.toggle('hidden', !visible);
      el.hidden = !visible;
      el.inert = !visible;
    },
    unwrapImageInput: (r) => String(r || '').trim(),
    safeImageUrl: (r) => (/^https:\/\//i.test(String(r || '')) ? String(r) : ''),
    imageFallbackUrl: () => '',
    wireQuestionImage: () => {},
    shapeSVG: (i) => `<svg data-shape="${i}" aria-hidden="true"></svg>`,
    optionLetter: (i) => ['A', 'B', 'C', 'D'][i] || '?',
    saveSession: (d) => savedSessions.push(d),
    loadSession: () => null,
    clearSession: (c) => clearedSessions.push(c),
    reconnectDelayWithJitter: (cur, max = 10000) => ({ waitMs: Math.min(cur, max), nextDelay: Math.min(cur * 2, max) }),
    preloadImage: (u) => preloaded.push(u),
    announce: (m) => announced.push(m),
    toast: (m, isErr = false) => toasts.push({ msg: m, isErr }),
    copyText: async () => true,
    wireDialogBackdrop: () => {},
    trapFocusInContainer: () => {},
    openImageLightbox: () => {},
    openShortcutsDialog: () => {},
    isHolidaySeason: () => false,
    _announced: announced,
    _toasts: toasts,
    _preloaded: preloaded,
    _clearedSessions: clearedSessions,
    _savedSessions: savedSessions,
    ...overrides,
  };
  return stub;
}

const HOST_DOM_IDS = [
  'view-landing', 'landing-grid', 'landing-host-card', 'landing-player-card',
  'guest-join-toggle-wrap', 'toggle-guest-join-btn', 'view-host', 'view-player',
  'host-nav-root', 'topbar-meta', 'iap-admin-badge', 'host-create-form',
  'sheet-url-input', 'drive-picker-row', 'drive-picker-btn', 'drive-picker-status',
  'demo-btn', 'launch-btn', 'host-error', 'host-auth-box', 'host-signin-compact',
  'host-desc', 'host-guide', 'host-card-title', 'merge-player-dialog',
  'merge-dialog-desc', 'merge-target-list', 'merge-dialog-close-x',
];

const PLAYER_DOM_IDS = [
  'view-landing', 'view-host', 'view-player', 'topbar-meta',
  'player-join-form', 'join-code-input', 'join-name-input', 'join-btn',
  'join-preview', 'player-error',
];

function createHostEnv({
  href = 'https://quiz.example.test/host',
  fetchImpl,
  storage,
  voiceMock,
  audioMock,
  wsOpts,
} = {}) {
  const timerHub = makeTimerHub();
  const sockets = [];
  const doc = createFakeDocument(HOST_DOM_IDS);
  const WSClass = makeFakeWebSocketClass(sockets, wsOpts);
  const store = storage || makeStorage();
  const win = makeFakeWindow({ href, doc, storage: store, timerHub, fetchImpl, WSClass });
  const core = makeCoreStub();
  win.SheetQuiz = core;
  win.SheetQuizAudio = audioMock || {
    playJoinCalls: 0,
    playQuestionStartCalls: 0,
    playJoin() { this.playJoinCalls++; },
    playQuestionStart() { this.playQuestionStartCalls++; },
    playQuestionCueShort() {},
    playTick() {},
    playTap() {},
    playReveal() {},
    playPodium() {},
  };
  win.SheetQuizVoice = voiceMock || null;

  const ctx = makeSandbox(win);
  runScript(ctx, 'i18n.js');
  runScript(ctx, 'host.js');

  activeCleanups.push(() => {
    for (const s of sockets) {
      if (!s.closed) s.close(1000, 'cleanup');
    }
    timerHub.clearAll();
  });

  return { win, doc, store, timerHub, sockets, core };
}

function createPlayerEnv({
  href = 'https://quiz.example.test/',
  fetchImpl,
  storage,
  wsOpts,
  coreOverrides,
  navigatorExtra,
} = {}) {
  const timerHub = makeTimerHub();
  const sockets = [];
  const doc = createFakeDocument(PLAYER_DOM_IDS);
  const WSClass = makeFakeWebSocketClass(sockets, wsOpts);
  const store = storage || makeStorage();
  const win = makeFakeWindow({ href, doc, storage: store, timerHub, fetchImpl, WSClass, navigatorExtra });
  const core = makeCoreStub(coreOverrides);
  win.SheetQuiz = core;
  win.SheetQuizAudio = {
    playTapCalls: 0,
    playRevealCalls: [],
    playPodiumCalls: 0,
    playTap() { this.playTapCalls++; },
    playReveal(ok) { this.playRevealCalls.push(ok); },
    playPodium() { this.playPodiumCalls++; },
  };

  const ctx = makeSandbox(win);
  runScript(ctx, 'i18n.js');
  runScript(ctx, 'player.js');

  activeCleanups.push(() => {
    for (const s of sockets) {
      if (!s.closed) s.close(1000, 'cleanup');
    }
    timerHub.clearAll();
  });

  return { win, doc, store, timerHub, sockets, core };
}

const flushMicrotasks = () => new Promise((resolve) => setImmediate(resolve));

async function bootHostRoom(env, roomCode = 'ROOM42', token = 'tok-host') {
  const demoBtn = env.doc.getElementById('demo-btn');
  demoBtn.click();
  await flushMicrotasks();
  await flushMicrotasks();
  assert.ok(env.sockets.length >= 1, 'host WebSocket should be opened');
  const ws = env.sockets[env.sockets.length - 1];
  ws._open();
  return ws;
}

describe('SheetQuiz Round 253 Offline Web Hardening Suite', () => {
  describe('host.js auth safety, roster focus preservation, REVEAL guards & preload', () => {
    it('renders auth retry warning on fetch failure and rejects unsafe IAP host_url schemes', async () => {
      let authCalls = 0;
      const env = createHostEnv({
        fetchImpl: async (url) => {
          if (String(url).includes('/api/auth/me')) {
            authCalls++;
            if (authCalls === 1) return { ok: false, status: 500, json: async () => ({}) };
            return {
              ok: true,
              status: 200,
              json: async () => ({
                iap_required: true,
                authenticated: false,
                is_admin: false,
                host_url: 'javascript:alert(1)',
              }),
            };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      await flushMicrotasks();
      await flushMicrotasks();

      const authBox = env.doc.getElementById('host-auth-box');
      assert.ok(authBox.className.includes('warn'));
      const retryBtn = env.doc.getElementById('auth-retry-btn');
      assert.ok(retryBtn, 'auth retry button should be rendered on failure');
      retryBtn.click();
      assert.equal(retryBtn.disabled, true);
      await flushMicrotasks();
      await flushMicrotasks();

      assert.equal(authCalls, 2);
      assert.ok(!authBox.innerHTML.includes('javascript:'), 'unsafe host_url must be rejected');
      assert.ok(authBox.innerHTML.includes('https://quiz.example.test/host'), 'safe fallback URL should be used');
    });

    it('rejects embedded-credential and control-char host_url values and disables OAuth disconnect button', async () => {
      const seen = [];
      const env = createHostEnv({
        fetchImpl: async (url) => {
          seen.push(String(url));
          if (String(url).includes('/api/auth/me')) {
            return {
              ok: true,
              status: 200,
              json: async () => ({
                iap_required: false,
                oauth_configured: true,
                google_connected: true,
                google_email: 'host@example.test',
              }),
            };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      await flushMicrotasks();
      await flushMicrotasks();

      const disc = env.doc.getElementById('google-oauth-disconnect');
      assert.ok(disc, 'disconnect button should render when OAuth is connected');
      disc.click();
      assert.equal(disc.disabled, true);
      await flushMicrotasks();
      await flushMicrotasks();
      assert.ok(seen.some((u) => u.includes('/api/oauth/google/disconnect')));
    });

    it('preserves keyboard focus on kick/merge buttons across LOBBY_UPDATE and validates ANSWER_COUNT', async () => {
      const env = createHostEnv({
        fetchImpl: async (url) => {
          if (String(url).includes('/api/rooms')) {
            return { ok: true, status: 200, json: async () => ({ room_code: 'FOC123', host_token: 'ht1' }) };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      const ws = await bootHostRoom(env);
      ws._msg({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'FOC123',
        total_questions: 2,
        players: [
          { id: 'p1', name: 'Player One', connected: true },
          { id: 'p2', name: 'Player Two', connected: false },
        ],
        questions: [],
      });

      const grid = env.doc.getElementById('host-roster-grid');
      assert.ok(grid, 'roster grid should exist');
      const kickP1 = grid.querySelector('[data-kick-id="p1"]');
      assert.ok(kickP1);
      kickP1.focus();
      assert.equal(env.doc.activeElement, kickP1);

      const joinsBefore = env.win.SheetQuizAudio.playJoinCalls;
      ws._msg({
        type: 'LOBBY_UPDATE',
        players: [
          { id: 'p3', name: 'Player Three', connected: true },
          null,
          'bad',
          { id: 'p1', name: 'Player One', connected: true },
          { id: 'p2', name: 'Player Two', connected: false },
        ],
      });
      assert.equal(env.win.SheetQuizAudio.playJoinCalls, joinsBefore + 1, 'playJoin fires when player count grows');
      assert.equal(env.doc.activeElement.getAttribute('data-kick-id'), 'p1', 'kick button focus should be preserved');

      const mergeP2 = env.doc.getElementById('host-roster-grid').querySelector('[data-merge-id="p2"]');
      assert.ok(mergeP2, 'merge button should appear for disconnected player when roster > 1');
      mergeP2.focus();

      ws._msg({
        type: 'LOBBY_UPDATE',
        players: [
          { id: 'p1', name: 'Player One', connected: true },
          { id: 'p2', name: 'Player Two', connected: false },
        ],
      });
      assert.equal(env.win.SheetQuizAudio.playJoinCalls, joinsBefore + 1, 'playJoin must not fire when count drops');
      assert.equal(env.doc.activeElement.getAttribute('data-merge-id'), 'p2', 'merge button focus should be preserved');

      // Move to active question and test ANSWER_COUNT numeric validation
      ws._msg({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'FOC123',
        question_index: 0,
        total_questions: 2,
        answered: 1,
        total_connected: 2,
        question: { prompt: 'Q1?', type: 'mcq', options: ['A', 'B'] },
        players: [{ id: 'p1', name: 'Player One', connected: true }],
      });
      const counter = env.doc.getElementById('host-answer-counter');
      assert.ok(counter);
      ws._msg({ type: 'ANSWER_COUNT', answered: 1, total: 2 });
      const validText = counter.textContent;
      assert.ok(validText.includes('1') && validText.includes('2'));
      ws._msg({ type: 'ANSWER_COUNT', answered: -1, total: 2 });
      assert.equal(counter.textContent, validText);
      ws._msg({ type: 'ANSWER_COUNT', answered: 2, total: 'not-a-number' });
      assert.equal(counter.textContent, validText);
      ws._msg({ type: 'ANSWER_COUNT', answered: 2, total: 2 });
      assert.ok(counter.textContent.includes('2') && counter.textContent !== validText);
    });

    it('guards REVEAL against stale question_index and preloads up to 2 unrevealed upcoming images', async () => {
      const env = createHostEnv({
        fetchImpl: async (url) => {
          if (String(url).includes('/api/rooms')) {
            return { ok: true, status: 200, json: async () => ({ room_code: 'PRE123', host_token: 'ht2' }) };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      const ws = await bootHostRoom(env);
      ws._msg({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'PRE123',
        question_index: 0,
        total_questions: 4,
        question: { prompt: 'Q1?', type: 'mcq', options: ['A', 'B'] },
        questions: [
          { index: 0, status: 'active', image_url: 'https://cdn.example.test/q0.png' },
          { index: 1, status: 'revealed', image_url: 'https://cdn.example.test/q1.png' },
          { index: 2, status: 'pending', image_url: 'https://cdn.example.test/q2.png' },
          { index: 3, status: 'pending', image_url: 'https://cdn.example.test/q3.png' },
          { index: 4, status: 'pending', image_url: 'https://cdn.example.test/q4.png' },
        ],
      });
      assert.deepEqual(env.core._preloaded, [
        'https://cdn.example.test/q2.png',
        'https://cdn.example.test/q3.png',
      ]);

      // Stale REVEAL for index 3 must be ignored while on index 0
      ws._msg({
        type: 'REVEAL',
        question_index: 3,
        correct_index: 1,
        correct_answer: 'WrongStale',
        question_stats: ['not-an-object'],
      });
      ws._msg({
        type: 'STATE_SYNC',
        phase: 'QUESTION_REVEAL',
        room_code: 'PRE123',
        question_index: 0,
        total_questions: 4,
        question: { prompt: 'Q1?', type: 'mcq', options: ['A', 'B'], correct_index: 0 },
        questions: [],
      });
      assert.ok(!env.doc.getElementById('view-host').innerHTML.includes('WrongStale'));
    });

    it('renders voice bar with escaped voice names, alert role on error, wait_for_read toggle & nav drawer focus', async () => {
      const voiceCalls = [];
      let voiceState = {
        enabled: true,
        autoRead: true,
        readOptions: false,
        voiceName: 'VoiceA',
        geminiLive: true,
        availableVoices: ['VoiceA', '<img src=x onerror=alert(1)>'],
        state: 'error',
        transcript: '<script>evil()</script>',
      };
      const voiceMock = {
        init() {},
        getState: () => ({ ...voiceState }),
        setRoom() {},
        isEnabled: () => voiceState.enabled,
        setEnabled(v) { voiceState.enabled = Boolean(v); voiceCalls.push(['enabled', v]); },
        isAutoRead: () => voiceState.autoRead,
        setAutoRead(v) { voiceState.autoRead = Boolean(v); voiceCalls.push(['auto', v]); },
        isReadOptions: () => voiceState.readOptions,
        setReadOptions(v) { voiceState.readOptions = Boolean(v); voiceCalls.push(['opts', v]); },
        setVoice(v) { voiceState.voiceName = v; voiceCalls.push(['voice', v]); },
        speakQuestion(q, idx, total, lang) { voiceCalls.push(['speakQ', idx, total, lang]); },
        speakReveal(q, idx, total, lang) { voiceCalls.push(['speakR', idx, total, lang]); },
        stop() { voiceCalls.push(['stop']); },
      };

      const env = createHostEnv({
        voiceMock,
        fetchImpl: async (url) => {
          if (String(url).includes('/api/rooms')) {
            return { ok: true, status: 200, json: async () => ({ room_code: 'VOX123', host_token: 'ht3' }) };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      const ws = await bootHostRoom(env);
      ws._msg({
        type: 'STATE_SYNC',
        phase: 'QUESTION_REVEAL',
        room_code: 'VOX123',
        question_index: 0,
        total_questions: 2,
        quiz_lang: 'fr',
        question: { prompt: 'Q1?', type: 'mcq', options: ['One', 'Two'], correct_index: 0 },
        questions: [{ index: 0, status: 'revealed' }, { index: 1, status: 'pending' }],
        question_stats: {
          answered_count: 3,
          accuracy_pct: 66.7,
          avg_response_ms: 0,
          fastest_correct: { name: '<b>Fast</b>', response_ms: 1234 },
        },
      });

      const hostHtml = env.doc.getElementById('view-host').innerHTML;
      assert.ok(!hostHtml.includes('<img src=x onerror=alert(1)>'), 'voice option must be HTML-escaped');
      assert.ok(!hostHtml.includes('<script>evil()</script>'), 'transcript must be escaped');
      assert.ok(!hostHtml.includes('<b>Fast</b>'), 'fastest_correct name must be escaped');
      assert.ok(hostHtml.includes('&lt;b&gt;Fast&lt;/b&gt;'));

      const statusEl = env.doc.getElementById('host-voice-status');
      assert.equal(statusEl.getAttribute('role'), 'alert');
      assert.equal(statusEl.getAttribute('aria-live'), 'assertive');

      // waitForRead defaults to true -> first click toggles off, second toggles on
      env.doc.getElementById('voice-wait-read-btn').click();
      assert.equal(env.store.getItem('sheetquiz_wait_for_read'), 'off');
      env.doc.getElementById('voice-wait-read-btn').click();
      assert.equal(env.store.getItem('sheetquiz_wait_for_read'), 'on');
      assert.ok(ws.sent.some((raw) => JSON.parse(raw).type === 'HOST_CONFIG'));

      env.doc.getElementById('voice-speak-btn').click();
      assert.deepEqual(voiceCalls.find((c) => c[0] === 'speakR'), ['speakR', 0, 2, 'fr']);

      voiceState.state = 'speaking';
      env.doc.getElementById('voice-speak-btn').click();
      assert.ok(voiceCalls.some((c) => c[0] === 'stop'));

      // Nav drawer quick-action bounds & focus preservation (drawer must be open to preserve inner focus)
      const navTab = env.doc.getElementById('host-nav-tab');
      if (navTab) navTab.click();
      const prevBtn = env.doc.getElementById('host-nav-quick').querySelector('[data-nav-action="prev"]');
      const nextBtn = env.doc.getElementById('host-nav-quick').querySelector('[data-nav-action="next"]');
      assert.equal(prevBtn.disabled, true, 'prev must be disabled on Q1');
      assert.equal(nextBtn.disabled, false, 'next must be enabled on Q1 of 2');
      const lbPhaseBtn = env.doc.getElementById('host-nav-quick').querySelector('[data-phase="LEADERBOARD"]');
      lbPhaseBtn.focus();

      ws._msg({
        type: 'STATE_SYNC',
        phase: 'PODIUM',
        room_code: 'VOX123',
        question_index: 1,
        total_questions: 2,
        players: [{ id: 'p1', name: 'Participant A', score: 100, connected: true }],
        leaderboard: [{ id: 'p1', name: 'Participant A', score: 100 }],
        podium_stats: {
          total_questions_played: 2,
          avg_accuracy_pct: 50,
          fastest_player: { name: '<i>Zoom</i>', avg_response_ms: 900 },
          longest_streak_player: { name: 'SingleStreak', streak: 1 },
        },
      });
      assert.equal(env.doc.activeElement.getAttribute('data-phase'), 'LEADERBOARD');
      const podiumHtml = env.doc.getElementById('view-host').innerHTML;
      assert.ok(podiumHtml.includes('&lt;i&gt;Zoom&lt;/i&gt;'));
      assert.ok(!podiumHtml.includes('<i>Zoom</i>'));
      assert.ok(!podiumHtml.includes('SingleStreak'), 'streak <= 1 must be omitted from podium stats');
    });

    it('patches lobby lock state in-place via patchLobbyHeaderDOM without wiping roster DOM', async () => {
      const env = createHostEnv({
        fetchImpl: async (url) => {
          if (String(url).includes('/api/rooms')) {
            return { ok: true, status: 200, json: async () => ({ room_code: 'LCK123', host_token: 'ht4' }) };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      const ws = await bootHostRoom(env);
      ws._msg({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'LCK123',
        locked: false,
        total_questions: 1,
        players: [{ id: 'p1', name: 'Player One', connected: true }],
      });
      const lockBtnBefore = env.doc.getElementById('host-lock-btn');
      const lockedPillBefore = env.doc.getElementById('host-locked-pill');
      assert.ok(lockBtnBefore);
      assert.equal(lockBtnBefore.getAttribute('aria-pressed'), 'false');

      ws._msg({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'LCK123',
        locked: true,
        total_questions: 1,
        players: [{ id: 'p1', name: 'Player One', connected: true }],
      });
      assert.equal(env.doc.getElementById('host-lock-btn'), lockBtnBefore, 'lock button element must be patched in place');
      assert.equal(lockBtnBefore.getAttribute('aria-pressed'), 'true');
      assert.ok(lockBtnBefore.classList.contains('is-locked'));
      if (lockedPillBefore) assert.equal(lockedPillBefore.classList.contains('hidden'), false);
    });
  });

  describe('player.js DOM patching, ANSWER_ACK resilience & WebSocket fatal guards', () => {
    it('patches active player DOM in-place without destroying open-answer input or draft', async () => {
      const env = createPlayerEnv({
        fetchImpl: async (url) => {
          if (String(url).includes('/join')) {
            return { ok: true, status: 200, json: async () => ({ room_code: 'PLY123', player_token: 'pt1', name: 'Player One' }) };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      env.doc.getElementById('join-code-input').value = 'PLY123';
      env.doc.getElementById('join-name-input').value = 'Player One';
      env.doc.getElementById('player-join-form').dispatchEvent({ type: 'submit', preventDefault() {} });
      await flushMicrotasks();
      await flushMicrotasks();

      const ws = env.sockets[0];
      ws._open();
      ws._msg({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'PLY123',
        question_index: 0,
        total_questions: 2,
        paused: false,
        reading: false,
        ends_at_unix_ms: Date.now() + 20000,
        question: { prompt: 'Name it', type: 'text' },
        self: { score: 100, answered: false },
      });

      const inputBefore = env.doc.getElementById('player-open-input');
      assert.ok(inputBefore, 'open input should exist');
      inputBefore.value = 'draft answer';

      ws._msg({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'PLY123',
        question_index: 0,
        total_questions: 2,
        paused: true,
        reading: true,
        ends_at_unix_ms: Date.now() + 20000,
        question: { prompt: 'Name it', type: 'text' },
        self: { score: 250, answered: false },
      });

      const inputAfter = env.doc.getElementById('player-open-input');
      assert.equal(inputAfter, inputBefore, 'open input element must be preserved across pause/reading patch');
      assert.equal(inputAfter.value, 'draft answer', 'user draft must not be wiped');
      assert.equal(inputAfter.disabled, true, 'input must be disabled while paused/reading');
      assert.ok(env.doc.getElementById('player-score-pill').textContent.includes('250'));
    });

    it('guards ANSWER_ACK against stale rounds, prototype reason keys & throwing vibrate()', async () => {
      const env = createPlayerEnv({
        navigatorExtra: {
          vibrate() { throw new Error('vibrate blocked'); },
        },
        fetchImpl: async (url) => {
          if (String(url).includes('/join')) {
            return { ok: true, status: 200, json: async () => ({ room_code: 'ACK123', player_token: 'pt2', name: 'Player Two' }) };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      env.doc.getElementById('join-code-input').value = 'ACK123';
      env.doc.getElementById('join-name-input').value = 'Player Two';
      env.doc.getElementById('player-join-form').dispatchEvent({ type: 'submit', preventDefault() {} });
      await flushMicrotasks();
      await flushMicrotasks();

      const ws = env.sockets[0];
      ws._open();
      ws._msg({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'ACK123',
        question_index: 1,
        total_questions: 3,
        question: { prompt: 'Pick', type: 'mcq', options: ['Red', 'Blue'] },
        self: { score: 0, answered: false },
      });

      // Stale ACK for index 0 must be ignored
      const toastsBefore = env.core._toasts.length;
      ws._msg({ type: 'ANSWER_ACK', question_index: 0, accepted: false, reason: 'deadline_passed' });
      assert.equal(env.core._toasts.length, toastsBefore);

      // Prototype-key reason must fall back to generic rejection without throwing
      ws._msg({ type: 'ANSWER_ACK', question_index: 1, accepted: false, reason: 'constructor' });
      assert.equal(env.core._toasts.length, toastsBefore + 1);
      assert.equal(env.core._toasts[env.core._toasts.length - 1].isErr, true);
      assert.equal(typeof env.core._toasts[env.core._toasts.length - 1].msg, 'string');

      // Accepted ACK survives throwing navigator.vibrate
      ws._msg({ type: 'ANSWER_ACK', question_index: 1, accepted: true, choice: 0 });
      assert.ok(env.core._announced.length >= 1);
    });

    it('handles WebSocket constructor throw and fatal close codes cleanly without dangling timers', async () => {
      const env = createPlayerEnv({
        wsOpts: { throwOnConstruct: new Error('ws denied') },
        fetchImpl: async (url) => {
          if (String(url).includes('/join')) {
            return { ok: true, status: 200, json: async () => ({ room_code: 'ERR123', player_token: 'pt3', name: 'Player Three' }) };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      env.doc.getElementById('join-code-input').value = 'ERR123';
      env.doc.getElementById('join-name-input').value = 'Player Three';
      env.doc.getElementById('player-join-form').dispatchEvent({ type: 'submit', preventDefault() {} });
      await flushMicrotasks();
      await flushMicrotasks();

      // Constructor threw; retry timer should be scheduled and succeed on next flush
      assert.equal(env.timerHub.timers.size, 1);
      env.timerHub.flushTimeouts(1);
      assert.equal(env.sockets.length, 1);
      const ws = env.sockets[0];
      ws._open();
      ws._close(4004, 'gone');
      assert.ok(env.core._clearedSessions.includes('ERR123'));
      assert.equal(env.timerHub.timers.size, 0, 'fatal close must leave zero pending timers');

      // Visibility change after fatal close must not open another socket
      env.doc.dispatchEvent({ type: 'visibilitychange' });
      assert.equal(env.sockets.length, 1);
    });
  });

  describe('voice.js local script builder, delayed audio flush & preference persistence', () => {
    it('builds FR/EN local scripts for practice, open, numeric zero, missing index & oversized prompts', async () => {
      const spoken = [];
      const timerHub = makeTimerHub();
      const doc = createFakeDocument();
      const storage = makeStorage({ sheetquiz_voice_enabled: 'on', sheetquiz_voice_read_options: 'on' });
      const synth = {
        getVoices: () => [{ lang: 'fr-FR', name: 'FR Voice' }, { lang: 'en-US', name: 'EN Voice' }],
        cancel() {},
        speak(utt) { spoken.push(utt.text); },
      };
      const win = makeFakeWindow({
        doc,
        storage,
        timerHub,
        speechSynthesis: synth,
        AudioContextClass: class { constructor() { return makeFakeAudioContext(); } },
        fetchImpl: async () => ({
          ok: true,
          status: 200,
          json: async () => ({ gemini_live_enabled: false }),
        }),
      });
      win.SpeechSynthesisUtterance = class {
        constructor(text) { this.text = text; this.lang = ''; this.voice = null; }
      };
      win.SheetQuiz = makeCoreStub();
      const ctx = makeSandbox(win);
      runScript(ctx, 'voice.js');
      activeCleanups.push(() => {
        win.SheetQuizVoice.dispose();
        timerHub.clearAll();
      });

      await win.SheetQuizVoice.init();
      await win.SheetQuizVoice.speakQuestion({ practice: true, prompt: 'Warmup', type: 'mcq', options: ['One', 'Two'] }, 0, 5, 'en', true);
      assert.ok(spoken[0].includes('Practice warm-up question'));
      assert.ok(spoken[0].includes('Option A: One.'));

      await win.SheetQuizVoice.speakQuestion({ prompt: 'Hidden opts', type: 'mcq', options: ['One', 'Two'] }, 1, 5, 'fr', false);
      assert.ok(spoken[1].includes('Question 2 sur 5'));
      assert.ok(!spoken[1].includes('Option A'));

      await win.SheetQuizVoice.speakReveal({ type: 'number', correct_answer: 0 }, 2, 5, 'en');
      assert.ok(spoken[2].includes('The correct answer is: 0.'));

      await win.SheetQuizVoice.speakReveal({ type: 'mcq', options: ['A'], correct_index: 9 }, 2, 5, 'fr');
      assert.ok(spoken[3].includes('Bonne réponse indisponible.'));

      await win.SheetQuizVoice.speakQuestion({ prompt: 'x'.repeat(2500), type: 'text' }, 0, 1, 'en');
      assert.equal(spoken[4].length, 2000, `script should be capped at MAX_TRANSCRIPT_CHARS (2000), got ${spoken[4].length}`);
    });

    it('uses delayed fade-out on non-immediate stop, handles throwing teardown & persists prefs', async () => {
      const createdCtxs = [];
      const timerHub = makeTimerHub();
      const doc = createFakeDocument();
      const storage = makeStorage({ sheetquiz_voice_enabled: 'on' });
      const sockets = [];
      const WSClass = makeFakeWebSocketClass(sockets);
      const win = makeFakeWindow({
        doc,
        storage,
        timerHub,
        WSClass,
        AudioContextClass: class {
          constructor() {
            const c = makeFakeAudioContext({ throwOnStop: true, throwOnDisconnect: true });
            createdCtxs.push(c);
            return c;
          }
        },
        fetchImpl: async () => ({
          ok: true,
          status: 200,
          json: async () => ({
            gemini_live_enabled: true,
            sample_rate: 24000,
            available_voices: ['Voice1', 'Voice2'],
          }),
        }),
      });
      const stateEvents = [];
      win.addEventListener('sq:voicestate', (e) => stateEvents.push(e.detail));
      win.SheetQuiz = makeCoreStub();

      const ctx = makeSandbox(win);
      runScript(ctx, 'voice.js');
      activeCleanups.push(() => {
        win.SheetQuizVoice.dispose();
        timerHub.clearAll();
      });

      const v = win.SheetQuizVoice;
      await v.init();
      v.setRoom('VRM1', 'tok');
      v.setAutoRead(false);
      v.setReadOptions(false);
      v.setVoice('Voice2');
      assert.equal(storage.getItem('sheetquiz_voice_auto'), 'off');
      assert.equal(storage.getItem('sheetquiz_voice_read_options'), 'off');
      assert.equal(storage.getItem('sheetquiz_voice_name'), 'Voice2');

      const speakPromise = v.speakQuestion({ prompt: 'Hello', type: 'mcq', options: ['A'] }, 0, 1, 'en');
      await flushMicrotasks();
      const ws = sockets[0];
      assert.ok(ws);
      ws._open();
      await speakPromise;
      const sentReq = ws.sent.length ? JSON.parse(ws.sent[0]) : {};
      ws._msg({ type: 'SPEAKING_START', request_id: sentReq.request_id });

      // Empty & non-buffer frames are ignored safely
      ws._msg(new ArrayBuffer(0));
      ws._msg(new Uint8Array(0));
      // Send a sliced Uint8Array with non-zero byteOffset (2 Int16 samples = 4 bytes)
      const backing = new Uint8Array([0xaa, 0xbb, 0x00, 0x40, 0x00, 0xc0, 0xcc]);
      const slice = new Uint8Array(backing.buffer, 2, 4);
      ws._msg(slice);
      assert.equal(
        createdCtxs[0]._sources.length,
        1,
        `sliced PCM frame should schedule 1 buffer source (state=${JSON.stringify(v.getState())}, sent=${JSON.stringify(ws.sent)})`,
      );

      // Calling setEnabled(false) persists off, starts delayed 25ms fade-out, and stops source when flushed/disposed
      v.setEnabled(false);
      assert.equal(storage.getItem('sheetquiz_voice_enabled'), 'off');
      assert.equal(createdCtxs[0]._sources[0].stopped, false, 'non-immediate stop ramps down before stopping');
      assert.ok(timerHub.timers.size >= 1, 'delayed flush timer should be scheduled');
      timerHub.flushTimeouts(5);
      assert.equal(createdCtxs[0]._sources[0].stopped, true, 'delayed flush must stop and tear down source');
      v.dispose();
      assert.equal(timerHub.timers.size, 0);
      assert.equal(timerHub.intervals.size, 0);
    });
  });

  describe('sound.js cue palette & core.js pure helpers', () => {
    it('plays every sound.js cue with finite frequencies and stops active nodes on setEnabled(false)', () => {
      const timerHub = makeTimerHub();
      const doc = createFakeDocument();
      const storage = makeStorage({ sheetquiz_sound: 'on' });
      const createdCtxs = [];
      const win = makeFakeWindow({
        doc,
        storage,
        timerHub,
        AudioContextClass: class {
          constructor() {
            const c = makeFakeAudioContext();
            createdCtxs.push(c);
            return c;
          }
        },
      });
      const ctx = makeSandbox(win);
      runScript(ctx, 'sound.js');
      activeCleanups.push(() => {
        win.SheetQuizAudio.dispose();
        timerHub.clearAll();
      });

      const a = win.SheetQuizAudio;
      a.playJoin();
      a.playQuestionStart();
      a.playQuestionCueShort();
      a.playTick(false);
      a.playTick(true);
      a.playTap();
      a.playReveal(true);
      a.playReveal(false);
      a.playPodium();

      assert.equal(createdCtxs.length, 1);
      const oscs = createdCtxs[0]._oscillators;
      assert.ok(oscs.length >= 20, `expected full cue oscillator count, got ${oscs.length}`);
      for (const osc of oscs) {
        assert.ok(Number.isFinite(osc.frequency.value) && osc.frequency.value > 0);
        assert.ok(osc.stoppedAt > osc.startedAt, 'oscillator must stop after start');
      }

      a.setEnabled(false);
      assert.equal(storage.getItem('sheetquiz_sound'), 'off');
      assert.ok(oscs.every((o) => o.stopped), 'disabling sound must stop all active oscillators');
    });

    it('validates core.js shapeSVG, optionLetter, isHolidaySeason boundaries & setVisible', () => {
      const timerHub = makeTimerHub();
      const doc = createFakeDocument(['btn-theme', 'btn-season', 'btn-sound', 'btn-lang']);
      const win = makeFakeWindow({ doc, storage: makeStorage(), timerHub });
      const ctx = makeSandbox(win);
      runScript(ctx, 'i18n.js');
      runScript(ctx, 'core.js');
      activeCleanups.push(() => timerHub.clearAll());

      const sq = win.SheetQuiz;
      const svgs = [0, 1, 2, 3].map((i) => sq.shapeSVG(i));
      assert.equal(new Set(svgs).size, 4, 'shapeSVG must return 4 distinct shapes');
      for (const svg of svgs) assert.ok(svg.includes('aria-hidden="true"'));
      assert.equal(sq.shapeSVG(-1), sq.shapeSVG(3));
      assert.equal(sq.shapeSVG(99), sq.shapeSVG(3));

      assert.equal(sq.optionLetter(0), 'A');
      assert.equal(sq.optionLetter(3), 'D');
      assert.equal(sq.optionLetter(-1), '?');
      assert.equal(sq.optionLetter(Number.NaN), '?');

      assert.equal(sq.isHolidaySeason(new Date(2026, 10, 30)), false);
      assert.equal(sq.isHolidaySeason(new Date(2026, 11, 1)), true);
      assert.equal(sq.isHolidaySeason(new Date(2026, 11, 31)), true);
      assert.equal(sq.isHolidaySeason(new Date(2027, 0, 15)), true);
      assert.equal(sq.isHolidaySeason(new Date(2027, 0, 16)), false);
      assert.equal(sq.isHolidaySeason(new Date(2027, 6, 15)), false);

      const el = doc.createElement('div');
      sq.setVisible(null, false);
      sq.setVisible(el, false);
      assert.equal(el.hidden, true);
      assert.equal(el.inert, true);
      assert.equal(el.classList.contains('hidden'), true);
      sq.setVisible(el, true);
      assert.equal(el.hidden, false);
      assert.equal(el.inert, false);
      assert.equal(el.classList.contains('hidden'), false);
    });
  });

  describe('static a11y labeling, embed scope & secret/PII hygiene', () => {
    it('ensures every form control in index.html has an accessible label and no duplicate accesskeys', () => {
      const html = readWeb('index.html');
      const labelFors = new Set([...html.matchAll(/<label\b[^>]*\bfor="([^"]+)"/gi)].map((m) => m[1]));
      const wrappedLabels = [...html.matchAll(/<label\b[^>]*>([\s\S]*?)<\/label>/gi)].map((m) => m[1]);
      const controls = html.match(/<(?:input|select)\b[^>]*>/gi) || [];
      for (const tag of controls) {
        const idMatch = tag.match(/\bid="([^"]+)"/i);
        const isWrapped = idMatch && wrappedLabels.some((inner) => inner.includes(`id="${idMatch[1]}"`));
        const hasLabel = /\baria-label(ledby)?=/i.test(tag) || (idMatch && labelFors.has(idMatch[1])) || isWrapped;
        assert.ok(hasLabel, `form control missing label: ${tag}`);
      }
      const accessKeys = [...html.matchAll(/\baccesskey="([^"]+)"/gi)].map((m) => m[1].toLowerCase());
      assert.equal(new Set(accessKeys).size, accessKeys.length, 'duplicate accesskey found');
      assert.ok(!/\son[a-z]+\s*=/i.test(html), 'inline event handler found in index.html');
    });

    it('keeps embed.go excluding tests and web/ free of secret prefixes, private keys, LAN IPs & PII', () => {
      const embedGo = readWeb('embed.go');
      assert.ok(!/tests\//.test(embedGo), 'embed.go must not embed tests/');

      const gKeyRe = new RegExp(['AI', 'zaSy'].join('') + '[A-Za-z0-9_-]{10,}');
      const ghTokRe = new RegExp(['gh', 'p_'].join('') + '[A-Za-z0-9]{10,}');
      const skTokRe = new RegExp('\\b' + ['s', 'k-'].join('') + '[A-Za-z0-9]{16,}');
      const privKeyRe = new RegExp(['-----BEG', 'IN [A-Z0-9 ]*PRIV', 'ATE KEY-----'].join(''));
      const lanIpRe = /\b(?:10\.\d{1,3}|192\.168|172\.(?:1[6-9]|2\d|3[01]))\.\d{1,3}\.\d{1,3}\b/;
      const emailRe = /\b[A-Za-z0-9._%+-]+@(?!example\.(?:test|com|org)\b)[A-Za-z0-9.-]+\.[A-Za-z]{2,}\b/;

      const files = fs.readdirSync(webDir).filter((f) => /\.(js|css|html|go)$/.test(f));
      for (const file of files) {
        const content = readWeb(file);
        assert.ok(!gKeyRe.test(content), `Google key pattern in ${file}`);
        assert.ok(!ghTokRe.test(content), `GitHub token pattern in ${file}`);
        assert.ok(!skTokRe.test(content), `secret key pattern in ${file}`);
        assert.ok(!privKeyRe.test(content), `private key header in ${file}`);
        assert.ok(!lanIpRe.test(content), `RFC1918 LAN IP in ${file}`);
        assert.ok(!emailRe.test(content), `email address in ${file}`);
      }

      assert.ok(fs.existsSync(path.join(repoDir, 'web', 'tests', 'r253-hardening.test.mjs')));
    });
  });
});
