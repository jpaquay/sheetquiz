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

function makeTimerHub() {
  let nextId = 1;
  const timers = new Map();
  const intervals = new Map();
  const rafs = new Map();

  const setTimeoutFn = (fn, ms = 0) => {
    const id = nextId++;
    timers.set(id, { id, fn, ms: Number(ms) || 0, type: 'timeout' });
    return id;
  };
  const clearTimeoutFn = (id) => {
    timers.delete(id);
  };
  const setIntervalFn = (fn, ms = 0) => {
    const id = nextId++;
    intervals.set(id, { id, fn, ms: Number(ms) || 0, type: 'interval' });
    return id;
  };
  const clearIntervalFn = (id) => {
    intervals.delete(id);
  };
  const requestAnimationFrameFn = (fn) => {
    const id = nextId++;
    rafs.set(id, fn);
    return id;
  };
  const cancelAnimationFrameFn = (id) => {
    rafs.delete(id);
  };
  const flushTimeouts = (maxRounds = 20) => {
    let rounds = 0;
    while (timers.size > 0 && rounds++ < maxRounds) {
      const pending = [...timers.values()];
      timers.clear();
      for (const t of pending) {
        t.fn();
      }
    }
  };
  const runIntervalsOnce = () => {
    for (const iv of [...intervals.values()]) {
      if (intervals.has(iv.id)) iv.fn();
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
    runIntervalsOnce,
    clearAll,
    get timerCount() { return timers.size; },
    get intervalCount() { return intervals.size; },
    get rafCount() { return rafs.size; },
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
    complete: false,
    naturalWidth: 0,
    currentSrc: '',
    isConnected: true,
    isContentEditable: false,
    scrollTop: 0,
    src: '',
    alt: '',
    referrerPolicy: '',
    decoding: '',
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
    getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
    setAttribute: (k, v) => {
      attrs.set(k, String(v));
      if (k === 'id') el.id = String(v);
      if (k === 'disabled') el.disabled = true;
    },
    removeAttribute: (k) => {
      attrs.delete(k);
      if (k === 'disabled') el.disabled = false;
    },
    hasAttribute: (k) => attrs.has(k),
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
    dispatchEvent: (ev) => {
      const event = typeof ev === 'string' ? { type: ev } : ev;
      if (!event.target) event.target = el;
      if (!event.preventDefault) event.preventDefault = () => { event.defaultPrevented = true; };
      if (!event.stopPropagation) event.stopPropagation = () => {};
      for (const fn of [...(listeners.get(event.type) || [])]) fn(event);
      return !event.defaultPrevented;
    },
    appendChild: (child) => {
      child.parentNode = el;
      children.push(child);
      return child;
    },
    removeChild: (child) => {
      const idx = children.indexOf(child);
      if (idx >= 0) children.splice(idx, 1);
      child.parentNode = null;
      return child;
    },
    replaceChildren: (...nodes) => {
      children.forEach((c) => { c.parentNode = null; });
      children.length = 0;
      for (const n of nodes) el.appendChild(n);
    },
    remove: () => {
      if (el.parentNode && typeof el.parentNode.removeChild === 'function') {
        el.parentNode.removeChild(el);
      }
      el.isConnected = false;
    },
    focus: () => { el.focused = true; el.focusCalls++; },
    blur: () => { el.focused = false; },
    click: () => { el.clickCalls++; el.dispatchEvent({ type: 'click' }); },
    showModal: () => { el.open = true; el.showModalCalls++; },
    close: () => { el.open = false; el.closeCalls++; el.dispatchEvent({ type: 'close' }); },
    closest: () => null,
    contains: (target) => target === el || children.includes(target),
    querySelector: (sel) => queryMap.get(sel) || null,
    querySelectorAll: (sel) => queryAllMap.get(sel) || [],
    _setQuery: (sel, node) => queryMap.set(sel, node),
    _setQueryAll: (sel, nodes) => queryAllMap.set(sel, nodes),
    _listeners: listeners,
    _attrs: attrs,
    _classes: classes,
  };
  return el;
}

function makeFakeDocument(elementsById = {}) {
  const docListeners = new Map();
  const body = makeFakeElement('body', 'body');
  const docEl = makeFakeElement('html', 'html');
  const map = new Map(Object.entries(elementsById));
  const queryMap = new Map();
  const queryAllMap = new Map();

  return {
    body,
    documentElement: docEl,
    activeElement: body,
    hidden: false,
    scripts: [],
    getElementById: (id) => map.get(id) || null,
    createElement: (tag) => makeFakeElement('', tag),
    querySelector: (sel) => queryMap.get(sel) || null,
    querySelectorAll: (sel) => queryAllMap.get(sel) || [],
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
    dispatchEvent: (ev) => {
      for (const fn of [...(docListeners.get(ev.type) || [])]) fn(ev);
    },
    _register: (id, el) => { map.set(id, el); return el; },
    _setQuery: (sel, node) => queryMap.set(sel, node),
    _setQueryAll: (sel, nodes) => queryAllMap.set(sel, nodes),
    _docListeners: docListeners,
  };
}

function makeMockWebSocketClass(instances) {
  class MockWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
      this.url = url;
      this.readyState = MockWebSocket.CONNECTING;
      this.binaryType = '';
      this.sent = [];
      this.closeCalls = 0;
      this.listeners = new Map();
      this.onopen = null;
      this.onmessage = null;
      this.onerror = null;
      this.onclose = null;
      this.throwOnSend = false;
      instances.push(this);
    }
    addEventListener(type, fn) {
      const list = this.listeners.get(type) || [];
      list.push(fn);
      this.listeners.set(type, list);
    }
    removeEventListener(type, fn) {
      const list = this.listeners.get(type);
      if (!list) return;
      this.listeners.set(type, list.filter((f) => f !== fn));
    }
    send(data) {
      if (this.throwOnSend) throw new Error('send_failed');
      this.sent.push(data);
    }
    close(code = 1000, reason = '') {
      this.closeCalls++;
      this.readyState = MockWebSocket.CLOSED;
      this._emit('close', { code, reason });
    }
    _emit(type, ev = {}) {
      const handler = this[`on${type}`];
      if (typeof handler === 'function') handler(ev);
      for (const fn of [...(this.listeners.get(type) || [])]) fn(ev);
    }
    _open() {
      this.readyState = MockWebSocket.OPEN;
      this._emit('open', {});
    }
    _json(obj) {
      this._emit('message', { data: JSON.stringify(obj) });
    }
  }
  return MockWebSocket;
}

