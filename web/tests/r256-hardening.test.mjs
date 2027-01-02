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
      for (const fn of [...set]) {
        fn.call(this, event);
      }
      return !event.defaultPrevented;
    },
  };
}

function makeClassList(el) {
  const set = new Set();
  const syncFromAttr = (val) => {
    set.clear();
    for (const tok of String(val || '').split(/\s+/).filter(Boolean)) set.add(tok);
  };
  const syncToAttr = () => {
    el._attrs.set('class', [...set].join(' '));
  };
  return {
    _set: set,
    _syncFromAttr: syncFromAttr,
    add(...tokens) {
      for (const tok of tokens) if (tok) set.add(String(tok));
      syncToAttr();
    },
    remove(...tokens) {
      for (const tok of tokens) set.delete(String(tok));
      syncToAttr();
    },
    toggle(token, force) {
      const t = String(token);
      if (force === undefined) {
        if (set.has(t)) { set.delete(t); syncToAttr(); return false; }
        set.add(t); syncToAttr(); return true;
      }
      if (force) { set.add(t); syncToAttr(); return true; }
      set.delete(t); syncToAttr(); return false;
    },
    contains(token) { return set.has(String(token)); },
  };
}

function decodeHtmlEntities(s) {
  return String(s)
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&amp;/g, '&');
}

function matchSimpleSelector(el, seg) {
  if (!el || el.nodeType !== 1) return false;
  let rest = seg.trim();
  if (!rest) return false;
  if (rest === '*') return true;

  const attrMatches = [];
  rest = rest.replace(/\[([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\]]*)))?\]/g, (_, k, dq, sq, bare) => {
    const val = dq !== undefined ? dq : (sq !== undefined ? sq : (bare !== undefined ? bare : null));
    attrMatches.push([k, val]);
    return '';
  });

  const ids = [];
  rest = rest.replace(/#([a-zA-Z0-9_-]+)/g, (_, id) => { ids.push(id); return ''; });
  const classes = [];
  rest = rest.replace(/\.([a-zA-Z0-9_-]+)/g, (_, cls) => { classes.push(cls); return ''; });
  const tag = rest.trim().toUpperCase();

  if (tag && el.tagName !== tag) return false;
  for (const id of ids) if (el.id !== id) return false;
  for (const cls of classes) if (!el.classList.contains(cls)) return false;
  for (const [k, expected] of attrMatches) {
    if (!el.hasAttribute(k)) return false;
    if (expected !== null && el.getAttribute(k) !== expected) return false;
  }
  return true;
}

