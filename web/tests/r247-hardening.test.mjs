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
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    _map: map,
  };
}

function makeFakeElement(id = '', tagName = 'div') {
  const attrs = new Map();
  const listeners = new Map();
  const classes = new Set();
  const children = [];
  let html = '';
  let text = '';
  const queryMap = new Map();
  const queryAllMap = new Map();

  const el = {
    id,
    tagName: tagName.toUpperCase(),
    value: '',
    disabled: false,
    hidden: false,
    inert: false,
    open: false,
    isConnected: true,
    isContentEditable: false,
    scrollTop: 0,
    src: '',
    alt: '',
    dataset: {},
    style: {},
    parentNode: null,
    children,
    className: '',
    focused: false,
    focusCalls: 0,
    clickCalls: 0,
    showModalCalls: 0,
    closeCalls: 0,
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
      if (el._onHtmlSet) el._onHtmlSet(html);
    },
    get textContent() { return text; },
    set textContent(v) { text = String(v ?? ''); },
    setAttribute: (k, v) => {
      attrs.set(k, String(v));
      if (k === 'id') el.id = String(v);
      if (k === 'src') el.src = String(v);
      if (k === 'alt') el.alt = String(v);
    },
    getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
    hasAttribute: (k) => attrs.has(k),
    removeAttribute: (k) => {
      attrs.delete(k);
      if (k === 'src') el.src = '';
    },
    appendChild: (ch) => {
      if (ch && typeof ch === 'object') ch.parentNode = el;
      children.push(ch);
      return ch;
    },
    removeChild: (ch) => {
      const idx = children.indexOf(ch);
      if (idx !== -1) { children.splice(idx, 1); if (ch) ch.parentNode = null; }
      return ch;
    },
    replaceChildren: (...next) => {
      children.length = 0;
      for (const ch of next) {
        if (ch && typeof ch === 'object') ch.parentNode = el;
        children.push(ch);
      }
    },
    addEventListener: (type, fn, opts) => {
      const list = listeners.get(type) || [];
      list.push({ fn, once: Boolean(opts && opts.once) });
      listeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = listeners.get(type);
      if (!list) return;
      listeners.set(type, list.filter((item) => item.fn !== fn));
    },
    dispatch: (type, ev = {}) => {
      const list = [...(listeners.get(type) || [])];
      if (listeners.has(type)) {
        listeners.set(type, (listeners.get(type) || []).filter((item) => !item.once));
      }
      for (const item of list) item.fn(ev);
    },
    _setQuery: (sel, target) => queryMap.set(sel, target),
    _setQueryAll: (sel, targets) => queryAllMap.set(sel, targets),
    querySelector: (sel) => queryMap.get(sel) || null,
    querySelectorAll: (sel) => queryAllMap.get(sel) || [],
    contains: (node) => (el._containsFn ? el._containsFn(node) : (node === el || children.includes(node))),
    closest: (sel) => (el._closestFn ? el._closestFn(sel) : null),
    focus: () => { el.focused = true; el.focusCalls++; },
    click: () => { el.clickCalls++; if (el._onClick) el._onClick(); },
    getBoundingClientRect: () => el._rect || { left: 100, right: 500, top: 100, bottom: 400 },
    showModal: () => { el.showModalCalls++; el.open = true; },
    close: () => {
      el.closeCalls++;
      el.open = false;
      el.dispatch('close');
    },
    scrollIntoView: () => {},
  };
  return el;
}

function createFakeTimerHub() {
  const timers = new Map();
  let nextId = 1;
  const setTimeoutFake = (fn, ms = 0) => {
    const id = nextId++;
    timers.set(id, { id, fn, ms: Number(ms) || 0, interval: false });
    return id;
  };
  const clearTimeoutFake = (id) => {
    timers.delete(id);
  };
  const setIntervalFake = (fn, ms = 0) => {
    const id = nextId++;
    timers.set(id, { id, fn, ms: Number(ms) || 0, interval: true });
    return id;
  };
  const clearIntervalFake = (id) => {
    timers.delete(id);
  };
  const flushMatching = (pred) => {
    const list = [...timers.values()].filter(pred);
    for (const entry of list) {
      if (!timers.has(entry.id)) continue;
      if (!entry.interval) timers.delete(entry.id);
      entry.fn();
    }
    return list.length;
  };
  const flushAllOnce = () => flushMatching(() => true);
  const flushTimeouts = () => flushMatching((t) => !t.interval);
  const clearAll = () => timers.clear();
  return {
    timers,
    setTimeout: setTimeoutFake,
    clearTimeout: clearTimeoutFake,
    setInterval: setIntervalFake,
    clearInterval: clearIntervalFake,
    flushMatching,
    flushAllOnce,
    flushTimeouts,
    clearAll,
  };
}

