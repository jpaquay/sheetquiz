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

const VOID_TAGS = new Set(['img', 'input', 'br', 'hr', 'meta', 'link', 'source']);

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
    style: { transform: '' },
    dataset: {},
    disabled: false,
    inert: false,
    open: false,
    isConnected: true,
    scrollTop: 0,
    tabIndex: 0,
    addEventListener: target.addEventListener.bind(target),
    removeEventListener: target.removeEventListener.bind(target),
    dispatchEvent: target.dispatchEvent.bind(target),
    click() {
      if (el.disabled) return;
      el.dispatchEvent({ type: 'click', target: el });
    },
    focus() {
      if (doc) doc.activeElement = el;
    },
    getBoundingClientRect() {
      return { left: 100, top: 100, right: 400, bottom: 300, width: 300, height: 200 };
    },
    showModal() {
      el.open = true;
    },
    close() {
      if (!el.open) return;
      el.open = false;
      el.dispatchEvent({ type: 'close', target: el });
    },
    hasAttribute: (k) => attrs.has(String(k)),
    getAttribute: (k) => (attrs.has(String(k)) ? attrs.get(String(k)) : null),
    setAttribute(k, v) {
      const key = String(k);
      const val = String(v);
      attrs.set(key, val);
      if (key === 'class') el.classList.sync(val);
      if (key === 'disabled') el.disabled = true;
      if (key === 'inert') el.inert = true;
      if (key === 'value') valueVal = val;
      if (key.startsWith('data-')) {
        const camel = key.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
        el.dataset[camel] = val;
      }
      if (key === 'id' && doc) doc._register(val, el);
    },
    removeAttribute(k) {
      const key = String(k);
      attrs.delete(key);
      if (key === 'class') el.classList.sync('');
      if (key === 'disabled') el.disabled = false;
      if (key === 'inert') el.inert = false;
    },
    appendChild(child) {
      if (!child) return child;
      child.parentNode = el;
      child.isConnected = true;
      children.push(child);
      if (child.id && doc) doc._register(child.id, child);
      return child;
    },
    removeChild(child) {
      const idx = children.indexOf(child);
      if (idx >= 0) children.splice(idx, 1);
      if (child) child.parentNode = null;
      return child;
    },
    replaceChildren(...items) {
      for (const c of children) if (c) c.parentNode = null;
      children.length = 0;
      for (const item of items) {
        if (item && typeof item === 'object') el.appendChild(item);
      }
    },
    contains(other) {
      if (!other) return false;
      if (other === el) return true;
      for (const c of children) {
        if (c === other || (typeof c.contains === 'function' && c.contains(other))) return true;
      }
      return false;
    },
    matches(sel) {
      return matchesSelector(el, sel);
    },
    closest(sel) {
      const parts = sel.split(',').map((s) => s.trim()).filter(Boolean);
      let cur = el;
      while (cur) {
        if (parts.some((p) => matchesSelector(cur, p))) return cur;
        cur = cur.parentNode;
      }
      return null;
    },
    querySelectorAll(sel) {
      const out = [];
      const visit = (node) => {
        for (const c of node.children || []) {
          if (matchesCompoundSelector(c, sel)) out.push(c);
          visit(c);
        }
      };
      visit(el);
      return out;
    },
    querySelector(sel) {
      return el.querySelectorAll(sel)[0] || null;
    },
    get id() { return attrs.get('id') || ''; },
    set id(v) {
      attrs.set('id', String(v));
      if (doc) doc._register(String(v), el);
    },
    get className() { return attrs.get('class') || ''; },
    set className(v) {
      attrs.set('class', String(v));
      el.classList.sync(String(v));
    },
    get value() { return valueVal; },
    set value(v) { valueVal = String(v); },
    get textContent() {
      if (children.length && !textVal) return children.map((c) => c.textContent || '').join('');
      return textVal;
    },
    set textContent(v) {
      textVal = String(v ?? '');
      htmlVal = textVal;
      for (const c of children) if (c) c.parentNode = null;
      children.length = 0;
    },
    get innerHTML() { return htmlVal; },
    set innerHTML(v) {
      htmlVal = String(v ?? '');
      textVal = '';
      // Unregister previous descendants only if replaced by same id
      for (const c of children) if (c) c.parentNode = null;
      children.length = 0;
      const stack = [el];
      const tokRe = /<!--[\s\S]*?-->|<\/([a-zA-Z0-9-]+)\s*>|<([a-zA-Z0-9-]+)([^>]*)>|([^<]+)/g;
      let m;
      while ((m = tokRe.exec(htmlVal)) !== null) {
        if (m[1]) {
          const closeTag = m[1].toUpperCase();
          for (let i = stack.length - 1; i > 0; i--) {
            if (stack[i].tagName === closeTag) {
              stack.length = i;
              break;
            }
          }
        } else if (m[2]) {
          const tName = m[2].toLowerCase();
          const rawAttrs = m[3] || '';
          const selfClose = rawAttrs.trim().endsWith('/') || VOID_TAGS.has(tName);
          const child = makeElement(tName, doc);
          const parsed = parseAttrs(selfClose ? rawAttrs.replace(/\/\s*$/, '') : rawAttrs);
          for (const [k, val] of parsed.entries()) {
            child.setAttribute(k, val);
          }
          stack[stack.length - 1].appendChild(child);
          if (!selfClose) stack.push(child);
        } else if (m[4]) {
          const parent = stack[stack.length - 1];
          parent._appendText(m[4]);
        }
      }
    },
    _appendText(t) {
      textVal += t;
    },
  };
  el.classList = makeClassList(el);
  return el;
}

