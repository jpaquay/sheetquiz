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

function makeStorage(initial = {}, opts = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => {
      if (opts.throwOnGet) throw new Error('storage_get_denied');
      return map.has(k) ? map.get(k) : null;
    },
    setItem: (k, v) => {
      if (opts.throwOnSet) throw new Error('storage_set_denied');
      map.set(k, String(v));
    },
    removeItem: (k) => {
      if (opts.throwOnRemove) throw new Error('storage_remove_denied');
      map.delete(k);
    },
    clear: () => { map.clear(); },
    _map: map,
  };
}

function makeTimerHub() {
  let nextId = 1;
  let nowMs = 1_770_000_000_000;
  const timers = new Map();
  const intervals = new Map();
  const rafs = new Map();

  const setTimeoutFn = (fn, ms = 0) => {
    const id = nextId++;
    timers.set(id, { id, fn, ms: Math.max(0, Number(ms) || 0), due: nowMs + Math.max(0, Number(ms) || 0) });
    return id;
  };
  const clearTimeoutFn = (id) => { timers.delete(id); };
  const setIntervalFn = (fn, ms = 0) => {
    const id = nextId++;
    intervals.set(id, { id, fn, ms: Math.max(1, Number(ms) || 1), nextDue: nowMs + Math.max(1, Number(ms) || 1) });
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
    const target = nowMs + ms;
    let guard = 0;
    while (guard++ < 500) {
      let nextTimer = null;
      for (const t of timers.values()) {
        if (t.due <= target && (!nextTimer || t.due < nextTimer.due)) nextTimer = t;
      }
      let nextInterval = null;
      for (const iv of intervals.values()) {
        if (iv.nextDue <= target && (!nextInterval || iv.nextDue < nextInterval.nextDue)) nextInterval = iv;
      }
      if (!nextTimer && !nextInterval) break;
      if (nextTimer && (!nextInterval || nextTimer.due <= nextInterval.nextDue)) {
        nowMs = nextTimer.due;
        timers.delete(nextTimer.id);
        nextTimer.fn();
      } else {
        nowMs = nextInterval.nextDue;
        nextInterval.nextDue = nowMs + nextInterval.ms;
        nextInterval.fn();
      }
    }
    nowMs = target;
  };

  const stepRaf = (deltaMs = 16) => {
    nowMs += deltaMs;
    const entries = [...rafs.entries()];
    rafs.clear();
    for (const [, fn] of entries) {
      fn(nowMs);
    }
  };

  const flushMicrotasks = async (turns = 6) => {
    for (let i = 0; i < turns; i++) {
      await Promise.resolve();
    }
  };

  const dispose = () => {
    timers.clear();
    intervals.clear();
    rafs.clear();
  };

  activeCleanups.push(dispose);

  return {
    get now() { return nowMs; },
    setNow: (v) => { nowMs = v; },
    timers,
    intervals,
    rafs,
    setTimeout: setTimeoutFn,
    clearTimeout: clearTimeoutFn,
    setInterval: setIntervalFn,
    clearInterval: clearIntervalFn,
    requestAnimationFrame: requestAnimationFrameFn,
    cancelAnimationFrame: cancelAnimationFrameFn,
    advance,
    stepRaf,
    flushMicrotasks,
    dispose,
  };
}