function createCoreEnv({
  footerConsentHidden = false,
  closedBySupported = false,
  activeElementInit = null,
} = {}) {
  const timerHub = createFakeTimerHub();
  const elements = new Map();
  const getEl = (id, tag = 'div') => {
    if (!elements.has(id)) elements.set(id, makeFakeElement(id, tag));
    return elements.get(id);
  };

  for (const id of [
    'privacy-open-btn', 'privacy-dialog', 'privacy-close-x', 'privacy-cookies-btn',
    'footer-consent-btn', 'footer-consent-wrap',
    'image-lightbox', 'image-lightbox-img', 'image-lightbox-caption', 'image-lightbox-close',
    'shortcuts-dialog', 'shortcuts-close-x', 'shortcuts-open-btn',
    'toast-region', 'live-announcer', 'lang-toggle', 'theme-toggle', 'sound-toggle',
  ]) {
    getEl(id);
  }
  const footerWrap = getEl('footer-consent-wrap');
  if (footerConsentHidden) footerWrap.classList.add('hidden');
  getEl('footer-consent-btn')._closestFn = (sel) => (sel === '.hidden' && footerWrap.classList.contains('hidden') ? footerWrap : null);

  if (closedBySupported) {
    getEl('privacy-dialog').closedBy = 'any';
    getEl('image-lightbox').closedBy = 'any';
    getEl('shortcuts-dialog').closedBy = 'any';
  }

  let consentOpened = 0;
  const docListeners = new Map();
  const winListeners = new Map();
  const doc = {
    activeElement: activeElementInit,
    documentElement: makeFakeElement('html', 'html'),
    body: makeFakeElement('body', 'body'),
    head: makeFakeElement('head', 'head'),
    scripts: [],
    getElementById: (id) => elements.get(id) || null,
    createElement: (tag) => makeFakeElement('', tag),
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener: (type, fn) => {
      const list = docListeners.get(type) || [];
      list.push(fn);
      docListeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = docListeners.get(type);
      if (!list) return;
      docListeners.set(type, list.filter((f) => f !== fn));
    },
  };

  const win = {
    location: new URL('https://quiz.example.test/'),
    history: { replaceState: () => {} },
    navigator: { onLine: true, language: 'en-US', clipboard: null },
    localStorage: makeStorage(),
    sessionStorage: makeStorage(),
    matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
    document: doc,
    setTimeout: timerHub.setTimeout,
    clearTimeout: timerHub.clearTimeout,
    setInterval: timerHub.setInterval,
    clearInterval: timerHub.clearInterval,
    requestAnimationFrame: () => 1,
    cancelAnimationFrame: () => {},
    addEventListener: (type, fn) => {
      const list = winListeners.get(type) || [];
      list.push(fn);
      winListeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = winListeners.get(type);
      if (!list) return;
      winListeners.set(type, list.filter((f) => f !== fn));
    },
    dispatchEvent: (ev) => {
      for (const fn of [...(winListeners.get(ev.type) || [])]) fn(ev);
    },
    CustomEvent: class CustomEvent {
      constructor(type, init = {}) {
        this.type = type;
        this.detail = init.detail;
      }
    },
    SheetQuizI18n: {
      getLang: () => 'en',
      t: (k, params) => `${k}${params ? ':' + JSON.stringify(params) : ''}`,
      apply: () => {},
    },
    SheetQuizAnalytics: {
      openConsent: () => { consentOpened++; },
      track: () => {},
    },
    URL,
    Date,
    Math,
    JSON,
    console,
    Array,
    Object,
    Map,
    Set,
    String,
    Number,
    Boolean,
    Promise,
    Error,
    RegExp,
    encodeURIComponent,
    decodeURIComponent,
  };
  win.window = win;
  win.globalThis = win;
  if (!closedBySupported) {
    win.HTMLDialogElement = { prototype: {} };
  } else {
    win.HTMLDialogElement = { prototype: { closedBy: '' } };
  }

  vm.runInNewContext(readWeb('core.js'), win, { filename: 'web/core.js' });
  activeCleanups.push(() => timerHub.clearAll());

  return {
    win,
    doc,
    getEl,
    timerHub,
    SQ: win.SheetQuiz,
    getConsentOpened: () => consentOpened,
  };
}

function createVoiceEnv({
  statusResp = { gemini_live_enabled: true, model: 'test-live', default_voice: 'Puck', sample_rate: 24000, available_voices: ['Puck'] },
  wsImpl = null,
  audioCtxFactory = null,
  synth = null,
  UtteranceCtor = null,
  nowStart = 1_760_000_000_000,
} = {}) {
  let fakeNow = nowStart;
  const timerHub = createFakeTimerHub();
  const sockets = [];
  const winListeners = new Map();
  const events = [];

  class DefaultFakeWS {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
      this.url = url;
      this.readyState = DefaultFakeWS.CONNECTING;
      this.sent = [];
      this.closed = false;
      this._listeners = new Map();
      sockets.push(this);
    }
    addEventListener(type, fn, opts) {
      const list = this._listeners.get(type) || [];
      list.push({ fn, once: Boolean(opts && opts.once) });
      this._listeners.set(type, list);
    }
    removeEventListener(type, fn) {
      const list = this._listeners.get(type);
      if (!list) return;
      this._listeners.set(type, list.filter((x) => x.fn !== fn));
    }
    send(data) {
      this.sent.push(data);
    }
    close() {
      this.closed = true;
      this.readyState = DefaultFakeWS.CLOSED;
    }
    emit(type, ev = {}) {
      if (type === 'open') this.readyState = DefaultFakeWS.OPEN;
      if (type === 'close') this.readyState = DefaultFakeWS.CLOSED;
      const list = [...(this._listeners.get(type) || [])];
      if (this._listeners.has(type)) {
        this._listeners.set(type, (this._listeners.get(type) || []).filter((x) => !x.once));
      }
      for (const item of list) item.fn(ev);
    }
    emitJSON(obj) {
      this.emit('message', { data: JSON.stringify(obj) });
    }
  }

  const WS = wsImpl ? wsImpl(DefaultFakeWS, sockets) : DefaultFakeWS;
  const defaultAudioCtx = () => {
    const sources = [];
    const ctx = {
      state: 'running',
      currentTime: 0,
      destination: {},
      closed: false,
      sources,
      createGain: () => ({
        gain: { setValueAtTime: () => {}, linearRampToValueAtTime: () => {} },
        connect: () => {},
        disconnect: () => {},
      }),
      createBuffer: (_ch, len, rate) => ({
        duration: len / rate,
        getChannelData: () => new Float32Array(len),
      }),
      createBufferSource: () => {
        const src = {
          buffer: null,
          onended: null,
          started: false,
          stopped: false,
          connect: () => {},
          disconnect: () => {},
          start: () => { src.started = true; },
          stop: () => { src.stopped = true; },
        };
        sources.push(src);
        return src;
      },
      resume: async () => { ctx.state = 'running'; },
      close: async () => { ctx.closed = true; ctx.state = 'closed'; },
    };
    return ctx;
  };

  const createdContexts = [];
  function FakeAudioContext() {
    const ctx = (audioCtxFactory || defaultAudioCtx)();
    createdContexts.push(ctx);
    return ctx;
  }

  const FakeDate = class extends Date {
    static now() { return fakeNow; }
  };

  const win = {
    location: new URL('https://quiz.example.test/app/'),
    localStorage: makeStorage({
      sheetquiz_voice_enabled: 'on',
      sheetquiz_voice_auto: 'on',
      sheetquiz_voice_read_options: 'on',
    }),
    sessionStorage: makeStorage(),
    WebSocket: WS,
    AudioContext: FakeAudioContext,
    speechSynthesis: synth,
    SpeechSynthesisUtterance: UtteranceCtor,
    CustomEvent: class CustomEvent {
      constructor(type, init = {}) {
        this.type = type;
        this.detail = init.detail;
      }
    },
    fetch: async () => ({
      ok: true,
      status: 200,
      json: async () => statusResp,
    }),
    SheetQuiz: {
      apiUrl: (p) => `/app/${p}`,
      wsUrl: (code, token, role) => `wss://quiz.example.test/app/ws?room=${encodeURIComponent(code)}&role=${role}${token ? '&token=' + encodeURIComponent(token) : ''}`,
      reconnectDelayWithJitter: (base, max) => ({ waitMs: Math.min(base, max), nextDelay: Math.min(base * 2, max) }),
    },
    setTimeout: timerHub.setTimeout,
    clearTimeout: timerHub.clearTimeout,
    setInterval: timerHub.setInterval,
    clearInterval: timerHub.clearInterval,
    addEventListener: (type, fn) => {
      const list = winListeners.get(type) || [];
      list.push(fn);
      winListeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = winListeners.get(type);
      if (!list) return;
      winListeners.set(type, list.filter((f) => f !== fn));
    },
    dispatchEvent: (ev) => {
      events.push(ev);
      for (const fn of [...(winListeners.get(ev.type) || [])]) fn(ev);
    },
    Date: FakeDate,
    URL,
    Math,
    JSON,
    console,
    Array,
    Object,
    Map,
    Set,
    String,
    Number,
    Boolean,
    Promise,
    Error,
    RegExp,
    Symbol,
    Uint8Array,
    Int16Array,
    Float32Array,
    DataView,
    ArrayBuffer,
    encodeURIComponent,
  };
  win.window = win;
  win.globalThis = win;

  vm.runInNewContext(readWeb('voice.js'), win, { filename: 'web/voice.js' });
  activeCleanups.push(() => {
    try { win.SheetQuizVoice.dispose(); } catch (_) {}
    timerHub.clearAll();
  });

  return {
    win,
    voice: win.SheetQuizVoice,
    sockets,
    events,
    timerHub,
    winListeners,
    createdContexts,
    advanceNow: (ms) => { fakeNow += ms; },
  };
}