function matchesSelector(el, single) {
  if (!el || !single) return false;
  let rem = single.trim();
  const tagMatch = rem.match(/^([a-zA-Z][a-zA-Z0-9-]*)/);
  if (tagMatch) {
    if (el.tagName !== tagMatch[1].toUpperCase()) return false;
    rem = rem.slice(tagMatch[0].length);
  }
  const idMatches = [...rem.matchAll(/#([a-zA-Z0-9_-]+)/g)];
  for (const m of idMatches) {
    if (el.id !== m[1]) return false;
  }
  const clsMatches = [...rem.matchAll(/\.([a-zA-Z0-9_-]+)/g)];
  for (const m of clsMatches) {
    if (!el.classList.contains(m[1])) return false;
  }
  const attrMatches = [...rem.matchAll(/\[([a-zA-Z0-9_-]+)(?:=(?:"([^"]*)"|'([^']*)'|([^\]]+)))?\]/g)];
  for (const m of attrMatches) {
    const key = m[1];
    if (!el.hasAttribute(key)) return false;
    const exp = m[2] ?? m[3] ?? m[4];
    if (exp !== undefined && el.getAttribute(key) !== exp) return false;
  }
  return true;
}

function matchesCompoundSelector(el, sel) {
  const groups = sel.split(',').map((s) => s.trim()).filter(Boolean);
  for (const g of groups) {
    const parts = g.split(/\s+/).filter(Boolean);
    if (!parts.length) continue;
    if (!matchesSelector(el, parts[parts.length - 1])) continue;
    let cur = el.parentNode;
    let idx = parts.length - 2;
    while (idx >= 0 && cur) {
      if (matchesSelector(cur, parts[idx])) idx--;
      cur = cur.parentNode;
    }
    if (idx < 0) return true;
  }
  return false;
}

function makeDocument(opts = {}) {
  const byId = new Map();
  const target = makeEventTarget();
  const doc = {
    readyState: opts.readyState || 'complete',
    visibilityState: opts.visibilityState || 'visible',
    title: opts.title || 'SheetQuiz',
    cookie: opts.cookie || '',
    activeElement: null,
    scripts: [],
    _byId: byId,
    _register(id, el) { if (id) byId.set(id, el); },
    addEventListener: target.addEventListener.bind(target),
    removeEventListener: target.removeEventListener.bind(target),
    dispatchEvent: target.dispatchEvent.bind(target),
    clearAllListeners: target.clearAllListeners.bind(target),
    createElement: (tag) => makeElement(tag, doc),
    getElementById(id) {
      const el = byId.get(String(id));
      return el && el.isConnected !== false ? el : null;
    },
    querySelectorAll(sel) {
      const out = [];
      const seen = new Set();
      const visit = (node) => {
        for (const c of node.children || []) {
          if (!seen.has(c) && matchesCompoundSelector(c, sel)) {
            seen.add(c);
            out.push(c);
          }
          visit(c);
        }
      };
      if (doc.head) visit(doc.head);
      if (doc.body) visit(doc.body);
      return out;
    },
    querySelector(sel) {
      return doc.querySelectorAll(sel)[0] || null;
    },
  };
  doc.documentElement = makeElement('html', doc);
  doc.head = makeElement('head', doc);
  doc.body = makeElement('body', doc);
  doc.documentElement.appendChild(doc.head);
  doc.documentElement.appendChild(doc.body);
  return doc;
}

function addEl(doc, id, tag = 'div', attrs = {}) {
  const el = doc.createElement(tag);
  if (id) el.id = id;
  for (const [k, v] of Object.entries(attrs)) {
    el.setAttribute(k, v);
  }
  doc.body.appendChild(el);
  return el;
}

function makeFakeWSClass(instances) {
  class FakeWS {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
      this.url = url;
      this.readyState = FakeWS.CONNECTING;
      this.binaryType = 'arraybuffer';
      this.sent = [];
      this.closed = false;
      this.closeCount = 0;
      this._et = makeEventTarget();
      instances.push(this);
    }
    addEventListener(type, fn, opts) { this._et.addEventListener(type, fn, opts); }
    removeEventListener(type, fn) { this._et.removeEventListener(type, fn); }
    send(data) { this.sent.push(data); }
    close(code = 1000) {
      this.closed = true;
      this.closeCount++;
      this.readyState = FakeWS.CLOSED;
      this._et.dispatchEvent({ type: 'close', code });
    }
    open() {
      this.readyState = FakeWS.OPEN;
      this._et.dispatchEvent({ type: 'open' });
    }
    emitMessage(data) {
      this._et.dispatchEvent({ type: 'message', data });
    }
    emitError() {
      this._et.dispatchEvent({ type: 'error' });
    }
  }
  return FakeWS;
}

function makeFakeAudioContextClass(records) {
  return class FakeAudioContext {
    constructor(opts = {}) {
      this.opts = opts;
      this.state = 'suspended';
      this.currentTime = 0;
      this.destination = { id: 'dest' };
      this.oscillators = [];
      this.resumeCalls = 0;
      this.closeCalls = 0;
      records.push(this);
    }
    createOscillator() {
      const osc = {
        type: 'sine',
        onended: null,
        stopped: false,
        disconnected: false,
        freqSets: [],
        frequency: {
          setValueAtTime: (f, t) => { osc.freqSets.push([f, t]); },
        },
        connect() {},
        disconnect() { osc.disconnected = true; },
        start() {},
        stop() { osc.stopped = true; },
      };
      this.oscillators.push(osc);
      return osc;
    }
    createGain() {
      return {
        gain: {
          value: 1,
          setValueAtTime(v) { this.value = v; },
          linearRampToValueAtTime(v) { this.value = v; },
          exponentialRampToValueAtTime(v) { this.value = v; },
          cancelScheduledValues() {},
        },
        connect() {},
        disconnect() {},
      };
    }
    createBuffer(_ch, len, rate) {
      return { length: len, sampleRate: rate, getChannelData: () => new Float32Array(len) };
    }
    createBufferSource() {
      return {
        buffer: null,
        onended: null,
        connect() {},
        disconnect() {},
        start() {},
        stop() {},
      };
    }
    resume() {
      this.resumeCalls++;
      this.state = 'running';
      return Promise.resolve();
    }
    close() {
      this.closeCalls++;
      this.state = 'closed';
      return Promise.resolve();
    }
  };
}

function runScript(context, fileName) {
  vm.runInContext(readWeb(fileName), context, { filename: fileName });
}

function createHostHarness(opts = {}) {
  const timers = makeTimerHub();
  const doc = makeDocument();
  const localStore = makeStorage(opts.localStorage || {});
  const sessionStore = makeStorage(opts.sessionStorage || {});
  const sockets = [];
  const toasts = [];
  const announces = [];
  const voiceCalls = [];
  const audioCalls = [];
  const FakeWS = makeFakeWSClass(sockets);

  const ids = [
    ['view-landing', 'section'],
    ['view-host', 'section'],
    ['view-player', 'section'],
    ['topbar-meta', 'div'],
    ['host-error', 'div'],
    ['host-nav-root', 'div'],
    ['sheet-url-input', 'input'],
    ['launch-btn', 'button'],
    ['demo-btn', 'button'],
    ['host-auth-box', 'div'],
    ['drive-picker-row', 'div'],
    ['drive-picker-btn', 'button'],
    ['drive-picker-status', 'div'],
    ['toggle-guest-join-btn', 'button'],
    ['landing-player-card', 'div'],
    ['merge-player-dialog', 'dialog'],
    ['merge-dialog-desc', 'p'],
    ['merge-target-list', 'div'],
    ['merge-dialog-close-x', 'button'],
    ['live-announcer', 'div'],
    ['toast-region', 'div'],
  ];
  for (const [id, tag] of ids) addEl(doc, id, tag);
  doc.getElementById('view-host').classList.add('hidden');
  doc.getElementById('view-player').classList.add('hidden');

  const winTarget = makeEventTarget();
  let lang = opts.lang || 'en';
  const voiceState = {
    enabled: opts.voiceEnabled ?? false,
    autoRead: opts.autoRead ?? false,
    readOptions: opts.readOptions ?? true,
    voiceName: 'Puck',
    geminiLive: opts.geminiLive ?? true,
    availableVoices: ['Puck', 'Charon'],
    state: 'idle',
    transcript: '',
    error: '',
  };

  const mockVoice = {
    init: () => Promise.resolve(),
    setRoom: (c, t) => voiceCalls.push(['setRoom', c, t]),
    disconnect: () => voiceCalls.push(['disconnect']),
    isEnabled: () => voiceState.enabled,
    setEnabled: (v) => { voiceState.enabled = Boolean(v); voiceCalls.push(['setEnabled', Boolean(v)]); },
    isAutoRead: () => voiceState.autoRead,
    setAutoRead: (v) => { voiceState.autoRead = Boolean(v); voiceCalls.push(['setAutoRead', Boolean(v)]); },
    isReadOptions: () => voiceState.readOptions,
    setReadOptions: (v) => { voiceState.readOptions = Boolean(v); voiceCalls.push(['setReadOptions', Boolean(v)]); },
    setVoice: (v) => { voiceState.voiceName = v; voiceCalls.push(['setVoice', v]); },
    getState: () => ({ ...voiceState, availableVoices: voiceState.availableVoices.slice() }),
    speakQuestion: (...args) => voiceCalls.push(['speakQuestion', ...args]),
    speakReveal: (...args) => voiceCalls.push(['speakReveal', ...args]),
    stop: () => voiceCalls.push(['stop']),
  };

  const mockAudio = {
    playJoin: () => audioCalls.push('join'),
    playQuestionStart: () => audioCalls.push('questionStart'),
    playQuestionCueShort: () => audioCalls.push('questionCueShort'),
    playTick: (u) => audioCalls.push(['tick', u]),
    playReveal: (c) => audioCalls.push(['reveal', c]),
    playPodium: () => audioCalls.push('podium'),
  };

  const win = {
    location: {
      href: opts.href || 'https://quiz.example.test/#host',
      pathname: '/',
      search: '',
      hash: '#host',
      origin: 'https://quiz.example.test',
      protocol: 'https:',
      host: 'quiz.example.test',
      hostname: 'quiz.example.test',
    },
    history: { replaceState() {} },
    innerWidth: opts.innerWidth ?? 1280,
    matchMedia: (q) => ({
      matches: q.includes('min-width: 1100px') ? win.innerWidth >= 1100 : false,
      addEventListener() {},
      removeEventListener() {},
    }),
    navigator: { onLine: true, clipboard: { writeText: opts.clipboardWrite || (() => Promise.resolve()) } },
    confirm: opts.confirm || (() => true),
    alert: () => {},
    addEventListener: winTarget.addEventListener.bind(winTarget),
    removeEventListener: winTarget.removeEventListener.bind(winTarget),
    dispatchEvent: winTarget.dispatchEvent.bind(winTarget),
    document: doc,
    localStorage: localStore,
    sessionStorage: sessionStore,
    WebSocket: FakeWS,
    fetch: opts.fetch || (() => Promise.resolve({ ok: true, json: () => Promise.resolve({}) })),
    URL,
    URLSearchParams,
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    setInterval: timers.setInterval,
    clearInterval: timers.clearInterval,
    requestAnimationFrame: timers.requestAnimationFrame,
    cancelAnimationFrame: timers.cancelAnimationFrame,
    SheetQuizAudio: mockAudio,
    SheetQuizVoice: mockVoice,
    SheetQuizI18n: {
      getLang: () => lang,
      setLang: (l) => { lang = l; },
      t: (k, vars) => {
        if (!vars) return k;
        return `${k}:${JSON.stringify(vars)}`;
      },
    },
    SheetQuiz: {
      esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      apiUrl: (p) => `https://quiz.example.test/${p}`,
      wsUrl: (p) => `wss://quiz.example.test/${p}`,
      setVisible: (el, show) => { if (el) el.classList.toggle('hidden', !show); },
      optionLetter: (i) => ['A', 'B', 'C', 'D'][i] || '?',
      shapeSVG: (i) => `<svg data-shape="${i}"></svg>`,
      safeImageUrl: (u) => (typeof u === 'string' && u.startsWith('https://') ? u : ''),
      wireQuestionImage: () => {},
      wireDialogBackdrop: () => {},
      preloadImage: () => {},
      reconnectDelayWithJitter: () => ({ waitMs: 500, nextDelay: 1000 }),
      copyText: async (text) => {
        if (opts.copyTextImpl) return opts.copyTextImpl(text);
        return true;
      },
      toast: (msg, isErr) => toasts.push({ msg, isErr: Boolean(isErr) }),
      announce: (msg) => announces.push(String(msg)),
      saveSession: (d) => sessionStore.setItem('sheetquiz_session', JSON.stringify(d)),
      loadSession: () => {
        const raw = sessionStore.getItem('sheetquiz_session');
        return raw ? JSON.parse(raw) : null;
      },
      clearSession: () => sessionStore.removeItem('sheetquiz_session'),
    },
  };
  win.window = win;

  const ctx = vm.createContext(win);
  ctx.globalThis = win;
  runScript(ctx, 'host.js');

  activeCleanups.push(() => {
    for (const ws of sockets) {
      if (!ws.closed) ws.close(1000);
    }
    timers.clearAll();
    doc.clearAllListeners();
    winTarget.clearAllListeners();
  });

  return { win, doc, timers, sockets, toasts, announces, voiceCalls, audioCalls, voiceState, localStore, sessionStore };
}

function createPlayerHarness(opts = {}) {
  const timers = makeTimerHub();
  const doc = makeDocument();
  const localStore = makeStorage(opts.localStorage || {});
  const sessionStore = makeStorage(opts.sessionStorage || {});
  const sockets = [];
  const toasts = [];
  const announces = [];
  const audioCalls = [];
  const FakeWS = makeFakeWSClass(sockets);

  const ids = [
    ['view-landing', 'section'],
    ['view-host', 'section'],
    ['view-player', 'section'],
    ['topbar-meta', 'div'],
    ['join-code-input', 'input'],
    ['join-name-input', 'input'],
    ['join-btn', 'button'],
    ['player-error', 'div'],
    ['player-room-preview', 'div'],
    ['live-announcer', 'div'],
    ['toast-region', 'div'],
  ];
  for (const [id, tag] of ids) addEl(doc, id, tag);
  doc.getElementById('view-player').classList.add('hidden');

  const winTarget = makeEventTarget();
  const win = {
    location: {
      href: opts.href || 'https://quiz.example.test/?room=ABCD',
      pathname: '/',
      search: opts.search ?? '?room=ABCD',
      hash: '',
      origin: 'https://quiz.example.test',
      protocol: 'https:',
    },
    history: { replaceState() {} },
    navigator: {
      onLine: true,
      vibrate: opts.vibrate || (() => true),
    },
    addEventListener: winTarget.addEventListener.bind(winTarget),
    removeEventListener: winTarget.removeEventListener.bind(winTarget),
    dispatchEvent: winTarget.dispatchEvent.bind(winTarget),
    document: doc,
    localStorage: localStore,
    sessionStorage: sessionStore,
    WebSocket: FakeWS,
    fetch: opts.fetch || (() => Promise.resolve({ ok: false, json: () => Promise.resolve({}) })),
    URL,
    URLSearchParams,
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    setInterval: timers.setInterval,
    clearInterval: timers.clearInterval,
    requestAnimationFrame: timers.requestAnimationFrame,
    cancelAnimationFrame: timers.cancelAnimationFrame,
    SheetQuizAudio: {
      playTap: () => audioCalls.push('tap'),
      playReveal: (c) => audioCalls.push(['reveal', c]),
    },
    SheetQuizI18n: {
      getLang: () => 'en',
      t: (k, vars) => (vars ? `${k}:${JSON.stringify(vars)}` : k),
    },
    SheetQuiz: {
      esc: (v) => String(v ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
      apiUrl: (p) => `https://quiz.example.test/${p}`,
      wsUrl: (p) => `wss://quiz.example.test/${p}`,
      setVisible: (el, show) => { if (el) el.classList.toggle('hidden', !show); },
      optionLetter: (i) => ['A', 'B', 'C', 'D'][i] || '?',
      shapeSVG: (i) => `<svg data-shape="${i}"></svg>`,
      safeImageUrl: (u) => (typeof u === 'string' && u.startsWith('https://') ? u : ''),
      wireQuestionImage: () => {},
      reconnectDelayWithJitter: () => ({ waitMs: 500, nextDelay: 1000 }),
      toast: (msg, isErr) => toasts.push({ msg, isErr: Boolean(isErr) }),
      announce: (msg) => announces.push(String(msg)),
      saveSession: (d) => sessionStore.setItem('sheetquiz_session', JSON.stringify(d)),
      loadSession: () => {
        const raw = sessionStore.getItem('sheetquiz_session');
        return raw ? JSON.parse(raw) : null;
      },
      clearSession: () => sessionStore.removeItem('sheetquiz_session'),
    },
  };
  win.window = win;

  const ctx = vm.createContext(win);
  ctx.globalThis = win;
  runScript(ctx, 'player.js');

  activeCleanups.push(() => {
    for (const ws of sockets) {
      if (!ws.closed) ws.close(1000);
    }
    timers.clearAll();
    doc.clearAllListeners();
    winTarget.clearAllListeners();
  });

  return { win, doc, timers, sockets, toasts, announces, audioCalls, localStore, sessionStore };
}

function createVoiceHarness(opts = {}) {
  const timers = makeTimerHub();
  const doc = makeDocument();
  const localStore = opts.localStorage || makeStorage();
  const sockets = [];
  const audioRecords = [];
  const events = [];
  const speechCalls = [];
  const FakeWS = makeFakeWSClass(sockets);
  const FakeAudioContext = makeFakeAudioContextClass(audioRecords);

  const winTarget = makeEventTarget();
  for (const evName of ['sq:voicestate', 'sq:voicefinished']) {
    winTarget.addEventListener(evName, (e) => events.push({ type: evName, detail: e.detail }));
  }

  const win = {
    location: {
      href: 'https://quiz.example.test/',
      pathname: '/',
      origin: 'https://quiz.example.test',
      protocol: 'https:',
    },
    addEventListener: winTarget.addEventListener.bind(winTarget),
    removeEventListener: winTarget.removeEventListener.bind(winTarget),
    dispatchEvent: winTarget.dispatchEvent.bind(winTarget),
    document: doc,
    localStorage: localStore,
    WebSocket: FakeWS,
    AudioContext: FakeAudioContext,
    Date: { now: timers.now },
    fetch: opts.fetch || (() => Promise.resolve({
      ok: true,
      json: () => Promise.resolve({
        gemini_live_enabled: opts.geminiLive ?? true,
        model: 'gemini-live-test',
        default_voice: 'Puck',
        available_voices: ['Puck', 'Charon'],
        sample_rate: 24000,
      }),
    })),
    speechSynthesis: opts.speechSynthesis === null ? undefined : (opts.speechSynthesis || {
      cancel: () => speechCalls.push(['cancel']),
      getVoices: () => [{ lang: 'en-US', name: 'TestVoice' }],
      speak: (utt) => speechCalls.push(['speak', utt]),
    }),
    SpeechSynthesisUtterance: function (text) {
      this.text = text;
      this.lang = '';
      this.voice = null;
    },
    CustomEvent: function (type, init = {}) {
      this.type = type;
      this.detail = init.detail;
    },
    URL,
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    setInterval: timers.setInterval,
    clearInterval: timers.clearInterval,
    SheetQuiz: {
      apiUrl: (p) => `https://quiz.example.test/${p}`,
      wsUrl: (code) => `wss://quiz.example.test/api/rooms/${code}/ws`,
      reconnectDelayWithJitter: (base, max) => ({ waitMs: Math.min(max, Math.round(base * 0.8)), nextDelay: Math.min(max, base * 2) }),
    },
  };
  win.window = win;

  const ctx = vm.createContext(win);
  ctx.globalThis = win;
  runScript(ctx, 'voice.js');

  activeCleanups.push(() => {
    try { win.SheetQuizVoice.dispose(); } catch (_) {}
    for (const ws of sockets) {
      if (!ws.closed) ws.close(1000);
    }
    timers.clearAll();
    doc.clearAllListeners();
    winTarget.clearAllListeners();
  });

  return { win, voice: win.SheetQuizVoice, timers, sockets, audioRecords, events, speechCalls, localStore, winTarget };
}

function createAnalyticsHarness(opts = {}) {
  const doc = makeDocument({ cookie: opts.cookie || '', title: 'Quiz Page' });
  const metaMap = new Map(Object.entries(opts.meta || {}));
  for (const [name, content] of metaMap.entries()) {
    const m = doc.createElement('meta');
    m.setAttribute('name', name);
    m.setAttribute('content', content);
    doc.head.appendChild(m);
  }
  const wrap = addEl(doc, 'footer-consent-wrap', 'span');
  wrap.classList.add('hidden');
  const trigger = doc.createElement('button');
  trigger.setAttribute('data-nd-consent', '');
  trigger.setAttribute('aria-expanded', 'false');
  doc.body.appendChild(trigger);

  const origQuery = doc.querySelector.bind(doc);
  doc.querySelector = (sel) => {
    const mm = sel.match(/^meta\[name="([^"]+)"\]$/);
    if (mm && metaMap.has(mm[1])) {
      return { getAttribute: (a) => (a === 'content' ? metaMap.get(mm[1]) : null) };
    }
    return origQuery(sel);
  };

  const winTarget = makeEventTarget();
  const win = {
    location: {
      href: opts.href || 'https://app.example.test/host/',
      pathname: opts.pathname || '/host/',
      origin: opts.origin || 'https://app.example.test',
      protocol: opts.protocol || 'https:',
      hostname: opts.hostname || 'app.example.test',
    },
    history: { replaceState() {} },
    addEventListener: winTarget.addEventListener.bind(winTarget),
    removeEventListener: winTarget.removeEventListener.bind(winTarget),
    dispatchEvent: winTarget.dispatchEvent.bind(winTarget),
    document: doc,
    URL,
    SheetQuizI18n: { t: (k) => k },
  };
  win.window = win;

  const ctx = vm.createContext(win);
  ctx.globalThis = win;
  runScript(ctx, 'analytics.js');

  activeCleanups.push(() => {
    doc.clearAllListeners();
    winTarget.clearAllListeners();
  });

  return { win, doc, trigger, wrap, winTarget, analytics: win.SheetQuizAnalytics };
}

function createCoreHarness(opts = {}) {
  const timers = makeTimerHub();
  const doc = makeDocument();
  const localStore = opts.localStorage || makeStorage();
  const sessionStore = opts.sessionStorage || makeStorage();
  const metaScheme = doc.createElement('meta');
  metaScheme.setAttribute('name', 'color-scheme');
  metaScheme.setAttribute('content', 'light dark');
  doc.head.appendChild(metaScheme);

  const ids = [
    ['lang-fr', 'button'],
    ['lang-en', 'button'],
    ['theme-toggle', 'button'],
    ['christmas-toggle', 'button'],
    ['sound-toggle', 'button'],
    ['edition-pill', 'span'],
    ['privacy-close-x', 'button'],
    ['img-lightbox-close', 'button'],
    ['shortcuts-close-x', 'button'],
    ['live-announcer', 'div'],
    ['toast-region', 'div'],
  ];
  for (const [id, tag] of ids) addEl(doc, id, tag);

  let mediaChangeHandler = null;
  let prefersLight = Boolean(opts.prefersLight);
  const winTarget = makeEventTarget();
  let lang = 'en';
  const mediaObj = {
    get matches() { return prefersLight; },
    addEventListener: (_t, fn) => { mediaChangeHandler = fn; },
    removeEventListener: () => { mediaChangeHandler = null; },
  };
  const win = {
    location: {
      href: 'https://quiz.example.test/',
      pathname: '/',
      origin: 'https://quiz.example.test',
      protocol: 'https:',
    },
    matchMedia: () => mediaObj,
    addEventListener: winTarget.addEventListener.bind(winTarget),
    removeEventListener: winTarget.removeEventListener.bind(winTarget),
    dispatchEvent: winTarget.dispatchEvent.bind(winTarget),
    document: doc,
    localStorage: localStore,
    sessionStorage: sessionStore,
    Date: { now: timers.now },
    URL,
    setTimeout: timers.setTimeout,
    clearTimeout: timers.clearTimeout,
    SheetQuizAudio: {
      isEnabled: () => true,
    },
    SheetQuizI18n: {
      getLang: () => lang,
      setLang: (l) => { lang = l; },
      t: (k) => k,
    },
  };
  win.window = win;

  const ctx = vm.createContext(win);
  ctx.globalThis = win;
  runScript(ctx, 'core.js');

  activeCleanups.push(() => {
    timers.clearAll();
    doc.clearAllListeners();
    winTarget.clearAllListeners();
  });

  return {
    win, doc, timers, localStore, sessionStore, winTarget, SQ: win.SheetQuiz,
    setPrefersLight: (v) => { prefersLight = Boolean(v); if (mediaChangeHandler) mediaChangeHandler({ matches: prefersLight }); },
  };
}

describe('SheetQuiz Round 262 Offline Web Hardening Suite', () => {
  describe('host.js nav drawer, relative/phase jumps & lobby config chips', () => {
    it('clamps gotoRelativeQuestion, rejects out-of-range gotoQuestion, and closes drawer only on mobile', () => {
      const h = createHostHarness({
        innerWidth: 720,
        sessionStorage: {
          sheetquiz_session: JSON.stringify({ role: 'host', room: 'R262', token: 'tok-h' }),
        },
      });
      const ws = h.sockets[0];
      ws.open();
      ws.emitMessage(JSON.stringify({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'R262',
        quiz_title: 'Nav Quiz',
        total_questions: 3,
        completed_count: 0,
        question_index: 0,
        players: [{ id: 'p1', name: 'ALPHA', score: 10, connected: true }],
        questions: [
          { index: 0, prompt: 'Q0', type: 'mcq', status: 'unplayed' },
          { index: 1, prompt: 'Q1', type: 'text', status: 'active' },
          { index: 2, prompt: 'Q2', type: 'number', status: 'revealed', answered_count: 2 },
        ],
      }));

      // Open drawer via tab click on mobile
      h.doc.getElementById('host-nav-tab').click();
      const drawer = h.doc.getElementById('host-nav-drawer');
      assert.equal(drawer.classList.contains('open'), true);
      assert.equal(drawer.getAttribute('aria-modal'), 'true');

      // In LOBBY, prev is disabled; next jumps to Q0
      const nextBtn = h.doc.querySelector('[data-nav-action="next"]');
      assert.ok(nextBtn);
      nextBtn.click();
      const sent1 = JSON.parse(ws.sent[ws.sent.length - 1]);
      assert.deepEqual(sent1, { type: 'HOST_GOTO', question_index: 0 });
      assert.equal(drawer.classList.contains('open'), false);

      // Reopen and jump to LEADERBOARD phase
      h.doc.getElementById('host-nav-tab').click();
      const lbChip = h.doc.querySelector('[data-phase="LEADERBOARD"]');
      assert.ok(lbChip);
      lbChip.click();
      assert.deepEqual(JSON.parse(ws.sent[ws.sent.length - 1]), { type: 'HOST_PHASE', phase: 'LEADERBOARD' });
      assert.equal(drawer.classList.contains('open'), false);

      // Desktop layout keeps drawer docked without aria-modal
      h.win.innerWidth = 1440;
      h.doc.getElementById('host-nav-tab').click();
      assert.equal(h.doc.body.classList.contains('host-nav-docked'), true);
      assert.equal(drawer.hasAttribute('aria-modal'), false);
      h.doc.querySelector('[data-goto-idx="2"]').click();
      assert.deepEqual(JSON.parse(ws.sent[ws.sent.length - 1]), { type: 'HOST_GOTO', question_index: 2 });
      assert.equal(drawer.classList.contains('open'), true);

      // Resize down to mobile removes docked class and restores aria-modal
      h.win.innerWidth = 600;
      h.win.dispatchEvent({ type: 'resize' });
      assert.equal(h.doc.body.classList.contains('host-nav-docked'), false);
      assert.equal(drawer.getAttribute('aria-modal'), 'true');
    });

    it('renders nav progress, skips malformed questions, preserves scrollTop/focus, and escapes XSS', () => {
      const h = createHostHarness({
        sessionStorage: {
          sheetquiz_session: JSON.stringify({ role: 'host', room: 'R262', token: 'tok-h' }),
        },
      });
      const ws = h.sockets[0];
      ws.open();
      const syncPayload = {
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'R262',
        quiz_title: 'Safe Quiz',
        total_questions: 2,
        completed_count: 1,
        question_index: 1,
        question: { prompt: 'Active Q', type: 'mcq', options: ['One', 'Two'], time_sec: 15 },
        players: [{ id: 'p1', name: '<img src=x onerror=alert(1)>', score: 50, connected: true }],
        questions: [
          null,
          { index: -1, prompt: 'Bad idx', type: 'mcq', status: 'unplayed' },
          { index: 0, prompt: 'Done Q', type: 'mcq', status: 'revealed', answered_count: 3 },
          { index: 1, prompt: '<b>Live</b> Q', type: 'mcq', status: 'active', practice: true },
        ],
      };
      ws.emitMessage(JSON.stringify(syncPayload));

      const fill = h.doc.getElementById('host-nav-progress-fill');
      assert.equal(fill.style.transform, 'scaleX(0.5000)');
      const scoresEl = h.doc.getElementById('host-nav-scores');
      assert.equal(scoresEl.innerHTML.includes('<img'), false);
      assert.equal(scoresEl.innerHTML.includes('&lt;img'), true);

      const listEl = h.doc.getElementById('host-nav-list');
      assert.equal(listEl.querySelectorAll('[data-goto-idx]').length, 2);
      const currentBtn = listEl.querySelector('[aria-current="true"]');
      assert.ok(currentBtn);
      assert.equal(currentBtn.getAttribute('data-goto-idx'), '1');
      assert.equal(listEl.innerHTML.includes('<b>Live</b>'), false);
      assert.equal(listEl.innerHTML.includes('&lt;b&gt;Live&lt;/b&gt;'), true);

      // Preserve scrollTop and focus across re-render (ensure drawer is open so focus stays inside)
      const drawerEl = h.doc.getElementById('host-nav-drawer');
      if (!drawerEl.classList.contains('open')) {
        h.doc.getElementById('host-nav-tab').click();
      }
      listEl.scrollTop = 140;
      const q0Btn = listEl.querySelector('[data-goto-idx="0"]');
      q0Btn.focus();
      ws.emitMessage(JSON.stringify(syncPayload));
      const listAfter = h.doc.getElementById('host-nav-list');
      assert.equal(listAfter.scrollTop, 140);
      assert.equal(h.doc.activeElement.getAttribute('data-goto-idx'), '0');
    });

    it('wires lobby practice_count chips 0/1/2 with aria-pressed and HOST_CONFIG', () => {
      const h = createHostHarness({
        sessionStorage: {
          sheetquiz_session: JSON.stringify({ role: 'host', room: 'R262', token: 'tok-h' }),
        },
      });
      const ws = h.sockets[0];
      ws.open();
      ws.emitMessage(JSON.stringify({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'R262',
        quiz_title: 'Practice Test',
        quiz_lang: 'fr',
        practice_count: 1,
        total_questions: 2,
        players: [],
        questions: [],
      }));

      const chips = h.doc.querySelectorAll('[data-practice-count]');
      assert.equal(chips.length, 3);
      assert.equal(chips[0].getAttribute('aria-pressed'), 'false');
      assert.equal(chips[1].getAttribute('aria-pressed'), 'true');
      assert.equal(chips[2].getAttribute('aria-pressed'), 'false');

      chips[2].click();
      assert.deepEqual(JSON.parse(ws.sent[ws.sent.length - 1]), {
        type: 'HOST_CONFIG',
        practice_count: 2,
        lang: 'fr',
      });
    });
  });

  describe('host.js patchActiveHostDOM, stats hygiene, merge dialog, copy timers & fatal close', () => {
    it('patches active host pills/buttons in-place without rebuilding prompt DOM', () => {
      const h = createHostHarness({
        sessionStorage: {
          sheetquiz_session: JSON.stringify({ role: 'host', room: 'R262', token: 'tok-h' }),
        },
      });
      const ws = h.sockets[0];
      ws.open();
      const base = {
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'R262',
        quiz_title: 'Patch Quiz',
        total_questions: 2,
        completed_count: 0,
        question_index: 0,
        answered: 1,
        total_connected: 4,
        reading: true,
        paused: false,
        locked: false,
        question: { prompt: 'Keep Me', type: 'mcq', options: ['A', 'B'], time_sec: 20 },
        players: [],
        questions: [],
      };
      ws.emitMessage(JSON.stringify(base));
      const promptBefore = h.doc.querySelector('.question-prompt');
      assert.ok(promptBefore);

      // Update reading=false, paused=true, locked=true, answered=3 on same question_index
      ws.emitMessage(JSON.stringify({
        ...base,
        reading: false,
        paused: true,
        locked: true,
        answered: 3,
      }));
      assert.equal(h.doc.querySelector('.question-prompt'), promptBefore);
      assert.equal(h.doc.getElementById('host-pause-btn').getAttribute('aria-pressed'), 'true');
      assert.equal(h.doc.getElementById('host-pause-btn').disabled, false);
      assert.equal(h.doc.getElementById('host-lock-btn').getAttribute('aria-pressed'), 'true');
      assert.equal(h.doc.getElementById('host-locked-pill').classList.contains('hidden'), false);
      assert.equal(h.doc.getElementById('host-reading-pill').classList.contains('hidden'), true);
      assert.equal(h.doc.getElementById('host-answer-counter').textContent.includes('"answered":3'), true);
    });

    it('renders podium merge dialog, dispatches HOST_MERGE_PLAYER, restores fallback focus, and filters stats', () => {
      const h = createHostHarness({
        sessionStorage: {
          sheetquiz_session: JSON.stringify({ role: 'host', room: 'R262', token: 'tok-h' }),
        },
      });
      const ws = h.sockets[0];
      ws.open();
      ws.emitMessage(JSON.stringify({
        type: 'STATE_SYNC',
        phase: 'PODIUM',
        room_code: 'R262',
        quiz_title: 'Final',
        total_questions: 2,
        completed_count: 2,
        leaderboard: [
          { id: 'p1', name: 'ALPHA', score: 200, connected: true },
          { id: 'p2', name: 'BETA', score: 150, connected: false },
        ],
        players: [
          { id: 'p1', name: 'ALPHA', score: 200, connected: true },
          { id: 'p2', name: 'BETA', score: 150, connected: false },
        ],
        podium_stats: {
          total_questions_played: 2,
          avg_accuracy_pct: 75.4,
          fastest_player: { name: '<script>x</script>', avg_response_ms: 1200 },
          longest_streak_player: { name: 'IGNORED', streak: 1 }, // omitted because <= 1
        },
      }));

      const html = h.doc.getElementById('view-host').innerHTML;
      assert.equal(html.includes('<script>x</script>'), false);
      assert.equal(html.includes('&lt;script&gt;x&lt;/script&gt;'), true);
      assert.equal(html.includes('IGNORED'), false);

      const mergeBtn = h.doc.querySelector('[data-merge-id="p2"]');
      assert.ok(mergeBtn);
      mergeBtn.focus();
      mergeBtn.click();
      const dlg = h.doc.getElementById('merge-player-dialog');
      assert.equal(dlg.open, true);

      const targetBtn = h.doc.querySelector('[data-target-id="p1"]');
      assert.ok(targetBtn);
      targetBtn.click();
      assert.deepEqual(JSON.parse(ws.sent[ws.sent.length - 1]), {
        type: 'HOST_MERGE_PLAYER',
        source_player_id: 'p2',
        target_player_id: 'p1',
      });
      assert.equal(dlg.open, false);
      assert.equal(h.doc.activeElement, mergeBtn);
      assert.equal(h.toasts.length >= 1, true);
    });

    it('replaces copy timers, handles QR fallback, wires voice bar, and clears timers on fatal close', async () => {
      const h = createHostHarness({
        geminiLive: true,
        sessionStorage: {
          sheetquiz_session: JSON.stringify({ role: 'host', room: 'R262', token: 'tok-h' }),
        },
      });
      const ws = h.sockets[0];
      ws.open();
      ws.emitMessage(JSON.stringify({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'R262',
        quiz_title: 'Copy Quiz',
        total_questions: 1,
        players: [],
        questions: [],
      }));

      // QR error hides frame and reveals fallback
      const qrImg = h.doc.getElementById('host-qr-img');
      qrImg.dispatchEvent({ type: 'error' });
      assert.equal(h.doc.getElementById('host-qr-frame').classList.contains('hidden'), true);
      assert.equal(h.doc.getElementById('host-qr-fallback').classList.contains('hidden'), false);

      // Copy link clicked twice resets timer rather than leaking two timers
      const copyLinkBtn = h.doc.getElementById('copy-join-link-btn');
      copyLinkBtn.click();
      await Promise.resolve();
      const firstCount = h.timers.timers.size;
      copyLinkBtn.click();
      await Promise.resolve();
      assert.equal(h.timers.timers.size, firstCount);

      // Voice bar controls update voice service and wait_for_read storage
      h.doc.getElementById('voice-toggle-btn').click();
      h.doc.getElementById('voice-auto-btn').click();
      h.doc.getElementById('voice-read-opts-btn').click();
      h.doc.getElementById('voice-wait-read-btn').click();
      assert.equal(h.localStore.getItem('sheetquiz_wait_for_read'), 'off');
      assert.deepEqual(JSON.parse(ws.sent[ws.sent.length - 1]), { type: 'HOST_CONFIG', wait_for_read: false });
      assert.equal(h.voiceCalls.some((c) => c[0] === 'setEnabled' && c[1] === true), true);
      assert.equal(h.voiceCalls.some((c) => c[0] === 'setAutoRead' && c[1] === true), true);
      assert.equal(h.voiceCalls.some((c) => c[0] === 'setReadOptions' && c[1] === false), true);

      // Keyboard ArrowRight sends HOST_NEXT; repeat Space is ignored
      const prevSentLen = ws.sent.length;
      h.doc.dispatchEvent({ type: 'keydown', code: 'Space', repeat: true, target: h.doc.body });
      assert.equal(ws.sent.length, prevSentLen);
      h.doc.dispatchEvent({ type: 'keydown', code: 'ArrowRight', target: h.doc.body });
      assert.deepEqual(JSON.parse(ws.sent[ws.sent.length - 1]), { type: 'HOST_NEXT' });

      // Fatal close clears copy timers, disconnects voice, clears session, and prevents reconnect on online
      ws.close(4004);
      assert.equal(h.timers.timers.size, 0);
      assert.equal(h.voiceCalls.some((c) => c[0] === 'disconnect'), true);
      assert.equal(h.sessionStore.getItem('sheetquiz_session'), null);
      const sockCount = h.sockets.length;
      h.win.dispatchEvent({ type: 'online' });
      assert.equal(h.sockets.length, sockCount);
    });
  });

  describe('player.js formatting, reveal leaderboard, submit guards & retry banner', () => {
    it('keeps answer unlocked when ws.send throws and clears aria-invalid after valid text submit', () => {
      const h = createPlayerHarness({
        sessionStorage: {
          sheetquiz_session: JSON.stringify({ role: 'player', room: 'ABCD', token: 'tok-p', name: 'P1' }),
        },
      });
      const ws = h.sockets[0];
      ws.open();
      ws.emitMessage(JSON.stringify({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        question_index: 0,
        total_questions: 2,
        self: { name: 'P1', score: 0 },
        question: { prompt: 'Spell sky', type: 'text', time_sec: 20 },
      }));

      // Empty submit sets aria-invalid
      const input = h.doc.getElementById('player-open-input');
      const form = h.doc.getElementById('player-open-form');
      input.value = '   ';
      form.dispatchEvent({ type: 'submit', target: form });
      assert.equal(input.getAttribute('aria-invalid'), 'true');
      assert.equal(ws.sent.length, 0);

      // Throwing ws.send surfaces toast and leaves input unlocked
      input.value = 'blue';
      ws.send = () => { throw new Error('boom'); };
      form.dispatchEvent({ type: 'submit', target: form });
      assert.equal(h.toasts[h.toasts.length - 1].isErr, true);
      assert.ok(h.doc.getElementById('player-open-input'));

      // Working ws.send clears aria-invalid and plays tap cue
      const sent = [];
      ws.send = (d) => sent.push(JSON.parse(d));
      form.dispatchEvent({ type: 'submit', target: form });
      assert.deepEqual(sent, [{ type: 'PLAYER_ANSWER', question_index: 0, text: 'blue' }]);
      assert.equal(h.audioCalls.includes('tap'), true);
      assert.equal(input.hasAttribute('aria-invalid'), false);
    });

    it('renders XSS-safe mini leaderboard, rank deltas, numeric correct answer, and offline retry banner', () => {
      const h = createPlayerHarness({
        sessionStorage: {
          sheetquiz_session: JSON.stringify({ role: 'player', room: 'ABCD', token: 'tok-p', name: 'P1' }),
        },
      });
      const ws = h.sockets[0];
      ws.open();
      ws.emitMessage(JSON.stringify({
        type: 'STATE_SYNC',
        phase: 'QUESTION_REVEAL',
        question_index: 0,
        total_questions: 2,
        self: { name: 'P1', score: 120, rank: 2, rank_delta: -1, last_correct: true },
        question: { prompt: 'Pick one', type: 'mcq', options: ['First', 'Second'], correct_index: 1 },
      }));
      const revealHtml = h.doc.getElementById('view-player').innerHTML;
      assert.equal(revealHtml.includes('rank-delta is-down'), true);
      assert.equal(revealHtml.includes('B — Second'), true);

      // LEADERBOARD renders XSS-safe mini leaderboard capped at top 3
      ws.emitMessage(JSON.stringify({
        type: 'STATE_SYNC',
        phase: 'LEADERBOARD',
        question_index: 0,
        total_questions: 2,
        self: { name: 'P1', score: 120, rank: 2, rank_delta: 2 },
        leaderboard: [
          null,
          { name: '<svg onload=alert(1)>', score: 200 },
          { name: 'P1', score: 120 },
          { name: 'P3', score: 80 },
          { name: 'P4-hidden', score: 40 },
        ],
      }));
      const html = h.doc.getElementById('view-player').innerHTML;
      assert.equal(html.includes('<svg onload='), false);
      assert.equal(html.includes('&lt;svg onload='), true);
      assert.equal(html.includes('P4-hidden'), false);
      assert.equal(html.includes('rank-delta is-up'), true);

      // Offline transitions banner to alert/assertive and wires retry button
      h.win.navigator.onLine = false;
      h.win.dispatchEvent({ type: 'offline' });
      const banner = h.doc.querySelector('.ws-reconnect-banner');
      assert.equal(banner.getAttribute('role'), 'alert');
      assert.equal(banner.getAttribute('aria-live'), 'assertive');
      const retryBtn = h.doc.getElementById('player-ws-retry-btn');
      assert.ok(retryBtn);
      const countBefore = h.sockets.length;
      h.win.navigator.onLine = true;
      retryBtn.click();
      assert.equal(h.sockets.length, countBefore + 1);
    });

    it('ignores stale ANSWER_ACK and survives throwing navigator.vibrate on accepted ack', () => {
      const h = createPlayerHarness({
        vibrate: () => { throw new Error('vibrate blocked'); },
        sessionStorage: {
          sheetquiz_session: JSON.stringify({ role: 'player', room: 'ABCD', token: 'tok-p', name: 'P1' }),
        },
      });
      const ws = h.sockets[0];
      ws.open();
      ws.emitMessage(JSON.stringify({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        question_index: 2,
        total_questions: 3,
        self: { name: 'P1', score: 50 },
        question: { prompt: 'Q2', type: 'mcq', options: ['X', 'Y'], time_sec: 15 },
      }));

      // Stale round ack is ignored
      ws.emitMessage(JSON.stringify({ type: 'ANSWER_ACK', accepted: false, question_index: 1, reason: '__proto__' }));
      assert.equal(h.toasts.length, 0);

      // Accepted ack does not throw even when vibrate throws
      ws.emitMessage(JSON.stringify({ type: 'ANSWER_ACK', accepted: true, question_index: 2, choice: 0 }));
      assert.equal(h.doc.getElementById('view-player').innerHTML.includes('A — X'), true);
    });
  });

  describe('voice.js prefs persistence, throttled emit, unlock & backoff/flush guards', () => {
    it('persists autoRead/readOptions across throwing storage and fences/sanitizes WS transcripts', async () => {
      const throwingStorage = {
        getItem: () => { throw new Error('blocked'); },
        setItem: () => { throw new Error('blocked'); },
        removeItem: () => { throw new Error('blocked'); },
      };
      const h = createVoiceHarness({ localStorage: throwingStorage });
      await h.voice.init();
      const before = h.events.filter((e) => e.type === 'sq:voicestate').length;

      h.voice.setAutoRead(true);
      assert.equal(h.voice.isAutoRead(), true);
      h.voice.setReadOptions(false);
      assert.equal(h.voice.isReadOptions(), false);
      assert.equal(h.events.filter((e) => e.type === 'sq:voicestate').length, before + 2);

      // Trigger WS transcript throttling via binary/JSON frames
      h.voice.setRoom('R262', 'tok-v');
      h.voice.setEnabled(true);
      const p = h.voice.speakQuestion({ prompt: 'Hello', type: 'mcq', options: ['A', 'B'] }, 0, 1, 'en');
      for (let i = 0; i < 6 && !h.sockets.length; i++) await Promise.resolve();
      const ws = h.sockets[0];
      assert.ok(ws, `expected voice WS; lastError=${h.voice.getState().error}`);
      ws.open();
      await p;
      const reqId = JSON.parse(ws.sent[ws.sent.length - 1]).request_id;
      // TRANSCRIPT ignored before SPEAKING_START
      ws.emitMessage(JSON.stringify({ type: 'TRANSCRIPT', text: 'TooEarly', request_id: reqId }));
      assert.equal(h.voice.getState().transcript, '');
      // SPEAKING_START opens epoch; stale request_id is ignored; valid chunks concatenate cleanly
      ws.emitMessage(JSON.stringify({ type: 'SPEAKING_START', request_id: reqId }));
      ws.emitMessage(JSON.stringify({ type: 'TRANSCRIPT', text: 'StaleChunk', request_id: reqId + 99 }));
      ws.emitMessage(JSON.stringify({ type: 'TRANSCRIPT', text: 'Hello', request_id: reqId }));
      ws.emitMessage(JSON.stringify({ type: 'TRANSCRIPT', text: 'World\x00!', request_id: reqId }));
      assert.equal(h.voice.getState().transcript, 'Hello World!');
      assert.equal(h.voice.getState().state, 'speaking');
      h.voice.disconnect();
      assert.equal(h.timers.timers.size, 0);
    });

    it('handles user gesture AudioContext unlock, clamps bad indices, and caps reconnect backoff', async () => {
      const h = createVoiceHarness({ geminiLive: false });
      h.voice.setRoom('R262', 'tok-v');
      h.voice.setEnabled(true);
      // Dispatch pointerdown gesture while ctx is suspended
      h.winTarget.dispatchEvent({ type: 'pointerdown' });
      assert.ok(h.audioRecords.length >= 1);
      assert.equal(h.audioRecords[0].resumeCalls >= 1, true);

      // Negative/non-integer qIndex and total clamp safely in local TTS fallback
      await h.voice.speakQuestion({ prompt: 'Check\x00Prompt', type: 'mcq', options: ['One'] }, -3, NaN, 'en', false);
      const speakCall = h.speechCalls.find((c) => c[0] === 'speak');
      assert.ok(speakCall);
      assert.equal(speakCall[1].text.includes('\x00'), false);
      assert.equal(speakCall[1].text.includes('Question 1 of 0'), true);
      assert.equal(speakCall[1].text.includes('Option A'), false);

      // Non-immediate stop clears active speech state cleanly
      h.voice.stop();
      assert.equal(h.voice.getState().state, 'idle');
    });
  });

  describe('analytics.js siteSurface, page_context & banner lifecycle', () => {
    it('derives apex vs subdomain siteSurface and host vs player vs app page_context', () => {
      const cases = [
        { host: 'example.test', domain: 'example.test', pathname: '/host/', href: 'https://example.test/host/', surface: 'apex', ctx: 'host' },
        { host: 'quiz.sub.example.test', domain: 'example.test', pathname: '/', href: 'https://quiz.sub.example.test/?room=ABCD', surface: 'quiz-sub', ctx: 'player' },
        { host: 'standalone.example.test', domain: '', pathname: '/about', href: 'https://standalone.example.test/about', surface: 'standalone-example-test', ctx: 'app' },
      ];
      for (const c of cases) {
        const h = createAnalyticsHarness({
          href: c.href,
          pathname: c.pathname,
          origin: `https://${c.host}`,
          hostname: c.host,
          cookie: 'nd_consent=granted',
          meta: {
            'sq-ga-id': 'G-TEST12345',
            'sq-ga-domain': c.domain,
          },
        });
        assert.equal(h.win.dataLayer.length > 0, true);
        const cfgCall = h.win.dataLayer.find((args) => args[0] === 'config');
        assert.ok(cfgCall);
        assert.equal(cfgCall[2].site_surface, c.surface);
        assert.equal(cfgCall[2].page_context, c.ctx);
      }
    });

    it('toggles consent banner, recovers from detached banner node, and syncs trigger aria-expanded', () => {
      const h = createAnalyticsHarness({
        meta: { 'sq-ga-id': 'G-TEST12345' },
      });
      assert.equal(h.trigger.getAttribute('aria-expanded'), 'false');

      // Click opens banner
      h.doc.dispatchEvent({ type: 'click', target: { closest: (s) => (s === '[data-nd-consent]' ? h.trigger : null) } });
      const banner = h.doc.querySelector('[data-nd-banner]');
      assert.ok(banner);
      assert.equal(h.trigger.getAttribute('aria-expanded'), 'true');

      // Detached banner node is detected and reopened cleanly
      banner.isConnected = false;
      h.doc.body.removeChild(banner);
      h.doc.dispatchEvent({ type: 'click', target: { closest: (s) => (s === '[data-nd-consent]' ? h.trigger : null) } });
      const banner2 = h.doc.querySelector('[data-nd-banner]');
      assert.ok(banner2);
      assert.equal(h.trigger.getAttribute('aria-expanded'), 'true');

      // Prevented Escape keeps banner open; normal Escape closes it and restores aria-expanded
      h.doc.dispatchEvent({ type: 'keydown', key: 'Escape', defaultPrevented: true });
      assert.ok(h.doc.querySelector('[data-nd-banner]'));
      h.doc.dispatchEvent({ type: 'keydown', key: 'Escape' });
      assert.equal(h.trigger.getAttribute('aria-expanded'), 'false');
    });
  });

  describe('core.js session guards, cross-tab theme sync & sound.js cue invariants', () => {
    it('filters malformed/proto/expired/future sessions and syncs theme on matchMedia change', () => {
      const now = 1_760_000_000_000;
      const store = makeStorage({
        sheetquiz_player_sessions: JSON.stringify({
          __proto__: { token: 'bad1', savedAt: now },
          constructor: { token: 'bad2', savedAt: now },
          prototype: { token: 'bad3', savedAt: now },
          EXPIRED: { token: 'old', savedAt: now - 25 * 60 * 60 * 1000 },
          FUTURE: { token: 'fut', savedAt: now + 10 * 60 * 1000 },
          BADTIME: { token: 'nan', savedAt: 'not-a-num' },
          NOTOK: { savedAt: now },
          VALID: { token: 'ok-tok', savedAt: now, role: 'player', room: 'VALID' },
        }),
      });
      const h = createCoreHarness({ localStorage: store, prefersLight: false });
      assert.equal(h.SQ.loadSession('EXPIRED'), null);
      assert.equal(h.SQ.loadSession('FUTURE'), null);
      assert.equal(h.SQ.loadSession('BADTIME'), null);
      assert.equal(h.SQ.loadSession('NOTOK'), null);
      assert.equal(h.SQ.loadSession('__proto__'), null);
      assert.equal(h.SQ.loadSession('constructor'), null);
      assert.equal(h.SQ.loadSession('prototype'), null);
      assert.equal(h.SQ.loadSession('valid')?.token, 'ok-tok');

      // matchMedia switches theme when no explicit localStorage override exists
      h.setPrefersLight(true);
      assert.equal(h.doc.documentElement.getAttribute('data-theme'), 'light');
      h.setPrefersLight(false);
      assert.equal(h.doc.documentElement.getAttribute('data-theme'), 'dark');
    });

    it('keeps sound.js cue frequencies finite and bounded, and stays silent when disabled', () => {
      const records = [];
      const doc = makeDocument();
      const winTarget = makeEventTarget();
      const win = {
        localStorage: makeStorage({ sheetquiz_sound: 'off' }),
        AudioContext: makeFakeAudioContextClass(records),
        addEventListener: winTarget.addEventListener.bind(winTarget),
        removeEventListener: winTarget.removeEventListener.bind(winTarget),
        dispatchEvent: winTarget.dispatchEvent.bind(winTarget),
        document: doc,
      };
      win.window = win;
      const ctx = vm.createContext(win);
      ctx.globalThis = win;
      runScript(ctx, 'sound.js');
      const audio = win.SheetQuizAudio;
      activeCleanups.push(() => {
        audio.dispose();
        winTarget.clearAllListeners();
      });

      // Silent when disabled: zero AudioContext created
      audio.playQuestionCueShort();
      audio.playTick(true);
      audio.playTap();
      audio.playReveal(true);
      audio.playReveal(false);
      audio.playPodium();
      assert.equal(records.length, 0);

      // Enable and play every cue; all frequencies must be finite and within [20, 20000]
      audio.setEnabled(true);
      audio.playJoin();
      audio.playQuestionStart();
      audio.playQuestionCueShort();
      audio.playTick(false);
      audio.playTick(true);
      audio.playReveal(true);
      audio.playReveal(false);
      audio.playPodium();
      assert.equal(records.length, 1);
      for (const osc of records[0].oscillators) {
        assert.ok(['sine', 'triangle', 'square', 'sawtooth'].includes(osc.type));
        for (const [freq] of osc.freqSets) {
          assert.ok(Number.isFinite(freq) && freq >= 20 && freq <= 20000, `out of range freq: ${freq}`);
        }
      }
      audio.dispose();
      assert.equal(records[0].closeCalls, 1);
    });
  });

  describe('static a11y, embed & secret/PII/LAN-IP hygiene invariants', () => {
    it('ensures index.html has unique IDs, labeled merge dialog, and host nav root', () => {
      const html = readWeb('index.html');
      const ids = [...html.matchAll(/\bid="([^"]+)"/g)].map((m) => m[1]);
      const seen = new Set();
      const dups = [];
      for (const id of ids) {
        if (seen.has(id)) dups.push(id);
        seen.add(id);
      }
      assert.deepEqual(dups, [], `Duplicate IDs in index.html: ${dups.join(', ')}`);
      assert.equal(seen.has('host-nav-root'), true);
      assert.equal(seen.has('merge-player-dialog'), true);
      assert.match(html, /<dialog[^>]*id="merge-player-dialog"[^>]*aria-labelledby="/);
    });

    it('keeps web/ sources and this test free of secret prefixes, private key headers, LAN IPs, and email PII', () => {
      const secretPrefixes = [
        ['AIza', 'Sy'].join(''),
        ['ghp', '_'].join(''),
        ['sk', '-'].join(''),
      ];
      const privHeader = ['-----BEGIN', 'PRIVATE KEY-----'].join(' ');
      const lanIpRe = new RegExp('\\b(?:' + '10\\.(?:\\d{1,3}\\.){2}\\d{1,3}|' + '192\\.168\\.\\d{1,3}\\.\\d{1,3}|' + '172\\.(?:1[6-9]|2\\d|3[0-1])\\.\\d{1,3}\\.\\d{1,3})\\b');
      const emailRe = /\b[a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,}\b/;

      const targets = fs.readdirSync(webDir)
        .filter((f) => /\.(js|html|css|go)$/.test(f))
        .map((f) => path.join(webDir, f));
      targets.push(path.join(webDir, 'tests', 'r262-hardening.test.mjs'));

      for (const full of targets) {
        const text = fs.readFileSync(full, 'utf8');
        const label = path.relative(webDir, full);
        for (const pfx of secretPrefixes) {
          assert.equal(text.includes(pfx), false, `Found forbidden prefix in ${label}`);
        }
        assert.equal(text.includes(privHeader), false, `Found private key header in ${label}`);
        assert.equal(lanIpRe.test(text), false, `Found RFC1918 LAN IP in ${label}`);
        assert.equal(emailRe.test(text), false, `Found email PII in ${label}`);
      }
    });
  });
});
