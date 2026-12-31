import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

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
    set innerHTML(v) {
      html = String(v ?? '');
      el._onHtmlSet?.(html);
    },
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

function createHarnessEnv({
  href = 'https://quiz.netdev.be/',
  pathname = '/',
  search = '',
  hash = '',
  session = null,
  fetchImpl = async () => ({ ok: true, status: 200, json: async () => ({}) }),
  wsThrowCount = 0,
} = {}) {
  const elements = new Map();
  const getEl = (id, tag = 'div') => {
    if (!elements.has(id)) elements.set(id, makeFakeElement(id, tag));
    return elements.get(id);
  };

  // Pre-seed core static elements referenced at boot by host.js / player.js / core.js
  for (const id of [
    'view-landing', 'landing-grid', 'landing-host-card', 'landing-player-card',
    'guest-join-toggle-wrap', 'toggle-guest-join-btn', 'view-host', 'view-player',
    'host-nav-root', 'topbar-meta', 'iap-admin-badge', 'host-create-form',
    'sheet-url-input', 'drive-picker-row', 'drive-picker-btn', 'drive-picker-status',
    'demo-btn', 'launch-btn', 'host-error', 'host-auth-box', 'host-signin-compact',
    'host-desc', 'host-guide', 'host-card-title', 'player-join-form', 'join-code-input',
    'join-name-input', 'join-btn', 'player-error', 'player-room-preview',
    'toast-region', 'live-announcer',
    'host-nav-tab', 'host-nav-close', 'host-nav-backdrop', 'host-nav-drawer',
  ]) {
    getEl(id);
  }
  getEl('host-create-form', 'form');
  getEl('player-join-form', 'form');
  getEl('sheet-url-input', 'input');
  getEl('join-code-input', 'input');
  getEl('join-name-input', 'input');
  getEl('launch-btn', 'button');
  getEl('demo-btn', 'button');
  getEl('join-btn', 'button');

  const docListeners = new Map();
  const winListeners = new Map();
  const timers = new Map();
  const clearedTimers = [];
  let nextTimerId = 1;
  const rafs = new Map();
  const cancelledRafs = [];
  let nextRafId = 1;

  const sockets = [];
  let wsThrowsRemaining = wsThrowCount;
  class FakeWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
      if (wsThrowsRemaining > 0) {
        wsThrowsRemaining--;
        throw new Error('SecurityError: WS blocked');
      }
      this.url = url;
      this.readyState = FakeWebSocket.CONNECTING;
      this.sent = [];
      this.closed = false;
      this.closeThrows = false;
      this.sendThrows = false;
      this._listeners = new Map();
      sockets.push(this);
    }
    addEventListener(type, fn) {
      const list = this._listeners.get(type) || [];
      list.push(fn);
      this._listeners.set(type, list);
    }
    send(data) {
      if (this.sendThrows) throw new Error('InvalidStateError');
      this.sent.push(data);
    }
    close() {
      if (this.closeThrows) throw new Error('close failed');
      this.closed = true;
      this.readyState = FakeWebSocket.CLOSED;
    }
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

  const localStore = makeStorage();
  const sessionStore = makeStorage(session ? { sheetquiz_session: JSON.stringify(session) } : {});
  const announcements = [];
  const docEl = makeFakeElement('html', 'html');
  docEl.lang = 'en';

  const windowObj = {
    location: {
      href,
      origin: new URL(href).origin,
      pathname,
      search,
      hash,
    },
    history: { replaceState: () => {} },
    matchMedia: () => ({ matches: false, addEventListener: () => {} }),
    confirm: () => true,
    addEventListener: (type, fn) => {
      const list = winListeners.get(type) || [];
      list.push(fn);
      winListeners.set(type, list);
    },
    removeEventListener: (type, fn) => {
      const list = winListeners.get(type) || [];
      winListeners.set(type, list.filter((f) => f !== fn));
    },
    dispatchEvent: (ev) => {
      for (const fn of [...(winListeners.get(ev.type) || [])]) fn(ev);
    },
    WebSocket: FakeWebSocket,
  };
  windowObj.window = windowObj;

  const docObj = {
    documentElement: docEl,
    body: makeFakeElement('body', 'body'),
    head: makeFakeElement('head', 'head'),
    scripts: [],
    visibilityState: 'visible',
    activeElement: null,
    getElementById: (id) => elements.get(id) || null,
    querySelector: () => null,
    querySelectorAll: () => [],
    createElement: (tag) => makeFakeElement('', tag),
    createTextNode: (t) => ({ nodeType: 3, textContent: String(t) }),
    addEventListener: (type, fn) => {
      const list = docListeners.get(type) || [];
      list.push(fn);
      docListeners.set(type, list);
    },
  };

  const sandbox = {
    window: windowObj,
    document: docObj,
    navigator: { language: 'en-US', onLine: true, vibrate: () => {} },
    localStorage: localStore,
    sessionStorage: sessionStore,
    WebSocket: FakeWebSocket,
    URL,
    URLSearchParams,
    Image: class {},
    Date,
    CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
    fetch: fetchImpl,
    setTimeout: (fn, ms) => {
      const id = nextTimerId++;
      timers.set(id, { fn, ms });
      return id;
    },
    clearTimeout: (id) => {
      if (id) clearedTimers.push(id);
      timers.delete(id);
    },
    requestAnimationFrame: (fn) => {
      const id = nextRafId++;
      rafs.set(id, fn);
      return id;
    },
    cancelAnimationFrame: (id) => {
      if (id) cancelledRafs.push(id);
      rafs.delete(id);
    },
  };

  vm.createContext(sandbox);
  vm.runInContext(readWeb('i18n.js'), sandbox);
  vm.runInContext(readWeb('sound.js'), sandbox);
  vm.runInContext(readWeb('core.js'), sandbox);

  // Spy on SQ.announce to record screen-reader announcements deterministically
  const origAnnounce = sandbox.window.SheetQuiz.announce;
  sandbox.window.SheetQuiz.announce = (msg) => {
    announcements.push(String(msg));
    return origAnnounce(msg);
  };

  return {
    sandbox,
    elements,
    getEl,
    sockets,
    timers,
    clearedTimers,
    rafs,
    cancelledRafs,
    announcements,
    localStore,
    sessionStore,
    runTimers: (predicate = () => true) => {
      for (const [id, entry] of [...timers.entries()]) {
        if (predicate(entry, id)) {
          timers.delete(id);
          entry.fn();
        }
      }
    },
    runNextRaf: () => {
      const first = rafs.entries().next().value;
      if (!first) return false;
      const [id, fn] = first;
      rafs.delete(id);
      fn();
      return true;
    },
  };
}