function makeEventTarget() {
  const listeners = new Map();
  return {
    _listeners: listeners,
    addEventListener(type, fn, opts) {
      if (typeof fn !== 'function') return;
      if (!listeners.has(type)) listeners.set(type, new Map());
      listeners.get(type).set(fn, Boolean(opts && opts.once));
    },
    removeEventListener(type, fn) {
      const map = listeners.get(type);
      if (map) map.delete(fn);
    },
    dispatchEvent(ev = {}) {
      const event = typeof ev === 'string' ? { type: ev } : ev;
      if (event.defaultPrevented === undefined) event.defaultPrevented = false;
      if (!event.preventDefault) event.preventDefault = () => { event.defaultPrevented = true; };
      if (!event.stopPropagation) event.stopPropagation = () => {};
      const map = listeners.get(event.type);
      if (!map) return true;
      for (const [fn, once] of [...map.entries()]) {
        if (once) map.delete(fn);
        fn.call(this, event);
      }
      return !event.defaultPrevented;
    },
    clearAllListeners() {
      listeners.clear();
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

function parseAttrs(raw) {
  const attrs = new Map();
  const re = /([a-zA-Z_:][-a-zA-Z0-9_:.]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;
  let m;
  while ((m = re.exec(raw)) !== null) {
    attrs.set(m[1], m[2] ?? m[3] ?? m[4] ?? '');
  }
  return attrs;
}

function decodeHtmlAttr(s) {
  return String(s || '')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

const VOID_TAGS = new Set(['img', 'input', 'br', 'hr', 'meta', 'link', 'source']);

function parseHtmlInto(parent, html, doc) {
  parent._children.length = 0;
  const src = String(html || '');
  const stack = [parent];
  const tokenRe = /<!--[\s\S]*?-->|<\/([a-zA-Z0-9-]+)\s*>|<([a-zA-Z0-9-]+)([^>]*?)(\/?)>|([^<]+)/g;
  let match;
  while ((match = tokenRe.exec(src)) !== null) {
    const [, closeTag, openTag, rawAttrs, selfClose, textChunk] = match;
    if (closeTag) {
      const upper = closeTag.toUpperCase();
      for (let i = stack.length - 1; i > 0; i--) {
        if (stack[i].tagName === upper) {
          stack.length = i;
          break;
        }
      }
      continue;
    }
    if (openTag) {
      const node = makeElement(openTag, doc);
      const attrs = parseAttrs(rawAttrs || '');
      for (const [k, v] of attrs.entries()) {
        node.setAttribute(k, decodeHtmlAttr(v));
      }
      stack[stack.length - 1].appendChild(node);
      if (!selfClose && !VOID_TAGS.has(openTag.toLowerCase())) {
        stack.push(node);
      }
      continue;
    }
    if (textChunk) {
      stack[stack.length - 1].appendChild(doc.createTextNode(decodeHtmlAttr(textChunk)));
    }
  }
}

function matchesSelector(el, selector) {
  if (!el || el.nodeType !== 1 || !selector) return false;
  const sel = selector.trim();
  if (!sel) return false;
  if (sel.includes(',')) {
    return sel.split(',').some((part) => matchesSelector(el, part));
  }
  if (sel.startsWith('#')) return el.id === sel.slice(1);
  if (sel.startsWith('.')) return el.classList.contains(sel.slice(1));
  const tagAttrMatch = sel.match(/^([a-zA-Z0-9-]+)?\[([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\]]+)))?\]$/);
  if (tagAttrMatch) {
    const [, tagPart, attrName, v1, v2, v3] = tagAttrMatch;
    if (tagPart && el.tagName !== tagPart.toUpperCase()) return false;
    if (!el.hasAttribute(attrName)) return false;
    const expected = v1 ?? v2 ?? v3;
    if (expected !== undefined) return el.getAttribute(attrName) === expected;
    return true;
  }
  return el.tagName === sel.toUpperCase();
}

function collectDescendants(root, predicate, out = []) {
  for (const ch of root._children) {
    if (ch && ch.nodeType === 1) {
      if (predicate(ch)) out.push(ch);
      collectDescendants(ch, predicate, out);
    }
  }
  return out;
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
    _children: children,
    parentNode: null,
    isConnected: true,
    disabled: false,
    hidden: false,
    inert: false,
    open: false,
    tabIndex: 0,
    scrollTop: 0,
    style: {
      setProperty(k, v) { this[k] = String(v); },
      removeProperty(k) { delete this[k]; },
    },
    dataset: {},
    classList: null,
    src: '',
    alt: '',
    href: '',
    download: '',
    async: false,
    defer: false,
    onload: null,
    onerror: null,
    onclick: null,
    _rect: { left: 100, top: 100, right: 300, bottom: 300, width: 200, height: 200 },
    getBoundingClientRect() { return this._rect; },
    get id() { return attrs.get('id') || ''; },
    set id(v) { attrs.set('id', String(v)); },
    get className() { return attrs.get('class') || ''; },
    set className(v) {
      attrs.set('class', String(v));
      this.classList.sync(v);
    },
    get value() { return valueVal; },
    set value(v) { valueVal = String(v ?? ''); },
    get textContent() {
      if (children.length) {
        return children.map((c) => c.textContent ?? '').join('');
      }
      return textVal;
    },
    set textContent(v) {
      children.length = 0;
      textVal = String(v ?? '');
      htmlVal = textVal;
    },
    get innerHTML() { return htmlVal; },
    set innerHTML(v) {
      htmlVal = String(v ?? '');
      textVal = '';
      if (doc) parseHtmlInto(this, htmlVal, doc);
    },
    get children() { return children.filter((c) => c && c.nodeType === 1); },
    get childNodes() { return children; },
    getAttribute(name) {
      const k = String(name);
      return attrs.has(k) ? attrs.get(k) : null;
    },
    setAttribute(name, val) {
      const k = String(name);
      const s = String(val ?? '');
      attrs.set(k, s);
      if (k === 'class') this.classList.sync(s);
      if (k === 'value') valueVal = s;
      if (k === 'src') this.src = s;
      if (k === 'alt') this.alt = s;
      if (k === 'href') this.href = s;
      if (k === 'disabled') this.disabled = true;
      if (k === 'hidden') this.hidden = true;
      if (k === 'inert') this.inert = true;
      if (k === 'open') this.open = true;
      if (k.startsWith('data-')) {
        const camel = k.slice(5).replace(/-([a-z])/g, (_, ch) => ch.toUpperCase());
        this.dataset[camel] = s;
      }
    },
    removeAttribute(name) {
      const k = String(name);
      attrs.delete(k);
      if (k === 'src') this.src = '';
      if (k === 'disabled') this.disabled = false;
      if (k === 'hidden') this.hidden = false;
      if (k === 'inert') this.inert = false;
      if (k === 'open') this.open = false;
      if (k === 'class') this.classList.sync('');
    },
    hasAttribute(name) { return attrs.has(String(name)); },
    appendChild(child) {
      if (!child) return child;
      if (child.parentNode && child.parentNode !== this && child.parentNode.removeChild) {
        child.parentNode.removeChild(child);
      }
      children.push(child);
      child.parentNode = this;
      child.isConnected = this.isConnected;
      return child;
    },
    removeChild(child) {
      const idx = children.indexOf(child);
      if (idx >= 0) {
        children.splice(idx, 1);
        child.parentNode = null;
        child.isConnected = false;
      }
      return child;
    },
    replaceChildren(...nodes) {
      for (const ch of children) {
        if (ch) ch.parentNode = null;
      }
      children.length = 0;
      textVal = '';
      for (const n of nodes) this.appendChild(n);
    },
    querySelector(sel) {
      return collectDescendants(this, (c) => matchesSelector(c, sel))[0] || null;
    },
    querySelectorAll(sel) {
      return collectDescendants(this, (c) => matchesSelector(c, sel));
    },
    closest(sel) {
      let cur = this;
      while (cur && cur.nodeType === 1) {
        if (matchesSelector(cur, sel)) return cur;
        cur = cur.parentNode;
      }
      return null;
    },
    contains(node) {
      let cur = node;
      while (cur) {
        if (cur === this) return true;
        cur = cur.parentNode;
      }
      return false;
    },
    focus() {
      if (doc) doc.activeElement = this;
    },
    select() {},
    click() {
      if (typeof this.onclick === 'function') this.onclick();
      this.dispatchEvent({ type: 'click', target: this, currentTarget: this });
    },
    showModal() {
      this.open = true;
      this.setAttribute('open', '');
    },
    close() {
      if (!this.open) return;
      this.open = false;
      this.removeAttribute('open');
      this.dispatchEvent({ type: 'close', target: this });
    },
    addEventListener: target.addEventListener,
    removeEventListener: target.removeEventListener,
    dispatchEvent(ev) {
      const event = typeof ev === 'string' ? { type: ev, target: this } : { target: this, ...ev };
      if (event.type === 'load' && typeof this.onload === 'function') this.onload(event);
      if (event.type === 'error' && typeof this.onerror === 'function') this.onerror(event);
      return target.dispatchEvent.call(this, event);
    },
    clearAllListeners: target.clearAllListeners,
  };
  el.classList = makeClassList(el);
  return el;
}

function makeDocument() {
  const target = makeEventTarget();
  const doc = {
    readyState: 'complete',
    visibilityState: 'visible',
    cookie: '',
    activeElement: null,
    documentElement: null,
    head: null,
    body: null,
    get scripts() {
      return collectDescendants(this.head, (c) => c.tagName === 'SCRIPT');
    },
    createElement(tag) { return makeElement(tag, doc); },
    createTextNode(text) {
      return { nodeType: 3, textContent: String(text ?? ''), parentNode: null };
    },
    getElementById(id) {
      return collectDescendants(this.documentElement, (c) => c.id === id)[0] || null;
    },
    querySelector(sel) {
      return collectDescendants(this.documentElement, (c) => matchesSelector(c, sel))[0] || null;
    },
    querySelectorAll(sel) {
      return collectDescendants(this.documentElement, (c) => matchesSelector(c, sel));
    },
    addEventListener: target.addEventListener,
    removeEventListener: target.removeEventListener,
    dispatchEvent: target.dispatchEvent,
    clearAllListeners: target.clearAllListeners,
  };
  doc.documentElement = makeElement('html', doc);
  doc.head = makeElement('head', doc);
  doc.body = makeElement('body', doc);
  doc.documentElement.appendChild(doc.head);
  doc.documentElement.appendChild(doc.body);
  doc.activeElement = doc.body;
  return doc;
}

function addById(parent, tag, id, attrs = {}) {
  const el = parent.parentNode ? makeElement(tag, parent.parentNode.ownerDocument) : makeElement(tag, null);
  el.id = id;
  for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
  parent.appendChild(el);
  return el;
}

function createSandbox(opts = {}) {
  const timers = opts.timers || makeTimerHub();
  const doc = opts.document || makeDocument();
  const storage = opts.localStorage || makeStorage();
  const winTarget = makeEventTarget();
  const url = new URL(opts.href || 'https://quiz.example.com/');

  const locationObj = {
    href: url.href,
    origin: url.origin,
    protocol: url.protocol,
    host: url.host,
    hostname: url.hostname,
    pathname: url.pathname,
    search: url.search,
    hash: url.hash,
    assign(v) { locationObj.href = String(v); },
  };
  Object.defineProperty(locationObj, 'href', {
    get() { return url.href; },
    set(v) {
      try {
        const next = new URL(String(v), url.href);
        url.href = next.href;
        locationObj.origin = next.origin;
        locationObj.protocol = next.protocol;
        locationObj.host = next.host;
        locationObj.hostname = next.hostname;
        locationObj.pathname = next.pathname;
        locationObj.search = next.search;
        locationObj.hash = next.hash;
      } catch (_) {}
    },
    enumerable: true,
    configurable: true,
  });

  const historyObj = {
    _calls: [],
    replaceState(_state, _title, nextUrl) {
      historyObj._calls.push(String(nextUrl ?? ''));
      if (nextUrl) locationObj.href = nextUrl;
    },
  };

  class FakeCustomEvent {
    constructor(type, init = {}) {
      this.type = type;
      this.detail = init.detail;
      this.defaultPrevented = false;
    }
    preventDefault() { this.defaultPrevented = true; }
    stopPropagation() {}
  }

  const realDate = Date;
  class FakeDate extends realDate {
    constructor(...args) {
      if (args.length === 0) super(timers.now);
      else super(...args);
    }
    static now() { return timers.now; }
  }

  const win = {
    location: locationObj,
    history: historyObj,
    document: doc,
    localStorage: storage,
    navigator: opts.navigator || { onLine: true, language: 'en-US', languages: ['en-US'] },
    innerWidth: opts.innerWidth ?? 1280,
    confirm: opts.confirm || (() => true),
    matchMedia: opts.matchMedia || (() => ({ matches: false, addEventListener() {}, removeEventListener() {} })),
    fetch: opts.fetch || (async () => ({ ok: false, status: 404, json: async () => null, text: async () => '' })),
    WebSocket: opts.WebSocket,
    AudioContext: opts.AudioContext,
    webkitAudioContext: opts.webkitAudioContext,
    speechSynthesis: opts.speechSynthesis,
    SpeechSynthesisUtterance: opts.SpeechSynthesisUtterance,
    CustomEvent: FakeCustomEvent,
    URL,
    URLSearchParams,
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    setInterval: timers.setInterval,
    clearInterval: timers.clearInterval,
    requestAnimationFrame: timers.requestAnimationFrame,
    cancelAnimationFrame: timers.cancelAnimationFrame,
    addEventListener: winTarget.addEventListener,
    removeEventListener: winTarget.removeEventListener,
    dispatchEvent: winTarget.dispatchEvent,
    clearAllListeners: winTarget.clearAllListeners,
  };
  win.window = win;
  win.self = win;
  win.globalThis = win;
  win.Date = FakeDate;
  win.console = { log() {}, warn() {}, error() {}, info() {} };
  win.HTMLElement = function HTMLElement() {};
  win.HTMLDialogElement = undefined;

  if (opts.URLObjectMethods) {
    win.URL = class extends URL {};
    win.URL.createObjectURL = opts.URLObjectMethods.createObjectURL;
    win.URL.revokeObjectURL = opts.URLObjectMethods.revokeObjectURL;
  }

  const ctx = vm.createContext(win);
  activeCleanups.push(() => {
    win.clearAllListeners();
    doc.clearAllListeners();
  });

  const run = (file) => vm.runInContext(readWeb(file), ctx, { filename: file });
  return { win, doc, storage, timers, historyObj, run };
}

function makeFakeWebSocketClass(instances, opts = {}) {
  class FakeWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
      if (opts.throwOnConstruct) {
        throw new Error('ws_construct_failed');
      }
      this.url = url;
      this.readyState = FakeWebSocket.CONNECTING;
      this.sent = [];
      this.closed = false;
      this.closeCalls = 0;
      const ev = makeEventTarget();
      this.addEventListener = ev.addEventListener;
      this.removeEventListener = ev.removeEventListener;
      this.dispatchEvent = ev.dispatchEvent;
      instances.push(this);
    }
    send(data) {
      if (opts.throwOnSend) throw new Error('ws_send_failed');
      this.sent.push(data);
    }
    close(code = 1000, reason = '') {
      if (this.closed) return;
      this.closed = true;
      this.closeCalls++;
      this.readyState = FakeWebSocket.CLOSED;
      this.dispatchEvent({ type: 'close', code, reason });
    }
    openNow() {
      this.readyState = FakeWebSocket.OPEN;
      this.dispatchEvent({ type: 'open' });
    }
    emitMessage(data) {
      this.dispatchEvent({ type: 'message', data: typeof data === 'string' ? data : JSON.stringify(data) });
    }
  }
  return FakeWebSocket;
}