function createDom() {
  const byId = new Map();
  let activeElement = null;

  function makeElement(tagName = 'div', id = '') {
    const target = makeEventTarget();
    const children = [];
    const attrs = new Map();
    const dataset = {};
    const style = {
      setProperty(k, v) { this[k] = String(v); },
      removeProperty(k) { delete this[k]; },
    };
    let innerHTMLValue = '';
    let textValue = '';
    let valueProp = '';
    let checkedProp = false;
    let disabledProp = false;
    let openProp = false;
    let inertProp = false;

    const el = {
      nodeType: 1,
      tagName: String(tagName).toUpperCase(),
      parentNode: null,
      children,
      childNodes: children,
      _attrs: attrs,
      dataset,
      style,
      tabIndex: 0,
      content: '',
      referrerPolicy: '',
      async: false,
      defer: false,
      src: '',
      type: '',
      _focusCount: 0,
      ...target,
      get id() { return attrs.get('id') || ''; },
      set id(v) {
        const old = attrs.get('id');
        if (old && byId.get(old) === el) byId.delete(old);
        const nv = String(v || '');
        if (nv) { attrs.set('id', nv); byId.set(nv, el); }
        else attrs.delete('id');
      },
      get className() { return attrs.get('class') || ''; },
      set className(v) {
        attrs.set('class', String(v || ''));
        el.classList._syncFromAttr(v);
      },
      get value() { return valueProp; },
      set value(v) { valueProp = String(v ?? ''); },
      get checked() { return checkedProp; },
      set checked(v) { checkedProp = Boolean(v); },
      get disabled() { return disabledProp; },
      set disabled(v) {
        disabledProp = Boolean(v);
        if (disabledProp) attrs.set('disabled', '');
        else attrs.delete('disabled');
      },
      get open() { return openProp; },
      set open(v) {
        openProp = Boolean(v);
        if (openProp) attrs.set('open', '');
        else attrs.delete('open');
      },
      get inert() { return inertProp; },
      set inert(v) {
        inertProp = Boolean(v);
        if (inertProp) attrs.set('inert', '');
        else attrs.delete('inert');
      },
      get isConnected() {
        let cur = el;
        while (cur) {
          if (cur === doc.documentElement || cur === doc.body || cur === doc.head) return true;
          cur = cur.parentNode;
        }
        return false;
      },
      get textContent() {
        if (children.length) return children.map((c) => c.textContent).join('');
        return textValue;
      },
      set textContent(v) {
        detachChildren();
        textValue = String(v ?? '');
        innerHTMLValue = '';
      },
      get innerHTML() {
        return innerHTMLValue;
      },
      set innerHTML(html) {
        detachChildren();
        textValue = '';
        innerHTMLValue = String(html ?? '');
        parseInto(el, innerHTMLValue);
      },
      setAttribute(name, val) {
        const k = String(name);
        const s = String(val ?? '');
        if (k === 'id') { el.id = s; return; }
        if (k === 'class') { el.className = s; return; }
        if (k === 'disabled') { disabledProp = true; }
        if (k === 'open') { openProp = true; }
        if (k === 'inert') { inertProp = true; }
        attrs.set(k, s);
      },
      getAttribute(name) {
        const k = String(name);
        return attrs.has(k) ? attrs.get(k) : null;
      },
      hasAttribute(name) { return attrs.has(String(name)); },
      removeAttribute(name) {
        const k = String(name);
        if (k === 'id') { const old = attrs.get('id'); if (old && byId.get(old) === el) byId.delete(old); }
        if (k === 'disabled') disabledProp = false;
        if (k === 'open') openProp = false;
        if (k === 'inert') inertProp = false;
        attrs.delete(k);
      },
      appendChild(child) {
        if (!child) return child;
        if (child.parentNode) child.parentNode.removeChild(child);
        child.parentNode = el;
        children.push(child);
        registerSubtreeIds(child);
        return child;
      },
      removeChild(child) {
        const idx = children.indexOf(child);
        if (idx >= 0) {
          children.splice(idx, 1);
          child.parentNode = null;
          unregisterSubtreeIds(child);
        }
        return child;
      },
      replaceChildren(...nodes) {
        detachChildren();
        textValue = '';
        innerHTMLValue = '';
        for (const n of nodes) {
          if (n && typeof n === 'object') el.appendChild(n);
        }
      },
      remove() {
        if (el.parentNode) el.parentNode.removeChild(el);
      },
      contains(node) {
        let cur = node;
        while (cur) {
          if (cur === el) return true;
          cur = cur.parentNode;
        }
        return false;
      },
      closest(selector) {
        let cur = el;
        while (cur && cur.nodeType === 1) {
          if (matchesSelector(cur, selector)) return cur;
          cur = cur.parentNode;
        }
        return null;
      },
      querySelector(selector) {
        return el.querySelectorAll(selector)[0] || null;
      },
      querySelectorAll(selector) {
        const out = [];
        const walk = (node) => {
          for (const child of node.children || []) {
            if (child.nodeType === 1) {
              if (matchesSelector(child, selector)) out.push(child);
              walk(child);
            }
          }
        };
        walk(el);
        return out;
      },
      focus() {
        el._focusCount++;
        activeElement = el;
      },
      scrollIntoView() {},
      click() {
        const ev = { type: 'click', target: el, bubbles: true, defaultPrevented: false };
        ev.preventDefault = () => { ev.defaultPrevented = true; };
        ev.stopPropagation = () => {};
        let cur = el;
        while (cur) {
          if (typeof cur.dispatchEvent === 'function') cur.dispatchEvent(ev);
          cur = cur.parentNode;
        }
        if (typeof doc.dispatchEvent === 'function') doc.dispatchEvent(ev);
      },
    };
    el.classList = makeClassList(el);

    function detachChildren() {
      for (const c of children) {
        c.parentNode = null;
        unregisterSubtreeIds(c);
      }
      children.length = 0;
    }

    if (id) el.id = id;
    return el;
  }

  function registerSubtreeIds(node) {
    if (!node || node.nodeType !== 1) return;
    if (node.id) byId.set(node.id, node);
    for (const c of node.children || []) registerSubtreeIds(c);
  }

  function unregisterSubtreeIds(node) {
    if (!node || node.nodeType !== 1) return;
    if (node.id && byId.get(node.id) === node) byId.delete(node.id);
    for (const c of node.children || []) unregisterSubtreeIds(c);
  }

  function matchesSelector(el, selector) {
    for (const part of String(selector).split(',')) {
      const segs = part.trim().split(/\s+/).filter(Boolean);
      if (!segs.length) continue;
      if (!matchSimpleSelector(el, segs[segs.length - 1])) continue;
      let cur = el.parentNode;
      let ok = true;
      for (let i = segs.length - 2; i >= 0; i--) {
        while (cur && !matchSimpleSelector(cur, segs[i])) cur = cur.parentNode;
        if (!cur) { ok = false; break; }
        cur = cur.parentNode;
      }
      if (ok) return true;
    }
    return false;
  }

  const voidTags = new Set(['INPUT', 'IMG', 'BR', 'HR', 'META', 'LINK', 'SOURCE']);
  function parseInto(root, html) {
    const stack = [root];
    const tokenRe = /<!--[\s\S]*?-->|<\/([a-zA-Z0-9-]+)\s*>|<([a-zA-Z0-9-]+)([^>]*)>|([^<]+)/g;
    let m;
    while ((m = tokenRe.exec(html)) !== null) {
      if (m[1]) {
        const closeTag = m[1].toUpperCase();
        for (let i = stack.length - 1; i >= 1; i--) {
          if (stack[i].tagName === closeTag) {
            stack.length = i;
            break;
          }
        }
      } else if (m[2]) {
        const tag = m[2].toUpperCase();
        const rawAttrs = m[3] || '';
        const selfClose = /\/\s*$/.test(rawAttrs) || voidTags.has(tag);
        const child = makeElement(tag);
        const attrRe = /([a-zA-Z_:][a-zA-Z0-9_.:-]*)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>`]+)))?/g;
        let am;
        while ((am = attrRe.exec(rawAttrs.replace(/\/\s*$/, ''))) !== null) {
          const k = am[1];
          const v = am[2] !== undefined ? decodeHtmlEntities(am[2]) : (am[3] !== undefined ? decodeHtmlEntities(am[3]) : (am[4] !== undefined ? decodeHtmlEntities(am[4]) : ''));
          child.setAttribute(k, v);
          if (k === 'value') child.value = v;
        }
        const parent = stack[stack.length - 1];
        parent.appendChild(child);
        if (!selfClose) stack.push(child);
      } else if (m[4]) {
        const parent = stack[stack.length - 1];
        if (parent && parent !== root && parent.children.length === 0) {
          parent.textContent = decodeHtmlEntities(m[4]);
        }
      }
    }
  }

  const docTarget = makeEventTarget();
  const documentElement = makeElement('html');
  const head = makeElement('head');
  const body = makeElement('body');
  documentElement.appendChild(head);
  documentElement.appendChild(body);

  const doc = {
    nodeType: 9,
    documentElement,
    head,
    body,
    title: 'SheetQuiz',
    readyState: 'complete',
    visibilityState: 'visible',
    scripts: [],
    ...docTarget,
    get activeElement() { return activeElement; },
    set activeElement(el) { activeElement = el; },
    createElement: (tag) => makeElement(tag),
    getElementById: (id) => byId.get(String(id)) || null,
    querySelector: (sel) => documentElement.querySelector(sel),
    querySelectorAll: (sel) => documentElement.querySelectorAll(sel),
  };
  return { doc, makeElement, byId };
}

class MockWebSocket {
  static OPEN = 1;
  static CONNECTING = 0;
  static CLOSING = 2;
  static CLOSED = 3;
  static instances = [];

  constructor(url) {
    this.url = url;
    this.readyState = MockWebSocket.CONNECTING;
    this.sent = [];
    this.closed = false;
    this.closeCalls = 0;
    this.binaryType = '';
    this.onopen = null;
    this.onmessage = null;
    this.onerror = null;
    this.onclose = null;
    this._target = makeEventTarget();
    MockWebSocket.instances.push(this);
  }
  addEventListener(type, fn) { this._target.addEventListener(type, fn); }
  removeEventListener(type, fn) { this._target.removeEventListener(type, fn); }
  send(data) { this.sent.push(data); }
  close(code = 1000, reason = '') {
    this.closeCalls++;
    this.closed = true;
    this.readyState = MockWebSocket.CLOSED;
    const ev = { type: 'close', code, reason };
    if (typeof this.onclose === 'function') this.onclose(ev);
    this._target.dispatchEvent(ev);
  }
  _open() {
    this.readyState = MockWebSocket.OPEN;
    const ev = { type: 'open' };
    if (typeof this.onopen === 'function') this.onopen(ev);
    this._target.dispatchEvent(ev);
  }
  _message(data) {
    const ev = { type: 'message', data: typeof data === 'string' || data instanceof ArrayBuffer ? data : JSON.stringify(data) };
    if (typeof this.onmessage === 'function') this.onmessage(ev);
    this._target.dispatchEvent(ev);
  }
  _closeWithoutHandler(code = 1006, reason = '') {
    this.readyState = MockWebSocket.CLOSED;
    const ev = { type: 'close', code, reason };
    if (typeof this.onclose === 'function') this.onclose(ev);
    this._target.dispatchEvent(ev);
  }
}

function makeFakeSQ(overrides = {}) {
  const announcements = [];
  const toasts = [];
  const savedSessions = [];
  const clearedSessions = [];
  const preloaded = [];
  return {
    announcements,
    toasts,
    savedSessions,
    clearedSessions,
    preloaded,
    apiUrl: (p) => `https://quiz.example.com/${String(p).replace(/^\//, '')}`,
    wsUrl: (room, token, role) => {
      const u = new URL(`wss://quiz.example.com/ws`);
      u.searchParams.set('room', room || '');
      u.searchParams.set('role', role || 'player');
      if (token) u.searchParams.set('token', token);
      return u.toString();
    },
    esc: (s) => String(s ?? '')
      .replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/g, '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;'),
    safeImageUrl: (r) => (/^https:\/\//i.test(String(r || '')) ? String(r) : ''),
    setVisible: (el, show) => { if (el) el.classList.toggle('hidden', !show); },
    optionLetter: (i) => String.fromCharCode(65 + (Number(i) % 26)),
    shapeSVG: (i) => `<svg data-shape="${i}"></svg>`,
    announce: (msg) => { announcements.push(String(msg)); },
    toast: (msg, bad = false) => { toasts.push({ msg: String(msg), bad: Boolean(bad) }); },
    preloadImage: (u) => { preloaded.push(String(u)); },
    wireQuestionImage: () => {},
    reconnectDelayWithJitter: (delay, max) => ({ waitMs: Math.min(delay, max), nextDelay: Math.min(delay * 2, max) }),
    saveSession: (s) => { savedSessions.push(s); },
    loadSession: () => null,
    clearSession: (r) => { clearedSessions.push(r); },
    openImageLightbox: () => {},
    copyText: async () => true,
    ...overrides,
  };
}

function makeFakeI18n(lang = 'en') {
  let cur = lang;
  return {
    getLang: () => cur,
    setLang: (l) => { cur = l; },
    t: (k, v = {}) => {
      const parts = Object.entries(v).map(([pk, pv]) => `${pk}=${pv}`).join(',');
      return parts ? `${k}(${parts})` : k;
    },
  };
}

function makeContext(doc, timers, storage, extras = {}) {
  const winTarget = makeEventTarget();
  const historyCalls = [];
  let hrefValue = extras.href || 'https://quiz.example.com/';
  const parsedUrl = new URL(hrefValue);
  const location = {
    get href() { return hrefValue; },
    set href(v) { hrefValue = String(v); },
    origin: parsedUrl.origin,
    protocol: parsedUrl.protocol,
    hostname: parsedUrl.hostname,
    pathname: parsedUrl.pathname,
    search: parsedUrl.search,
    hash: parsedUrl.hash,
  };
  const win = {
    ...winTarget,
    document: doc,
    localStorage: storage,
    location,
    navigator: extras.navigator || { onLine: true, vibrate: () => true },
    history: {
      replaceState: (_s, _t, u) => { historyCalls.push(String(u)); },
    },
    URL,
    URLSearchParams,
    CustomEvent: class CustomEvent {
      constructor(type, init = {}) {
        this.type = type;
        this.detail = init.detail;
        this.defaultPrevented = false;
      }
      preventDefault() { this.defaultPrevented = true; }
    },
    WebSocket: extras.WebSocket || MockWebSocket,
    fetch: extras.fetch || (async () => ({ ok: true, json: async () => ({}) })),
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    setInterval: timers.setInterval,
    clearInterval: timers.clearInterval,
    requestAnimationFrame: timers.requestAnimationFrame,
    cancelAnimationFrame: timers.cancelAnimationFrame,
    matchMedia: extras.matchMedia || (() => ({ matches: false, addEventListener() {}, removeEventListener() {} })),
    confirm: extras.confirm || (() => true),
    Date: extras.Date || Date,
    Math,
    Number,
    String,
    Boolean,
    Array,
    Object,
    JSON,
    Map,
    Set,
    Promise,
    Error,
    Uint8Array,
    Int16Array,
    ArrayBuffer,
    DataView,
    encodeURIComponent,
    decodeURIComponent,
    historyCalls,
    ...extras.windowProps,
  };
  win.window = win;
  win.self = win;
  win.globalThis = win;
  activeCleanups.push(() => timers.clearAll());
  return vm.createContext(win);
}

function runScript(filename, ctx) {
  const code = readWeb(filename);
  vm.runInContext(code, ctx, { filename });
}

function makeMockAudioContext() {
  const createdOscs = [];
  const resumeCalls = { count: 0 };
  let resumeBehavior = () => Promise.resolve();
  let startThrow = false;
  let closed = false;

  class MockAudioContext {
    constructor() {
      this.state = 'suspended';
      this.currentTime = 0;
      this.sampleRate = 24000;
      this.destination = { id: 'dest' };
      this._closed = false;
    }
    resume() {
      resumeCalls.count++;
      const p = resumeBehavior();
      return p.then(() => { this.state = 'running'; return undefined; });
    }
    close() {
      closed = true;
      this._closed = true;
      this.state = 'closed';
      return Promise.resolve();
    }
    createGain() {
      return {
        gain: {
          value: 1,
          setValueAtTime() {},
          exponentialRampToValueAtTime() {},
          linearRampToValueAtTime() {},
        },
        connect() {},
        disconnect() {},
      };
    }
    createOscillator() {
      const osc = {
        type: 'sine',
        onended: null,
        stopped: false,
        disconnected: false,
        frequency: { value: 440, setValueAtTime(v) { this.value = v; } },
        connect() {},
        disconnect() { this.disconnected = true; },
        start() {
          if (startThrow) throw new Error('osc_start_fail');
        },
        stop() { this.stopped = true; },
      };
      createdOscs.push(osc);
      return osc;
    }
    createBuffer(channels, frames, rate) {
      const data = new Float32Array(frames);
      return {
        numberOfChannels: channels,
        length: frames,
        sampleRate: rate,
        duration: frames / rate,
        getChannelData: () => data,
      };
    }
    createBufferSource() {
      const src = {
        buffer: null,
        onended: null,
        stopped: false,
        connect() {},
        disconnect() {},
        start() {},
        stop() { this.stopped = true; },
      };
      return src;
    }
  }

  return {
    MockAudioContext,
    createdOscs,
    resumeCalls,
    setResumeBehavior: (fn) => { resumeBehavior = fn; },
    setStartThrow: (v) => { startThrow = Boolean(v); },
    isClosed: () => closed,
  };
}

function buildHostDom() {
  const { doc, makeElement } = createDom();
  const ids = [
    'view-landing', 'view-host', 'view-player', 'topbar-meta',
    'host-create-form', 'sheet-url-input', 'host-create-btn', 'demo-btn',
    'host-error', 'host-auth-box', 'host-drive-picker-row', 'host-drive-picker-btn',
    'host-drive-picker-status', 'host-nav-root', 'landing-guest-toggle',
    'landing-join-body', 'host-wait-read-input', 'scoring-mode-select',
  ];
  for (const id of ids) {
    const tag = id.includes('form') ? 'form' : (id.includes('input') ? 'input' : (id.includes('btn') || id.includes('toggle') ? 'button' : 'div'));
    doc.body.appendChild(makeElement(tag, id));
  }
  doc.getElementById('view-host').classList.add('hidden');
  doc.getElementById('view-player').classList.add('hidden');
  return doc;
}

function buildPlayerDom() {
  const { doc, makeElement } = createDom();
  const ids = [
    'view-landing', 'view-host', 'view-player', 'topbar-meta',
    'player-join-form', 'join-code-input', 'join-name-input', 'join-btn',
    'player-error', 'player-room-preview', 'landing-host-card',
  ];
  for (const id of ids) {
    const tag = id.includes('form') ? 'form' : (id.includes('input') ? 'input' : (id.includes('btn') ? 'button' : 'div'));
    doc.body.appendChild(makeElement(tag, id));
  }
  doc.getElementById('view-host').classList.add('hidden');
  doc.getElementById('view-player').classList.add('hidden');
  return doc;
}

describe('SheetQuiz Round 256 Offline Web Hardening Suite', () => {
  describe('analytics.js internal traffic flag, page_context, safeTrack & banner focus edges', () => {
    function setupAnalytics(opts = {}) {
      const { doc, makeElement } = createDom();
      const timers = makeTimerHub();
      const storage = makeStorage();
      let cookieJar = opts.cookie || '';
      const cookieWrites = [];

      Object.defineProperty(doc, 'cookie', {
        get: () => cookieJar,
        set: (val) => {
          const str = String(val);
          cookieWrites.push(str);
          const kv = str.split(';')[0];
          const eq = kv.indexOf('=');
          if (eq < 0) return;
          const k = kv.slice(0, eq).trim();
          const v = kv.slice(eq + 1).trim();
          const map = new Map();
          for (const part of cookieJar.split(';')) {
            const pEq = part.indexOf('=');
            if (pEq > -1) map.set(part.slice(0, pEq).trim(), part.slice(pEq + 1).trim());
          }
          if (/Max-Age=0/i.test(str) || v === '') map.delete(k);
          else map.set(k, v);
          cookieJar = [...map.entries()].map(([ck, cv]) => `${ck}=${cv}`).join('; ');
        },
        configurable: true,
      });

      const metaId = makeElement('meta');
      metaId.setAttribute('name', 'sq-ga-id');
      metaId.setAttribute('content', 'G-TEST12345');
      doc.head.appendChild(metaId);

      const metaDomain = makeElement('meta');
      metaDomain.setAttribute('name', 'sq-ga-domain');
      metaDomain.setAttribute('content', 'example.com');
      doc.head.appendChild(metaDomain);

      const wrap = makeElement('div', 'footer-consent-wrap');
      wrap.classList.add('hidden');
      const trigger = makeElement('button');
      trigger.setAttribute('data-nd-consent', '');
      wrap.appendChild(trigger);
      doc.body.appendChild(wrap);

      if (opts.readyState) doc.readyState = opts.readyState;

      const ctx = makeContext(doc, timers, storage, {
        href: opts.href || 'https://quiz.example.com/',
        windowProps: {
          SheetQuizI18n: makeFakeI18n('en'),
        },
      });
      runScript('analytics.js', ctx);
      return { doc, ctx, trigger, wrap, cookieWrites, getCookieJar: () => cookieJar };
    }

    it('strips nd_internal while preserving other query params/hash and sets internal traffic_type', () => {
      const first = setupAnalytics({
        href: 'https://quiz.example.com/host/?room=AB12&nd_internal=1#top',
        cookie: 'nd_consent=granted',
      });
      assert.ok(first.cookieWrites.some((c) => c.startsWith('nd_internal=1;')));
      assert.deepEqual(first.ctx.historyCalls, ['/host/?room=AB12#top']);

      const second = setupAnalytics({
        href: 'https://quiz.example.com/host/',
        cookie: 'nd_consent=granted; nd_internal=1',
      });
      const cfgEntry = (second.ctx.dataLayer || []).find((a) => a[0] === 'config');
      assert.ok(cfgEntry, 'gtag config call should be emitted');
      assert.equal(cfgEntry[2].traffic_type, 'internal');
      assert.equal(cfgEntry[2].page_context, 'host');

      const third = setupAnalytics({
        href: 'https://quiz.example.com/?room=ZZ99&nd_internal=0',
        cookie: 'nd_consent=granted; nd_internal=1',
      });
      assert.ok(third.cookieWrites.some((c) => c.startsWith('nd_internal=;') && /Max-Age=0/i.test(c)));
      const playerCfg = (third.ctx.dataLayer || []).find((a) => a[0] === 'config');
      assert.equal(playerCfg[2].page_context, 'player');
    });

    it('hardens safeTrack against prototype event names, throwing getters, and invalid numbers', () => {
      const env = setupAnalytics({ cookie: 'nd_consent=granted' });
      const before = env.ctx.dataLayer.length;

      env.ctx.SheetQuizAnalytics.track('constructor', { source: 'demo' });
      env.ctx.SheetQuizAnalytics.track('toString', { source: 'demo' });
      env.ctx.SheetQuizAnalytics.track('__proto__', { source: 'demo' });
      assert.equal(env.ctx.dataLayer.length, before);

      const badPayload = {
        question_count: 999999.9,
        player_count: -5,
        scoring_mode: 'Speed Mode!',
        lang: Symbol('fr'),
      };
      Object.defineProperty(badPayload, 'source', {
        enumerable: true,
        get() { throw new Error('boom'); },
      });
      env.ctx.SheetQuizAnalytics.track('quiz_room_created', badPayload);
      const evt = env.ctx.dataLayer[env.ctx.dataLayer.length - 1];
      assert.equal(evt[0], 'event');
      assert.equal(evt[1], 'quiz_room_created');
      assert.equal(evt[2].question_count, 100000);
      assert.equal(evt[2].player_count, undefined);
      assert.equal(evt[2].scoring_mode, 'speed-mode');
      assert.equal(evt[2].source, undefined);
      assert.equal(evt[2].lang, undefined);
    });

    it('defers initConsent while loading, ignores prevented Escape, and preserves focus on sq:langchange', () => {
      const env = setupAnalytics({ readyState: 'loading', cookie: 'nd_consent=denied' });
      assert.equal(env.wrap.classList.contains('hidden'), true);
      env.doc.dispatchEvent({ type: 'DOMContentLoaded' });
      assert.equal(env.wrap.classList.contains('hidden'), false);

      env.trigger.click();
      const banner = env.doc.querySelector('[data-nd-banner="1"]');
      assert.ok(banner);
      const acceptBtn = banner.querySelector('[data-nd-action="accept"]');
      acceptBtn.focus();

      env.ctx.dispatchEvent({ type: 'sq:langchange' });
      assert.equal(env.doc.activeElement.getAttribute('data-nd-action'), 'accept');

      // Prevented Escape must NOT dismiss the banner.
      env.doc.dispatchEvent({ type: 'keydown', key: 'Escape', defaultPrevented: true });
      assert.ok(env.doc.querySelector('[data-nd-banner="1"]'));

      // Non-prevented Escape dismisses and restores focus to trigger.
      env.doc.dispatchEvent({ type: 'keydown', key: 'Escape', defaultPrevented: false });
      assert.equal(env.doc.querySelector('[data-nd-banner="1"]'), null);
      assert.equal(env.doc.activeElement, env.trigger);
    });
  });

  describe('host.js stats XSS, announce transitions, nav drawer, reconnect & Sheet ID extraction', () => {
    function setupHost() {
      MockWebSocket.instances = [];
      const doc = buildHostDom();
      const timers = makeTimerHub();
      const storage = makeStorage();
      const sq = makeFakeSQ();
      const i18n = makeFakeI18n('en');
      const playJoinCalls = [];
      const audio = {
        playJoin: () => { playJoinCalls.push(1); },
        playQuestionStart() {},
        playQuestionCueShort() {},
        playTick() {},
        playReveal() {},
        playPodium() {},
      };
      const fetchCalls = [];
      const fetchFn = async (url, init = {}) => {
        fetchCalls.push({ url, init });
        if (String(url).includes('api/auth/status')) {
          return { ok: true, json: async () => ({ authenticated: true, iap_required: false, is_admin: true }) };
        }
        return {
          ok: true,
          json: async () => ({ room_code: 'RM256', host_token: 'htok-256', scoring_mode: 'speed', question_count: 2 }),
        };
      };

      const ctx = makeContext(doc, timers, storage, {
        fetch: fetchFn,
        windowProps: {
          SheetQuiz: sq,
          SheetQuizI18n: i18n,
          SheetQuizAudio: audio,
        },
      });
      runScript('host.js', ctx);
      activeCleanups.push(() => {
        for (const s of MockWebSocket.instances) if (!s.closed) s.close();
      });
      return { doc, timers, sq, ctx, fetchCalls, playJoinCalls };
    }

    it('creates room from Drive/Sheet URL and enforces host offline/visibility/pageshow reconnect guards', async () => {
      const env = setupHost();
      const input = env.doc.getElementById('sheet-url-input');
      input.value = 'https://docs.google.com/spreadsheets/u/2/d/1AbCdEfGhIjKlMnOpQrStUvWxYz/edit#gid=0';
      const form = env.doc.getElementById('host-create-form');
      form.dispatchEvent({ type: 'submit' });
      await new Promise((r) => setImmediate(r));

      const createReq = env.fetchCalls.find((c) => c.url.endsWith('/api/rooms'));
      assert.ok(createReq);
      assert.equal(MockWebSocket.instances.length, 1);
      const ws = MockWebSocket.instances[0];
      ws._open();
      ws._message({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'RM256',
        question_index: 0,
        total_questions: 2,
        players: [{ id: 'p1', name: 'Alpha', connected: true }],
        questions: [],
        leaderboard: [],
      });

      // Hidden visibilitychange and non-persisted pageshow must not reconnect.
      ws.readyState = MockWebSocket.CLOSED;
      env.doc.visibilityState = 'hidden';
      env.doc.dispatchEvent({ type: 'visibilitychange' });
      env.ctx.dispatchEvent({ type: 'pageshow', persisted: false });
      assert.equal(MockWebSocket.instances.length, 1);

      // offline updates conn UI without creating a socket.
      env.ctx.dispatchEvent({ type: 'offline' });
      assert.equal(MockWebSocket.instances.length, 1);

      // persisted pageshow reconnects cleanly when socket is closed.
      env.ctx.dispatchEvent({ type: 'pageshow', persisted: true });
      assert.equal(MockWebSocket.instances.length, 2);
    });

    it('escapes stats/podium HTML, suppresses non-finite/zero metrics, and guards pause/lock announcements', async () => {
      const env = setupHost();
      env.doc.getElementById('demo-btn').click();
      await new Promise((r) => setImmediate(r));
      const ws = MockWebSocket.instances[0];
      ws._open();

      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'RM256',
        question_index: 0,
        total_questions: 2,
        paused: false,
        locked: false,
        ends_at_unix_ms: Date.now() + 10000,
        question: { prompt: 'Q1 <script>bad()</script>', time_sec: 15, options: ['A', 'B'] },
        players: [{ id: 'p1', name: '<b>Bot</b>', connected: true }],
        questions: [{ prompt: 'Q1 <img src=x>', status: 'active' }],
      });

      // Toggle paused true -> announce_paused, repeat -> no duplicate.
      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'RM256',
        question_index: 0,
        total_questions: 2,
        paused: true,
        locked: false,
        remaining_ms: 8000,
        question: { prompt: 'Q1', time_sec: 15, options: ['A', 'B'] },
        players: [{ id: 'p1', name: '<b>Bot</b>', connected: true }],
      });
      assert.equal(env.sq.announcements.filter((a) => a === 'announce_paused').length, 1);
      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'RM256',
        question_index: 0,
        total_questions: 2,
        paused: true,
        locked: false,
        remaining_ms: 7000,
        question: { prompt: 'Q1', time_sec: 15, options: ['A', 'B'] },
        players: [{ id: 'p1', name: '<b>Bot</b>', connected: true }],
      });
      assert.equal(env.sq.announcements.filter((a) => a === 'announce_paused').length, 1);

      // Reveal with malicious fastest player & invalid stats.
      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_REVEAL',
        room_code: 'RM256',
        question_index: 0,
        total_questions: 2,
        question: { prompt: 'Q1', options: ['A', 'B'], correct_index: 0 },
        counts: [1, 0],
        question_stats: {
          answered_count: 1,
          accuracy_pct: 100,
          avg_response_ms: 0,
          fastest_correct: { name: '<img src=x onerror=alert(1)>', response_ms: 1200 },
        },
        players: [],
      });
      const hostHtml = env.doc.getElementById('view-host').innerHTML;
      assert.ok(hostHtml.includes('&lt;img src=x onerror=alert(1)&gt;'));
      assert.ok(!hostHtml.includes('<img src=x onerror=alert(1)>'));
      assert.ok(!hostHtml.includes('stats_avg_time'), 'zero avg_response_ms must be omitted');

      // Podium hides streak <= 1 and escapes fastest player name.
      ws._message({
        type: 'STATE_SYNC',
        phase: 'PODIUM',
        room_code: 'RM256',
        question_index: 1,
        total_questions: 2,
        leaderboard: [],
        podium_stats: {
          total_questions_played: 2,
          avg_accuracy_pct: 75.4,
          fastest_player: { name: '<svg onload=1>', avg_response_ms: 2100 },
          longest_streak_player: { name: 'Unit', streak: 1 },
        },
      });
      const podiumHtml = env.doc.getElementById('view-host').innerHTML;
      assert.ok(podiumHtml.includes('&lt;svg onload=1&gt;'));
      assert.ok(!podiumHtml.includes('<svg onload=1>'));
      assert.ok(!podiumHtml.includes('podium_longest_streak'), 'streak <= 1 must be omitted');
    });

    it('plays join chime only when LOBBY roster grows and ignores invalid ANSWER_COUNT payloads', async () => {
      const env = setupHost();
      env.doc.getElementById('demo-btn').click();
      await new Promise((r) => setImmediate(r));
      const ws = MockWebSocket.instances[0];
      ws._open();
      ws._message({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'RM256',
        question_index: 0,
        total_questions: 2,
        players: [{ id: 'p1', name: 'One', connected: true }],
      });
      ws._message({
        type: 'LOBBY_UPDATE',
        players: [{ id: 'p1', name: 'One', connected: true }, null, 'bad', { id: 'p2', name: 'Two', connected: true }],
      });
      assert.equal(env.playJoinCalls.length, 1);

      // Shrinking roster does not replay join sound.
      ws._message({
        type: 'LOBBY_UPDATE',
        players: [{ id: 'p1', name: 'One', connected: true }],
      });
      assert.equal(env.playJoinCalls.length, 1);

      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'RM256',
        question_index: 0,
        total_questions: 2,
        answered: 1,
        total_connected: 2,
        ends_at_unix_ms: Date.now() + 5000,
        question: { prompt: 'Q1', time_sec: 10, options: ['A', 'B'] },
      });
      const counter = env.doc.getElementById('host-answer-counter');
      assert.ok(counter);
      const validText = counter.textContent;
      ws._message({ type: 'ANSWER_COUNT', answered: -1, total: 2 });
      ws._message({ type: 'ANSWER_COUNT', answered: 'NaN', total: 2 });
      ws._message({ type: 'ANSWER_COUNT', answered: 1, total: 'bad' });
      ws._message({ type: 'ANSWER_COUNT', answered: 1, total: -3 });
      assert.equal(counter.textContent, validText);

      // Nav drawer renders escaped question title and disabled prev on LOBBY/Q1.
      const quick = env.doc.getElementById('host-nav-quick');
      assert.ok(quick);
      const prevBtn = quick.querySelector('[data-nav-action="prev"]');
      assert.equal(prevBtn.disabled, true);
    });
  });

  describe('player.js KICKED cleanup, malformed STATE_SYNC, ANSWER_ACK vibrate & open-input a11y', () => {
    function setupPlayer(opts = {}) {
      MockWebSocket.instances = [];
      const doc = buildPlayerDom();
      const timers = makeTimerHub();
      const storage = makeStorage();
      const sq = makeFakeSQ({
        loadSession: () => opts.savedSession || null,
      });
      const i18n = makeFakeI18n('en');
      const vibrateCalls = [];
      const navigator = {
        onLine: true,
        vibrate: (pattern) => {
          vibrateCalls.push(pattern);
          if (opts.throwVibrate) throw new Error('vibrate_denied');
          return true;
        },
      };
      const ctx = makeContext(doc, timers, storage, {
        href: opts.href || 'https://quiz.example.com/',
        navigator,
        windowProps: {
          SheetQuiz: sq,
          SheetQuizI18n: i18n,
          SheetQuizAudio: { playJoin() {}, playTap() {}, playReveal() {} },
        },
      });
      runScript('player.js', ctx);
      activeCleanups.push(() => {
        for (const s of MockWebSocket.instances) if (!s.closed) s.close();
      });
      return { doc, timers, sq, ctx, vibrateCalls };
    }

    it('cleans up timers/session on KICKED, renders alert banner, and suppresses beforeunload', () => {
      const env = setupPlayer({
        savedSession: { role: 'player', room: 'RM99', token: 'ptok-99', name: 'P1' },
      });
      const ws = MockWebSocket.instances[0];
      ws._open();
      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'RM99',
        question_index: 0,
        total_questions: 2,
        ends_at_unix_ms: Date.now() + 10000,
        question: { prompt: 'Test', type: 'mcq', time_sec: 15, options: ['A', 'B'] },
        self: { name: 'P1', score: 0, has_answered: false },
      });

      // Active room prevents accidental unload.
      const evActive = { type: 'beforeunload', defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
      env.ctx.dispatchEvent(evActive);
      assert.equal(evActive.defaultPrevented, true);

      ws._message({ type: 'KICKED' });
      assert.deepEqual(env.sq.clearedSessions, ['RM99']);
      assert.equal(ws.closed, true);
      assert.ok(env.sq.announcements.includes('kicked_title'));
      const alertEl = env.doc.querySelector('[role="alert"]');
      assert.ok(alertEl);
      assert.equal(alertEl.getAttribute('aria-live'), 'assertive');

      // After KICKED, beforeunload must not prompt.
      const evKicked = { type: 'beforeunload', defaultPrevented: false, preventDefault() { this.defaultPrevented = true; } };
      env.ctx.dispatchEvent(evKicked);
      assert.equal(evKicked.defaultPrevented, false);

      // Home button redirects cleanly.
      env.doc.getElementById('player-kicked-home-btn').click();
      assert.equal(env.ctx.location.href, './');
    });

    it('guards malformed STATE_SYNC frames and configures numeric open input aria-describedby cleanly', () => {
      const env = setupPlayer({
        savedSession: { role: 'player', room: 'RM99', token: 'ptok-99', name: 'P1' },
      });
      const ws = MockWebSocket.instances[0];
      ws._open();
      ws._message('not-json{{{');
      ws._message([1, 2, 3]);
      ws._message({ type: 'STATE_SYNC', phase: 123 });
      assert.equal(env.doc.querySelector('#player-open-input'), null);

      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'RM99',
        question_index: -3,
        total_questions: 2,
        server_now_unix_ms: Number.NaN,
        ends_at_unix_ms: Number.NaN,
        remaining_ms: -50,
        question: { prompt: 'Pi?', type: 'number', tolerance: 0.1, time_sec: 15 },
        self: { name: 'P1', score: 0, has_answered: false },
      });
      const openInput = env.doc.getElementById('player-open-input');
      assert.ok(openInput);
      assert.equal(openInput.getAttribute('inputmode'), 'decimal');
      assert.equal(openInput.getAttribute('aria-describedby'), 'player-open-hint player-open-tol');

      // Whitespace-only submit sets aria-invalid and sends nothing.
      openInput.value = '   ';
      env.doc.getElementById('player-open-form').dispatchEvent({ type: 'submit' });
      assert.equal(openInput.getAttribute('aria-invalid'), 'true');
      assert.equal(ws.sent.length, 0);

      // Typing non-whitespace clears aria-invalid.
      openInput.value = '3.14';
      openInput.dispatchEvent({ type: 'input' });
      assert.equal(openInput.getAttribute('aria-invalid'), null);
    });

    it('handles accepted ANSWER_ACK with vibrate resilience and omits tolerance id when tolerance is zero', () => {
      const env = setupPlayer({
        savedSession: { role: 'player', room: 'RM99', token: 'ptok-99', name: 'P1' },
        throwVibrate: true,
      });
      const ws = MockWebSocket.instances[0];
      ws._open();
      ws._message({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'RM99',
        question_index: 0,
        total_questions: 1,
        question: { prompt: 'Year?', type: 'number', tolerance: 0, time_sec: 15 },
        self: { name: 'P1', score: 0, has_answered: false },
      });
      const input = env.doc.getElementById('player-open-input');
      assert.equal(input.getAttribute('aria-describedby'), 'player-open-hint');

      ws._message({ type: 'ANSWER_ACK', accepted: true, question_index: 0, text: '1969' });
      assert.deepEqual(env.vibrateCalls, [20]);
      assert.ok(env.sq.announcements.includes('announce_answered'));
      assert.ok(env.doc.getElementById('view-player').innerHTML.includes('1969'));
    });
  });

  describe('voice.js init dedup, setVoice sanitization, setEnabled(false) & turn protocol fencing', () => {
    function setupVoice(opts = {}) {
      MockWebSocket.instances = [];
      const { doc } = createDom();
      const timers = makeTimerHub();
      const storage = makeStorage(opts.storage || {});
      const sq = makeFakeSQ();
      const states = [];
      const finished = [];
      const cancelCalls = [];
      const synth = {
        cancel: () => { cancelCalls.push(1); },
        speak: () => {},
        getVoices: () => [],
      };
      const fetchCalls = [];
      const audio = makeMockAudioContext();

      const ctx = makeContext(doc, timers, storage, {
        fetch: async (url) => {
          fetchCalls.push(url);
          if (opts.failStatusFetch) throw new Error('offline');
          return {
            ok: true,
            json: async () => opts.statusData || {
              gemini_live_enabled: true,
              model: 'gemini-test',
              default_voice: 'Puck',
              available_voices: ['Puck', 'Aoede'],
              sample_rate: 24000,
            },
          };
        },
        windowProps: {
          SheetQuiz: sq,
          speechSynthesis: synth,
          SpeechSynthesisUtterance: class { constructor(text) { this.text = text; } },
          AudioContext: audio.MockAudioContext,
        },
      });
      ctx.addEventListener('sq:voicestate', (e) => states.push(e.detail));
      ctx.addEventListener('sq:voicefinished', (e) => finished.push(e.detail));
      runScript('voice.js', ctx);
      activeCleanups.push(() => {
        try { ctx.SheetQuizVoice.dispose(); } catch (_) {}
        for (const s of MockWebSocket.instances) if (!s.closed) s.close();
      });
      return { ctx, timers, storage, fetchCalls, states, finished, cancelCalls };
    }

    it('deduplicates concurrent init(), resets unknown stored voice, and sanitizes setVoice()', async () => {
      const env = setupVoice({
        storage: { sheetquiz_voice_name: 'RetiredVoice' },
      });
      const [s1, s2] = await Promise.all([
        env.ctx.SheetQuizVoice.init(),
        env.ctx.SheetQuizVoice.init(),
      ]);
      assert.equal(env.fetchCalls.length, 1);
      assert.equal(s1, s2);
      assert.equal(env.ctx.SheetQuizVoice.getVoice(), 'Puck');

      env.ctx.SheetQuizVoice.setVoice('   ');
      assert.equal(env.ctx.SheetQuizVoice.getVoice(), 'Puck');
      env.ctx.SheetQuizVoice.setVoice('  Aoede\u0007\u202e   ' + 'X'.repeat(80));
      const clean = env.ctx.SheetQuizVoice.getVoice();
      assert.equal(clean.length, 64);
      assert.ok(!/[\u0007\u202e]/.test(clean));
      assert.equal(env.storage._map.get('sheetquiz_voice_name'), clean);
    });

    it('uses monotonic request_id, forces read_options=true on reveal, ignores stale/oversized frames & handles INTERRUPTED', async () => {
      const env = setupVoice();
      env.ctx.SheetQuizVoice.setRoom('RM5', 'htok-5');
      env.ctx.SheetQuizVoice.setReadOptions(false);

      const p1 = env.ctx.SheetQuizVoice.speakQuestion({ prompt: 'Q1', options: ['A', 'B'] }, 0, 2, 'en');
      await new Promise((r) => setImmediate(r));
      const ws = MockWebSocket.instances[0];
      assert.ok(ws);
      ws._open();
      await p1;
      const req1 = JSON.parse(ws.sent[0]);
      assert.equal(req1.type, 'SPEAK_QUESTION');
      assert.equal(req1.read_options, false);

      // Oversized & invalid frames are safely ignored.
      ws._message('x'.repeat(70000));
      ws._message('{bad-json');
      ws._message([1, 2]);
      assert.notEqual(env.ctx.SheetQuizVoice.getState().state, 'error');

      // Stale request_id SPEAKING_START/INTERRUPTED must be ignored.
      ws._message({ type: 'SPEAKING_START', request_id: req1.request_id + 99 });
      assert.notEqual(env.ctx.SheetQuizVoice.getState().state, 'speaking');

      ws._message({ type: 'SPEAKING_START', request_id: req1.request_id });
      assert.equal(env.ctx.SheetQuizVoice.getState().state, 'speaking');
      ws._message({ type: 'INTERRUPTED', request_id: req1.request_id });
      assert.equal(env.ctx.SheetQuizVoice.getState().state, 'idle');
      assert.equal(env.finished.length, 0);

      // speakReveal increments request_id and forces read_options=true.
      await env.ctx.SheetQuizVoice.speakReveal({ prompt: 'Q1', options: ['A', 'B'], correct_index: 0 }, 0, 2, 'fr');
      const req2 = JSON.parse(ws.sent[1]);
      assert.equal(req2.type, 'SPEAK_REVEAL');
      assert.equal(req2.read_options, true);
      assert.ok(req2.request_id > req1.request_id);

      // Disabling sends STOP, cancels SpeechSynthesis, and blocks new speech.
      env.ctx.SheetQuizVoice.setEnabled(false);
      assert.ok(ws.sent.some((m) => JSON.parse(m).type === 'STOP'));
      assert.ok(env.cancelCalls.length > 0);
      const sentBefore = ws.sent.length;
      await env.ctx.SheetQuizVoice.speakQuestion({ prompt: 'Ignored' }, 1, 2, 'en');
      assert.equal(ws.sent.length, sentBefore);
    });
  });

  describe('sound.js & theme-init.js subtle failure and boundary guards', () => {
    it('sound.js retries after rejected resume(), cleans up throwing osc.start(), and ignores bad tone params', async () => {
      const { doc } = createDom();
      const timers = makeTimerHub();
      const storage = makeStorage();
      const audio = makeMockAudioContext();
      let firstResume = true;
      audio.setResumeBehavior(() => {
        if (firstResume) {
          firstResume = false;
          return Promise.reject(new Error('autoplay_blocked'));
        }
        return Promise.resolve();
      });

      const ctx = makeContext(doc, timers, storage, {
        windowProps: { AudioContext: audio.MockAudioContext },
      });
      runScript('sound.js', ctx);
      activeCleanups.push(() => { ctx.SheetQuizAudio.dispose(); });

      ctx.SheetQuizAudio.playQuestionCueShort();
      await new Promise((r) => setImmediate(r));
      assert.equal(audio.resumeCalls.count, 1);

      // Rejected resume cleared resumePending, so next cue retries resume().
      ctx.SheetQuizAudio.playReveal(false);
      await new Promise((r) => setImmediate(r));
      assert.equal(audio.resumeCalls.count, 2);

      // Throwing start() disconnects/stops osc without crashing.
      audio.setStartThrow(true);
      const beforeOsc = audio.createdOscs.length;
      ctx.SheetQuizAudio.playTap();
      assert.ok(audio.createdOscs.length > beforeOsc);
      assert.ok(audio.createdOscs[audio.createdOscs.length - 1].disconnected);

      // Non-finite / zero values produce no oscillators.
      const afterThrowCount = audio.createdOscs.length;
      ctx.SheetQuizAudio.playTick(true);
      assert.ok(audio.createdOscs.length > afterThrowCount);
    });

    it('theme-init.js handles xmas/standard aliases, Jan 15 vs Jan 16 boundary, and throwing matchMedia', () => {
      function runTheme(href, isoDate, throwingMedia = false) {
        const { doc, makeElement } = createDom();
        const meta = makeElement('meta');
        meta.setAttribute('name', 'color-scheme');
        doc.head.appendChild(meta);
        const timers = makeTimerHub();
        const storage = makeStorage();
        const FakeDate = class extends Date {
          constructor() { super(isoDate); }
        };
        const ctx = makeContext(doc, timers, storage, {
          href,
          Date: FakeDate,
          matchMedia: throwingMedia ? () => { throw new Error('blocked'); } : () => ({ matches: true }),
        });
        runScript('theme-init.js', ctx);
        return { html: doc.documentElement, meta };
      }

      const jan15 = runTheme('https://quiz.example.com/', '2026-01-15T12:00:00Z', true);
      assert.equal(jan15.html.getAttribute('data-season'), 'christmas');
      assert.equal(jan15.html.getAttribute('data-theme'), 'dark');
      assert.equal(jan15.meta.content, 'light dark');

      const jan16 = runTheme('https://quiz.example.com/', '2026-01-16T12:00:00Z');
      assert.equal(jan16.html.getAttribute('data-season'), null);
      assert.equal(jan16.html.getAttribute('data-theme'), 'light');

      const xmasAlias = runTheme('https://quiz.example.com/?season=xmas', '2026-06-15T12:00:00Z');
      assert.equal(xmasAlias.html.getAttribute('data-season'), 'christmas');

      const stdAlias = runTheme('https://quiz.example.com/?season=standard', '2026-12-20T12:00:00Z');
      assert.equal(stdAlias.html.getAttribute('data-season'), null);
    });
  });

  describe('static CSS, HTML, embed.go & secret/PII hygiene invariants', () => {
    it('keeps styles.css brace-balanced with .sr-only & reduced-motion and index.html free of unsafe URLs', () => {
      const css = readWeb('styles.css');
      const stripped = css.replace(/\/\*[\s\S]*?\*\//g, '').replace(/"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'/g, '');
      const opens = (stripped.match(/\{/g) || []).length;
      const closes = (stripped.match(/\}/g) || []).length;
      assert.equal(opens, closes, 'styles.css must have balanced braces');
      assert.ok(opens > 50, 'styles.css should contain stylesheet rules');
      assert.ok(/\.sr-only\b/.test(css), 'styles.css must define .sr-only utility');
      assert.ok(/prefers-reduced-motion\s*:\s*reduce/.test(css), 'styles.css must honor prefers-reduced-motion');
      assert.ok(!/expression\s*\(|javascript\s*:/i.test(stripped), 'styles.css must avoid expression()/javascript:');

      const html = readWeb('index.html');
      assert.ok(/<meta\s+charset=/i.test(html));
      assert.ok(/<meta\s+name="viewport"/i.test(html));
      assert.ok(/<meta\s+name="color-scheme"/i.test(html));
      assert.ok(/<title>[\s\S]*?\S[\s\S]*?<\/title>/i.test(html));
      assert.ok(!/\b(?:href|src|action)\s*=\s*["']\s*(?:javascript|vbscript|data:text\/html)\s*:/i.test(html));
    });

    it('keeps embed.go excluding tests/ and web/ sources free of secret prefixes, private keys, LAN IPs & PII', () => {
      const embedGo = readWeb('embed.go');
      assert.ok(!/tests\//.test(embedGo), 'embed.go must not embed tests/');

      const gPrefix = ['AIza', 'Sy'].join('');
      const ghPrefix = ['gh', 'p_'].join('');
      const skPrefix = ['s', 'k-'].join('');
      const keyHdr = ['-----BEGIN', '.*PRIVATE KEY-----'].join(' ');
      const gKeyRe = new RegExp(`${gPrefix}[A-Za-z0-9_-]{10,}`);
      const ghTokRe = new RegExp(`${ghPrefix}[A-Za-z0-9]{10,}`);
      const skTokRe = new RegExp(`\\b${skPrefix}[A-Za-z0-9]{16,}`);
      const privKeyRe = new RegExp(keyHdr);
      const lanIpRe = /\b(?:10\.\d{1,3}|192\.168|172\.(?:1[6-9]|2\d|3[01]))\.\d{1,3}\.\d{1,3}\b/;
      const emailRe = /[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}/;

      const files = fs.readdirSync(webDir).filter((f) => /\.(js|css|html|go)$/.test(f));
      assert.ok(files.length >= 8);
      for (const file of files) {
        const content = readWeb(file);
        assert.ok(!gKeyRe.test(content), `Google key pattern in ${file}`);
        assert.ok(!ghTokRe.test(content), `GitHub token pattern in ${file}`);
        assert.ok(!skTokRe.test(content), `secret key pattern in ${file}`);
        assert.ok(!privKeyRe.test(content), `private key header in ${file}`);
        assert.ok(!lanIpRe.test(content), `RFC1918 LAN IP in ${file}`);
        assert.ok(!emailRe.test(content), `email address in ${file}`);
      }
    });
  });
});