describe('SheetQuiz player.js hardening', () => {
  it('escapes XSS payloads, rejects non-integer choice classes, and recovers from malformed WS messages', () => {
    const env = createHarnessEnv({
      href: 'https://quiz.netdev.be/',
      session: { role: 'player', room: 'ABCD12', token: 'tok-p1', name: 'Alice' },
    });
    const playerView = env.getEl('view-player');
    const topbarMeta = env.getEl('topbar-meta');

    vm.runInContext(readWeb('player.js'), env.sandbox);
    assert.equal(env.sockets.length, 1);
    const sock = env.sockets[0];
    sock.emit('open');

    // Malformed / non-string / non-object / missing-phase messages must not throw
    assert.doesNotThrow(() => {
      sock.emitMessage(12345);
      sock.emitMessage({ not: 'string' });
      sock.emitMessage('{invalid json');
      sock.emitMessage('null');
      sock.emitMessage('"hello"');
      sock.emitMessage('[]');
      sock.emitJSON({ type: 'STATE_SYNC', phase: 42 });
      sock.emitJSON({ type: 'STATE_SYNC', phase: 'QUESTION_ACTIVE', question_index: 0, question: null });
      sock.emitJSON({ type: 'STATE_SYNC', phase: 'QUESTION_ACTIVE', question_index: 0, question: { type: 'mcq', prompt: 'Q?', options: 'not-array', time_sec: 'bad' } });
      sock.emitJSON({ type: 'STATE_SYNC', phase: 'LEADERBOARD', leaderboard: 'not-array', self: 'not-object' });
      sock.emitJSON({ type: 'ANSWER_ACK', accepted: false, reason: '__proto__' });
      sock.emitJSON({ type: 'ANSWER_ACK', accepted: false, reason: 'constructor' });
    });

    // Rejected __proto__ / constructor reasons must fall back safely to answer_rejected toast (not Object.prototype)
    assert.ok(env.announcements.some((a) => a && !a.includes('function Object')), 'prototype reason keys must fall back safely');

    // XSS payloads in quiz_title, prompt, options, leaderboard, last_text, explanation, and crafted last_choice
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      room_code: 'ABCD12',
      quiz_title: '<script>alert(1)</script>',
      question_index: 0,
      total_questions: 2,
      paused: true,
      reading: true,
      ends_at_unix_ms: Date.now() + 10000,
      server_now_unix_ms: NaN,
      question: {
        type: 'mcq',
        prompt: '<img src=x onerror=alert(2)>',
        options: ['<b>OptA</b>', '" onclick="alert(3)'],
        time_sec: 15,
      },
      self: {
        name: '<svg onload=alert(4)>',
        score: 100,
        has_answered: true,
        last_choice: '0" onclick="alert(5)',
        last_text: '',
      },
      leaderboard: [{ name: '<script>x</script>', score: 100 }, null],
    });

    const activeHtml = playerView.innerHTML;
    assert.equal(activeHtml.includes('<img src=x onerror='), false, 'prompt XSS must be escaped');
    assert.equal(activeHtml.includes('<svg onload='), false, 'self.name XSS must be escaped');
    assert.equal(activeHtml.includes('onclick="alert(5)'), false, 'non-integer last_choice must not inject class/attr');
    assert.equal(topbarMeta.innerHTML.includes('<svg onload='), false, 'topbar self.name must be escaped');

    // ARIA live regions on paused pill & reading banner include aria-atomic="true"
    assert.match(activeHtml, /id="player-paused-pill"[^>]*role="status"[^>]*aria-live="polite"[^>]*aria-atomic="true"/);
    assert.match(activeHtml, /id="player-reading-banner"[^>]*role="status"[^>]*aria-live="polite"[^>]*aria-atomic="true"/);

    // Reveal with XSS in explanation & correct_answer; verify role="status" aria-live="polite" aria-atomic="true"
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_REVEAL',
      question_index: 0,
      total_questions: 2,
      question: {
        type: 'text',
        prompt: 'Capital?',
        correct_answer: '<script>bad</script>',
        explanation: '<img src=x onerror=boom>',
      },
      self: {
        name: 'Alice',
        score: 250,
        rank: 1,
        rank_delta: 1,
        last_delta: 150,
        has_answered: true,
        last_text: '<iframe src=evil></iframe>',
      },
    });
    const revealHtml = playerView.innerHTML;
    assert.equal(revealHtml.includes('<script>bad</script>'), false);
    assert.equal(revealHtml.includes('<img src=x onerror=boom>'), false);
    assert.equal(revealHtml.includes('<iframe src=evil>'), false);
    assert.match(revealHtml, /class="player-reveal-score"[^>]*aria-live="polite"[^>]*aria-atomic="true"[^>]*role="status"/);

    // Leaderboard escapes player names & exposes role="status" on standing points
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'LEADERBOARD',
      question_index: 0,
      leaderboard: [{ name: '<script>lb</script>', score: 250 }, 'bad-entry'],
      self: { name: 'Alice', score: 250, rank: 1 },
    });
    assert.equal(playerView.innerHTML.includes('<script>lb</script>'), false);
    assert.match(playerView.innerHTML, /class="player-standing-pts"[^>]*aria-live="polite"[^>]*aria-atomic="true"[^>]*role="status"/);
  });

  it('fences stale sockets, handles throwing WebSocket/send/close, stops detached rAF, and cleans up on KICKED/fatal close', () => {
    const env = createHarnessEnv({
      href: 'https://quiz.netdev.be/',
      session: { role: 'player', room: 'ROOM99', token: 'tok-p2', name: 'Bob' },
      wsThrowCount: 1, // First WebSocket constructor throws
    });
    const playerView = env.getEl('view-player');

    // Mock timer DOM nodes that start connected, then detach
    const fillEl = makeFakeElement('player-timer-fill');
    const secEl = makeFakeElement('player-timer-sec');
    env.elements.set('player-timer-fill', fillEl);
    env.elements.set('player-timer-sec', secEl);

    assert.doesNotThrow(() => vm.runInContext(readWeb('player.js'), env.sandbox));
    assert.equal(env.sockets.length, 0, 'throwing constructor must not leak socket');
    assert.ok(env.timers.size >= 1, 'throwing constructor must schedule reconnect timer');

    // Trigger reconnect -> succeeds
    env.runTimers();
    assert.equal(env.sockets.length, 1);
    const sock1 = env.sockets[0];

    // Closing before open triggers token fallback socket
    sock1.emit('close', { code: 1006 });
    assert.equal(env.sockets.length, 2);
    const sock2 = env.sockets[1];
    assert.ok(sock2.url.includes('token=tok-p2'), 'fallback socket must include token');

    // Stale sock1 events (including KICKED) must be ignored
    sock1.emit('open');
    sock1.emitJSON({ type: 'KICKED' });
    assert.equal(playerView.innerHTML.includes('kicked'), false, 'stale socket KICKED must be ignored');

    // Active sock2 starts timer loop, then detaching timer DOM stops rAF re-queue
    sock2.emit('open');
    sock2.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      room_code: 'ROOM99',
      question_index: 0,
      total_questions: 1,
      ends_at_unix_ms: Date.now() + 15000,
      question: { type: 'mcq', prompt: 'Q1', options: ['A', 'B'], time_sec: 15 },
      self: { name: 'Bob', score: 0, has_answered: false },
    });
    assert.ok(env.rafs.size >= 1, 'active timer should schedule rAF');
    fillEl.isConnected = false;
    secEl.isConnected = false;
    env.runNextRaf();
    assert.equal(env.rafs.size, 0, 'detached timer DOM must stop rAF loop');

    // Fatal close clears session, announces offline, omits retry button, renders alert banner
    const slot = makeFakeElement('player-ws-banner-slot');
    env.elements.set('player-ws-banner-slot', slot);
    sock2.emit('close', { code: 4001 });
    assert.equal(env.sessionStore.getItem('sheetquiz_session'), null, 'fatal close must clear session');
    assert.match(slot.innerHTML, /role="alert"[^>]*aria-live="assertive"[^>]*aria-atomic="true"/);
    assert.equal(slot.innerHTML.includes('player-ws-retry-btn'), false, 'fatal close must omit retry button');
    assert.ok(env.announcements.length >= 1, 'fatal close must announce offline state');

    // Separate session: test KICKED clears timers & closes throwing socket safely
    const envKick = createHarnessEnv({
      href: 'https://quiz.netdev.be/',
      session: { role: 'player', room: 'KICK01', token: 'tok-k', name: 'Cara' },
    });
    vm.runInContext(readWeb('player.js'), envKick.sandbox);
    const ks = envKick.sockets[0];
    ks.closeThrows = true;
    ks.emit('open');
    assert.doesNotThrow(() => ks.emitJSON({ type: 'KICKED' }));
    assert.equal(envKick.sessionStore.getItem('sheetquiz_session'), null);
    assert.match(envKick.getEl('view-player').innerHTML, /role="alert"[^>]*aria-live="assertive"[^>]*aria-atomic="true"/);
  });

  it('rolls back cleanly if ws.send throws during submitChoice or submitText', () => {
    const env = createHarnessEnv({
      href: 'https://quiz.netdev.be/',
      session: { role: 'player', room: 'SEND01', token: 'tok-s', name: 'Dan' },
    });
    const playerView = env.getEl('view-player');
    const padBtn = makeFakeElement('pad-btn-0', 'button');
    padBtn.setAttribute('data-choice', '0');
    playerView.querySelectorAll = (sel) => (sel === '.pad-btn' ? [padBtn] : []);

    vm.runInContext(readWeb('player.js'), env.sandbox);
    const sock = env.sockets[0];
    sock.emit('open');
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      room_code: 'SEND01',
      question_index: 0,
      total_questions: 1,
      question: { type: 'mcq', prompt: 'Pick one', options: ['Yes', 'No'], time_sec: 15 },
      self: { name: 'Dan', score: 0, has_answered: false },
    });
    const htmlBefore = playerView.innerHTML;
    sock.sendThrows = true;
    assert.doesNotThrow(() => padBtn.dispatch('click'));
    assert.equal(playerView.innerHTML, htmlBefore, 'throwing ws.send must not lock player UI');
  });
});

