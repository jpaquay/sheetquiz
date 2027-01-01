import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';
import { describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const webDir = path.resolve(__dirname, '..');

function readWeb(name) {
  return fs.readFileSync(path.join(webDir, name), 'utf8');
}

function makeFakeElement(id = '', tag = 'div') {
  const listeners = new Map();
  const attrs = new Map();
  const classes = new Set();
  const children = [];
  const el = {
    id,
    tagName: tag.toUpperCase(),
    className: '',
    textContent: '',
    innerHTML: '',
    value: '',
    disabled: false,
    hidden: false,
    inert: false,
    open: false,
    src: '',
    currentSrc: '',
    alt: '',
    complete: false,
    naturalWidth: 100,
    parentNode: null,
    isConnected: true,
    offsetParent: {},
    style: {},
    dataset: {},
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
    hasAttribute(k) { return attrs.has(k); },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      if (!listeners.has(type)) return;
      listeners.set(type, listeners.get(type).filter((f) => f !== fn));
    },
    emit(type, ev = {}) {
      for (const fn of (listeners.get(type) || []).slice()) {
        fn(ev);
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
    focus() { el._focused = true; },
    select() {},
    scrollIntoView() {},
    closest() { return null; },
    contains(other) { return other === el || children.includes(other); },
    querySelector() { return null; },
    querySelectorAll() { return []; },
    getBoundingClientRect() { return { left: 100, top: 100, right: 300, bottom: 300 }; },
    showModal() { el.open = true; },
    close() { el.open = false; el.emit('close'); },
    children,
  };
  return el;
}

function makeFakeTimers() {
  let nextId = 1;
  const timers = new Map();
  return {
    timers,
    setTimeout(fn, delay = 0) {
      const id = nextId++;
      timers.set(id, { fn, delay, type: 'timeout' });
      return id;
    },
    clearTimeout(id) {
      timers.delete(id);
    },
    setInterval(fn, delay = 0) {
      const id = nextId++;
      timers.set(id, { fn, delay, type: 'interval' });
      return id;
    },
    clearInterval(id) {
      timers.delete(id);
    },
    runByDelay(delay) {
      for (const [id, entry] of [...timers.entries()]) {
        if (entry.type === 'timeout' && entry.delay === delay) {
          timers.delete(id);
          entry.fn();
        }
      }
    },
    flushAll() {
      for (const [id, entry] of [...timers.entries()]) {
        if (entry.type === 'timeout') {
          timers.delete(id);
          entry.fn();
        }
      }
    },
  };
}

function makeStubI18n() {
  return {
    getLang: () => 'en',
    setLang: () => {},
    applyStaticTranslations: () => {},
    t(k, vars = {}) {
      let s = k;
      if (vars && typeof vars === 'object') {
        const parts = Object.entries(vars).map(([vk, vv]) => `${vk}=${vv}`);
        if (parts.length) s = `${k}(${parts.join(',')})`;
      }
      return s;
    },
  };
}

async function flushMicrotasks(n = 8) {
  for (let i = 0; i < n; i++) await Promise.resolve();
}

describe('SheetQuiz R71 Deep JS Hardening', () => {
  it('core.js strips BiDi controls, guards lightbox Symbol alt, prevents dataset-less fallback loops, ignores right-click backdrop close, and skips hidden/inert focus targets', () => {
    const fakeTimers = makeFakeTimers();
    const lightbox = makeFakeElement('image-lightbox', 'dialog');
    const lightboxImg = makeFakeElement('image-lightbox-img', 'img');
    const lightboxCap = makeFakeElement('image-lightbox-caption', 'p');
    const lightboxClose = makeFakeElement('image-lightbox-close', 'button');
    const announcer = makeFakeElement('live-announcer', 'div');
    const byId = new Map([
      ['image-lightbox', lightbox],
      ['image-lightbox-img', lightboxImg],
      ['image-lightbox-caption', lightboxCap],
      ['image-lightbox-close', lightboxClose],
      ['live-announcer', announcer],
    ]);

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
      Set,
      Map,
      setTimeout: fakeTimers.setTimeout,
      clearTimeout: fakeTimers.clearTimeout,
      window: {
        location: { href: 'https://quiz.example.test/?season=%20christmas%20', origin: 'https://quiz.example.test', search: '?season=%20christmas%20' },
        addEventListener: () => {},
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
        SheetQuizI18n: makeStubI18n(),
      },
      document: {
        activeElement: null,
        getElementById: (id) => byId.get(id) || null,
        querySelector: () => null,
        createElement: (tag) => makeFakeElement('', tag),
        documentElement: { setAttribute: () => {}, getAttribute: () => 'dark', removeAttribute: () => {} },
      },
      localStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      sessionStorage: { getItem: () => null, setItem: () => {}, removeItem: () => {} },
      navigator: {},
      Image: class { constructor() { this.src = ''; } },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    const SQ = sandbox.window.SheetQuiz;

    // 1. BiDi override/isolate control chars stripped in esc()
    assert.equal(SQ.esc('safe\u202eevil\u2066text\u2069'), 'safeeviltext');

    // 2. openImageLightbox tolerates Symbol / throwing altText
    assert.doesNotThrow(() => SQ.openImageLightbox('https://quiz.example.test/pic.png', Symbol('alt')));
    assert.equal(lightbox.open, true);
    assert.equal(lightboxImg.alt, '');
    assert.doesNotThrow(() => SQ.openImageLightbox('https://quiz.example.test/pic.png', { toString() { throw new Error('boom'); } }));
    assert.equal(lightboxImg.alt, '');

    // 3. wireQuestionImage stops ping-ponging even without dataset
    const img = makeFakeElement('q-img', 'img');
    img.dataset = undefined;
    img.src = 'https://drive.google.com/thumbnail?id=1234567890abcd&sz=w1600';
    img.currentSrc = img.src;
    const fb = makeFakeElement('q-fb', 'p');
    fb.classList.add('hidden');
    let srcChanges = 0;
    const origSrc = img.src;
    Object.defineProperty(img, 'src', {
      get() { return this._s ?? origSrc; },
      set(v) { srcChanges++; this._s = v; this.currentSrc = v; },
    });
    SQ.wireQuestionImage(img, fb);
    img.emit('error');
    assert.equal(srcChanges, 1, 'should attempt fallback once');
    img.emit('error');
    assert.equal(srcChanges, 1, 'must not loop fallback without dataset');
    assert.equal(fb.classList.contains('hidden'), false);

    // 4. wireDialogBackdrop ignores right-click outside dialog
    const dlg = makeFakeElement('test-dlg', 'dialog');
    dlg.open = true;
    SQ.wireDialogBackdrop(dlg);
    dlg.emit('pointerdown', { pointerType: 'mouse', button: 2, clientX: 5, clientY: 5 });
    dlg.emit('pointerup', { pointerType: 'mouse', button: 2, clientX: 5, clientY: 5 });
    assert.equal(dlg.open, true, 'right-click outside must not close dialog');

    // 5. trapFocusInContainer skips elements inside [hidden]/[inert]
    const hiddenChild = makeFakeElement('h-btn', 'button');
    hiddenChild.closest = (sel) => sel.includes('[inert]') ? {} : null;
    const visibleA = makeFakeElement('v-a', 'button');
    const visibleB = makeFakeElement('v-b', 'button');
    const container = makeFakeElement('dlg', 'div');
    container.querySelectorAll = () => [hiddenChild, visibleA, visibleB];
    sandbox.document.activeElement = visibleB;
    let prevented = false;
    SQ.trapFocusInContainer({ key: 'Tab', shiftKey: false, preventDefault: () => { prevented = true; } }, container);
    assert.equal(prevented, true);
    assert.equal(visibleA._focused, true);
    assert.equal(hiddenChild._focused, undefined);

    // 6. announce skips detached announcer inside timer callback
    SQ.announce('first message');
    announcer.isConnected = false;
    fakeTimers.runByDelay(30);
    assert.equal(announcer.textContent, '', 'must not write to detached announcer');
  });

  it('player.js fences stale ANSWER_ACK rejections, validates timer numbers, guards join/session responses, handles Symbol errors, and avoids focus steal on langchange', async () => {
    const fakeTimers = makeFakeTimers();
    const elements = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elements.has(id)) elements.set(id, makeFakeElement(id, tag));
      return elements.get(id);
    };
    const ids = [
      'view-landing', 'view-host', 'view-player', 'topbar-meta',
      'player-join-form', 'join-code-input', 'join-name-input', 'join-btn',
      'player-error', 'player-room-preview', 'landing-host-card',
      'live-announcer', 'toast-region',
    ];
    for (const id of ids) getEl(id);
    const joinForm = getEl('player-join-form', 'form');
    const codeInput = getEl('join-code-input', 'input');
    const nameInput = getEl('join-name-input', 'input');
    const playerView = getEl('view-player', 'div');
    const playerError = getEl('player-error', 'p');
    const openInput = makeFakeElement('player-open-input', 'input');
    openInput.disabled = false;
    const timerFill = makeFakeElement('player-timer-fill', 'div');
    const timerSec = makeFakeElement('player-timer-sec', 'span');

    const toasts = [];
    const sockets = [];
    const winListeners = new Map();
    let fetchCalls = 0;
    let fetchImpl = async () => {
      fetchCalls++;
      return { ok: true, status: 200, json: async () => ({ name: 'PlayerOne' }) }; // missing room_code/player_token
    };
    let savedSess = null;
    const rafCalls = [];

    class FakeWS {
      constructor(url) {
        this.url = url;
        this.readyState = 1;
        this.sent = [];
        this.listeners = new Map();
        sockets.push(this);
      }
      addEventListener(type, fn) {
        if (!this.listeners.has(type)) this.listeners.set(type, []);
        this.listeners.get(type).push(fn);
      }
      emit(type, ev) {
        for (const fn of (this.listeners.get(type) || []).slice()) fn(ev);
      }
      emitJSON(obj) {
        this.emit('message', { data: JSON.stringify(obj) });
      }
      send(data) { this.sent.push(data); }
      close() { this.readyState = 3; }
    }
    FakeWS.OPEN = 1;
    FakeWS.CONNECTING = 0;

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
      Promise,
      setTimeout: fakeTimers.setTimeout,
      clearTimeout: fakeTimers.clearTimeout,
      requestAnimationFrame: (fn) => { rafCalls.push(fn); return rafCalls.length; },
      cancelAnimationFrame: () => {},
      WebSocket: FakeWS,
      fetch: (...args) => fetchImpl(...args),
      navigator: { onLine: true, vibrate: () => {} },
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test', search: '', hash: '' },
        addEventListener(type, fn) {
          if (!winListeners.has(type)) winListeners.set(type, []);
          winListeners.get(type).push(fn);
        },
        dispatchEvent(ev) {
          for (const fn of (winListeners.get(ev.type) || []).slice()) fn(ev);
        },
        SheetQuizI18n: makeStubI18n(),
        SheetQuizAudio: { playJoin: () => {}, playTap: () => {}, playReveal: () => {} },
        SheetQuiz: {
          apiUrl: (p) => `https://quiz.example.test/${p}`,
          wsUrl: (r, tok, role) => `wss://quiz.example.test/ws?room=${r}&role=${role}`,
          esc: (s) => String(s ?? ''),
          setVisible: (el, v) => { if (el) el.classList.toggle('hidden', !v); },
          safeImageUrl: () => '',
          wireQuestionImage: () => {},
          shapeSVG: () => '<svg></svg>',
          optionLetter: (i) => ['A', 'B', 'C', 'D'][i] || '?',
          saveSession: (d) => { savedSess = d; },
          loadSession: () => null,
          clearSession: () => { savedSess = null; },
          reconnectDelayWithJitter: () => ({ waitMs: 500, nextDelay: 1000 }),
          announce: () => {},
          toast: (m, isErr) => { toasts.push({ m, isErr }); },
        },
      },
      document: {
        visibilityState: 'visible',
        activeElement: null,
        getElementById(id) {
          if (id === 'player-open-input' && playerView.innerHTML.includes('player-open-input')) return openInput;
          if (id === 'player-timer-fill') return timerFill;
          if (id === 'player-timer-sec') return timerSec;
          return elements.get(id) || null;
        },
        querySelector: () => null,
        querySelectorAll: () => [],
        addEventListener: () => {},
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('player.js'), sandbox);

    // 1. Malformed /join 200 without room_code/player_token is rejected cleanly
    codeInput.value = 'ROOM1';
    nameInput.value = 'PlayerOne';
    joinForm.emit('submit', { preventDefault: () => {} });
    await flushMicrotasks();
    assert.equal(savedSess, null, 'must not save corrupt session');
    assert.equal(sockets.length, 0, 'must not open WS without room_code/token');
    assert.equal(playerError.textContent, 'err_join_room');

    // 2. Symbol error from server does not throw
    fetchImpl = async () => ({ ok: false, status: 400, json: async () => ({ error: Symbol('bad') }) });
    joinForm.emit('submit', { preventDefault: () => {} });
    await flushMicrotasks();
    assert.equal(playerError.textContent, '');

    // 3. Valid join enters player mode
    fetchImpl = async () => ({
      ok: true,
      status: 200,
      json: async () => ({ room_code: 'ROOM1', player_token: 'tok-1', name: 'PlayerOne' }),
    });
    joinForm.emit('submit', { preventDefault: () => {} });
    await flushMicrotasks();
    assert.equal(sockets.length, 1);
    const sock = sockets[0];
    sock.emit('open');

    // 4. Stale ANSWER_ACK rejection for Q0 while on Q1 must be ignored
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      question_index: 1,
      total_questions: 3,
      server_now_unix_ms: Date.now(),
      ends_at_unix_ms: 'not-a-number',
      question: { type: 'mcq', prompt: 'Q1?', options: ['A', 'B'], time_sec: 15 },
      self: { name: 'PlayerOne', score: 100, has_answered: true, last_choice: 0, rank: 1, rank_delta: Infinity },
    });
    // Malformed ends_at_unix_ms must not schedule rAF
    assert.equal(rafCalls.length, 0, 'malformed ends_at_unix_ms must not start rAF');

    const toastsBefore = toasts.length;
    sock.emitJSON({ type: 'ANSWER_ACK', accepted: false, question_index: 0, reason: 'deadline_passed' });
    assert.equal(toasts.length, toastsBefore, 'stale rejection must not toast');
    assert.ok(playerView.innerHTML.includes('answer_locked'), 'Q1 lock must remain intact');

    // 5. Paused timer with NaN remaining_ms yields 0s and scaleX(0.0000), not NaN
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      question_index: 1,
      total_questions: 3,
      paused: true,
      remaining_ms: 'bad',
      question: { type: 'text', prompt: 'Open Q?', time_sec: 20 },
      self: { name: 'PlayerOne', score: 100, has_answered: false, rank: 1, rank_delta: Infinity },
    });
    assert.equal(timerFill.style.transform, 'scaleX(0.0000)');
    assert.ok(!timerSec.textContent.includes('NaN'));

    // 6. sq:langchange while focus is NOT on #player-open-input skips auto-focus
    sandbox.document.activeElement = makeFakeElement('lang-en', 'button');
    openInput._focused = false;
    sandbox.window.dispatchEvent({ type: 'sq:langchange' });
    fakeTimers.runByDelay(50);
    assert.equal(openInput._focused, false, 'langchange must not steal focus to open input');

    // 7. rank_delta: Infinity renders no badge
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'LEADERBOARD',
      question_index: 1,
      total_questions: 3,
      leaderboard: [],
      self: { name: 'PlayerOne', score: 100, rank: 1, rank_delta: Infinity },
    });
    assert.ok(!playerView.innerHTML.includes('Infinity'), 'must not render Infinity rank delta');
  });

  it('voice.js transitions connect timeout to error, clears turnStartTimer on error, supports numeric correct_answer, and guards re-entrant stop before speechSynthesis.speak', async () => {
    const fakeTimers = makeFakeTimers();
    const sockets = [];
    const states = [];
    const spoken = [];
    let stopOnSpeaking = false;

    class FakeWS {
      constructor(url) {
        this.url = url;
        this.readyState = 0;
        this.listeners = new Map();
        sockets.push(this);
      }
      addEventListener(type, fn) {
        if (!this.listeners.has(type)) this.listeners.set(type, []);
        this.listeners.get(type).push(fn);
      }
      removeEventListener(type, fn) {
        if (!this.listeners.has(type)) return;
        this.listeners.set(type, this.listeners.get(type).filter((f) => f !== fn));
      }
      send() {}
      close() { this.readyState = 3; }
    }
    FakeWS.OPEN = 1;

    class FakeUtterance {
      constructor(text) { this.text = text; }
    }

    const sandbox = {
      URL,
      JSON,
      Math,
      Date,
      Number,
      Boolean,
      Array,
      Object,
      String,
      Set,
      Symbol,
      Promise,
      Uint8Array,
      ArrayBuffer,
      DataView,
      setTimeout: fakeTimers.setTimeout,
      clearTimeout: fakeTimers.clearTimeout,
      setInterval: fakeTimers.setInterval,
      clearInterval: fakeTimers.clearInterval,
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      WebSocket: FakeWS,
      SpeechSynthesisUtterance: FakeUtterance,
      fetch: async () => ({
        ok: true,
        json: async () => ({ gemini_live_enabled: true, model: 'test-model', default_voice: 'Puck', available_voices: ['Puck'], sample_rate: 24000 }),
      }),
      localStorage: { getItem: () => null, setItem: () => {} },
      window: {
        location: { href: 'https://quiz.example.test/' },
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent(ev) {
          if (ev.type === 'sq:voicestate') {
            states.push(ev.detail);
            if (stopOnSpeaking && ev.detail.state === 'speaking') {
              stopOnSpeaking = false;
              sandbox.window.SheetQuizVoice.stop();
            }
          }
        },
        speechSynthesis: {
          cancel: () => {},
          getVoices: () => [],
          speak: (utt) => { spoken.push(utt.text); },
        },
        SheetQuiz: {
          apiUrl: (p) => `https://quiz.example.test/${p}`,
          wsUrl: (r) => `wss://quiz.example.test/ws?room=${r}`,
          reconnectDelayWithJitter: () => ({ waitMs: 500, nextDelay: 1000 }),
        },
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('voice.js'), sandbox);
    const voice = sandbox.window.SheetQuizVoice;

    voice.setRoom('ROOM9', 'tok-9');
    const speakP = voice.speakQuestion({ type: 'mcq', prompt: 'Hello?', options: ['A'] }, 0, 1, 'en');
    await flushMicrotasks();
    assert.equal(sockets.length, 1);

    // 1. Connect timeout sets liveState = 'error' and emits error state
    fakeTimers.runByDelay(6000);
    await speakP;
    assert.ok(states.some((s) => s.state === 'error' && s.error === 'Voice connection timeout'), 'connect timeout must emit error state');

    // 2. Numeric correct_answer (including 0) reads out properly in fallback TTS
    spoken.length = 0;
    const revP = voice.speakReveal({ type: 'number', prompt: 'Count?', correct_answer: 0 }, 0, 1, 'en');
    await flushMicrotasks();
    fakeTimers.runByDelay(6000);
    await revP;
    assert.equal(spoken[spoken.length - 1], 'The correct answer is: 0.');

    // 3. Re-entrant voice.stop() inside sq:voicestate prevents zombie synth.speak()
    const before = spoken.length;
    stopOnSpeaking = true;
    const rev2 = voice.speakReveal({ type: 'number', prompt: 'Ans?', correct_answer: 42 }, 0, 1, 'en');
    await flushMicrotasks();
    fakeTimers.runByDelay(6000);
    await rev2;
    assert.equal(spoken.length, before, 're-entrant stop must suppress synth.speak');
  });

  it('host.js validates room_code on createRoom, handles missing matchMedia/hostView safely, guards keyboard repeats/modifiers, and validates strict numeric stats', async () => {
    const fakeTimers = makeFakeTimers();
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
      'host-desc', 'host-guide', 'host-card-title',
    ]) {
      getEl(id);
    }
    const createForm = getEl('host-create-form', 'form');
    const sheetInput = getEl('sheet-url-input', 'input');
    const hostError = getEl('host-error', 'p');
    const hostView = getEl('view-host', 'div');
    const nextBtn = makeFakeElement('host-next-btn', 'button');
    const timerFill = makeFakeElement('host-timer-fill', 'div');
    const timerSec = makeFakeElement('host-timer-sec', 'span');
    const docListeners = new Map();
    const sockets = [];
    let savedSess = null;
    let sentCommands = [];

    class FakeWS {
      constructor(url) {
        this.url = url;
        this.readyState = 1;
        this.listeners = new Map();
        sockets.push(this);
      }
      addEventListener(type, fn) {
        if (!this.listeners.has(type)) this.listeners.set(type, []);
        this.listeners.get(type).push(fn);
      }
      emit(type, ev) {
        for (const fn of (this.listeners.get(type) || []).slice()) fn(ev);
      }
      emitJSON(obj) {
        this.emit('message', { data: JSON.stringify(obj) });
      }
      send(data) { sentCommands.push(JSON.parse(data)); }
      close() { this.readyState = 3; }
    }
    FakeWS.OPEN = 1;

    let createResp = { ok: true, status: 200, json: async () => ({ host_token: 'h-tok' }) }; // missing room_code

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
      Map,
      Set,
      Promise,
      setTimeout: fakeTimers.setTimeout,
      clearTimeout: fakeTimers.clearTimeout,
      requestAnimationFrame: () => 1,
      cancelAnimationFrame: () => {},
      WebSocket: FakeWS,
      fetch: async (url) => {
        if (String(url).includes('api/auth/me')) {
          return { ok: true, status: 200, json: async () => ({ iap_required: false }) };
        }
        return createResp;
      },
      navigator: { onLine: true },
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test', pathname: '/', search: '', hash: '' },
        history: { replaceState: () => {} },
        addEventListener: () => {},
        confirm: () => true,
        matchMedia() { throw new Error('matchMedia unavailable'); },
        SheetQuizI18n: makeStubI18n(),
        SheetQuizAudio: null, // verify missing audio never throws
        SheetQuizVoice: null,
        SheetQuiz: {
          apiUrl: (p) => `https://quiz.example.test/${p}`,
          wsUrl: (r) => `wss://quiz.example.test/ws?room=${r}`,
          esc: (s) => String(s ?? ''),
          setVisible: (el, v) => { if (el) el.classList.toggle('hidden', !v); },
          safeImageUrl: () => '',
          wireQuestionImage: () => {},
          shapeSVG: () => '<svg></svg>',
          optionLetter: (i) => ['A', 'B', 'C', 'D'][i] || '?',
          saveSession: (d) => { savedSess = d; },
          loadSession: () => null,
          clearSession: () => { savedSess = null; },
          reconnectDelayWithJitter: () => ({ waitMs: 500, nextDelay: 1000 }),
          preloadImage: () => {},
          announce: () => {},
          toast: () => {},
          copyText: async () => true,
          wireDialogBackdrop: () => {},
          trapFocusInContainer: () => {},
          openShortcutsDialog: () => {},
        },
      },
      document: {
        body: makeFakeElement('body', 'body'),
        head: makeFakeElement('head', 'head'),
        scripts: [],
        activeElement: null,
        visibilityState: 'visible',
        getElementById(id) {
          if (id === 'host-next-btn') return nextBtn;
          if (id === 'host-timer-fill') return timerFill;
          if (id === 'host-timer-sec') return timerSec;
          return elements.get(id) || null;
        },
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => makeFakeElement('', tag),
        addEventListener(type, fn) {
          if (!docListeners.has(type)) docListeners.set(type, []);
          docListeners.get(type).push(fn);
        },
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('host.js'), sandbox);
    await Promise.resolve();

    // 1. Malformed POST /api/rooms response without room_code must not enter host mode
    sheetInput.value = 'https://docs.google.com/spreadsheets/d/abcdefghijklmnopqrstuv/edit';
    createForm.emit('submit', { preventDefault: () => {} });
    await flushMicrotasks();
    assert.equal(savedSess, null);
    assert.equal(sockets.length, 0);
    assert.equal(hostError.textContent, 'err_create_room');

    // 2. Valid createRoom works even when matchMedia throws and audio is null
    createResp = { ok: true, status: 200, json: async () => ({ room_code: 'HOST1', host_token: 'h-tok' }) };
    createForm.emit('submit', { preventDefault: () => {} });
    await flushMicrotasks();
    assert.equal(sockets.length, 1);
    const sock = sockets[0];
    sock.emit('open');

    // 3. Space/Enter with repeat or Ctrl/Meta/Alt must NOT trigger HOST_NEXT
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      room_code: 'HOST1',
      question_index: 0,
      total_questions: 2,
      paused: true,
      remaining_ms: 'bad',
      question: { type: 'mcq', prompt: 'Q?', options: ['A', 'B'], time_sec: 15 },
      players: [],
      questions: [],
      leaderboard: [],
    });
    assert.equal(timerFill.style.transform, 'scaleX(0.0000)');
    assert.ok(!timerSec.textContent.includes('NaN'));

    const keyHandler = docListeners.get('keydown')[0];
    const target = { tagName: 'DIV', closest: () => null };
    keyHandler({ code: 'Space', key: ' ', repeat: true, metaKey: false, ctrlKey: false, altKey: false, target, preventDefault: () => {} });
    keyHandler({ code: 'Enter', key: 'Enter', repeat: false, metaKey: false, ctrlKey: true, altKey: false, target, preventDefault: () => {} });
    assert.equal(sentCommands.length, 0, 'repeated or modified Space/Enter must not send HOST_NEXT');

    // 4. Reveal stats ignore empty-string / boolean numeric values
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_REVEAL',
      room_code: 'HOST1',
      question_index: 0,
      total_questions: 2,
      question: { type: 'mcq', prompt: 'Q?', options: ['A', 'B'], correct_index: 0, time_sec: 15 },
      question_stats: { answered_count: '', accuracy_pct: true, avg_response_ms: '1000' },
      players: [{ id: 'p1', name: 'One', score: 10 }],
      questions: [],
      leaderboard: [{ id: '', name: 'NoId', score: 10 }, { id: 'p1', name: 'One', score: 10 }],
      counts: [1, 0],
    });
    assert.ok(!hostView.innerHTML.includes('stats_answered'), 'empty string answered_count must be ignored');
    assert.ok(!hostView.innerHTML.includes('stats_accuracy'), 'boolean accuracy_pct must be ignored');
    assert.ok(!hostView.innerHTML.includes('stats_avg_time'), 'string avg_response_ms must be ignored');

    // 5. Podium omits merge button for player entries missing id
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'PODIUM',
      room_code: 'HOST1',
      question_index: 1,
      total_questions: 2,
      leaderboard: [{ id: '', name: 'NoId', score: 10 }, { id: 'p1', name: 'One', score: 20 }],
      podium_stats: { total_questions_played: true, avg_accuracy_pct: '' },
      players: [],
      questions: [],
    });
    assert.ok(!hostView.innerHTML.includes('data-merge-id=""'), 'must not render merge button with empty id');
    assert.ok(!hostView.innerHTML.includes('podium_best_accuracy'), 'boolean total_questions_played must be ignored');
  });
});