function createHostPlayerEnv({
  scriptName,
  session = null,
  hash = '',
  confirmImpl = () => true,
  wsFactory = null,
  voiceStub = null,
  audioStub = null,
  openDialogActive = false,
  online = true,
} = {}) {
  const timerHub = createFakeTimerHub();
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
    'host-desc', 'host-guide', 'host-card-title', 'player-join-form', 'join-code-input',
    'join-name-input', 'join-btn', 'player-error', 'player-room-preview',
    'merge-player-dialog', 'merge-dialog-desc', 'merge-target-list', 'merge-dialog-close-x',
    'host-next-btn', 'host-answer-counter', 'host-roster-grid', 'host-nav-drawer', 'host-nav-list',
    'toast-region', 'live-announcer',
  ]) {
    getEl(id);
  }
  getEl('host-create-form', 'form');
  getEl('player-join-form', 'form');
  getEl('sheet-url-input', 'input');
  getEl('join-code-input', 'input');
  getEl('join-name-input', 'input');
  getEl('merge-player-dialog', 'dialog');

  const sockets = [];
  const docListeners = new Map();
  const winListeners = new Map();
  const announcements = [];
  const toasts = [];
  let clearSessionCalls = 0;
  let dialogOpenFlag = openDialogActive;

  class DefaultFakeWS {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
      this.url = url;
      this.readyState = DefaultFakeWS.CONNECTING;
      this.sent = [];
      this.closed = false;
      this._listeners = new Map();
      sockets.push(this);
    }
    addEventListener(type, fn) {
      const list = this._listeners.get(type) || [];
      list.push(fn);
      this._listeners.set(type, list);
    }
    removeEventListener(type, fn) {
      const list = this._listeners.get(type);
      if (!list) return;
      this._listeners.set(type, list.filter((f) => f !== fn));
    }
    send(data) {
      this.sent.push(data);
    }
    close() {
      this.closed = true;
      this.readyState = DefaultFakeWS.CLOSED;
    }
    emit(type, ev = {}) {
      if (type === 'open') this.readyState = DefaultFakeWS.OPEN;
      if (type === 'close') this.readyState = DefaultFakeWS.CLOSED;
      for (const fn of [...(this._listeners.get(type) || [])]) fn(ev);
    }
    emitJSON(obj) {
      this.emit('message', { data: JSON.stringify(obj) });
    }
  }

  const WS = wsFactory ? wsFactory(DefaultFakeWS, sockets) : DefaultFakeWS;
  const sessionStore = makeStorage(session ? { sheetquiz_session: JSON.stringify(session) } : {});
  const nav = { onLine: online, language: 'en-US', vibrate: () => {} };
  const doc = {
    visibilityState: 'visible',
    activeElement: null,
    scripts: [],
    head: makeFakeElement('head', 'head'),
    body: makeFakeElement('body', 'body'),
    getElementById: (id) => elements.get(id) || null,
    createElement: (tag) => makeFakeElement('', tag),
    querySelector: (sel) => {
      if (sel === 'dialog[open]') return dialogOpenFlag ? getEl('merge-player-dialog') : null;
      return null;
    },
    querySelectorAll: () => [],
    addEventListener: (type, fn) => {
      const list = docListeners.get(type) || [];
      list.push(fn);
      docListeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = docListeners.get(type);
      if (!list) return;
      docListeners.set(type, list.filter((f) => f !== fn));
    },
  };

  let cancelledRafs = 0;
  const win = {
    location: new URL(`https://quiz.example.test/${hash}`),
    history: { replaceState: () => {} },
    navigator: nav,
    localStorage: makeStorage(),
    sessionStorage: sessionStore,
    innerWidth: 1200,
    confirm: confirmImpl,
    WebSocket: WS,
    fetch: async () => ({ ok: true, status: 200, json: async () => ({ configured: false }) }),
    URL,
    URLSearchParams,
    Date,
    Math,
    JSON,
    console,
    Array,
    Object,
    Map,
    Set,
    String,
    Number,
    Boolean,
    Promise,
    Error,
    RegExp,
    encodeURIComponent,
    decodeURIComponent,
    setTimeout: timerHub.setTimeout,
    clearTimeout: timerHub.clearTimeout,
    setInterval: timerHub.setInterval,
    clearInterval: timerHub.clearInterval,
    requestAnimationFrame: () => 1,
    cancelAnimationFrame: () => { cancelledRafs++; },
    addEventListener: (type, fn) => {
      const list = winListeners.get(type) || [];
      list.push(fn);
      winListeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = winListeners.get(type);
      if (!list) return;
      winListeners.set(type, list.filter((f) => f !== fn));
    },
    dispatchEvent: (ev) => {
      for (const fn of [...(winListeners.get(ev.type) || [])]) fn(ev);
    },
    SheetQuizI18n: {
      getLang: () => 'en',
      t: (k, params) => `${k}${params ? ':' + JSON.stringify(params) : ''}`,
      apply: () => {},
    },
    SheetQuiz: {
      esc: (s) => String(s ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
      apiUrl: (p) => `/${p}`,
      wsUrl: (code, token, role) => `wss://quiz.example.test/ws?room=${encodeURIComponent(code)}&role=${role}${token ? '&token=' + encodeURIComponent(token) : ''}`,
      safeImageUrl: (u) => (typeof u === 'string' && /^https:\/\//.test(u) ? u : ''),
      fallbackImageUrl: () => '',
      wireQuestionImage: () => {},
      preloadImage: () => {},
      wireDialogBackdrop: () => {},
      optionLetter: (i) => String.fromCharCode(65 + i),
      shapeSVG: () => '<svg></svg>',
      setVisible: (el, show) => { if (el) el.classList.toggle('hidden', !show); },
      announce: (m) => announcements.push(m),
      toast: (m, err) => toasts.push({ msg: m, err: Boolean(err) }),
      saveSession: (s) => sessionStore.setItem('sheetquiz_session', JSON.stringify(s)),
      loadSession: () => {
        const raw = sessionStore.getItem('sheetquiz_session');
        return raw ? JSON.parse(raw) : null;
      },
      clearSession: () => {
        clearSessionCalls++;
        sessionStore.removeItem('sheetquiz_session');
      },
      copyText: async () => true,
      reconnectDelayWithJitter: (base, max) => ({ waitMs: Math.min(base, max), nextDelay: Math.min(base * 2, max) }),
      getPreferredTheme: () => 'light',
      getHoliday: () => '',
      openImageLightbox: () => {},
      openShortcutsDialog: () => {},
    },
    SheetQuizVoice: voiceStub,
    SheetQuizAudio: audioStub,
    SheetQuizAnalytics: { track: () => {} },
    document: doc,
  };
  win.window = win;
  win.globalThis = win;

  vm.runInNewContext(readWeb(scriptName), win, { filename: `web/${scriptName}` });
  activeCleanups.push(() => timerHub.clearAll());

  return {
    win,
    doc,
    nav,
    getEl,
    sockets,
    timerHub,
    announcements,
    toasts,
    winListeners,
    docListeners,
    setDialogOpen: (v) => { dialogOpenFlag = Boolean(v); },
    getClearSessionCalls: () => clearSessionCalls,
    getCancelledRafs: () => cancelledRafs,
  };
}

describe('SheetQuiz Round 247 Offline Web Hardening Suite', () => {
  describe('core.js dialogs: lightbox safety, backdrop drag guard, privacy & shortcuts focus', () => {
    it('openImageLightbox rejects unsafe schemes, clears src on close, and skips detached opener focus', () => {
      const env = createCoreEnv();
      const dlg = env.getEl('image-lightbox');
      const img = env.getEl('image-lightbox-img');
      const cap = env.getEl('image-lightbox-caption');
      const closeBtn = env.getEl('image-lightbox-close');
      const opener = makeFakeElement('thumb-btn', 'button');

      env.SQ.openImageLightbox('javascript:alert(1)', 'bad', opener);
      assert.equal(dlg.showModalCalls, 0);
      env.SQ.openImageLightbox('data:image/svg+xml,<svg onload=alert(1)>', 'bad2', opener);
      assert.equal(dlg.showModalCalls, 0);

      env.SQ.openImageLightbox('https://cdn.example.test/q1.png', '  Diagram One  ', opener);
      assert.equal(dlg.showModalCalls, 1);
      assert.equal(img.src, 'https://cdn.example.test/q1.png');
      assert.equal(img.alt, 'Diagram One');
      assert.equal(cap.textContent, 'Diagram One');
      assert.equal(cap.classList.contains('hidden'), false);
      assert.equal(closeBtn.getAttribute('aria-label'), 'img_lightbox_close');

      // Re-opening while open updates content without calling showModal again.
      env.SQ.openImageLightbox('https://cdn.example.test/q2.png', '', opener);
      assert.equal(dlg.showModalCalls, 1);
      assert.equal(cap.classList.contains('hidden'), true);

      // Closing clears src and restores focus when opener is still connected.
      dlg.close();
      assert.equal(img.hasAttribute('src'), false);
      assert.equal(opener.focusCalls, 1);

      // Detached opener must not receive focus on close.
      const detached = makeFakeElement('gone-btn', 'button');
      detached.isConnected = false;
      env.SQ.openImageLightbox('https://cdn.example.test/q3.png', 'Alt', detached);
      dlg.close();
      assert.equal(detached.focusCalls, 0);
    });

    it('wireDialogBackdrop ignores drag-out releases, pointercancel resets state, and respects closed dialogs', () => {
      const env = createCoreEnv({ closedBySupported: false });
      const dlg = makeFakeElement('custom-dlg', 'dialog');
      dlg.open = true;
      dlg._rect = { left: 100, right: 400, top: 100, bottom: 300 };

      env.SQ.wireDialogBackdrop(dlg);
      // Calling twice must be a no-op (dataset guard).
      env.SQ.wireDialogBackdrop(dlg);

      // Pointer down inside, release outside -> must NOT close (prevents accidental drag dismissal).
      dlg.dispatch('pointerdown', { clientX: 200, clientY: 200 });
      dlg.dispatch('pointerup', { clientX: 10, clientY: 10 });
      assert.equal(dlg.closeCalls, 0);

      // Pointer down outside followed by pointercancel -> pointerup outside must NOT close.
      dlg.dispatch('pointerdown', { clientX: 10, clientY: 10 });
      dlg.dispatch('pointercancel', {});
      dlg.dispatch('pointerup', { clientX: 10, clientY: 10 });
      assert.equal(dlg.closeCalls, 0);

      // Pointer down outside while dialog already closed -> must NOT close.
      dlg.open = false;
      dlg.dispatch('pointerdown', { clientX: 10, clientY: 10 });
      dlg.dispatch('pointerup', { clientX: 10, clientY: 10 });
      assert.equal(dlg.closeCalls, 0);

      // Valid backdrop click while open -> closes exactly once.
      dlg.open = true;
      dlg.dispatch('pointerdown', { clientX: 50, clientY: 50 });
      dlg.dispatch('pointerup', { clientX: 55, clientY: 55 });
      assert.equal(dlg.closeCalls, 1);
    });

    it('privacyDialog hides cookies button when consent footer is hidden and shortcutsDialog restores opener focus', () => {
      const env = createCoreEnv({ footerConsentHidden: true });
      const privacyBtn = env.getEl('privacy-open-btn');
      const privacyDlg = env.getEl('privacy-dialog');
      const cookiesBtn = env.getEl('privacy-cookies-btn');
      const shortcutsDlg = env.getEl('shortcuts-dialog');
      const opener = makeFakeElement('kbd-trigger', 'button');

      env.doc.activeElement = opener;
      privacyBtn.dispatch('click');
      assert.equal(privacyDlg.showModalCalls, 1);
      assert.equal(cookiesBtn.classList.contains('hidden'), true);

      // Double-click while open must not call showModal again.
      privacyBtn.dispatch('click');
      assert.equal(privacyDlg.showModalCalls, 1);
      privacyDlg.close();
      assert.equal(opener.focusCalls, 1);

      const scOpener = makeFakeElement('sc-btn', 'button');
      env.SQ.openShortcutsDialog(scOpener);
      assert.equal(shortcutsDlg.showModalCalls, 1);
      shortcutsDlg.close();
      assert.equal(scOpener.focusCalls, 1);
    });
  });

  describe('host.js & player.js dialogs, confirm guards, override XSS safety & focus suppression', () => {
    it('openMergePlayerDialog escapes names, guards double-open & empty target IDs, and falls back focus', () => {
      const env = createHostPlayerEnv({
        scriptName: 'host.js',
        session: { role: 'host', room: 'ROOM42', token: 'tok-host' },
        hash: '#host',
      });
      const ws = env.sockets[0];
      ws.emit('open');

      const dlg = env.getEl('merge-player-dialog');
      const listEl = env.getEl('merge-target-list');
      const rosterGrid = env.getEl('host-roster-grid');
      const fallbackNext = env.getEl('host-next-btn');

      let mergeBtn = null;
      const targetBtns = [];
      let emptyBtn = null;
      rosterGrid._setQueryAll('[data-kick-id]', []);
      rosterGrid._setQueryAll('[data-merge-id]', [
        (mergeBtn = Object.assign(makeFakeElement('m1', 'button'), {
          _attrs: { 'data-merge-id': 'p1', 'data-merge-name': '<img src=x onerror=alert(1)>' },
        })),
      ]);
      mergeBtn.getAttribute = (k) => mergeBtn._attrs[k] || null;

      listEl._onHtmlSet = (html) => {
        assert.equal(html.includes('<script>'), false);
        assert.equal(html.includes('&lt;script&gt;'), true);
        emptyBtn = makeFakeElement('empty-t', 'button');
        emptyBtn.setAttribute('data-target-id', '');
        const validBtn = makeFakeElement('valid-t', 'button');
        validBtn.setAttribute('data-target-id', 'p2');
        validBtn.setAttribute('data-target-name', 'Beta');
        targetBtns.length = 0;
        targetBtns.push(emptyBtn, validBtn);
        listEl._setQueryAll('[data-target-id]', targetBtns);
      };

      ws.emitJSON({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'ROOM42',
        server_now_unix_ms: Date.now(),
        question_index: 0,
        total_questions: 1,
        players: [
          { id: 'p1', name: '<img src=x onerror=alert(1)>', connected: false, score: 10 },
          { id: 'p2', name: '<script>xss()</script>', connected: true, score: 20 },
        ],
      });

      // Set detached opener so focus falls back to #host-next-btn on close.
      const detachedOpener = makeFakeElement('old-btn', 'button');
      detachedOpener.isConnected = false;
      env.doc.activeElement = detachedOpener;

      mergeBtn.dispatch('click');
      assert.equal(dlg.showModalCalls, 1);
      // Opening again while dlg.open === true must be ignored.
      mergeBtn.dispatch('click');
      assert.equal(dlg.showModalCalls, 1);

      // Clicking empty target ID must send nothing and keep dialog open.
      emptyBtn.dispatch('click');
      assert.equal(ws.sent.length, 0);
      assert.equal(dlg.open, true);

      // Clicking valid target sends HOST_MERGE_PLAYER, closes dialog, and restores fallback focus.
      targetBtns[1].dispatch('click');
      assert.equal(ws.sent.length, 1);
      const sent = JSON.parse(ws.sent[0]);
      assert.deepEqual(sent, {
        type: 'HOST_MERGE_PLAYER',
        source_player_id: 'p1',
        target_player_id: 'p2',
      });
      assert.equal(dlg.open, false);
      assert.equal(fallbackNext.focusCalls, 1);
    });

    it('kickPlayer and reopenQuestion respect confirm=false and send commands only when confirmed', () => {
      let allowConfirm = false;
      const env = createHostPlayerEnv({
        scriptName: 'host.js',
        session: { role: 'host', room: 'ROOM42', token: 'tok-host' },
        hash: '#host',
        confirmImpl: () => allowConfirm,
      });
      const ws = env.sockets[0];
      ws.emit('open');

      const rosterGrid = env.getEl('host-roster-grid');
      const kickBtn = makeFakeElement('k1', 'button');
      kickBtn.setAttribute('data-kick-id', 'p1');
      kickBtn.setAttribute('data-kick-name', 'PlayerOne');
      rosterGrid._setQueryAll('[data-kick-id]', [kickBtn]);
      rosterGrid._setQueryAll('[data-merge-id]', []);

      const navList = env.getEl('host-nav-list');
      const reopenBtn = makeFakeElement('r0', 'button');
      reopenBtn.setAttribute('data-reopen-idx', '0');
      navList._setQueryAll('[data-goto-idx]', []);
      navList._setQueryAll('[data-reopen-idx]', [reopenBtn]);

      ws.emitJSON({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'ROOM42',
        server_now_unix_ms: Date.now(),
        question_index: 0,
        total_questions: 2,
        players: [{ id: 'p1', name: 'PlayerOne', connected: true, score: 0 }],
        questions: [{ index: 0, status: 'revealed', prompt: 'Q1', type: 'mcq' }],
      });

      kickBtn.dispatch('click');
      reopenBtn.dispatch('click');
      assert.equal(ws.sent.length, 0);

      allowConfirm = true;
      kickBtn.dispatch('click');
      reopenBtn.dispatch('click');
      assert.equal(ws.sent.length, 2);
      assert.deepEqual(JSON.parse(ws.sent[0]), { type: 'HOST_KICK', target_player_id: 'p1' });
      assert.deepEqual(JSON.parse(ws.sent[1]), { type: 'HOST_REOPEN', question_index: 0 });
    });

    it('host QUESTION_REVEAL open-answer chips escape player text and dispatch HOST_OVERRIDE_ANSWER', () => {
      const env = createHostPlayerEnv({
        scriptName: 'host.js',
        session: { role: 'host', room: 'ROOM42', token: 'tok-host' },
        hash: '#host',
      });
      const ws = env.sockets[0];
      ws.emit('open');
      const hostView = env.getEl('view-host');

      const overrideBtn = makeFakeElement('ov1', 'button');
      overrideBtn.setAttribute('data-override-player', 'p7');
      overrideBtn.setAttribute('data-override-next', '1');
      let capturedHtml = '';
      hostView._onHtmlSet = (html) => {
        capturedHtml = html;
        hostView._setQueryAll('[data-override-player]', [overrideBtn]);
      };

      ws.emitJSON({
        type: 'STATE_SYNC',
        phase: 'QUESTION_REVEAL',
        room_code: 'ROOM42',
        server_now_unix_ms: Date.now(),
        question_index: 1,
        total_questions: 3,
        question: { type: 'text', prompt: 'Capital?', correct_answer: 'Paris' },
        open_answers: [
          { player_id: 'p7', player_name: '<b>P7</b>', text: '<script>x()</script>', correct: false },
        ],
      });

      assert.equal(capturedHtml.includes('<script>x()</script>'), false);
      assert.equal(capturedHtml.includes('&lt;script&gt;x()&lt;/script&gt;'), true);
      assert.equal(capturedHtml.includes('aria-pressed="false"'), true);

      overrideBtn.dispatch('click');
      assert.equal(ws.sent.length, 1);
      assert.deepEqual(JSON.parse(ws.sent[0]), {
        type: 'HOST_OVERRIDE_ANSWER',
        question_index: 1,
        target_player_id: 'p7',
        correct: true,
      });
    });

    it('player.js suppresses focus stealing when any modal dialog[open] is active', () => {
      const env = createHostPlayerEnv({
        scriptName: 'player.js',
        session: { role: 'player', room: 'ROOM42', token: 'tok-p', name: 'PlayerOne' },
        hash: '#play',
        openDialogActive: true,
      });
      const ws = env.sockets[0];
      ws.emit('open');
      const playerView = env.getEl('view-player');
      const heading = makeFakeElement('kicked-h1', 'h1');
      playerView._setQuery('h1.view-title', heading);

      ws.emitJSON({ type: 'KICKED' });
      assert.equal(heading.focusCalls, 0);
      assert.equal(playerView.innerHTML.includes('role="alert"'), true);
      assert.equal(playerView.innerHTML.includes('aria-live="assertive"'), true);
      assert.equal(env.getClearSessionCalls(), 1);
    });
  });

  describe('voice.js reconnect caps, ping watchdog, turn-start timeout, fallback & dispose guards', () => {
    async function flushMicrotasks(n = 8) {
      for (let i = 0; i < n; i++) await Promise.resolve();
    }

    it('caps reconnect attempts at 3, transitions to error, and respects manual disconnect', async () => {
      const env = createVoiceEnv();
      env.voice.setRoom('ROOM42', 'tok-v');
      await env.voice.init();

      const speakP = env.voice.speakQuestion({ prompt: 'Hello' }, 0, 1, 'en');
      await flushMicrotasks();
      assert.equal(env.sockets.length, 1);

      // Open socket, finish turn so fallback does not intercept close, then close unexpectedly.
      const ws0 = env.sockets[0];
      ws0.emit('open');
      await speakP;
      const reqId = JSON.parse(ws0.sent.find((s) => s.includes('SPEAK_QUESTION'))).request_id;
      ws0.emitJSON({ type: 'SPEAKING_START', request_id: reqId });
      ws0.emitJSON({ type: 'TURN_COMPLETE', request_id: reqId });

      ws0.emit('close');
      assert.equal(env.voice.getState().state, 'reconnecting');

      // 3 reconnect attempts fail before opening (so reconnectAttempts does not reset to 0).
      for (let i = 1; i <= 3; i++) {
        env.timerHub.flushMatching((t) => !t.interval && t.ms <= 4000);
        await flushMicrotasks();
        const sock = env.sockets[env.sockets.length - 1];
        sock.emit('close');
        await flushMicrotasks();
      }

      assert.equal(env.voice.getState().state, 'error');
      assert.equal(env.voice.getState().error, 'Voice connection lost');
      const countAtCap = env.sockets.length;
      env.timerHub.flushMatching((t) => !t.interval);
      await flushMicrotasks();
      assert.equal(env.sockets.length, countAtCap);

      // Manual disconnect must prevent any further reconnect scheduling.
      env.voice.disconnect();
      env.timerHub.flushMatching((t) => !t.interval);
      assert.equal(env.sockets.length, countAtCap);
    });

    it('ping timer sends PING on interval and self-clears when send() throws or on dispose()', async () => {
      let throwOnSend = false;
      const env = createVoiceEnv({
        wsImpl: (Base) => class extends Base {
          send(data) {
            if (throwOnSend && String(data).includes('PING')) throw new Error('broken pipe');
            super.send(data);
          }
        },
      });
      env.voice.setRoom('ROOM42', 'tok-v');
      await env.voice.init();
      const speakP = env.voice.speakQuestion({ prompt: 'Test' }, 0, 1, 'en');
      await flushMicrotasks();
      const ws = env.sockets[0];
      assert.ok(ws, 'voice WebSocket should be created');
      ws.emit('open');
      await speakP;

      const pingCountBefore = env.timerHub.flushMatching((t) => t.interval && t.ms === 25000);
      assert.equal(pingCountBefore, 1);
      assert.equal(ws.sent.some((s) => s === JSON.stringify({ type: 'PING' })), true);

      // Throwing PING must clear the interval so no runaway errors occur.
      throwOnSend = true;
      env.timerHub.flushMatching((t) => t.interval && t.ms === 25000);
      const remainingPings = [...env.timerHub.timers.values()].filter((t) => t.interval && t.ms === 25000);
      assert.equal(remainingPings.length, 0);

      // dispose() must detach all 4 window gesture unlock listeners.
      const gestureTypes = ['pointerdown', 'touchend', 'click', 'keydown'];
      for (const gt of gestureTypes) {
        assert.equal((env.winListeners.get(gt) || []).length > 0, true);
      }
      env.voice.dispose();
      for (const gt of gestureTypes) {
        assert.equal((env.winListeners.get(gt) || []).length, 0);
      }
    });

    it('ensureWS times out hung socket and shares connectPromise for concurrent calls', async () => {
      const env = createVoiceEnv();
      env.voice.setRoom('ROOM42', 'tok-v');
      await env.voice.init();

      const p1 = env.voice.speakQuestion({ prompt: 'One' }, 0, 2, 'en');
      const p2 = env.voice.speakQuestion({ prompt: 'Two' }, 1, 2, 'en');
      await flushMicrotasks();
      assert.equal(env.sockets.length, 1);

      // Trigger the 6s connect timeout.
      env.timerHub.flushMatching((t) => !t.interval && t.ms === 6000);
      await Promise.all([p1, p2]);
      assert.equal(env.sockets[0].closed, true);
      // After timeout fallback runs or error state is recorded.
      assert.equal(['idle', 'speaking', 'error'].includes(env.voice.getState().state), true);
    });

    it('ERROR falls back to SpeechSynthesis only before first PCM chunk and not after audio begins', async () => {
      const spoken = [];
      const synth = {
        getVoices: () => [{ lang: 'en-US', name: 'TestVoice' }],
        cancel: () => {},
        speak: (u) => { spoken.push(u.text); },
      };
      class FakeUtterance {
        constructor(text) { this.text = text; this.lang = ''; this.onend = null; this.onerror = null; }
      }

      const env = createVoiceEnv({ synth, UtteranceCtor: FakeUtterance });
      env.voice.setRoom('ROOM42', 'tok-v');
      await env.voice.init();

      const p1 = env.voice.speakQuestion({ prompt: 'Fallback question' }, 0, 2, 'en');
      await flushMicrotasks();
      const ws = env.sockets[0];
      assert.ok(ws, 'voice WebSocket should be created');
      ws.emit('open');
      await p1;
      const req1 = JSON.parse(ws.sent.find((s) => s.includes('SPEAK_QUESTION'))).request_id;
      ws.emitJSON({ type: 'ERROR', request_id: req1, error: 'upstream busy' });
      assert.equal(spoken.length, 1);
      assert.equal(spoken[0].includes('Fallback question'), true);

      // Second turn receives PCM first -> ERROR must NOT trigger browser TTS fallback.
      const p2 = env.voice.speakQuestion({ prompt: 'No fallback after audio' }, 1, 2, 'en');
      await p2;
      const req2 = JSON.parse(ws.sent.filter((s) => s.includes('SPEAK_QUESTION'))[1]).request_id;
      ws.emitJSON({ type: 'SPEAKING_START', request_id: req2 });
      const pcm = new Uint8Array(8).buffer;
      ws.emit('message', { data: pcm });
      ws.emitJSON({ type: 'ERROR', request_id: req2, error: 'mid-stream failure' });
      assert.equal(spoken.length, 1);
      assert.equal(env.voice.getState().state, 'error');
      assert.equal(env.events.some((e) => e.type === 'sq:voicefinished' && e.detail.reason === 'error'), true);
    });

    it('schedulePCM resets odd carry byte on oversized chunk and recovers when start() throws', async () => {
      let throwStart = false;
      const env = createVoiceEnv({
        audioCtxFactory: () => {
          const sources = [];
          return {
            state: 'running',
            currentTime: 0,
            destination: {},
            sources,
            createGain: () => ({
              gain: { setValueAtTime: () => {}, linearRampToValueAtTime: () => {} },
              connect: () => {},
              disconnect: () => {},
            }),
            createBuffer: (_ch, len, rate) => ({ duration: len / rate, getChannelData: () => new Float32Array(len) }),
            createBufferSource: () => {
              const s = {
                onended: null,
                connect: () => {},
                disconnect: () => {},
                start: () => { if (throwStart) throw new Error('start failed'); },
                stop: () => {},
              };
              sources.push(s);
              return s;
            },
            resume: async () => {},
            close: async () => {},
          };
        },
      });
      env.voice.setRoom('ROOM42', 'tok-v');
      await env.voice.init();
      const p = env.voice.speakQuestion({ prompt: 'PCM edge' }, 0, 1, 'en');
      await flushMicrotasks();
      const ws = env.sockets[0];
      assert.ok(ws, 'voice WebSocket should be created');
      ws.emit('open');
      await p;
      const reqId = JSON.parse(ws.sent.find((s) => s.includes('SPEAK_QUESTION'))).request_id;
      ws.emitJSON({ type: 'SPEAKING_START', request_id: reqId });

      // Odd byte chunk leaves carry byte; oversized chunk triggers PCM_DROP_RESET and clears it.
      ws.emit('message', { data: new Uint8Array([0x01, 0x02, 0x03]).buffer });
      const ctx = env.createdContexts[0];
      assert.equal(ctx.sources.length, 1);

      const oversized = new ArrayBuffer(1024 * 1024 + 2);
      ws.emit('message', { data: oversized });
      // Next 2-byte chunk should schedule exactly 1 sample (carry byte was reset).
      ws.emit('message', { data: new Uint8Array([0x10, 0x20]).buffer });
      assert.equal(ctx.sources.length, 2);

      // Throwing start() must be swallowed without crashing message handler.
      throwStart = true;
      ws.emit('message', { data: new Uint8Array([0x10, 0x20, 0x30, 0x40]).buffer });
      assert.equal(env.voice.getState().state, 'speaking');
    });
  });

  describe('host.js & player.js reconnect transitions, token fallback, fatal close & ANSWER_ACK edges', () => {
    it('host.js retries with token URL on unopened close and stops cleanly on fatal codes 4001/4004/1008', () => {
      for (const fatalCode of [4001, 4004, 1008]) {
        let voiceDisconnected = 0;
        const env = createHostPlayerEnv({
          scriptName: 'host.js',
          session: { role: 'host', room: 'ROOM42', token: 'secret-tok' },
          hash: '#host',
          voiceStub: { setRoom: () => {}, init: () => {}, stop: () => {}, disconnect: () => { voiceDisconnected++; } },
        });
        const ws1 = env.sockets[0];
        assert.equal(ws1.url.includes('token='), false);

        // Close before ever opening -> immediate token fallback reconnect.
        ws1.emit('close', { code: 1006 });
        assert.equal(env.sockets.length, 2);
        const ws2 = env.sockets[1];
        assert.equal(ws2.url.includes('token=secret-tok'), true);

        ws2.emit('open');
        ws2.emit('close', { code: fatalCode });
        assert.equal(env.getClearSessionCalls(), 1);
        assert.equal(voiceDisconnected, 1);
        assert.equal(env.announcements.includes('ws_offline'), true);
        assert.equal(env.sockets.length, 2);
        env.timerHub.flushAllOnce();
        assert.equal(env.sockets.length, 2);
      }
    });

    it('host.js survives WebSocket constructor throw and ignores malformed server frames', () => {
      let shouldThrow = true;
      const env = createHostPlayerEnv({
        scriptName: 'host.js',
        session: { role: 'host', room: 'ROOM42', token: 'tok-host' },
        hash: '#host',
        online: false,
        wsFactory: (Base) => class extends Base {
          constructor(url) {
            if (shouldThrow) throw new Error('ws blocked');
            super(url);
          }
        },
      });
      assert.equal(env.sockets.length, 0);
      assert.equal(env.timerHub.timers.size, 1);

      shouldThrow = false;
      env.timerHub.flushTimeouts();
      assert.equal(env.sockets.length, 1);

      const ws = env.sockets[0];
      ws.emit('open');
      // Malformed frames must all be ignored without throwing.
      ws.emit('message', { data: new ArrayBuffer(4) });
      ws.emit('message', { data: '{bad json' });
      ws.emit('message', { data: 'null' });
      ws.emit('message', { data: '[]' });
      ws.emitJSON({ type: 'STATE_SYNC', phase: 123 });
      ws.emitJSON({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'ROOM42',
        server_now_unix_ms: Date.now(),
        question_index: 0,
        total_questions: 2,
        question: { type: 'mcq', prompt: 'Q1', options: ['A', 'B'] },
        answered: 0,
        total_connected: 2,
      });
      ws.emitJSON({ type: 'ANSWER_COUNT', answered: -1, total: 2 });
      ws.emitJSON({ type: 'ANSWER_COUNT', answered: 'NaN', total: 2 });
      const counter = env.getEl('host-answer-counter');
      assert.equal(counter.textContent, '');
      ws.emitJSON({ type: 'ANSWER_COUNT', answered: 1, total: 2 });
      assert.equal(counter.textContent, 'answered_of:{"answered":1,"total":2}');

      // REVEAL with mismatched question_index must be ignored.
      ws.emitJSON({ type: 'REVEAL', question_index: 99, correct_index: 1 });
      assert.equal(env.getEl('view-host').innerHTML.includes('Q1'), true);
    });

    it('player.js handles token fallback, fatal close, reopened unlock, and ANSWER_ACK rejection map safely', () => {
      const env = createHostPlayerEnv({
        scriptName: 'player.js',
        session: { role: 'player', room: 'ROOM42', token: 'tok-p', name: 'Alpha' },
        hash: '#play',
      });
      const ws1 = env.sockets[0];
      assert.equal(ws1.url.includes('token='), false);
      ws1.emit('close', { code: 1006 });
      assert.equal(env.sockets.length, 2);
      const ws2 = env.sockets[1];
      assert.equal(ws2.url.includes('token=tok-p'), true);
      ws2.emit('open');

      ws2.emitJSON({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'ROOM42',
        server_now_unix_ms: Date.now(),
        question_index: 2,
        total_questions: 4,
        question: { type: 'mcq', prompt: 'Q3', options: ['A', 'B'] },
        self: { name: 'Alpha', has_answered: true, last_choice: 0, score: 10 },
      });

      // Stale ANSWER_ACK for wrong round must be ignored.
      const toastCountBefore = env.toasts.length;
      ws2.emitJSON({ type: 'ANSWER_ACK', question_index: 0, accepted: false, reason: 'reading' });
      assert.equal(env.toasts.length, toastCountBefore);

      // Prototype-key reason must safely map to generic 'answer_rejected'.
      ws2.emitJSON({ type: 'ANSWER_ACK', question_index: 2, accepted: false, reason: '__proto__' });
      assert.equal(env.toasts.at(-1).msg, 'answer_rejected');

      // Known reason maps cleanly.
      ws2.emitJSON({ type: 'ANSWER_ACK', question_index: 2, accepted: false, reason: 'deadline_passed' });
      assert.equal(env.toasts.at(-1).msg, 'answer_rejected_late');

      // Reopened question (has_answered: false) unlocks state cleanly.
      ws2.emitJSON({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'ROOM42',
        server_now_unix_ms: Date.now(),
        question_index: 2,
        total_questions: 4,
        question: { type: 'mcq', prompt: 'Q3', options: ['A', 'B'] },
        self: { name: 'Alpha', has_answered: false, score: 10 },
      });

      // Fatal close clears session and stops reconnect.
      ws2.emit('close', { code: 4001 });
      assert.equal(env.getClearSessionCalls(), 1);
      env.timerHub.flushAllOnce();
      assert.equal(env.sockets.length, 2);
    });
  });

  describe('web/ static a11y, embed scope & secret hygiene invariants', () => {
    it('enforces aria-live="off" on timers, alt+referrerpolicy on question images, and no inline on* handlers', () => {
      const indexHtml = readWeb('index.html');
      assert.equal(/\son[a-z]+\s*=/i.test(indexHtml), false, 'index.html must not contain inline event handlers');

      for (const file of ['host.js', 'player.js']) {
        const src = readWeb(file);
        const timerMatches = src.match(/role="timer"[^>]*>/g) || [];
        for (const tag of timerMatches) {
          assert.equal(/aria-live="off"/.test(tag), true, `timer in ${file} must use aria-live="off": ${tag}`);
        }
        const qImgMatches = src.match(/<img\b[^>]*question-img[^>]*>/g) || [];
        for (const tag of qImgMatches) {
          assert.equal(/\balt="/.test(tag), true, `question img in ${file} missing alt`);
          assert.equal(/referrerpolicy="no-referrer"/.test(tag), true, `question img in ${file} missing referrerpolicy`);
        }
      }

      const embedGo = readWeb('embed.go');
      assert.equal(/\btests\b/.test(embedGo), false, 'web/embed.go must not embed tests/');
    });

    it('contains zero secret prefixes, private key headers, RFC1918 LAN IPs, or personal email PII in web/ sources', () => {
      const forbidden = [
        new RegExp('AIza' + 'Sy[0-9A-Za-z_-]{10,}'),
        new RegExp('ghp' + '_[0-9A-Za-z]{10,}'),
        new RegExp('\\bsk' + '-[0-9A-Za-z]{12,}'),
        new RegExp('-----BEGIN [A-Z ]*PRI' + 'VATE KEY-----'),
        /\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})\b/,
      ];
      const entries = fs.readdirSync(webDir).filter((f) => /\.(?:js|mjs|html|css|go)$/.test(f));
      for (const file of entries) {
        const content = readWeb(file);
        for (const re of forbidden) {
          assert.equal(re.test(content), false, `unexpected match ${re} in web/${file}`);
        }
        const emails = content.match(/[A-Za-z0-9._%+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}/g) || [];
        for (const em of emails) {
          assert.equal(/@(?:example\.(?:com|test|org)|sheetquiz\.test)$/i.test(em), true, `unexpected email ${em} in web/${file}`);
        }
      }
    });
  });
});