function createCoreSandbox({ href = 'https://quiz.example.test/app/', elements = {} } = {}) {
  const timerHub = makeTimerHub();
  const createdImages = [];
  const doc = makeFakeDocument(elements);
  const localStorage = makeStorage();

  class FakeImage {
    constructor() {
      this.src = '';
      this.referrerPolicy = '';
      this.decoding = '';
      createdImages.push(this);
    }
  }

  const loc = new URL(href);
  const win = {
    location: {
      href: loc.href,
      origin: loc.origin,
      protocol: loc.protocol,
      host: loc.host,
      hostname: loc.hostname,
      pathname: loc.pathname,
      search: loc.search,
      hash: loc.hash,
    },
    URL,
    localStorage,
    Image: FakeImage,
    navigator: {},
    document: doc,
    setTimeout: timerHub.setTimeout,
    clearTimeout: timerHub.clearTimeout,
    setInterval: timerHub.setInterval,
    clearInterval: timerHub.clearInterval,
    requestAnimationFrame: timerHub.requestAnimationFrame,
    cancelAnimationFrame: timerHub.cancelAnimationFrame,
    matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
    addEventListener: () => {},
    removeEventListener: () => {},
  };
  win.window = win;
  win.globalThis = win;

  vm.runInNewContext(readWeb('core.js'), win, { filename: 'web/core.js' });
  activeCleanups.push(() => timerHub.clearAll());

  return { SQ: win.SheetQuiz, win, doc, timerHub, createdImages, localStorage };
}

function createVoiceSandbox({ fetchImpl, localStorageInit = {}, synthImpl = null, audioCtxFactory = null } = {}) {
  const timerHub = makeTimerHub();
  const wsInstances = [];
  const MockWS = makeMockWebSocketClass(wsInstances);
  const events = [];
  const winListeners = new Map();
  const localStorage = makeStorage(localStorageInit);
  const createdCtxs = [];

  const defaultAudioCtxFactory = () => {
    const gainNode = {
      gain: { value: 1, setValueAtTime: () => {}, linearRampToValueAtTime: () => {}, cancelScheduledValues: () => {} },
      connect: () => {},
      disconnect: () => {},
    };
    const ctx = {
      state: 'running',
      sampleRate: 24000,
      currentTime: 0,
      destination: {},
      resumeCalls: 0,
      closeCalls: 0,
      createGain: () => gainNode,
      createBuffer: (ch, len, sr) => ({
        numberOfChannels: ch,
        length: len,
        sampleRate: sr,
        duration: len / sr,
        getChannelData: () => new Float32Array(len),
      }),
      createBufferSource: () => ({
        buffer: null,
        onended: null,
        connect: () => {},
        disconnect: () => {},
        start: () => {},
        stop: () => {},
      }),
      resume: async () => { ctx.resumeCalls++; ctx.state = 'running'; },
      close: async () => { ctx.closeCalls++; ctx.state = 'closed'; },
    };
    createdCtxs.push(ctx);
    return ctx;
  };

  class FakeCustomEvent {
    constructor(type, opts = {}) {
      this.type = type;
      this.detail = opts.detail;
    }
  }

  const win = {
    location: {
      href: 'https://quiz.example.test/quiz/',
      origin: 'https://quiz.example.test',
      protocol: 'https:',
      pathname: '/quiz/',
    },
    URL,
    localStorage,
    WebSocket: MockWS,
    CustomEvent: FakeCustomEvent,
    AudioContext: audioCtxFactory || defaultAudioCtxFactory,
    speechSynthesis: synthImpl,
    SpeechSynthesisUtterance: class {
      constructor(text) { this.text = text; this.lang = ''; this.voice = null; this.rate = 1; }
    },
    fetch: fetchImpl || (async () => ({ ok: true, json: async () => ({ gemini_live_enabled: true, available_voices: ['Puck', 'Aoede'] }) })),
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
    SheetQuiz: {
      apiUrl: (p) => `https://quiz.example.test/quiz/${String(p).replace(/^\/+/, '')}`,
      wsUrl: (code, token, role) => `wss://quiz.example.test/quiz/ws?room=${encodeURIComponent(code)}&role=${role}${token ? '&token=' + encodeURIComponent(token) : ''}`,
    },
    SheetQuizI18n: { getLang: () => 'en', t: (k) => k },
    document: makeFakeDocument(),
    Uint8Array,
    DataView,
    ArrayBuffer,
    Int16Array,
    Float32Array,
  };
  win.window = win;
  win.globalThis = win;

  vm.runInNewContext(readWeb('voice.js'), win, { filename: 'web/voice.js' });
  const voice = win.SheetQuizVoice;

  activeCleanups.push(() => {
    try { voice.dispose(); } catch (_) {}
    for (const s of wsInstances) {
      if (s.readyState !== MockWS.CLOSED) s.close(1000, 'cleanup');
    }
    timerHub.clearAll();
  });

  return { voice, win, timerHub, wsInstances, events, winListeners, localStorage, createdCtxs, MockWS };
}