function makeFakeAudioContextClass(records) {
  return class FakeAudioContext {
    constructor() {
      this.state = records.initialState || 'running';
      this.currentTime = 0;
      this.destination = { id: 'dest' };
      this.closed = false;
      this.oscs = [];
      this.gains = [];
      this.buffers = [];
      this.sources = [];
      records.instances.push(this);
    }
    resume() {
      if (records.resumeReject) return Promise.reject(new Error('resume_failed'));
      if (!records.keepSuspended) this.state = 'running';
      return Promise.resolve();
    }
    close() {
      this.closed = true;
      this.state = 'closed';
      return Promise.resolve();
    }
    createGain() {
      const g = {
        connected: false,
        disconnected: false,
        gain: {
          value: 1,
          events: [],
          setValueAtTime(v, t) { this.events.push(['set', v, t]); this.value = v; },
          linearRampToValueAtTime(v, t) { this.events.push(['lin', v, t]); this.value = v; },
          exponentialRampToValueAtTime(v, t) { this.events.push(['exp', v, t]); this.value = v; },
        },
        connect() { this.connected = true; },
        disconnect() { this.disconnected = true; },
      };
      this.gains.push(g);
      return g;
    }
    createOscillator() {
      const o = {
        type: 'sine',
        frequency: {
          value: 440,
          setValueAtTime(v) { this.value = v; },
        },
        started: false,
        stopped: false,
        disconnected: false,
        startAt: 0,
        stopAt: 0,
        stopCalls: [],
        onended: null,
        connect() {},
        disconnect() { this.disconnected = true; },
        start(t = 0) { this.started = true; this.startAt = t; },
        stop(t = 0) { this.stopped = true; this.stopAt = t; this.stopCalls.push(t); },
      };
      this.oscs.push(o);
      return o;
    }
    createBuffer(channels, length, sampleRate) {
      const data = new Float32Array(length);
      const buf = {
        numberOfChannels: channels,
        length,
        sampleRate,
        duration: length / sampleRate,
        getChannelData() { return data; },
      };
      this.buffers.push(buf);
      return buf;
    }
    createBufferSource() {
      const s = {
        buffer: null,
        onended: null,
        started: false,
        stopped: false,
        disconnected: false,
        connect() {},
        disconnect() { this.disconnected = true; },
        start() {
          if (records.throwOnSourceStart) throw new Error('start_failed');
          this.started = true;
        },
        stop() { this.stopped = true; },
      };
      this.sources.push(s);
      return s;
    }
  };
}

function makeCoreDoc() {
  const doc = makeDocument();
  const make = (tag, id, attrs = {}) => {
    const el = doc.createElement(tag);
    el.id = id;
    for (const [k, v] of Object.entries(attrs)) el.setAttribute(k, v);
    doc.body.appendChild(el);
    return el;
  };
  make('div', 'live-announcer');
  make('div', 'toast-region');
  const lightbox = make('dialog', 'image-lightbox');
  const lightboxImg = doc.createElement('img');
  lightboxImg.id = 'image-lightbox-img';
  const lightboxCap = doc.createElement('p');
  lightboxCap.id = 'image-lightbox-caption';
  const lightboxClose = doc.createElement('button');
  lightboxClose.id = 'image-lightbox-close';
  lightbox.appendChild(lightboxImg);
  lightbox.appendChild(lightboxCap);
  lightbox.appendChild(lightboxClose);

  const shortcuts = make('dialog', 'shortcuts-dialog');
  const shortcutsCloseX = doc.createElement('button');
  shortcutsCloseX.id = 'shortcuts-close-x';
  shortcuts.appendChild(shortcutsCloseX);

  make('button', 'privacy-open-btn');
  const privacy = make('dialog', 'privacy-dialog');
  const trigger = make('button', 'test-trigger');
  return { doc, lightbox, lightboxImg, lightboxCap, lightboxClose, shortcuts, shortcutsCloseX, privacy, trigger };
}