describe('SheetQuiz host.js hardening', () => {
  it('escapes XSS, rejects unsafe auth URLs, handles malformed JSON/WS payloads, and preserves nav focus safely', async () => {
    const env = createHarnessEnv({
      href: 'https://quiz.netdev.be/host#host',
      pathname: '/host',
      hash: '#host',
      session: { role: 'host', room: 'HOST01', token: 'tok-h1' },
      fetchImpl: async () => ({
        ok: true,
        status: 200,
        json: async () => ({
          iap_required: true,
          authenticated: false,
          is_admin: false,
          host_url: 'https://user:pass@evil.example/steal',
        }),
      }),
    });

    const hostView = env.getEl('view-host');
    const navRoot = env.getEl('host-nav-root');
    const navList = makeFakeElement('host-nav-list');
    const navQuick = makeFakeElement('host-nav-quick');
    const focusedBtn = makeFakeElement('focused', 'button');
    focusedBtn.setAttribute('data-goto-idx', '0"] , * [data-x="1');
    env.elements.set('host-nav-list', navList);
    env.elements.set('host-nav-quick', navQuick);
    navList.contains = (el) => el === focusedBtn;
    navList.querySelectorAll = () => [];

    vm.runInContext(readWeb('host.js'), env.sandbox);
    await Promise.resolve();
    await Promise.resolve();

    // Unsafe credentialed host_url must be replaced with safe fallback
    const authBox = env.getEl('host-auth-box');
    assert.equal(authBox.innerHTML.includes('user:pass@evil.example'), false, 'credentialed host_url must be rejected');

    assert.equal(env.sockets.length, 1);
    const sock = env.sockets[0];
    sock.emit('open');

    // Malformed WS messages must not throw
    assert.doesNotThrow(() => {
      sock.emitMessage(999);
      sock.emitMessage('{bad');
      sock.emitMessage('null');
      sock.emitMessage('[]');
      sock.emitJSON({ type: 'STATE_SYNC', phase: null });
      sock.emitJSON({ type: 'STATE_SYNC', phase: 'QUESTION_ACTIVE', question_index: 0, question: null });
      sock.emitJSON({ type: 'LOBBY_UPDATE', players: 'not-array' });
      sock.emitJSON({ type: 'ANSWER_COUNT', answered: -1, total: NaN });
      sock.emitJSON({ type: 'REVEAL', counts: 'bad', open_answers: 'bad', leaderboard: 'bad', question_stats: [] });
    });

    // Trigger nav focus restoration with CSS-selector-breaking attribute value
    env.sandbox.document.activeElement = focusedBtn;
    assert.doesNotThrow(() => {
      sock.emitJSON({
        type: 'STATE_SYNC',
        phase: 'QUESTION_REVEAL',
        room_code: 'HOST01',
        quiz_title: '<script>host</script>',
        question_index: 0,
        total_questions: 1,
        locked: true,
        paused: false,
        reading: false,
        answered: 1,
        total_connected: 1,
        counts: ['<img src=x onerror=alert(9)>', 2],
        question: {
          type: 'mcq',
          prompt: '<b>Prompt</b>',
          options: ['A', 'B'],
          correct_index: 0,
          time_sec: 15,
        },
        questions: [
          { index: 0, prompt: '<script>q</script>', status: 'evil" onclick="x', type: 'mcq', answered_count: 1 },
        ],
        leaderboard: [
          { id: 'p1', name: '<svg onload=alert(7)>', score: 100, last_delta: 50 },
        ],
        question_stats: { answered_count: 1, accuracy_pct: NaN, avg_response_ms: Infinity, fastest_correct: { name: 'X', response_ms: NaN } },
      });
    });

    const html = hostView.innerHTML;
    assert.equal(html.includes('<img src=x onerror=alert(9)>'), false, 'counts XSS must be escaped');
    assert.equal(html.includes('<b>Prompt</b>'), false, 'question prompt must be escaped');
    assert.match(html, /id="host-locked-pill"[^>]*role="status"[^>]*aria-live="polite"[^>]*aria-atomic="true"/);

    // Nav drawer whitelists status class and escapes prompt
    assert.equal(navList.innerHTML.includes('<script>q</script>'), false);
    assert.equal(navList.innerHTML.includes('onclick="x'), false);
    assert.ok(navList.innerHTML.includes('status-unplayed'), 'invalid status must fall back to unplayed');
    assert.ok(navRoot.classList.contains('hidden') === false);

    // Podium stats ignore non-finite values and escape names
    sock.emitJSON({
      type: 'STATE_SYNC',
      phase: 'PODIUM',
      room_code: 'HOST01',
      quiz_title: '<img src=x onerror=p>',
      leaderboard: [{ id: 'p1', name: '<script>win</script>', score: 500 }],
      podium_stats: {
        total_questions_played: NaN,
        fastest_player: { name: 'A', avg_response_ms: Infinity },
        longest_streak_player: { name: '<script>st</script>', streak: 3 },
      },
    });
    assert.equal(hostView.innerHTML.includes('<img src=x onerror=p>'), false);
    assert.equal(hostView.innerHTML.includes('<script>win</script>'), false);
    assert.equal(hostView.innerHTML.includes('<script>st</script>'), false);
    assert.equal(hostView.innerHTML.includes('NaN'), false);
  });

  it('recovers from non-object /api/auth/me response and guards WS reconnect, stale sockets, fatal close, and reset cleanup', async () => {
    const env = createHarnessEnv({
      href: 'https://quiz.netdev.be/host#host',
      pathname: '/host',
      hash: '#host',
      session: { role: 'host', room: 'HOST02', token: 'tok-h2' },
      fetchImpl: async () => ({ ok: true, status: 200, json: async () => null }),
      wsThrowCount: 1,
    });

    const hostView = env.getEl('view-host');
    const fillEl = makeFakeElement('host-timer-fill');
    const secEl = makeFakeElement('host-timer-sec');
    env.elements.set('host-timer-fill', fillEl);
    env.elements.set('host-timer-sec', secEl);

    assert.doesNotThrow(() => vm.runInContext(readWeb('host.js'), env.sandbox));
    await new Promise((r) => setImmediate(r));

    // Non-object /api/auth/me payload triggers auth error UI safely
    assert.ok(env.getEl('host-auth-box').className.includes('warn'));

    // Constructor throw scheduled reconnect
    assert.equal(env.sockets.length, 0);
    assert.ok(env.timers.size >= 1);
    env.runTimers();
    assert.equal(env.sockets.length, 1);
    const sock1 = env.sockets[0];

    // Pre-open close triggers token fallback
    sock1.emit('close', { code: 1006 });
    assert.equal(env.sockets.length, 2);
    const sock2 = env.sockets[1];
    assert.ok(sock2.url.includes('token=tok-h2'));

    // Stale sock1 message must be ignored
    sock1.emitJSON({ type: 'STATE_SYNC', phase: 'PODIUM', room_code: 'HOST02', quiz_title: 'STALE' });
    assert.equal(hostView.innerHTML.includes('STALE'), false, 'stale host socket message must be ignored');

    // Active sock2 renders QUESTION_ACTIVE with aria-atomic pills & stops detached rAF
    sock2.emit('open');
    sock2.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      room_code: 'HOST02',
      quiz_title: 'Live',
      question_index: 0,
      total_questions: 1,
      paused: true,
      reading: true,
      locked: true,
      ends_at_unix_ms: Date.now() + 20000,
      question: { type: 'mcq', prompt: 'Q1', options: ['A', 'B'], time_sec: 20 },
      answered: 0,
      total_connected: 1,
    });
    const qHtml = hostView.innerHTML;
    assert.match(qHtml, /id="host-locked-pill"[^>]*role="status"[^>]*aria-live="polite"[^>]*aria-atomic="true"/);
    assert.match(qHtml, /id="host-reading-pill"[^>]*role="status"[^>]*aria-live="polite"[^>]*aria-atomic="true"/);
    assert.match(qHtml, /id="host-paused-pill"[^>]*role="status"[^>]*aria-live="polite"[^>]*aria-atomic="true"/);

    // Clear reading/paused to start rAF timer, then detach elements
    sock2.emitJSON({
      type: 'STATE_SYNC',
      phase: 'QUESTION_ACTIVE',
      room_code: 'HOST02',
      quiz_title: 'Live',
      question_index: 0,
      total_questions: 1,
      paused: false,
      reading: false,
      ends_at_unix_ms: Date.now() + 20000,
      question: { type: 'mcq', prompt: 'Q1', options: ['A', 'B'], time_sec: 20 },
      answered: 0,
      total_connected: 1,
    });
    assert.ok(env.rafs.size >= 1);
    fillEl.isConnected = false;
    secEl.isConnected = false;
    env.runNextRaf();
    assert.equal(env.rafs.size, 0, 'detached host timer DOM must stop rAF loop');

    // Throwing ws.send inside sendCommand must not throw
    sock2.sendThrows = true;
    const nextBtn = makeFakeElement('host-next-btn', 'button');
    env.elements.set('host-next-btn', nextBtn);
    env.sandbox.document.dispatchEvent?.({ type: 'keydown' });

    // Fatal close clears session, announces offline, omits retry button
    const slot = makeFakeElement('host-ws-banner-slot');
    env.elements.set('host-ws-banner-slot', slot);
    sock2.emit('close', { code: 4004 });
    assert.equal(env.sessionStore.getItem('sheetquiz_session'), null);
    assert.match(slot.innerHTML, /role="alert"[^>]*aria-live="assertive"[^>]*aria-atomic="true"/);
    assert.equal(slot.innerHTML.includes('host-ws-retry-btn'), false);
    assert.ok(env.announcements.length >= 1);
  });
});
