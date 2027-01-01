import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

function makeElement(id = '', tagName = 'div') {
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
    open: false,
    isConnected: true,
    scrollTop: 0,
    dataset: {},
    style: {},
    parentNode: null,
    children,
    className: '',
    focusCalls: 0,
    classList: {
      add: (...names) => names.forEach((n) => n && classes.add(n)),
      remove: (...names) => names.forEach((n) => classes.delete(n)),
      toggle: (name, force) => {
        if (force === undefined) {
          if (classes.has(name)) {
            classes.delete(name);
            return false;
          }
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
      for (const ch of children) ch.parentNode = null;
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
    closest: () => null,
    querySelector: () => null,
    querySelectorAll: () => [],
    contains: () => false,
    focus: () => { el.focusCalls++; },
    scrollIntoView: () => {},
    getBoundingClientRect: () => ({ left: 10, right: 110, top: 10, bottom: 110 }),
    showModal: () => {
      if (el.open) throw new Error('InvalidStateError: dialog already open');
      el.open = true;
    },
    close: () => {
      el.open = false;
      el.dispatch('close');
    },
  };
  return el;
}

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
  };
}

describe('SheetQuiz R62 Deep-Audit Hardening', () => {
  it('core.js handles missing i18n, already-open lightbox, privacy focus restore, cancelled backdrop drag, and dataset-less images', () => {
    const els = new Map();
    const getEl = (id, tag = 'div') => {
      if (!els.has(id)) els.set(id, makeElement(id, tag));
      return els.get(id);
    };
    const privacyOpenBtn = getEl('privacy-open-btn', 'button');
    const privacyDialog = getEl('privacy-dialog', 'dialog');
    const privacyCloseX = getEl('privacy-close-x', 'button');
    const privacyCookiesBtn = getEl('privacy-cookies-btn', 'button');
    const imageLightbox = getEl('image-lightbox', 'dialog');
    const imageLightboxImg = getEl('image-lightbox-img', 'img');
    const imageLightboxCaption = getEl('image-lightbox-caption', 'p');
    const imageLightboxClose = getEl('image-lightbox-close', 'button');
    const shortcutsDialog = getEl('shortcuts-dialog', 'dialog');
    const shortcutsCloseX = getEl('shortcuts-close-x', 'button');

    const doc = {
      activeElement: privacyOpenBtn,
      getElementById: (id) => (els.has(id) ? els.get(id) : null),
      querySelector: () => null,
      createElement: (tag) => makeElement('', tag),
      documentElement: { setAttribute: () => {}, getAttribute: () => null, removeAttribute: () => {} },
    };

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
      setTimeout,
      clearTimeout,
      window: {
        location: { href: 'https://quiz.example.test/' },
        addEventListener: () => {},
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
        SheetQuizAnalytics: { openConsent: () => {} },
      },
      document: doc,
      localStorage: makeStorage(),
      sessionStorage: makeStorage(),
      navigator: {},
      Image: class { constructor() { this.src = ''; } },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    const SQ = sandbox.window.SheetQuiz;

    // Missing i18n must not crash privacy, lightbox, or shortcuts dialogs.
    assert.doesNotThrow(() => privacyOpenBtn.dispatch('click'));
    assert.equal(privacyDialog.open, true);
    privacyDialog.close();
    assert.equal(privacyOpenBtn.focusCalls, 1, 'privacy dialog must restore focus to opener on close');

    // Transitioning to consent banner must not yank focus back to privacyOpenBtn.
    privacyOpenBtn.dispatch('click');
    privacyCookiesBtn.dispatch('click');
    assert.equal(privacyOpenBtn.focusCalls, 1, 'cookies button transition must skip restoring focus to privacyOpenBtn');

    // Already-open lightbox must not throw InvalidStateError and must keep original trigger.
    const triggerA = makeElement('trig-a', 'button');
    const triggerB = makeElement('trig-b', 'button');
    assert.doesNotThrow(() => SQ.openImageLightbox('https://quiz.example.test/a.png', 'First', triggerA));
    assert.equal(imageLightbox.open, true);
    assert.doesNotThrow(() => SQ.openImageLightbox('https://quiz.example.test/b.png', 'Second', triggerB));
    assert.equal(imageLightboxImg.src, 'https://quiz.example.test/b.png');
    assert.equal(imageLightboxCaption.textContent, 'Second');
    imageLightbox.close();
    assert.equal(triggerA.focusCalls, 1, 'closing lightbox must restore focus to original trigger');
    assert.equal(triggerB.focusCalls, 0);

    // Cancelled backdrop pointer drag must not close a reopened dialog.
    assert.doesNotThrow(() => SQ.openShortcutsDialog(triggerA));
    assert.equal(shortcutsDialog.open, true);
    shortcutsDialog.dispatch('pointerdown', { clientX: 0, clientY: 0 });
    shortcutsDialog.dispatch('pointercancel');
    shortcutsDialog.dispatch('pointerup', { clientX: 0, clientY: 0 });
    assert.equal(shortcutsDialog.open, true, 'pointercancel must clear pressedOutside state');
    shortcutsDialog.dispatch('pointerdown', { clientX: 0, clientY: 0 });
    shortcutsDialog.dispatch('pointerup', { clientX: 0, clientY: 0 });
    assert.equal(shortcutsDialog.open, false);

    // wireQuestionImage must handle minimal img elements without dataset.
    const imgNoDataset = makeElement('img-no-ds', 'img');
    delete imgNoDataset.dataset;
    imgNoDataset.src = 'https://drive.google.com/thumbnail?id=1234567890abcd&sz=w1600';
    imgNoDataset.currentSrc = imgNoDataset.src;
    const fallback = makeElement('img-fb', 'p');
    fallback.classList.add('hidden');
    assert.doesNotThrow(() => SQ.wireQuestionImage(imgNoDataset, fallback));
    assert.doesNotThrow(() => imgNoDataset.dispatch('error'));
    assert.ok(imgNoDataset.src.includes('lh3.googleusercontent.com/d/1234567890abcd'));

    // Ensure references remain intact (avoid unused vars).
    assert.ok(privacyCloseX && imageLightboxClose && shortcutsCloseX);
  });

  it('voice.js unlocks silent buffer once per suspended ctx, cleans up throwing unlock, guards speechSynthesis getter, and formats invalid reveal fallback', async () => {
    const timers = new Map();
    let nextTimerId = 1;
    let silentNodes = 0;
    let disconnectedSilentNodes = 0;
    let throwUnlockStart = true;
    const events = [];
    const sockets = [];
    const winListeners = new Map();

    class FakeWS {
      constructor(url) {
        this.url = url;
        this.readyState = 0;
        this.sent = [];
        this.listeners = new Map();
        sockets.push(this);
      }
      addEventListener(type, fn) {
        const list = this.listeners.get(type) || [];
        list.push(fn);
        this.listeners.set(type, list);
      }
      removeEventListener(type, fn) {
        const list = this.listeners.get(type) || [];
        this.listeners.set(type, list.filter((f) => f !== fn));
      }
      send(raw) { this.sent.push(raw); }
      close() { this.readyState = 3; }
      emit(type, ev = {}) {
        if (type === 'open') this.readyState = 1;
        for (const fn of [...(this.listeners.get(type) || [])]) fn(ev);
      }
    }
    FakeWS.OPEN = 1;

    class FakeAudioCtx {
      constructor() {
        this.state = 'suspended';
        this.currentTime = 0;
        this.sampleRate = 24000;
        this.destination = {};
      }
      resume() { return Promise.resolve(); }
      close() { this.state = 'closed'; return Promise.resolve(); }
      createGain() {
        return {
          gain: { value: 1, setValueAtTime() {}, linearRampToValueAtTime() {}, cancelScheduledValues() {} },
          connect() {},
          disconnect() {},
        };
      }
      createBuffer(_ch, len, rate) {
        return {
          length: len,
          duration: len / rate,
          getChannelData: () => new Float32Array(len),
        };
      }
      createBufferSource() {
        const isUnlock = throwUnlockStart || silentNodes === 0;
        if (isUnlock) silentNodes++;
        const node = {
          buffer: null,
          onended: null,
          connect() {},
          disconnect() { if (isUnlock) disconnectedSilentNodes++; },
          start() {
            if (throwUnlockStart) {
              throwUnlockStart = false;
              throw new Error('unlock start failed');
            }
          },
          stop() {},
        };
        return node;
      }
    }

    const win = {
      location: { href: 'https://quiz.example.test/host' },
      AudioContext: FakeAudioCtx,
      addEventListener: (type, fn) => {
        const list = winListeners.get(type) || [];
        list.push(fn);
        winListeners.set(type, list);
      },
      removeEventListener: () => {},
      dispatchEvent: (ev) => events.push(ev),
    };
    Object.defineProperty(win, 'speechSynthesis', {
      get() { throw new Error('SecurityError: speechSynthesis blocked'); },
      configurable: true,
    });
    win.window = win;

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
      Uint8Array,
      ArrayBuffer,
      DataView,
      Float32Array,
      Set,
      WebSocket: FakeWS,
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      fetch: async () => ({
        ok: true,
        json: async () => ({ gemini_live_enabled: true, sample_rate: 24000, available_voices: ['Puck'] }),
      }),
      setTimeout: (fn, delay) => {
        const id = nextTimerId++;
        timers.set(id, { fn, delay });
        return id;
      },
      clearTimeout: (id) => timers.delete(id),
      setInterval: () => 999,
      clearInterval: () => {},
      window: win,
      document: {
        getElementById: () => null,
        querySelector: () => null,
        createElement: (tag) => makeElement('', tag),
        documentElement: { setAttribute: () => {}, getAttribute: () => null, removeAttribute: () => {} },
      },
      localStorage: makeStorage(),
      sessionStorage: makeStorage(),
      navigator: {},
    };
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    vm.runInContext(readWeb('voice.js'), sandbox);
    const voice = sandbox.window.SheetQuizVoice;

    voice.setRoom('ABCD', 'tok-1');
    const p = voice.speakQuestion({ type: 'mcq', prompt: 'Hello?', options: ['A', 'B'] }, 0, 1, 'en');
    for (let i = 0; i < 10; i++) await Promise.resolve();

    // Throwing silent unlock start must disconnect the allocated node.
    assert.equal(silentNodes, 1);
    assert.equal(disconnectedSilentNodes, 1);

    // Repeated gesture unlock while still suspended must not spawn extra silent nodes.
    for (const fn of winListeners.get('pointerdown') || []) fn();
    assert.equal(silentNodes, 1, 'suspended ctx must not allocate duplicate silent unlock nodes');

    // Open WS, send request, emit STATUS(resuming) to arm turnStartTimer (12000ms).
    const sock = sockets[0];
    assert.ok(sock);
    sock.emit('open');
    await p;
    assert.equal(sock.sent.length, 1);
    sock.emit('message', { data: JSON.stringify({ type: 'STATUS', state: 'resuming' }) });
    const turnTimerEntry = [...timers.entries()].find(([, t]) => t.delay === 12000);
    assert.ok(turnTimerEntry, 'STATUS resuming must arm 12000ms turnStartTimer');

    // Firing turnStartTimer exits stuck connecting state and emits sq:voicefinished(error).
    events.length = 0;
    turnTimerEntry[1].fn();
    assert.equal(voice.getState().state, 'idle');
    assert.equal(events.some((e) => e.type === 'sq:voicefinished' && e.detail.reason === 'error'), true);

    // Throwing speechSynthesis getter must not throw on stop/disconnect.
    assert.doesNotThrow(() => voice.stop());
    assert.doesNotThrow(() => voice.disconnect());

    // Invalid reveal correct_index must fall back to correct_answer rather than empty option text.
    const envFallback = {
      ...sandbox,
      window: {
        location: { href: 'https://quiz.example.test/host' },
        addEventListener: () => {},
        removeEventListener: () => {},
        dispatchEvent: () => {},
        speechSynthesis: {
          cancel() {},
          getVoices: () => [],
          speak(utt) { spokenText = utt.text; },
        },
      },
      SpeechSynthesisUtterance: class { constructor(text) { this.text = text; } },
      fetch: async () => ({ ok: true, json: async () => ({ gemini_live_enabled: false }) }),
    };
    let spokenText = '';
    envFallback.window.window = envFallback.window;
    vm.createContext(envFallback);
    vm.runInContext(readWeb('core.js'), envFallback);
    vm.runInContext(readWeb('voice.js'), envFallback);
    await envFallback.window.SheetQuizVoice.speakReveal(
      { type: 'mcq', options: ['A', 'B'], correct_index: 99, correct_answer: '42' },
      0,
      1,
      'en'
    );
    assert.equal(spokenText, 'The correct answer is: 42.');
    // Out-of-bounds correct_index without correct_answer emits clean unavailable message (not empty option text).
    await envFallback.window.SheetQuizVoice.speakReveal(
      { type: 'mcq', options: ['A', 'B'], correct_index: 99 },
      0,
      1,
      'en'
    );
    assert.equal(spokenText, 'Correct answer unavailable.');
  });

  it('player.js handles practice reveal audio, numeric 0 answers, stale ANSWER_ACK fencing, score pill patch, aria-invalid clearing, and langchange dialog focus guard', () => {
    const els = new Map();
    const getEl = (id, tag = 'div') => {
      if (!els.has(id)) els.set(id, makeElement(id, tag));
      return els.get(id);
    };
    const landingView = getEl('view-landing');
    const hostView = getEl('view-host');
    const playerView = getEl('view-player');
    const topbarMeta = getEl('topbar-meta');
    const joinForm = getEl('player-join-form', 'form');
    const codeInput = getEl('join-code-input', 'input');
    const nameInput = getEl('join-name-input', 'input');
    const joinBtn = getEl('join-btn', 'button');
    const playerError = getEl('player-error', 'p');
    const roomPreview = getEl('player-room-preview', 'p');
    const hostCard = getEl('landing-host-card');
    const scorePill = getEl('player-score-pill', 'span');
    const timerSec = getEl('player-timer-sec', 'span');
    const timerFill = getEl('player-timer-fill', 'div');

    let lastRevealWon = null;
    const sockets = [];
    const winListeners = new Map();
    let dialogOpen = false;

    class FakeWS {
      constructor() {
        this.readyState = 1;
        this.listeners = new Map();
        sockets.push(this);
      }
      addEventListener(type, fn) {
        const list = this.listeners.get(type) || [];
        list.push(fn);
        this.listeners.set(type, list);
      }
      send() {}
      close() { this.readyState = 3; }
      emitJSON(obj) {
        for (const fn of [...(this.listeners.get('message') || [])]) fn({ data: JSON.stringify(obj) });
      }
    }
    FakeWS.OPEN = 1;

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
      setTimeout,
      clearTimeout,
      requestAnimationFrame: () => 0,
      cancelAnimationFrame: () => {},
      WebSocket: FakeWS,
      fetch: async () => ({ ok: false, status: 404, json: async () => ({}) }),
      window: {
        location: { href: 'https://quiz.example.test/', search: '', hash: '' },
        addEventListener: (type, fn) => {
          const list = winListeners.get(type) || [];
          list.push(fn);
          winListeners.set(type, list);
        },
        dispatchEvent: () => {},
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
      },
      document: {
        activeElement: null,
        getElementById: (id) => (els.has(id) ? els.get(id) : null),
        querySelector: (sel) => (sel === 'dialog[open]' && dialogOpen ? makeElement('dlg', 'dialog') : null),
        querySelectorAll: () => [],
        createElement: (tag) => makeElement('', tag),
        addEventListener: () => {},
        documentElement: { setAttribute: () => {}, getAttribute: () => null, removeAttribute: () => {} },
      },
      localStorage: makeStorage(),
      sessionStorage: makeStorage({
        sheetquiz_session: JSON.stringify({ role: 'player', room: 'GAME', token: 'tok', name: 'Alice' }),
      }),
      navigator: { onLine: true },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    sandbox.window.SheetQuizI18n = {
      getLang: () => 'en',
      t: (k, v) => (k === 'pts' ? `${v?.n} pts` : (k === 'correct_answer_is' ? `Ans: ${v?.ans}` : k)),
    };
    sandbox.window.SheetQuizAudio = {
      playJoin: () => {},
      playTap: () => {},
      playReveal: (won) => { lastRevealWon = won; },
    };
    vm.runInContext(readWeb('player.js'), sandbox);

    // Clearing aria-invalid on codeInput / nameInput once user enters non-empty text.
    codeInput.setAttribute('aria-invalid', 'true');
    codeInput.value = 'ab12';
    codeInput.dispatch('input');
    assert.equal(codeInput.getAttribute('aria-invalid'), null);

    nameInput.setAttribute('aria-invalid', 'true');
    nameInput.value = 'Alice';
    nameInput.dispatch('input');
    assert.equal(nameInput.getAttribute('aria-invalid'), null);

    const sock = sockets[0];
    assert.ok(sock);

    // Active question patch updates #player-score-pill.
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      room_code: 'GAME',
      question_index: 0,
      total_questions: 2,
      question: { type: 'number', prompt: '0?', time_sec: 15, correct_answer: 0 },
      self: { name: 'Alice', score: 100, has_answered: false },
    });
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      room_code: 'GAME',
      question_index: 0,
      total_questions: 2,
      question: { type: 'number', prompt: '0?', time_sec: 15, correct_answer: 0 },
      self: { name: 'Alice', score: 250, has_answered: false },
    });
    assert.equal(scorePill.textContent, '250 pts');

    // Practice reveal with last_delta=0 and last_correct=true plays winning reveal sound and displays numeric 0 answer.
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_REVEAL',
      room_code: 'GAME',
      question_index: 0,
      total_questions: 2,
      question: { type: 'number', prompt: '0?', practice: true, correct_answer: 0 },
      self: { name: 'Alice', score: 250, last_delta: 0, last_correct: true, has_answered: true, last_text: '0' },
    });
    assert.equal(lastRevealWon, true, 'practice question reveal must use last_correct for audio');
    assert.ok(playerView.innerHTML.includes('Ans: 0'), 'numeric 0 correct_answer must not be dropped');

    // Stale ANSWER_ACK while in QUESTION_REVEAL must not re-render or overwrite state.
    const prevHtml = playerView.innerHTML;
    sock.emitJSON({ type: 'ANSWER_ACK', accepted: true, question_index: 0, choice: 1 });
    assert.equal(playerView.innerHTML, prevHtml, 'stale ANSWER_ACK outside QUESTION_ACTIVE must be ignored');

    // sq:langchange must not steal focus when a dialog is open.
    const openInput = makeElement('player-open-input', 'input');
    openInput.disabled = false;
    els.set('player-open-input', openInput);
    sandbox.document.activeElement = openInput;
    dialogOpen = true;
    for (const fn of winListeners.get('sq:langchange') || []) fn();
    assert.equal(openInput.focusCalls, 0, 'langchange must not steal focus out of an open dialog');

    assert.ok(landingView && hostView && topbarMeta && joinForm && joinBtn && playerError && roomPreview && hostCard && timerSec && timerFill);
  });

  it('host.js disconnects voice on fatal WS close, rejects stale REVEAL index, cleans up CSV export on error, and handles reconnecting voice state', async () => {
    const els = new Map();
    const getEl = (id, tag = 'div') => {
      if (!els.has(id)) els.set(id, makeElement(id, tag));
      return els.get(id);
    };
    const required = [
      'view-landing', 'view-host', 'view-player', 'topbar-meta', 'iap-admin-badge',
      'host-create-form', 'sheet-url-input', 'drive-picker-row', 'drive-picker-btn',
      'drive-picker-status', 'demo-btn', 'launch-btn', 'host-error', 'host-auth-box',
      'host-signin-compact', 'host-desc', 'host-guide', 'host-card-title', 'host-nav-root',
    ];
    for (const id of required) getEl(id);
    const voiceStatus = getEl('host-voice-status', 'span');
    const voiceSpeakBtn = getEl('voice-speak-btn', 'button');
    const mergeDlg = getEl('merge-player-dialog', 'dialog');
    const mergeList = getEl('merge-target-list', 'div');
    const exportBtn = getEl('host-export-csv-btn', 'button');

    let voiceDisconnects = 0;
    let voiceStops = 0;
    let voiceState = {
      enabled: true,
      autoRead: true,
      readOptions: true,
      voiceName: 'Puck',
      geminiLive: true,
      availableVoices: ['Puck'],
      state: 'reconnecting',
      transcript: '',
      error: '',
    };
    const sockets = [];
    const winListeners = new Map();
    const bodyChildren = [];
    let revokedUrls = 0;
    const timeouts = [];

    class FakeWS {
      constructor() {
        this.readyState = 1;
        this.listeners = new Map();
        sockets.push(this);
      }
      addEventListener(type, fn) {
        const list = this.listeners.get(type) || [];
        list.push(fn);
        this.listeners.set(type, list);
      }
      send() {}
      close() { this.readyState = 3; }
      emit(type, ev = {}) {
        for (const fn of [...(this.listeners.get(type) || [])]) fn(ev);
      }
      emitJSON(obj) {
        this.emit('message', { data: JSON.stringify(obj) });
      }
    }
    FakeWS.OPEN = 1;
    FakeWS.CONNECTING = 0;

    const sandbox = {
      URL: Object.assign(URL, {
        createObjectURL: () => 'blob:https://quiz.example.test/csv',
        revokeObjectURL: () => { revokedUrls++; },
      }),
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
      setTimeout: (fn) => { timeouts.push(fn); return timeouts.length; },
      clearTimeout: () => {},
      requestAnimationFrame: () => 0,
      cancelAnimationFrame: () => {},
      WebSocket: FakeWS,
      fetch: async () => ({
        ok: true,
        status: 200,
        json: async () => ({}),
        blob: async () => ({}),
      }),
      window: {
        location: { href: 'https://quiz.example.test/host#host', pathname: '/host', search: '', hash: '#host' },
        history: { replaceState: () => {} },
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
        addEventListener: (type, fn) => {
          const list = winListeners.get(type) || [];
          list.push(fn);
          winListeners.set(type, list);
        },
        dispatchEvent: () => {},
      },
      document: {
        activeElement: null,
        body: {
          classList: { toggle: () => {}, remove: () => {} },
          appendChild: (ch) => { ch.parentNode = sandbox.document.body; bodyChildren.push(ch); return ch; },
          removeChild: (ch) => {
            const idx = bodyChildren.indexOf(ch);
            if (idx !== -1) bodyChildren.splice(idx, 1);
            ch.parentNode = null;
          },
        },
        scripts: [],
        getElementById: (id) => (els.has(id) ? els.get(id) : null),
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => {
          const el = makeElement('', tag);
          if (tag === 'a') {
            el.click = () => { throw new Error('download blocked'); };
          }
          return el;
        },
        addEventListener: () => {},
        documentElement: { setAttribute: () => {}, getAttribute: () => null, removeAttribute: () => {} },
      },
      localStorage: makeStorage(),
      sessionStorage: makeStorage({
        sheetquiz_session: JSON.stringify({ role: 'host', room: 'HOST1', token: 'htok' }),
      }),
      navigator: { onLine: true },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    sandbox.window.SheetQuizI18n = { getLang: () => 'en', t: (k) => k };
    sandbox.window.SheetQuizAudio = {
      playJoin: () => {},
      playQuestionStart: () => {},
      playQuestionCueShort: () => {},
      playReveal: () => {},
      playPodium: () => {},
      playTick: () => {},
    };
    sandbox.window.SheetQuizVoice = {
      init: async () => {},
      setRoom: () => {},
      isEnabled: () => true,
      setEnabled: () => {},
      isAutoRead: () => false,
      isReadOptions: () => true,
      getState: () => voiceState,
      speakQuestion: () => {},
      speakReveal: () => {},
      stop: () => { voiceStops++; },
      disconnect: () => { voiceDisconnects++; },
    };
    vm.runInContext(readWeb('host.js'), sandbox);

    const sock = sockets[0];
    assert.ok(sock);

    // Sync active question Q2 (index 1).
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      room_code: 'HOST1',
      question_index: 1,
      total_questions: 3,
      question: { type: 'mcq', prompt: 'Q2?', options: ['A', 'B'], time_sec: 20, correct_answer: 'A' },
      players: [],
      questions: [],
      leaderboard: [],
    });

    // Voice reconnecting state shows connecting status and Stop label.
    for (const fn of winListeners.get('sq:voicestate') || []) fn();
    assert.equal(voiceStatus.textContent, 'voice_state_connecting');
    assert.equal(voiceSpeakBtn.textContent, 'voice_stop_btn');

    // Stale REVEAL for question_index 0 must NOT overwrite Q2's correct_answer.
    sock.emitJSON({
      type: 'REVEAL',
      question_index: 0,
      correct_answer: 'STALE',
      counts: [9, 9],
    });
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_REVEAL',
      room_code: 'HOST1',
      question_index: 1,
      total_questions: 3,
      question: { type: 'mcq', prompt: 'Q2?', options: ['A', 'B'], time_sec: 20, correct_answer: 'A' },
      players: [],
      questions: [],
      leaderboard: [],
    });
    // Wait: renderHost outputs Q2 HTML; verify stale counts/answer didn't leak.
    assert.equal(els.get('view-host').innerHTML.includes('STALE'), false);

    // Verify PODIUM CSV export removes anchor and schedules URL revocation even if a.click() throws.
    const podiumExportBtn = makeElement('host-export-csv-btn', 'button');
    els.set('host-export-csv-btn', podiumExportBtn);
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'PODIUM',
      room_code: 'HOST1',
      question_index: 1,
      total_questions: 3,
      players: [{ id: 'p1', name: 'A', score: 10 }, { id: 'p2', name: 'B', score: 5 }],
      questions: [],
      leaderboard: [{ id: 'p1', name: 'A', score: 10 }, { id: 'p2', name: 'B', score: 5 }],
    });
    podiumExportBtn.dispatch('click');
    for (let i = 0; i < 6; i++) await Promise.resolve();
    assert.equal(bodyChildren.length, 0, 'failed CSV download click must still remove anchor from body');
    while (timeouts.length) timeouts.shift()();
    assert.equal(revokedUrls, 1, 'failed CSV download click must still revoke object URL');

    // Fatal WS close must disconnect voice.
    sock.emit('close', { code: 4001 });
    assert.equal(voiceDisconnects, 1, 'fatal WS close must disconnect voice session');

    // Merge dialog and voice stop verified.
    assert.ok(mergeDlg && mergeList && voiceStops >= 1);
  });
});