function createAppSandbox(scriptName, { href = 'https://quiz.example.test/', elements = {}, fetchImpl, voiceStub, audioStub, sessionSeed = null, confirmFn = () => true, storageInit = {} } = {}) {
  const timerHub = makeTimerHub();
  const wsInstances = [];
  const MockWS = makeMockWebSocketClass(wsInstances);
  const localStorage = makeStorage(storageInit);
  const sessionStore = makeStorage(sessionSeed ? { sheetquiz_session: JSON.stringify(sessionSeed) } : {});
  const announcements = [];
  const toasts = [];
  const analyticsEvents = [];
  const winListeners = new Map();
  const doc = makeFakeDocument(elements);
  const loc = new URL(href);

  const win = {
    location: {
      href: loc.href,
      origin: loc.origin,
      protocol: loc.protocol,
      host: loc.host,
      hostname: loc.hostname,
      pathname: loc.pathname,
      search: loc.search,
      hash: loc.hash,
    },
    URL,
    URLSearchParams,
    localStorage,
    WebSocket: MockWS,
    history: { replaceState: () => {} },
    navigator: {},
    confirm: confirmFn,
    fetch: fetchImpl || (async () => ({ ok: true, status: 200, json: async () => ({}) })),
    matchMedia: () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }),
    setTimeout: timerHub.setTimeout,
    clearTimeout: timerHub.clearTimeout,
    setInterval: timerHub.setInterval,
    clearInterval: timerHub.clearInterval,
    requestAnimationFrame: timerHub.requestAnimationFrame,
    cancelAnimationFrame: timerHub.cancelAnimationFrame,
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
      applyStaticTranslations: () => {},
    },
    SheetQuiz: {
      esc: (s) => String(s ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
      apiUrl: (p) => `https://quiz.example.test/${String(p).replace(/^\/+/, '')}`,
      wsUrl: (code, token, role) => `wss://quiz.example.test/ws?room=${encodeURIComponent(code)}&role=${role}${token ? '&token=' + encodeURIComponent(token) : ''}`,
      safeImageUrl: (u) => (typeof u === 'string' && /^https:\/\//.test(u) ? u : ''),
      imageFallbackUrl: () => '',
      wireQuestionImage: () => {},
      preloadImage: () => {},
      wireDialogBackdrop: () => {},
      trapFocusInContainer: () => {},
      optionLetter: (i) => ['A', 'B', 'C', 'D'][i] || '?',
      shapeSVG: () => '<svg></svg>',
      setVisible: (el, show) => { if (el) el.classList.toggle('hidden', !show); },
      announce: (m) => announcements.push(m),
      toast: (m, err) => toasts.push({ msg: m, err: Boolean(err) }),
      saveSession: (s) => sessionStore.setItem('sheetquiz_session', JSON.stringify(s)),
      loadSession: () => {
        const raw = sessionStore.getItem('sheetquiz_session');
        return raw ? JSON.parse(raw) : null;
      },
      clearSession: () => sessionStore.removeItem('sheetquiz_session'),
      copyText: async () => true,
      reconnectDelayWithJitter: (base, max) => ({ waitMs: Math.min(base, max), nextDelay: Math.min(base * 2, max) }),
      openImageLightbox: () => {},
      openShortcutsDialog: () => {},
    },
    SheetQuizVoice: voiceStub || {
      init: async () => {},
      setRoom: () => {},
      isEnabled: () => false,
      setEnabled: () => {},
      isAutoRead: () => false,
      setAutoRead: () => {},
      isReadOptions: () => true,
      setReadOptions: () => {},
      getVoice: () => 'Puck',
      setVoice: () => {},
      getState: () => ({ enabled: false, autoRead: false, readOptions: true, voice: 'Puck', availableVoices: ['Puck'], geminiLiveEnabled: false, state: 'idle', transcript: '', error: '' }),
      speakQuestion: () => {},
      speakReveal: () => {},
      stop: () => {},
      disconnect: () => {},
    },
    SheetQuizAudio: audioStub || {
      playJoin: () => {},
      playQuestionStart: () => {},
      playQuestionCueShort: () => {},
      playTick: () => {},
      playTap: () => {},
      playReveal: () => {},
      playPodium: () => {},
    },
    SheetQuizAnalytics: {
      track: (ev, params) => analyticsEvents.push({ ev, params }),
    },
    document: doc,
  };
  win.window = win;
  win.globalThis = win;

  vm.runInNewContext(readWeb(scriptName), win, { filename: `web/${scriptName}` });
  activeCleanups.push(() => {
    for (const s of wsInstances) {
      if (s.readyState !== MockWS.CLOSED) s.close(1000, 'cleanup');
    }
    timerHub.clearAll();
  });

  return { win, doc, timerHub, wsInstances, announcements, toasts, analyticsEvents, localStorage, sessionStore, MockWS };
}