describe('SheetQuiz Round 266 Offline Web Hardening Suite', () => {
  describe('core.js lightbox, shortcuts dialog, backdrop guard, toast clamping & storage sync', () => {
    it('guards openImageLightbox URLs, restores focus on close, and toggles shortcuts dialog', () => {
      const dom = makeCoreDoc();
      const { win, run } = createSandbox({ document: dom.doc });
      run('i18n.js');
      run('core.js');
      const SQ = win.SheetQuiz;

      // Unsafe protocols are rejected without opening dialog.
      SQ.openImageLightbox('javascript:alert(1)', 'bad', dom.trigger);
      assert.equal(dom.lightbox.open, false);
      SQ.openImageLightbox('data:image/svg+xml,<svg/>', 'bad', dom.trigger);
      assert.equal(dom.lightbox.open, false);

      // Valid HTTPS URL opens lightbox, sets caption and close aria-label.
      SQ.openImageLightbox('https://cdn.example.com/pic.png', '  Sample chart  ', dom.trigger);
      assert.equal(dom.lightbox.open, true);
      assert.equal(dom.lightboxImg.src, 'https://cdn.example.com/pic.png');
      assert.equal(dom.lightboxImg.alt, 'Sample chart');
      assert.equal(dom.lightboxCap.textContent, 'Sample chart');
      assert.equal(dom.lightboxCap.classList.contains('hidden'), false);
      assert.ok(dom.lightboxClose.getAttribute('aria-label'));

      // Empty alt hides caption.
      SQ.openImageLightbox('https://cdn.example.com/pic2.png', '   ', dom.trigger);
      assert.equal(dom.lightboxCap.classList.contains('hidden'), true);

      // Close clears image src and restores focus to connected trigger.
      dom.doc.activeElement = dom.lightboxClose;
      dom.lightbox.close();
      assert.equal(dom.lightboxImg.hasAttribute('src'), false);
      assert.equal(dom.doc.activeElement, dom.trigger);

      // Detached trigger does not steal focus.
      dom.trigger.isConnected = false;
      dom.doc.activeElement = dom.doc.body;
      SQ.openImageLightbox('https://cdn.example.com/pic3.png', 'detached', dom.trigger);
      dom.lightbox.close();
      assert.equal(dom.doc.activeElement, dom.doc.body);
      dom.trigger.isConnected = true;

      // Shortcuts dialog toggles open/close and restores focus.
      SQ.openShortcutsDialog(dom.trigger);
      assert.equal(dom.shortcuts.open, true);
      assert.ok(dom.shortcutsCloseX.getAttribute('aria-label'));
      dom.doc.activeElement = dom.shortcutsCloseX;
      SQ.openShortcutsDialog(dom.trigger);
      assert.equal(dom.shortcuts.open, false);
      assert.equal(dom.doc.activeElement, dom.trigger);
    });

    it('ignores right-click backdrop presses, prevents double-wiring, and closes only on outside press+release', () => {
      const dom = makeCoreDoc();
      const { win, run } = createSandbox({ document: dom.doc });
      run('i18n.js');
      run('core.js');
      const SQ = win.SheetQuiz;

      const dlg = dom.privacy;
      dlg._rect = { left: 50, top: 50, right: 250, bottom: 250 };
      // core.js already wired privacy-dialog once; re-wiring must be a no-op.
      assert.equal(dlg.dataset.backdropWired, '1');
      SQ.wireDialogBackdrop(dlg);

      dlg.showModal();
      // Right-click outside must NOT close.
      dlg.dispatchEvent({ type: 'pointerdown', pointerType: 'mouse', button: 2, clientX: 10, clientY: 10 });
      dlg.dispatchEvent({ type: 'pointerup', pointerType: 'mouse', button: 2, clientX: 10, clientY: 10 });
      assert.equal(dlg.open, true);

      // Press inside, release outside must NOT close.
      dlg.dispatchEvent({ type: 'pointerdown', pointerType: 'mouse', button: 0, clientX: 100, clientY: 100 });
      dlg.dispatchEvent({ type: 'pointerup', pointerType: 'mouse', button: 0, clientX: 10, clientY: 10 });
      assert.equal(dlg.open, true);

      // Primary button press outside AND release outside closes.
      dlg.dispatchEvent({ type: 'pointerdown', pointerType: 'mouse', button: 0, clientX: 10, clientY: 10 });
      dlg.dispatchEvent({ type: 'pointerup', pointerType: 'mouse', button: 0, clientX: 12, clientY: 12 });
      assert.equal(dlg.open, false);
    });

    it('clamps toast duration, truncates long text, replaces active timer, and handles storage sync', () => {
      const dom = makeCoreDoc();
      const storage = makeStorage({ sheetquiz_theme: 'dark' });
      const { win, timers, run } = createSandbox({ document: dom.doc, localStorage: storage });
      run('theme-init.js');
      run('i18n.js');
      run('core.js');
      const SQ = win.SheetQuiz;

      const toastRegion = dom.doc.getElementById('toast-region');
      const longMsg = 'X'.repeat(620);
      SQ.toast(longMsg, true, 50); // clamped up to 1200ms
      assert.equal(toastRegion.children.length, 1);
      assert.equal(toastRegion.children[0].getAttribute('role'), 'alert');
      assert.equal(toastRegion.children[0].textContent.length, 500);
      timers.advance(1100);
      assert.equal(toastRegion.children.length, 1);
      timers.advance(150);
      assert.equal(toastRegion.children.length, 0);

      // NaN duration falls back to 3200ms; second toast replaces timer with role="status".
      SQ.toast('first', true, NaN);
      timers.advance(2000);
      SQ.toast('second', false, 999999); // clamped down to 15000ms
      assert.equal(toastRegion.children[0].getAttribute('role'), 'status');
      assert.equal(toastRegion.children[0].textContent, 'second');
      timers.advance(14000);
      assert.equal(toastRegion.children.length, 1);
      timers.advance(1200);
      assert.equal(toastRegion.children.length, 0);

      // reconnectDelayWithJitter bounds & non-finite fallback.
      const r1 = SQ.reconnectDelayWithJitter(NaN, 5000);
      assert.ok(r1.waitMs >= 375 && r1.waitMs <= 750);
      assert.equal(r1.nextDelay, 1000);
      const r2 = SQ.reconnectDelayWithJitter(8000, 10000);
      assert.ok(r2.waitMs <= 10000);
      assert.equal(r2.nextDelay, 10000);

      // Cross-tab storage sync updates theme/season only for relevant keys.
      assert.equal(dom.doc.documentElement.getAttribute('data-theme'), 'dark');
      storage._map.set('sheetquiz_theme', 'light');
      win.dispatchEvent({ type: 'storage', key: 'unrelated_key' });
      assert.equal(dom.doc.documentElement.getAttribute('data-theme'), 'dark');
      win.dispatchEvent({ type: 'storage', key: 'sheetquiz_theme' });
      assert.equal(dom.doc.documentElement.getAttribute('data-theme'), 'light');
      storage._map.set('sheetquiz_season', 'christmas');
      win.dispatchEvent({ type: 'storage', key: null });
      assert.equal(dom.doc.documentElement.getAttribute('data-season'), 'christmas');
    });
  });

  describe('i18n.js detectLang priority, prototype guards & applyStaticTranslations', () => {
    it('prioritizes localStorage over navigator.language and navigator.languages', () => {
      const s1 = createSandbox({
        localStorage: makeStorage({ sheetquiz_lang: '  FR  ' }),
        navigator: { language: 'en-US', languages: ['en-GB'] },
      });
      s1.run('i18n.js');
      assert.equal(s1.win.SheetQuizI18n.getLang(), 'fr');

      const s2 = createSandbox({
        localStorage: makeStorage({ sheetquiz_lang: 'de' }),
        navigator: { language: '  ', languages: ['', 'fr-BE', 'en-US'] },
      });
      s2.run('i18n.js');
      assert.equal(s2.win.SheetQuizI18n.getLang(), 'fr');

      const s3 = createSandbox({
        localStorage: makeStorage({}, { throwOnGet: true }),
        navigator: { language: 'es-ES', languages: ['fr-CA'] },
      });
      s3.run('i18n.js');
      assert.equal(s3.win.SheetQuizI18n.getLang(), 'en');
    });

    it('guards prototype keys, survives throwing var getters, and translates static DOM safely', () => {
      const doc = makeDocument();
      const pText = doc.createElement('p');
      pText.setAttribute('data-i18n', 'hero_title');
      const pHtml = doc.createElement('p');
      pHtml.setAttribute('data-i18n', 'host_desc');
      pHtml.setAttribute('data-i18n-html', '');
      const pBlank = doc.createElement('p');
      pBlank.setAttribute('data-i18n', '   ');
      pBlank.textContent = 'keep-me';
      const pUnknownHtml = doc.createElement('p');
      pUnknownHtml.setAttribute('data-i18n', '__proto__');
      pUnknownHtml.setAttribute('data-i18n-html', '');
      const inp = doc.createElement('input');
      inp.setAttribute('data-i18n-placeholder', 'join_code_placeholder');
      doc.body.appendChild(pText);
      doc.body.appendChild(pHtml);
      doc.body.appendChild(pBlank);
      doc.body.appendChild(pUnknownHtml);
      doc.body.appendChild(inp);

      const { win, run } = createSandbox({ document: doc });
      run('i18n.js');
      const i18n = win.SheetQuizI18n;

      assert.equal(i18n.t('toString'), 'toString');
      assert.equal(i18n.t('constructor'), 'constructor');
      assert.equal(i18n.t('__proto__'), '__proto__');

      const evilVars = {};
      Object.defineProperty(evilVars, 'idx', {
        enumerable: true,
        get() { throw new Error('boom'); },
      });
      const kept = i18n.t('nav_reopen_confirm', evilVars);
      assert.ok(kept.includes('{idx}'));

      i18n.applyStaticTranslations();
      assert.equal(doc.documentElement.lang, 'en');
      assert.notEqual(pText.textContent, 'hero_title');
      assert.equal(pBlank.textContent, 'keep-me');
      assert.equal(pUnknownHtml.textContent, '__proto__');
      assert.ok(pHtml.children.some((c) => c.tagName === 'STRONG'));
      assert.ok(inp.getAttribute('placeholder'));
    });
  });

  describe('host.js external script loader, reading failsafe, sq:voicefinished, CSV export & shortcuts', () => {
    function setupHostEnv(opts = {}) {
      const doc = makeDocument();
      const ids = [
        ['section', 'view-landing'],
        ['div', 'landing-grid'],
        ['article', 'landing-host-card'],
        ['article', 'landing-player-card'],
        ['div', 'guest-join-toggle-wrap'],
        ['button', 'toggle-guest-join-btn'],
        ['section', 'view-host'],
        ['section', 'view-player'],
        ['div', 'host-nav-root'],
        ['div', 'topbar-meta'],
        ['div', 'iap-admin-badge'],
        ['form', 'host-create-form'],
        ['input', 'sheet-url-input'],
        ['div', 'drive-picker-row'],
        ['button', 'drive-picker-btn'],
        ['div', 'drive-picker-status'],
        ['button', 'demo-btn'],
        ['button', 'launch-btn'],
        ['p', 'host-error'],
        ['div', 'host-auth-box'],
        ['div', 'host-signin-compact'],
        ['p', 'host-desc'],
        ['div', 'host-guide'],
        ['h2', 'host-card-title'],
        ['div', 'live-announcer'],
        ['div', 'toast-region'],
      ];
      for (const [tag, id] of ids) {
        const el = doc.createElement(tag);
        el.id = id;
        doc.body.appendChild(el);
      }
      const wsInstances = [];
      const FakeWS = makeFakeWebSocketClass(wsInstances);
      const voiceCalls = [];
      const audioCalls = [];
      const timers = makeTimerHub();
      const createdUrls = [];
      const revokedUrls = [];
      const clicks = [];
      const origCreate = doc.createElement.bind(doc);
      doc.createElement = (tag) => {
        const el = origCreate(tag);
        if (String(tag).toLowerCase() === 'a') {
          el.click = () => {
            clicks.push({ href: el.href, download: el.download, attached: el.parentNode === doc.body });
          };
        }
        return el;
      };

      const fetchImpl = opts.fetch || (async (reqUrl) => {
        if (String(reqUrl).includes('api/auth/me')) {
          return {
            ok: true,
            status: 200,
            json: async () => opts.authStatus || { configured: false, picker_configured: false },
          };
        }
        if (String(reqUrl).includes('export.csv')) {
          if (opts.csvFail) return { ok: false, status: 500 };
          return { ok: true, status: 200, blob: async () => ({ size: 12, type: 'text/csv' }) };
        }
        if (String(reqUrl).includes('api/rooms')) {
          return {
            ok: true,
            status: 200,
            json: async () => ({ room_code: 'RM42', host_token: 'htok_42' }),
          };
        }
        return { ok: false, status: 404, json: async () => null };
      });

      const sb = createSandbox({
        document: doc,
        timers,
        innerWidth: opts.innerWidth ?? 1280,
        fetch: fetchImpl,
        WebSocket: FakeWS,
        confirm: opts.confirm || (() => true),
        URLObjectMethods: {
          createObjectURL: (b) => {
            const u = `blob:test/${createdUrls.length + 1}`;
            createdUrls.push({ u, b });
            return u;
          },
          revokeObjectURL: (u) => { revokedUrls.push(u); },
        },
      });
      sb.run('i18n.js');
      sb.run('core.js');
      sb.win.SheetQuizAudio = {
        isEnabled: () => true,
        playJoin: () => audioCalls.push(['join']),
        playQuestionStart: () => audioCalls.push(['qstart']),
        playQuestionCueShort: () => audioCalls.push(['qshort']),
        playTick: (urgent) => audioCalls.push(['tick', urgent]),
        playReveal: (c) => audioCalls.push(['reveal', c]),
        playPodium: () => audioCalls.push(['podium']),
      };
      sb.win.SheetQuizVoice = {
        init: () => Promise.resolve(),
        setRoom: (c, t) => voiceCalls.push(['setRoom', c, t]),
        isEnabled: () => opts.voiceEnabled ?? true,
        isAutoRead: () => opts.voiceAutoRead ?? true,
        isReadOptions: () => true,
        getState: () => ({ status: { enabled: false }, liveState: 'idle' }),
        speakQuestion: (...args) => voiceCalls.push(['speakQuestion', ...args]),
        speakReveal: (...args) => voiceCalls.push(['speakReveal', ...args]),
        stop: () => voiceCalls.push(['stop']),
      };
      sb.run('host.js');

      const startDemoRoom = async () => {
        doc.getElementById('demo-btn').click();
        await timers.flushMicrotasks(10);
        const ws = wsInstances[wsInstances.length - 1];
        ws.openNow();
        return ws;
      };

      return { ...sb, wsInstances, voiceCalls, audioCalls, createdUrls, revokedUrls, clicks, startDemoRoom };
    }

    it('deduplicates external picker script loads, cleans up failed script tag, and retries on next sync', async () => {
      const env = setupHostEnv({ authStatus: { configured: false, picker_configured: true } });
      await env.timers.flushMicrotasks(10);

      const scripts1 = env.doc.scripts;
      assert.equal(scripts1.length, 2);
      const gsi = scripts1.find((s) => s.src.includes('gsi/client'));
      assert.ok(gsi);
      assert.equal(gsi.async, true);
      assert.equal(gsi.defer, true);

      // Simulate load error on gsi script: element must be removed from head.
      gsi.dispatchEvent({ type: 'error' });
      await env.timers.flushMicrotasks(6);
      assert.equal(env.doc.scripts.some((s) => s.src.includes('gsi/client')), false);

      // Language change triggers syncDrivePickerUI() -> retries loading failed script without duplicating the healthy one.
      env.win.dispatchEvent({ type: 'sq:langchange' });
      await env.timers.flushMicrotasks(6);
      assert.equal(env.doc.scripts.filter((s) => s.src.includes('gsi/client')).length, 1);
      assert.equal(env.doc.scripts.filter((s) => s.src.includes('apis.google.com')).length, 1);
    });

    it('arms 45s reading failsafe, gates sq:voicefinished, and enforces reopenQuestion confirm/mobile close', async () => {
      let confirmCalls = 0;
      let confirmResult = false;
      const env = setupHostEnv({
        innerWidth: 640,
        voiceEnabled: true,
        voiceAutoRead: true,
        confirm: () => { confirmCalls++; return confirmResult; },
      });
      const ws = await env.startDemoRoom();

      // Active reading question arms readingFailsafeTimer (45s) and invokes speakQuestion.
      ws.emitMessage({
        type: 'STATE_SYNC',
        room_code: 'RM42',
        phase: 'QUESTION_ACTIVE',
        reading: true,
        question_index: 0,
        total_questions: 3,
        remaining_ms: 15000,
        ends_at_unix_ms: env.timers.now + 15000,
        server_now_unix_ms: env.timers.now,
        players: [{ id: 'p1', name: 'P1', connected: true, score: 0 }],
        question: { prompt: 'Q1?', type: 'mcq', options: ['A', 'B'], time_sec: 15 },
      });
      assert.equal(env.voiceCalls.some((c) => c[0] === 'speakQuestion'), true);
      assert.equal(env.audioCalls.some((c) => c[0] === 'qshort'), true);

      // Irrelevant voicefinished events must NOT emit HOST_START_TIMER.
      env.win.dispatchEvent({ type: 'sq:voicefinished', detail: { isReveal: true, reason: 'completed', questionIndex: 0 } });
      env.win.dispatchEvent({ type: 'sq:voicefinished', detail: { isReveal: false, reason: 'cancelled', questionIndex: 0 } });
      env.win.dispatchEvent({ type: 'sq:voicefinished', detail: { isReveal: false, reason: 'completed', questionIndex: 2 } });
      env.timers.advance(300);
      assert.equal(ws.sent.length, 0);

      // Matching completed voicefinished emits HOST_START_TIMER after 250ms.
      env.win.dispatchEvent({ type: 'sq:voicefinished', detail: { isReveal: false, reason: 'completed', questionIndex: 0 } });
      env.timers.advance(200);
      assert.equal(ws.sent.length, 0);
      env.timers.advance(60);
      assert.equal(ws.sent.length, 1);
      assert.deepEqual(JSON.parse(ws.sent[0]), { type: 'HOST_START_TIMER', expected_question_index: 0 });

      // Reading failsafe fires at 45s if still reading same question.
      ws.sent.length = 0;
      ws.emitMessage({
        type: 'STATE_SYNC',
        room_code: 'RM42',
        phase: 'QUESTION_ACTIVE',
        reading: true,
        question_index: 1,
        total_questions: 3,
        remaining_ms: 15000,
        ends_at_unix_ms: env.timers.now + 15000,
        server_now_unix_ms: env.timers.now,
        players: [{ id: 'p1', name: 'P1', connected: true, score: 0 }],
        question: { prompt: 'Q2?', type: 'mcq', options: ['A', 'B'], time_sec: 15 },
      });
      env.timers.advance(44999);
      assert.equal(ws.sent.length, 0);
      env.timers.advance(1);
      assert.equal(ws.sent.length, 1);
      assert.deepEqual(JSON.parse(ws.sent[0]), { type: 'HOST_START_TIMER', expected_question_index: 1 });

      // Moving to QUESTION_REVEAL renders nav reopen button; confirm=false aborts, confirm=true sends HOST_REOPEN.
      ws.sent.length = 0;
      ws.emitMessage({
        type: 'STATE_SYNC',
        room_code: 'RM42',
        phase: 'QUESTION_REVEAL',
        question_index: 0,
        total_questions: 3,
        players: [{ id: 'p1', name: 'P1', connected: true, score: 10 }],
        question: { prompt: 'Q1?', type: 'mcq', options: ['A', 'B'], correct_index: 0, time_sec: 15 },
        questions: [
          { index: 0, prompt: 'Q1?', type: 'mcq', status: 'revealed', answered_count: 1 },
          { index: 1, prompt: 'Q2?', type: 'mcq', status: 'unplayed', answered_count: 0 },
        ],
      });
      const reopenBtn = env.doc.querySelector('[data-reopen-idx]');
      assert.ok(reopenBtn);
      confirmResult = false;
      reopenBtn.click();
      assert.equal(confirmCalls, 1);
      assert.equal(ws.sent.length, 0);
      confirmResult = true;
      reopenBtn.click();
      assert.equal(confirmCalls, 2);
      assert.deepEqual(JSON.parse(ws.sent[0]), { type: 'HOST_REOPEN', question_index: 0 });
    });

    it('runs startHostTimer paused/active ticks, exports CSV cleanly, and filters Space/Enter shortcuts', async () => {
      const env = setupHostEnv({ voiceEnabled: false, voiceAutoRead: false });
      const ws = await env.startDemoRoom();

      // Active countdown with 5s left announces once and marks urgent <= 2 on playTick.
      ws.emitMessage({
        type: 'STATE_SYNC',
        room_code: 'RM42',
        phase: 'QUESTION_ACTIVE',
        reading: false,
        paused: false,
        question_index: 0,
        total_questions: 2,
        remaining_ms: 5000,
        ends_at_unix_ms: env.timers.now + 5000,
        server_now_unix_ms: env.timers.now,
        players: [],
        question: { prompt: 'Tick test', type: 'mcq', options: ['A', 'B'], time_sec: 10 },
      });
      env.timers.stepRaf(0);
      const fill = env.doc.getElementById('host-timer-fill');
      const secEl = env.doc.getElementById('host-timer-sec');
      assert.equal(fill.classList.contains('urgent'), true);
      assert.deepEqual(env.audioCalls.find((c) => c[0] === 'tick'), ['tick', false]);

      // Advance to 2s left -> urgent tick = true.
      env.timers.stepRaf(3000);
      assert.ok(env.audioCalls.some((c) => c[0] === 'tick' && c[1] === true));

      // Detaching timer DOM nodes cancels RAF loop cleanly.
      fill.isConnected = false;
      secEl.isConnected = false;
      env.timers.stepRaf(500);
      assert.equal(env.timers.rafs.size, 0);

      // Keyboard shortcut: Space triggers HOST_NEXT only without repeat/modifiers/button focus.
      ws.sent.length = 0;
      const nextBtn = env.doc.getElementById('host-next-btn');
      assert.ok(nextBtn);
      env.doc.dispatchEvent({ type: 'keydown', code: 'Space', repeat: true, target: env.doc.body });
      env.doc.dispatchEvent({ type: 'keydown', code: 'Space', ctrlKey: true, target: env.doc.body });
      env.doc.dispatchEvent({ type: 'keydown', code: 'Space', target: nextBtn });
      assert.equal(ws.sent.length, 0);
      env.doc.dispatchEvent({ type: 'keydown', code: 'Space', target: env.doc.body });
      assert.equal(ws.sent.length, 1);
      assert.deepEqual(JSON.parse(ws.sent[0]), { type: 'HOST_NEXT' });

      // Podium CSV export triggers download with sanitized name and revokes object URL after 1s.
      ws.emitMessage({
        type: 'STATE_SYNC',
        room_code: 'RM/42!',
        phase: 'PODIUM',
        total_questions: 2,
        players: [{ id: 'p1', name: 'P1', score: 20, connected: true }],
      });
      const csvBtn = env.doc.getElementById('host-export-csv-btn');
      assert.ok(csvBtn);
      csvBtn.click();
      await env.timers.flushMicrotasks(10);
      assert.equal(env.clicks.length, 1);
      assert.equal(env.clicks[0].attached, true);
      assert.equal(env.clicks[0].download, 'sheetquiz-RM42-results.csv');
      assert.equal(env.revokedUrls.length, 0);
      env.timers.advance(1000);
      assert.equal(env.revokedUrls.length, 1);
      assert.equal(env.revokedUrls[0], env.createdUrls[0].u);
    });
  });

  describe('player.js init boot recovery, WS construct throw, timer RAF, langchange draft & leave cleanup', () => {
    function setupPlayerEnv(opts = {}) {
      const doc = makeDocument();
      const ids = [
        ['section', 'view-landing'],
        ['section', 'view-player'],
        ['form', 'player-join-form'],
        ['input', 'join-code-input'],
        ['input', 'join-name-input'],
        ['button', 'join-btn'],
        ['p', 'player-error'],
        ['div', 'join-room-preview'],
        ['div', 'topbar-meta'],
        ['div', 'live-announcer'],
        ['div', 'toast-region'],
      ];
      for (const [tag, id] of ids) {
        const el = doc.createElement(tag);
        el.id = id;
        doc.body.appendChild(el);
      }
      const wsInstances = [];
      const FakeWS = makeFakeWebSocketClass(wsInstances, { throwOnConstruct: opts.throwOnConstruct });
      const timers = makeTimerHub();
      const sb = createSandbox({
        document: doc,
        timers,
        href: opts.href || 'https://quiz.example.com/',
        navigator: opts.navigator || { onLine: true, language: 'en-US', languages: ['en-US'] },
        localStorage: opts.localStorage || makeStorage(),
        fetch: opts.fetch || (async () => ({ ok: false, status: 404, json: async () => null })),
        WebSocket: FakeWS,
      });
      sb.run('i18n.js');
      sb.run('core.js');
      sb.run('player.js');
      return { ...sb, wsInstances };
    }

    it('recovers active session from /api/rooms/{code}/session and ignores malformed payloads', async () => {
      const envOk = setupPlayerEnv({
        href: 'https://quiz.example.com/?room=ab12',
        fetch: async (u) => {
          if (String(u).includes('/session')) {
            return {
              ok: true,
              status: 200,
              json: async () => ({ active: true, room_code: 'AB12', player_token: 'ptok_1', name: 'Guest1' }),
            };
          }
          return { ok: false, status: 404, json: async () => null };
        },
      });
      await envOk.timers.flushMicrotasks(10);
      assert.equal(envOk.wsInstances.length, 1);
      assert.equal(envOk.doc.getElementById('view-player').classList.contains('hidden'), false);

      const envBad = setupPlayerEnv({
        href: 'https://quiz.example.com/?room=zz99',
        fetch: async (u) => {
          if (String(u).includes('/session')) {
            return { ok: true, status: 200, json: async () => ['not-an-object'] };
          }
          return { ok: false, status: 404, json: async () => null };
        },
      });
      await envBad.timers.flushMicrotasks(10);
      assert.equal(envBad.wsInstances.length, 0);
      assert.equal(envBad.doc.getElementById('join-code-input').value, 'ZZ99');
    });

    it('schedules reconnect when WebSocket constructor throws and preserves open draft+focus across sq:langchange', async () => {
      const envThrow = setupPlayerEnv({
        href: 'https://quiz.example.com/?room=xy10',
        navigator: { onLine: false, language: 'en-US', languages: ['en-US'] },
        throwOnConstruct: true,
        localStorage: makeStorage({
          sheetquiz_player_sessions: JSON.stringify({
            XY10: { role: 'player', room: 'XY10', token: 't1', name: 'P1', savedAt: 1_770_000_000_000 },
          }),
        }),
      });
      await envThrow.timers.flushMicrotasks(8);
      assert.equal(envThrow.timers.timers.size, 1);

      const env = setupPlayerEnv({
        href: 'https://quiz.example.com/?room=cd34',
        localStorage: makeStorage({
          sheetquiz_player_sessions: JSON.stringify({
            CD34: { role: 'player', room: 'CD34', token: 't2', name: 'P2', savedAt: 1_770_000_000_000 },
          }),
        }),
      });
      await env.timers.flushMicrotasks(8);
      const ws = env.wsInstances[0];
      ws.openNow();

      ws.emitMessage({
        type: 'STATE_SYNC',
        room_code: 'CD34',
        phase: 'QUESTION_ACTIVE',
        reading: false,
        paused: false,
        question_index: 0,
        total_questions: 2,
        remaining_ms: 5000,
        ends_at_unix_ms: env.timers.now + 5000,
        server_now_unix_ms: env.timers.now,
        question: { prompt: 'Type answer', type: 'text', time_sec: 10 },
        self: { name: 'P2', score: 0, has_answered: false, connected: true },
      });

      // Timer announces once at 5s and stops RAF when detached.
      env.timers.stepRaf(0);
      assert.equal(env.doc.getElementById('player-timer-fill').classList.contains('urgent'), true);

      // Preserve open input draft and focus across sq:langchange.
      const openInput = env.doc.getElementById('player-open-input');
      assert.ok(openInput);
      openInput.value = 'my draft';
      openInput.focus();
      env.win.SheetQuizI18n.setLang('fr');
      const nextInput = env.doc.getElementById('player-open-input');
      assert.equal(nextInput.value, 'my draft');
      assert.equal(env.doc.activeElement, nextInput);

      // Leave button is rendered in PODIUM; clicking it clears session, closes ws, and navigates to './'.
      ws.emitMessage({
        type: 'STATE_SYNC',
        room_code: 'CD34',
        phase: 'PODIUM',
        question_index: 1,
        total_questions: 2,
        leaderboard: [{ rank: 1, name: 'P2', score: 20 }],
        self: { name: 'P2', score: 20, rank: 1, has_answered: true, connected: true },
      });
      const leaveBtn = env.doc.getElementById('player-leave-btn');
      assert.ok(leaveBtn);
      leaveBtn.click();
      assert.equal(ws.closed, true);
      assert.equal(env.win.SheetQuiz.loadSession('CD34'), null);
      assert.equal(env.win.location.pathname, '/');
    });
  });

  describe('voice.js local script builder, browser TTS fallback, PCM backpressure & ping lifecycle', () => {
    function setupVoiceEnv(opts = {}) {
      const timers = makeTimerHub();
      const wsInstances = [];
      const audioRec = {
        instances: [],
        initialState: opts.audioState || 'running',
        keepSuspended: Boolean(opts.keepSuspended),
        throwOnSourceStart: opts.throwOnSourceStart,
      };
      const FakeWS = makeFakeWebSocketClass(wsInstances);
      const FakeAC = makeFakeAudioContextClass(audioRec);
      const spoken = [];
      let cancelled = 0;

      class FakeUtterance {
        constructor(text) {
          this.text = text;
          this.lang = '';
          this.rate = 1;
          this.voice = null;
          this.onend = null;
          this.onerror = null;
        }
      }

      const synth = opts.noSpeech ? undefined : {
        cancel() { cancelled++; },
        getVoices() { return opts.voices || [{ lang: 'fr-BE', name: 'FR-BE' }, { lang: 'en-GB', name: 'EN-GB' }]; },
        speak(utt) { spoken.push(utt); },
      };

      const sb = createSandbox({
        timers,
        WebSocket: opts.noWs ? undefined : FakeWS,
        AudioContext: FakeAC,
        speechSynthesis: synth,
        SpeechSynthesisUtterance: opts.noSpeech ? undefined : FakeUtterance,
        fetch: opts.fetch || (async () => ({
          ok: true,
          status: 200,
          json: async () => opts.statusPayload || { enabled: false, mode: 'browser', sample_rate: 24000 },
        })),
      });
      sb.run('i18n.js');
      sb.run('core.js');
      sb.run('voice.js');
      return {
        ...sb,
        wsInstances,
        audioRec,
        spoken,
        getCancelled: () => cancelled,
        voice: sb.win.SheetQuizVoice,
      };
    }

    it('builds FR/EN local scripts for practice, open, MCQ, reveal fallbacks & selects preferred browser voice', async () => {
      const env = setupVoiceEnv();
      const finished = [];
      env.win.addEventListener('sq:voicefinished', (e) => finished.push(e.detail));

      env.voice.setEnabled(true);
      await env.voice.speakQuestion({ practice: true, prompt: 'Warmup', type: 'mcq', options: ['Red', 'Blue'] }, 0, 5, 'fr', false);
      assert.equal(env.spoken.length, 1);
      assert.equal(env.spoken[0].voice.name, 'FR-BE');
      assert.ok(env.spoken[0].text.includes("Question d'essai"));
      assert.equal(env.spoken[0].text.includes('Option A'), false);

      // Stale utterance onend must NOT emit finished.
      const staleUtt = env.spoken[0];
      await env.voice.speakQuestion({ prompt: 'Open Q', type: 'number' }, 1, 5, 'en', true);
      staleUtt.onend();
      assert.equal(finished.length, 0);
      assert.equal(env.spoken[1].voice.name, 'EN-GB');
      assert.ok(env.spoken[1].text.includes('Open question'));
      env.spoken[1].onend();
      assert.equal(finished.length, 1);
      assert.equal(finished[0].reason, 'completed');

      // Reveal with out-of-range correct_index falls back to numeric correct_answer.
      await env.voice.speakReveal({ prompt: 'Num', type: 'mcq', options: ['1'], correct_index: 9, correct_answer: 42 }, 2, 5, 'en');
      assert.ok(env.spoken[2].text.includes('42'));

      // Missing correct_answer on out-of-range index emits unavailable message.
      await env.voice.speakReveal({ prompt: 'Missing', type: 'mcq', options: ['1'], correct_index: 9 }, 2, 5, 'fr');
      assert.ok(env.spoken[3].text.includes('indisponible'));
    });

    it('emits error when speechSynthesis is unavailable and cleans up ping timer on dispose', async () => {
      const noTts = setupVoiceEnv({ noSpeech: true });
      const events = [];
      noTts.win.addEventListener('sq:voicefinished', (e) => events.push(e.detail));
      noTts.voice.setEnabled(true);
      await noTts.voice.speakQuestion({ prompt: 'Hi', type: 'text' }, 0, 1, 'en');
      assert.equal(events.length, 1);
      assert.equal(events[0].reason, 'error');

      // Live WS ping timer sends PING at 25s and is cleared on dispose().
      const live = setupVoiceEnv({
        statusPayload: { gemini_live_enabled: true, sample_rate: 24000, available_voices: ['Puck'] },
      });
      live.voice.setRoom('RM1', 'htok');
      live.voice.setEnabled(true);
      await live.voice.init();
      await live.timers.flushMicrotasks(6);
      const speakP = live.voice.speakQuestion({ prompt: 'Live Q', type: 'text' }, 0, 1, 'en');
      await live.timers.flushMicrotasks(8);
      const ws = live.wsInstances[0];
      assert.ok(ws);
      ws.openNow();
      await speakP;
      live.timers.advance(25000);
      assert.ok(ws.sent.some((m) => String(m).includes('"PING"')));
      live.voice.dispose();
      const sentAfterDispose = ws.sent.length;
      live.timers.advance(50000);
      assert.equal(ws.sent.length, sentAfterDispose);
      assert.equal(live.timers.intervals.size, 0);
    });

    it('caps suspended PCM sources at 12 and disconnects source when start() throws', async () => {
      const env = setupVoiceEnv({
        audioState: 'suspended',
        keepSuspended: true,
        statusPayload: { gemini_live_enabled: true, sample_rate: 24000, available_voices: ['Puck'] },
      });
      env.voice.setRoom('RM2', 'htok');
      env.voice.setEnabled(true);
      await env.voice.init();
      const speakP1 = env.voice.speakQuestion({ prompt: 'PCM', type: 'text' }, 0, 1, 'en');
      await env.timers.flushMicrotasks(8);
      const ws = env.wsInstances[0];
      ws.openNow();
      await speakP1;
      const reqId1 = JSON.parse(ws.sent[0]).request_id;
      ws.emitMessage({ type: 'SPEAKING_START', request_id: reqId1 });
      const pcm = new Uint8Array(640);
      for (let i = 0; i < 20; i++) {
        ws.emitMessage({ type: 'PCM_DUMMY' }); // ignored
        ws.dispatchEvent({ type: 'message', data: pcm });
      }
      const ctx = env.audioRec.instances[0];
      // 1 silent unlock source from ensureAudioCtx() + 12 capped suspended PCM sources.
      assert.equal(ctx.sources.length, 13);

      // Throwing src.start() rolls back and disconnects cleanly without crashing.
      const envErr = setupVoiceEnv({
        audioState: 'running',
        throwOnSourceStart: true,
        statusPayload: { gemini_live_enabled: true, sample_rate: 24000, available_voices: ['Puck'] },
      });
      envErr.voice.setRoom('RM3', 'htok');
      envErr.voice.setEnabled(true);
      await envErr.voice.init();
      const speakP2 = envErr.voice.speakQuestion({ prompt: 'Err', type: 'text' }, 0, 1, 'en');
      await envErr.timers.flushMicrotasks(8);
      const wsErr = envErr.wsInstances[0];
      wsErr.openNow();
      await speakP2;
      const reqId2 = JSON.parse(wsErr.sent[0]).request_id;
      wsErr.emitMessage({ type: 'SPEAKING_START', request_id: reqId2 });
      const pcmErr = new Uint8Array(640);
      wsErr.dispatchEvent({ type: 'message', data: pcmErr });
      const errCtx = envErr.audioRec.instances[0];
      assert.equal(errCtx.sources.length, 1);
      assert.equal(errCtx.sources[0].disconnected, true);
      env.voice.dispose();
      envErr.voice.dispose();
    });
  });

  describe('sound.js cue bounds & analytics.js cookie/param sanitization', () => {
    it('keeps every sound cue frequency/gain/duration finite and bounded and stops active nodes on disable', () => {
      const audioRec = { instances: [] };
      const sb = createSandbox({ AudioContext: makeFakeAudioContextClass(audioRec) });
      sb.run('sound.js');
      const audio = sb.win.SheetQuizAudio;
      audio.playJoin();
      audio.playQuestionStart();
      audio.playQuestionCueShort();
      audio.playTick(false);
      audio.playTick(true);
      audio.playTap();
      audio.playReveal(true);
      audio.playReveal(false);
      audio.playPodium();

      const ctx = audioRec.instances[0];
      assert.ok(ctx.oscs.length >= 15);
      for (const osc of ctx.oscs) {
        assert.ok(Number.isFinite(osc.frequency.value) && osc.frequency.value >= 100 && osc.frequency.value <= 4000);
        assert.ok(osc.stopCalls.length >= 1 && osc.stopCalls[0] > osc.startAt);
      }
      for (const g of ctx.gains) {
        assert.ok(g.gain.events.every(([, v]) => Number.isFinite(v) && v >= 0 && v <= 0.5));
      }
      audio.setEnabled(false);
      assert.ok(ctx.oscs.every((o) => o.stopped && o.disconnected));
    });

    it('sanitizes analytics safeTrack params and preserves query/hash when stripping nd_internal', () => {
      const doc = makeDocument();
      const meta = doc.createElement('meta');
      meta.setAttribute('name', 'sq-ga-id');
      meta.setAttribute('content', 'G-TEST123456');
      doc.head.appendChild(meta);
      const cookieJar = new Map([['nd_consent', 'granted']]);
      Object.defineProperty(doc, 'cookie', {
        get() { return [...cookieJar.entries()].map(([k, v]) => `${k}=${v}`).join('; '); },
        set(raw) {
          const [pair] = String(raw || '').split(';');
          const eq = pair.indexOf('=');
          if (eq === -1) return;
          const k = pair.slice(0, eq).trim();
          const v = pair.slice(eq + 1).trim();
          if (/Max-Age=0\b/i.test(raw)) cookieJar.delete(k);
          else cookieJar.set(k, v);
        },
        configurable: true,
      });

      const sb = createSandbox({
        document: doc,
        href: 'https://quiz.example.com/host?nd_internal=1&room=AB12#top',
      });
      sb.win.dataLayer = [];
      sb.run('analytics.js');
      assert.equal(sb.win.location.search, '?room=AB12');
      assert.equal(sb.win.location.hash, '#top');

      sb.win.SheetQuizAnalytics.track('quiz_completed', {
        question_count: 9999999,
        player_count: -5,
        lang: 'fr',
        unknown_key: 'drop_me',
      });
      const cfgEvent = sb.win.dataLayer.filter((row) => row && row[0] === 'config').pop();
      assert.ok(cfgEvent);
      assert.equal(cfgEvent[2].traffic_type, 'internal');
      const lastEvent = sb.win.dataLayer.filter((row) => row && row[0] === 'event').pop();
      assert.ok(lastEvent);
      assert.equal(lastEvent[1], 'quiz_completed');
      assert.equal(lastEvent[2].question_count, 100000);
      assert.equal(lastEvent[2].player_count, undefined);
      assert.equal(lastEvent[2].unknown_key, undefined);
    });
  });

  describe('static CSP, CSS theme parity & secret/PII/LAN-IP hygiene invariants', () => {
    it('ensures index.html has no inline handlers, local script tags only, and viewport/color-scheme meta', () => {
      const html = readWeb('index.html');
      assert.equal(/\bon[a-z]+\s*=/i.test(html), false, 'Found inline event handler in index.html');
      assert.ok(/<meta\s+name="viewport"/i.test(html));
      assert.ok(/<meta\s+name="color-scheme"/i.test(html));
      const scripts = [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)];
      assert.ok(scripts.length >= 6);
      for (const [, attrs, body] of scripts) {
        assert.equal(body.trim(), '', 'Found inline executable script in index.html');
        const src = attrs.match(/\bsrc="([^"]+)"/i);
        assert.ok(src && src[1].startsWith('./') && src[1].endsWith('.js'), `Unexpected script src: ${attrs}`);
      }
    });

    it('ensures styles.css keeps balanced braces and defines light/dark theme blocks', () => {
      const css = readWeb('styles.css');
      assert.ok(css.includes(':root'));
      assert.ok(css.includes('[data-theme="light"]'));
      assert.ok(css.includes('[data-theme="dark"]'));
      let depth = 0;
      for (const ch of css) {
        if (ch === '{') depth++;
        else if (ch === '}') depth--;
        assert.ok(depth >= 0, 'Unbalanced closing brace in styles.css');
      }
      assert.equal(depth, 0, 'Unbalanced opening brace in styles.css');
    });

    it('keeps web/ sources and this test free of secret prefixes, private key headers, LAN IPs & email PII', () => {
      const p1 = ['AIza', 'Sy'].join('');
      const p2 = ['gh', 'p_'].join('');
      const p3 = ['s', 'k-'].join('');
      const priv = ['-----BEGIN', 'PRIVATE KEY-----'].join(' ');
      const lanIpRe = /\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})\b/;
      const emailRe = /\b[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}\b/;

      const targets = fs.readdirSync(webDir)
        .filter((f) => /\.(js|html|css|go)$/.test(f))
        .map((f) => path.join(webDir, f));
      targets.push(path.join(webDir, 'tests', 'r266-hardening.test.mjs'));

      for (const full of targets) {
        const text = fs.readFileSync(full, 'utf8');
        const label = path.relative(webDir, full);
        assert.equal(text.includes(p1), false, `Forbidden prefix in ${label}`);
        assert.equal(text.includes(p2), false, `Forbidden prefix in ${label}`);
        assert.equal(text.includes(p3), false, `Forbidden prefix in ${label}`);
        assert.equal(text.includes(priv), false, `Private key header in ${label}`);
        assert.equal(lanIpRe.test(text), false, `RFC1918 LAN IP in ${label}`);
        assert.equal(emailRe.test(text), false, `Email PII in ${label}`);
      }
    });
  });
});