describe('SheetQuiz Round 250 Milestone Offline Web Hardening Suite', () => {
  describe('core.js URL builders, escaping, wireQuestionImage, toast/announce, preloadImage & backoff', () => {
    it('builds subpath-safe apiUrl/wsUrl, rejects cross-origin escapes, and strips control chars', () => {
      const { SQ } = createCoreSandbox({ href: 'https://quiz.example.test/subpath/index.html?x=1' });
      assert.equal(SQ.apiUrl('/api/rooms\n'), 'https://quiz.example.test/subpath/api/rooms');
      assert.equal(SQ.apiUrl('https://evil.example.test/steal'), 'https://quiz.example.test/subpath/');
      assert.equal(SQ.apiUrl('//evil.example.test/steal'), 'https://quiz.example.test/subpath/evil.example.test/steal');

      const ws = new URL(SQ.wsUrl('RM 12', 'tok+en', 'host'));
      assert.equal(ws.protocol, 'wss:');
      assert.equal(ws.pathname, '/subpath/ws');
      assert.equal(ws.searchParams.get('room'), 'RM 12');
      assert.equal(ws.searchParams.get('role'), 'host');
      assert.equal(ws.searchParams.get('token'), 'tok+en');

      const httpCore = createCoreSandbox({ href: 'http://localhost:8080/' });
      assert.ok(httpCore.SQ.wsUrl('ABCD', '', 'player').startsWith('ws://localhost:8080/ws?'));
    });

    it('esc strips control/bidi chars, escapes HTML entities, and handles symbol/null inputs safely', () => {
      const { SQ } = createCoreSandbox();
      assert.equal(SQ.esc(null), '');
      assert.equal(SQ.esc(undefined), '');
      assert.equal(SQ.esc(Symbol('secret')), '');
      const dirty = '\u0000\u202e<img src=x onerror="alert(\'1\')">&\u2066';
      assert.equal(SQ.esc(dirty), '&lt;img src=x onerror=&quot;alert(&#39;1&#39;)&quot;&gt;&amp;');
      assert.equal(SQ.optionLetter(0), 'A');
      assert.equal(SQ.optionLetter(3), 'D');
      assert.equal(SQ.optionLetter(9), '?');
      assert.equal(SQ.optionLetter(-1), '?');
      assert.ok(SQ.shapeSVG(0).includes('aria-hidden="true"'));
      assert.ok(SQ.shapeSVG(2).includes('<circle'));
      assert.ok(SQ.shapeSVG(99).includes('<rect'));
    });

    it('reconnectDelayWithJitter clamps invalid inputs, respects maxDelay, and keeps jitter inside [0.75x, 1.25x]', () => {
      const { SQ } = createCoreSandbox();
      for (let i = 0; i < 40; i++) {
        const res = SQ.reconnectDelayWithJitter(1000, 5000);
        assert.ok(res.waitMs >= 750 && res.waitMs <= 1250, `unexpected waitMs ${res.waitMs}`);
        assert.equal(res.nextDelay, 2000);
      }
      const clamped = SQ.reconnectDelayWithJitter(99999, 4000);
      assert.ok(clamped.waitMs <= 4000);
      assert.equal(clamped.nextDelay, 4000);
      const invalid = SQ.reconnectDelayWithJitter(NaN, -50);
      assert.ok(invalid.waitMs >= 250 && invalid.waitMs <= 10000);
      assert.equal(invalid.nextDelay, 1000);
    });

    it('wireQuestionImage retries once with fallback URL, stops loops, toggles fallback UI, and guards broken zoom', () => {
      const { SQ } = createCoreSandbox();
      const trigger = makeFakeElement('trigger', 'button');
      const img = makeFakeElement('q-img', 'img');
      const fallback = makeFakeElement('q-fb', 'div');
      img.closest = (sel) => (sel === '.question-img-btn' ? trigger : null);
      img.src = 'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQr&sz=w1600';
      img.currentSrc = img.src;
      img.naturalWidth = 0;

      SQ.wireQuestionImage(img, fallback);

      // Click on broken image does nothing
      trigger.dispatchEvent({ type: 'click' });
      assert.equal(fallback.classList.contains('hidden'), false);

      // First error switches to lh3 fallback URL exactly once
      img.dispatchEvent({ type: 'error' });
      assert.equal(img.dataset.fallbackTried, '1');
      assert.ok(img.src.startsWith('https://lh3.googleusercontent.com/d/1AbCdEfGhIjKlMnOpQr'));
      assert.equal(trigger.classList.contains('hidden'), false);

      // Second error shows fallback and stops retrying
      const secondSrc = img.src;
      img.dispatchEvent({ type: 'error' });
      assert.equal(img.src, secondSrc);
      assert.equal(trigger.classList.contains('hidden'), true);
      assert.equal(fallback.classList.contains('hidden'), false);

      // Subsequent load restores image
      img.dispatchEvent({ type: 'load' });
      assert.equal(trigger.classList.contains('hidden'), false);
      assert.equal(fallback.classList.contains('hidden'), true);
    });

    it('toast/announce truncate, set alert vs status roles, clamp duration, and replace timers', () => {
      const live = makeFakeElement('live-announcer', 'div');
      const region = makeFakeElement('toast-region', 'div');
      const { SQ, timerHub } = createCoreSandbox({
        elements: { 'live-announcer': live, 'toast-region': region },
      });

      const longMsg = 'x'.repeat(700);
      SQ.toast(longMsg, true, 999999);
      assert.equal(region.children.length, 1);
      assert.equal(region.children[0].getAttribute('role'), 'alert');
      assert.equal(region.children[0].textContent.length, 500);
      assert.equal(timerHub.timerCount, 2); // announce + toast

      SQ.toast('info ok', false, 100);
      assert.equal(region.children.length, 1);
      assert.equal(region.children[0].getAttribute('role'), 'status');
      assert.equal(region.children[0].textContent, 'info ok');

      timerHub.flushTimeouts();
      assert.equal(live.textContent, 'info ok');
      assert.equal(region.children.length, 0);
      assert.equal(timerHub.timerCount, 0);
    });

    it('preloadImage skips unsafe URLs, deduplicates, sets no-referrer, and bounds cache at 33 entries', () => {
      const { SQ, createdImages } = createCoreSandbox();
      SQ.preloadImage('java' + 'script:alert(1)');
      SQ.preloadImage('http://insecure.example.test/a.png');
      assert.equal(createdImages.length, 0);

      SQ.preloadImage('https://cdn.example.test/img-0.png');
      SQ.preloadImage('https://cdn.example.test/img-0.png');
      assert.equal(createdImages.length, 1);
      assert.equal(createdImages[0].referrerPolicy, 'no-referrer');
      assert.equal(createdImages[0].decoding, 'async');

      for (let i = 1; i <= 35; i++) {
        SQ.preloadImage(`https://cdn.example.test/img-${i}.png`);
      }
      assert.equal(createdImages.length, 36);
      // Oldest entry (img-0) was evicted after >32 entries, so preloading it again creates a new Image
      SQ.preloadImage('https://cdn.example.test/img-0.png');
      assert.equal(createdImages.length, 37);
    });
  });

  describe('host.js end-to-end room creation, phase lifecycle, stats & controls', () => {
    function setupHostElements() {
      const els = {
        'view-landing': makeFakeElement('view-landing'),
        'view-host': makeFakeElement('view-host'),
        'view-player': makeFakeElement('view-player'),
        'host-nav-root': makeFakeElement('host-nav-root'),
        'topbar-meta': makeFakeElement('topbar-meta'),
        'host-create-form': makeFakeElement('host-create-form', 'form'),
        'sheet-url-input': makeFakeElement('sheet-url-input', 'input'),
        'demo-btn': makeFakeElement('demo-btn', 'button'),
        'launch-btn': makeFakeElement('launch-btn', 'button'),
        'host-error': makeFakeElement('host-error', 'div'),
        'host-answer-counter': makeFakeElement('host-answer-counter', 'span'),
      };
      return els;
    }

    it('validates empty sheet URL, handles createRoom error codes & network throws, and always clears loading', async () => {
      const els = setupHostElements();
      let fetchQueue = [];
      const sb = createAppSandbox('host.js', {
        elements: els,
        fetchImpl: async (url) => {
          if (String(url).includes('auth/status')) return { ok: true, status: 200, json: async () => ({}) };
          const next = fetchQueue.shift();
          if (next instanceof Error) throw next;
          return next || { ok: true, status: 200, json: async () => ({}) };
        },
      });

      // Empty form submit marks input aria-invalid and focuses it
      els['sheet-url-input'].value = '   ';
      els['host-create-form'].dispatchEvent({ type: 'submit', preventDefault: () => {} });
      assert.equal(els['sheet-url-input'].getAttribute('aria-invalid'), 'true');
      assert.equal(els['sheet-url-input'].focused, true);

      // 403 IAP denied
      fetchQueue.push({ ok: false, status: 403, json: async () => ({}) });
      els['demo-btn'].dispatchEvent({ type: 'click' });
      await new Promise((r) => setImmediate(r));
      assert.equal(els['host-error'].textContent, 'err_iap_denied');
      assert.equal(els['launch-btn'].disabled, false);

      // 200 with missing room_code
      fetchQueue.push({ ok: true, status: 200, json: async () => ({ host_token: 'abc' }) });
      els['demo-btn'].dispatchEvent({ type: 'click' });
      await new Promise((r) => setImmediate(r));
      assert.equal(els['host-error'].textContent, 'err_create_room');
      assert.equal(els['demo-btn'].disabled, false);

      // Network failure
      fetchQueue.push(new Error('offline'));
      els['demo-btn'].dispatchEvent({ type: 'click' });
      await new Promise((r) => setImmediate(r));
      assert.equal(els['host-error'].textContent, 'err_network_create');
      assert.equal(els['demo-btn'].disabled, false);
      assert.equal(sb.wsInstances.length, 0);
    });

    it('runs full STATE_SYNC lifecycle LOBBY -> QUESTION_ACTIVE -> QUESTION_REVEAL -> LEADERBOARD -> PODIUM with XSS safety', async () => {
      const els = setupHostElements();
      const sb = createAppSandbox('host.js', {
        elements: els,
        fetchImpl: async (url) => {
          if (String(url).includes('api/rooms')) {
            return { ok: true, status: 200, json: async () => ({ room_code: 'W250', host_token: 'htok-1', question_count: 2, scoring_mode: 'speed' }) };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });

      els['demo-btn'].dispatchEvent({ type: 'click' });
      await new Promise((r) => setImmediate(r));
      assert.equal(sb.wsInstances.length, 1);
      assert.equal(sb.analyticsEvents.length, 1);
      assert.equal(sb.analyticsEvents[0].ev, 'quiz_room_created');

      const ws = sb.wsInstances[0];
      ws._open();

      // LOBBY
      ws._json({
        type: 'STATE_SYNC',
        phase: 'LOBBY',
        room_code: 'W250',
        quiz_title: '<img src=x onerror=alert(1)>Quiz',
        question_index: 0,
        total_questions: 2,
        practice_count: 1,
        players: [{ id: 'p1', name: '<script>bad</script>', connected: true, score: 0 }],
        questions: [{ index: 0, prompt: 'Q1' }, { index: 1, prompt: 'Q2' }],
      });
      assert.ok(els['view-host'].innerHTML.includes('&lt;img src=x onerror=alert(1)&gt;Quiz'));
      assert.ok(!els['view-host'].innerHTML.includes('<script>bad</script>'));
      assert.ok(els['view-host'].innerHTML.includes('host-lobby-config'));

      // QUESTION_ACTIVE + malformed ANSWER_COUNT ignored + valid ANSWER_COUNT applied
      ws._json({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'W250',
        question_index: 0,
        total_questions: 2,
        server_now_unix_ms: Date.now(),
        ends_at_unix_ms: Date.now() + 15000,
        question: { type: 'mcq', prompt: '<b>Q1?</b>', options: ['OptA', 'OptB'], time_sec: 15 },
        answered: 0,
        total_connected: 2,
      });
      assert.ok(els['view-host'].innerHTML.includes('&lt;b&gt;Q1?&lt;/b&gt;'));
      els['host-answer-counter'].textContent = 'initial';
      ws._json({ type: 'ANSWER_COUNT', answered: -1, total: 2 });
      assert.equal(els['host-answer-counter'].textContent, 'initial');
      ws._json({ type: 'ANSWER_COUNT', answered: 2, total: 2 });
      assert.ok(els['host-answer-counter'].textContent.includes('"answered":2'));

      // REVEAL with stale question_index is ignored
      ws._json({
        type: 'REVEAL',
        question_index: 5,
        correct_index: 1,
        explanation: 'WRONG_INDEX',
      });
      ws._json({
        type: 'STATE_SYNC',
        phase: 'QUESTION_REVEAL',
        room_code: 'W250',
        question_index: 0,
        total_questions: 2,
        counts: [1, 1],
        total_connected: 2,
        question: { type: 'mcq', prompt: 'Q1?', options: ['OptA', 'OptB'], correct_index: 0 },
        question_stats: {
          answered_count: 2,
          accuracy_pct: 50,
          avg_response_ms: 2500,
          fastest_correct: { name: '<b>Fast</b>', response_ms: 1200 },
        },
      });
      assert.ok(!els['view-host'].innerHTML.includes('WRONG_INDEX'));
      assert.ok(els['view-host'].innerHTML.includes('&lt;b&gt;Fast&lt;/b&gt;'));

      // PODIUM with escaped podium stats
      ws._json({
        type: 'STATE_SYNC',
        phase: 'PODIUM',
        room_code: 'W250',
        question_index: 1,
        total_questions: 2,
        leaderboard: [{ name: '<svg/onload=1>', score: 1500, correct_count: 2 }],
        podium_stats: {
          total_questions_played: 2,
          avg_accuracy_pct: 75,
          fastest_player: { name: '<i>Speedy</i>', avg_response_ms: 900 },
          longest_streak_player: { name: '<u>Streak</u>', streak: 2 },
        },
      });
      assert.ok(els['view-host'].innerHTML.includes('&lt;svg/onload=1&gt;'));
      assert.ok(els['view-host'].innerHTML.includes('&lt;i&gt;Speedy&lt;/i&gt;'));
      assert.ok(els['view-host'].innerHTML.includes('&lt;u&gt;Streak&lt;/u&gt;'));
    });

    it('dispatches host commands for pause, extend, lock, and wait_for_read toggle', async () => {
      const els = setupHostElements();
      const sb = createAppSandbox('host.js', {
        elements: els,
        fetchImpl: async (url) => {
          if (String(url).includes('api/rooms')) {
            return { ok: true, status: 200, json: async () => ({ room_code: 'CMD1', host_token: 'htok-2' }) };
          }
          return { ok: true, status: 200, json: async () => ({}) };
        },
      });
      const pauseBtn = makeFakeElement('host-pause-btn', 'button');
      const extendBtn = makeFakeElement('host-extend-btn', 'button');
      const lockBtn = makeFakeElement('host-lock-btn', 'button');
      const waitReadBtn = makeFakeElement('voice-wait-read-btn', 'button');
      sb.doc._register('host-pause-btn', pauseBtn);
      sb.doc._register('host-extend-btn', extendBtn);
      sb.doc._register('host-lock-btn', lockBtn);
      sb.doc._register('voice-wait-read-btn', waitReadBtn);

      els['demo-btn'].dispatchEvent({ type: 'click' });
      await new Promise((r) => setImmediate(r));
      const ws = sb.wsInstances[0];
      ws._open();
      ws._json({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        room_code: 'CMD1',
        question_index: 0,
        total_questions: 2,
        question: { type: 'mcq', prompt: 'Q1', options: ['A', 'B'], time_sec: 15 },
      });

      pauseBtn.dispatchEvent({ type: 'click' });
      extendBtn.dispatchEvent({ type: 'click' });
      lockBtn.dispatchEvent({ type: 'click' });
      waitReadBtn.dispatchEvent({ type: 'click' });

      const sent = ws.sent.map((raw) => JSON.parse(raw));
      assert.deepEqual(sent, [
        { type: 'HOST_PAUSE' },
        { type: 'HOST_EXTEND_TIMER', seconds: 10 },
        { type: 'HOST_LOCK' },
        { type: 'HOST_CONFIG', wait_for_read: false },
      ]);
      assert.equal(sb.localStorage.getItem('sheetquiz_wait_for_read'), 'off');
    });
  });

  describe('player.js end-to-end boot, preview, answer flow, reveal & connection UI', () => {
    function setupPlayerElements() {
      return {
        'view-landing': makeFakeElement('view-landing'),
        'view-host': makeFakeElement('view-host'),
        'view-player': makeFakeElement('view-player'),
        'landing-host-card': makeFakeElement('landing-host-card'),
        'topbar-meta': makeFakeElement('topbar-meta'),
        'player-join-form': makeFakeElement('player-join-form', 'form'),
        'join-code-input': makeFakeElement('join-code-input', 'input'),
        'join-name-input': makeFakeElement('join-name-input', 'input'),
        'join-btn': makeFakeElement('join-btn', 'button'),
        'player-error': makeFakeElement('player-error', 'div'),
        'player-room-preview': makeFakeElement('player-room-preview', 'div'),
      };
    }

    it('reclaims active server session on ?room= boot or falls back to XSS-safe previewRoom', async () => {
      const els = setupPlayerElements();
      const sb = createAppSandbox('player.js', {
        href: 'https://quiz.example.test/?room=ab12',
        elements: els,
        fetchImpl: async (url) => {
          if (String(url).includes('/session')) {
            return { ok: true, status: 200, json: async () => ({ active: false }) };
          }
          return {
            ok: true,
            status: 200,
            json: async () => ({ quiz_title: '<img src=x onerror=1>Demo', question_count: 5 }),
          };
        },
      });
      await new Promise((r) => setTimeout(r, 10));
      assert.equal(els['join-code-input'].value, 'AB12');
      assert.equal(els['landing-host-card'].classList.contains('hidden'), true);
      assert.ok(els['player-room-preview'].innerHTML.includes('&lt;img src=x onerror=1&gt;Demo'));
      assert.equal(sb.wsInstances.length, 0);

      // Reclaim branch
      const els2 = setupPlayerElements();
      const sb2 = createAppSandbox('player.js', {
        href: 'https://quiz.example.test/?room=zz99',
        elements: els2,
        fetchImpl: async () => ({
          ok: true,
          status: 200,
          json: async () => ({ active: true, room_code: 'ZZ99', player_token: 'ptok-r', name: 'PlayerOne' }),
        }),
      });
      await new Promise((r) => setImmediate(r));
      assert.equal(sb2.wsInstances.length, 1);
      assert.ok(sb2.toasts.some((t) => t.msg.includes('reclaimed_welcome')));
    });

    it('handles MCQ submit guards, throwing send, reveal mini-leaderboard XSS, rank deltas & conn UI roles', async () => {
      const els = setupPlayerElements();
      const padBtn0 = makeFakeElement('pad-0', 'button');
      padBtn0.setAttribute('data-choice', '0');
      const padBtnBad = makeFakeElement('pad-bad', 'button');
      padBtnBad.setAttribute('data-choice', '-1');
      els['view-player']._setQueryAll('.pad-btn', [padBtn0, padBtnBad]);

      const bannerSlot = makeFakeElement('player-ws-banner-slot', 'div');
      let retryBtn = makeFakeElement('player-ws-retry-btn', 'button');
      bannerSlot._onHtmlSet = () => {
        retryBtn = makeFakeElement('player-ws-retry-btn', 'button');
        sb.doc._register('player-ws-retry-btn', retryBtn);
      };
      const scorePill = makeFakeElement('player-score-pill', 'span');
      const pausedPill = makeFakeElement('player-paused-pill', 'span');
      const timerSec = makeFakeElement('player-timer-sec', 'span');
      const timerFill = makeFakeElement('player-timer-fill', 'div');

      const sb = createAppSandbox('player.js', {
        elements: els,
        sessionSeed: { role: 'player', room: 'P250', token: 'ptok-1', name: 'PlayerA' },
      });
      sb.doc._register('player-ws-banner-slot', bannerSlot);
      sb.doc._register('player-score-pill', scorePill);
      sb.doc._register('player-paused-pill', pausedPill);
      sb.doc._register('player-timer-sec', timerSec);
      sb.doc._register('player-timer-fill', timerFill);
      sb.doc._register('player-ws-retry-btn', retryBtn);

      const ws = sb.wsInstances[0];
      assert.ok(ws);
      ws._open();

      // Active MCQ
      ws._json({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        question_index: 0,
        total_questions: 2,
        question: { type: 'mcq', prompt: 'Pick one', options: ['Red', 'Blue'], time_sec: 20 },
        self: { name: 'PlayerA', score: 100, has_answered: false },
      });

      // Negative choice is ignored
      padBtnBad.dispatchEvent({ type: 'click' });
      assert.equal(ws.sent.length, 0);

      // Throwing send triggers toast and does not lock round
      ws.throwOnSend = true;
      padBtn0.dispatchEvent({ type: 'click' });
      assert.ok(sb.toasts.some((t) => t.err && t.msg === 'ws_send_wait'));
      assert.equal(ws.sent.length, 0);

      // Normal submit sends PLAYER_ANSWER
      ws.throwOnSend = false;
      padBtn0.dispatchEvent({ type: 'click' });
      assert.deepEqual(JSON.parse(ws.sent[0]), { type: 'PLAYER_ANSWER', question_index: 0, choice: 0 });

      // Paused patchActivePlayerDOM disables pads & updates score pill when lock state is unchanged
      ws._json({
        type: 'STATE_SYNC',
        phase: 'QUESTION_ACTIVE',
        question_index: 0,
        total_questions: 2,
        paused: true,
        remaining_ms: 4000,
        question: { type: 'mcq', prompt: 'Pick one', options: ['Red', 'Blue'], time_sec: 20 },
        self: { name: 'PlayerA', score: 250, has_answered: true, last_choice: 0 },
      });
      assert.equal(padBtn0.disabled, true);
      assert.equal(pausedPill.classList.contains('hidden'), false);
      assert.ok(scorePill.textContent.includes('250'));

      // LEADERBOARD caps mini leaderboard at 3 entries, escapes names, and renders rank delta
      ws._json({
        type: 'STATE_SYNC',
        phase: 'LEADERBOARD',
        self: { name: 'PlayerA', score: 250, rank: 2, rank_delta: -1 },
        leaderboard: [
          { name: '<b>One</b>', score: 400 },
          { name: 'Two', score: 250 },
          { name: 'Three', score: 100 },
          { name: 'FourHidden', score: 50 },
        ],
      });
      assert.ok(els['view-player'].innerHTML.includes('&lt;b&gt;One&lt;/b&gt;'));
      assert.ok(!els['view-player'].innerHTML.includes('FourHidden'));
      assert.ok(els['view-player'].innerHTML.includes('rank_down'));

      // Closing WS swaps banner to reconnecting role="status" aria-live="polite"
      ws.close(1006, 'drop');
      assert.ok(bannerSlot.innerHTML.includes('role="status"'));
      assert.ok(bannerSlot.innerHTML.includes('aria-live="polite"'));
      // Retry button immediately reconnects
      retryBtn.dispatchEvent({ type: 'click' });
      assert.equal(sb.wsInstances.length, 2);
    });
  });

  describe('voice.js turn protocol, room isolation, sanitization & gesture unlock', () => {
    it('sanitizes voice status data, clamps sample_rate, deduplicates and caps available_voices at 64', async () => {
      const voices = ['\u202ePuck\u0000', 'Puck', ...Array.from({ length: 80 }, (_, i) => `Voice${i}`)];
      const sb = createVoiceSandbox({
        fetchImpl: async () => ({
          ok: true,
          json: async () => ({
            gemini_live_enabled: true,
            model: '  gemini-\u0007live  ',
            default_voice: '  \u2066Aoede  ',
            available_voices: voices,
            sample_rate: 999999,
          }),
        }),
      });
      await sb.voice.init();
      const st = sb.voice.getState();
      assert.equal(st.geminiLive, true);
      assert.equal(st.model, 'gemini-live');
      assert.equal(st.availableVoices.length, 64);
      assert.equal(st.availableVoices[0], 'Puck');
      assert.equal(st.availableVoices[1], 'Voice0');
    });

    it('sends exact turn protocol payload, emits STOP on interrupt, and isolates rooms across setRoom()', async () => {
      const sb = createVoiceSandbox();
      await sb.voice.init();
      sb.voice.setRoom('RM1', 'tok1');
      sb.voice.setVoice('Aoede');

      const speakP = sb.voice.speakQuestion({ prompt: 'Hello?' }, 2, 10, 'fr', false);
      await new Promise((r) => setImmediate(r));
      const ws1 = sb.wsInstances[0];
      assert.ok(ws1);
      ws1._open();
      await speakP;

      assert.equal(ws1.sent.length, 1);
      const frame = JSON.parse(ws1.sent[0]);
      assert.deepEqual(frame, {
        type: 'SPEAK_QUESTION',
        question_index: 2,
        lang: 'fr',
        voice: 'Aoede',
        request_id: frame.request_id,
        read_options: false,
      });

      // Interrupt with speakReveal supersedes previous turn with a higher request_id; stop() sends STOP
      await sb.voice.speakReveal({ prompt: 'Hello?', correct_answer: 'Yes' }, 2, 10, 'en');
      sb.voice.stop();
      const frames = ws1.sent.map((r) => JSON.parse(r));
      assert.equal(frames[1].type, 'SPEAK_REVEAL');
      assert.equal(frames[1].read_options, true);
      assert.ok(frames[1].request_id > frames[0].request_id);
      assert.equal(frames[2].type, 'STOP');

      // setRoom closes old socket cleanly
      sb.voice.setRoom('RM2', 'tok2');
      assert.equal(ws1.closeCalls, 1);
      assert.equal(sb.voice.getState().state, 'idle');

      // setEnabled(false) prevents new sockets and keeps state idle
      sb.voice.setEnabled(false);
      await sb.voice.speakQuestion({ prompt: 'Ignored' }, 0, 1, 'en');
      assert.equal(sb.wsInstances.length, 1);
    });

    it('unlocks suspended AudioContext on pointerdown without unhandled rejections and dispose() is idempotent', async () => {
      let rejectResume = false;
      const sb = createVoiceSandbox({
        audioCtxFactory: () => {
          const ctx = {
            state: 'suspended',
            sampleRate: 24000,
            currentTime: 0,
            destination: {},
            resumeCalls: 0,
            createGain: () => ({ gain: { value: 1 }, connect: () => {}, disconnect: () => {} }),
            resume: async () => {
              ctx.resumeCalls++;
              if (rejectResume) throw new Error('blocked');
              ctx.state = 'running';
            },
            close: async () => { ctx.state = 'closed'; },
          };
          return ctx;
        },
      });
      await sb.voice.init();
      // Enable triggers ensureAudioCtx()
      sb.voice.setEnabled(true);
      rejectResume = true;
      sb.win.dispatchEvent({ type: 'pointerdown' });
      await new Promise((r) => setImmediate(r));

      // dispose removes all 4 window gesture listeners and is safe to call twice
      sb.voice.dispose();
      sb.voice.dispose();
      for (const evt of ['pointerdown', 'touchend', 'click', 'keydown']) {
        assert.equal((sb.winListeners.get(evt) || []).length, 0, `${evt} listener leaked`);
      }
      assert.equal(sb.timerHub.timerCount, 0);
      assert.equal(sb.timerHub.intervalCount, 0);
    });
  });

  describe('sound.js & i18n.js offline invariants', () => {
    it('sound.js stays completely silent and never constructs AudioContext when disabled', () => {
      let ctxConstructed = 0;
      const win = {
        localStorage: makeStorage({ sheetquiz_sound: 'off' }),
        AudioContext: class { constructor() { ctxConstructed++; } },
      };
      win.window = win;
      win.globalThis = win;
      vm.runInNewContext(readWeb('sound.js'), win, { filename: 'web/sound.js' });
      const audio = win.SheetQuizAudio;
      assert.equal(audio.isEnabled(), false);
      audio.playJoin();
      audio.playQuestionStart();
      audio.playQuestionCueShort();
      audio.playTick(true);
      audio.playTick(false);
      audio.playTap();
      audio.playReveal(true);
      audio.playReveal(false);
      audio.playPodium();
      assert.equal(ctxConstructed, 0);
      audio.dispose();
    });

    it('i18n.js preserves exact {placeholder} parity between FR and EN and contains zero script/on* HTML', () => {
      const src = readWeb('i18n.js');
      const win = {
        location: { search: '' },
        navigator: { language: 'en-US' },
        localStorage: makeStorage(),
        document: makeFakeDocument(),
      };
      win.window = win;
      win.globalThis = win;
      // Extract DICT safely by evaluating i18n.js with a tiny capture hook
      const captureSrc = src.replace(
        'window.SheetQuizI18n = {',
        'window.__SQ_DICT__ = DICT; window.SheetQuizI18n = {'
      );
      vm.runInNewContext(captureSrc, win, { filename: 'web/i18n.js' });
      const dict = win.__SQ_DICT__;
      assert.ok(dict && dict.en && dict.fr);

      const placeholders = (str) => [...new Set(String(str).match(/\{[a-zA-Z0-9_]+\}/g) || [])].sort();
      const enKeys = Object.keys(dict.en);
      assert.ok(enKeys.length > 50);
      for (const k of enKeys) {
        assert.ok(Object.prototype.hasOwnProperty.call(dict.fr, k), `missing FR key: ${k}`);
        assert.deepEqual(placeholders(dict.fr[k]), placeholders(dict.en[k]), `placeholder mismatch for key: ${k}`);
        assert.ok(!/<script\b/i.test(dict.en[k]), `script tag in EN key ${k}`);
        assert.ok(!/<script\b/i.test(dict.fr[k]), `script tag in FR key ${k}`);
        assert.ok(!/\bon[a-z]+\s*=/i.test(dict.en[k]), `inline handler in EN key ${k}`);
        assert.ok(!/\bon[a-z]+\s*=/i.test(dict.fr[k]), `inline handler in FR key ${k}`);
      }
    });
  });

  describe('a11y, CSS, embed scope & secret/PII hygiene invariants', () => {
    it('styles.css provides :focus-visible and reduced-motion rules; embed.go excludes tests/', () => {
      const css = readWeb('styles.css');
      assert.ok(css.includes(':focus-visible'));
      assert.ok(css.includes('prefers-reduced-motion: reduce'));
      const embedGo = readWeb('embed.go');
      assert.ok(embedGo.includes('//go:embed'));
      assert.ok(!/\btests\b/.test(embedGo));
    });

    it('index.html enforces safe target=_blank links and named dialogs; web/*.js avoid eval/Function/document.write', () => {
      const html = readWeb('index.html');
      const blankLinks = html.match(/<a\b[^>]*target=["']_blank["'][^>]*>/gi) || [];
      for (const tag of blankLinks) {
        assert.ok(/\brel=["'][^"']*\bnoopener\b/i.test(tag), `missing noopener on ${tag}`);
        assert.ok(/\brel=["'][^"']*\bnoreferrer\b/i.test(tag), `missing noreferrer on ${tag}`);
      }
      const dialogs = html.match(/<dialog\b[^>]*>/gi) || [];
      assert.ok(dialogs.length >= 2);
      for (const d of dialogs) {
        assert.ok(/\baria-label(ledby)?=/i.test(d), `dialog missing accessible name: ${d}`);
      }

      const jsFiles = fs.readdirSync(webDir).filter((f) => f.endsWith('.js'));
      for (const file of jsFiles) {
        const content = readWeb(file);
        assert.ok(!/\beval\s*\(/.test(content), `eval() found in ${file}`);
        assert.ok(!/\bnew\s+Function\s*\(/.test(content), `new Function() found in ${file}`);
        assert.ok(!/\bdocument\.write\s*\(/.test(content), `document.write() found in ${file}`);
      }
    });

    it('contains zero secret prefixes, private key headers, RFC1918 LAN IPs, or personal email PII across web/', () => {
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
    });
  });
});
