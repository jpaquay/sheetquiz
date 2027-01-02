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
  let queryMap = new Map();
  let queryAllMap = new Map();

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
    },
    getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
    hasAttribute: (k) => attrs.has(k),
    removeAttribute: (k) => attrs.delete(k),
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
      const keep = [];
      for (const item of list) {
        if (!item.once) keep.push(item);
      }
      if (listeners.has(type)) {
        listeners.set(type, (listeners.get(type) || []).filter((item) => !item.once));
      }
      for (const item of list) item.fn(ev);
    },
    _setQuery: (sel, target) => queryMap.set(sel, target),
    _setQueryAll: (sel, targets) => queryAllMap.set(sel, targets),
    querySelector: (sel) => queryMap.get(sel) || null,
    querySelectorAll: (sel) => queryAllMap.get(sel) || [],
    contains: (node) => el._containsFn ? el._containsFn(node) : (node === el || children.includes(node)),
    closest: () => null,
    focus: () => { el.focused = true; el.focusCalls++; },
    click: () => { el.clickCalls++; if (el._onClick) el._onClick(); },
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

function createAppEnv({
  href = 'https://quiz.example.test/',
  pathname = '/',
  search = '',
  hash = '',
  session = null,
  localInit = {},
  fetchImpl = async () => ({ ok: true, status: 200, json: async () => ({}) }),
  desktop = false,
  confirmImpl = () => true,
  voiceStub = null,
  audioStub = null,
  speechSynthesis = null,
  SpeechSynthesisUtteranceCtor = null,
  nowStart = 1_760_000_000_000,
} = {}) {
  let fakeNow = nowStart;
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
    'toast-region', 'live-announcer',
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
  getEl('drive-picker-btn', 'button');

  const docListeners = new Map();
  const winListeners = new Map();
  const docQueryMap = new Map();
  const timers = new Map();
  const clearedTimers = [];
  let nextTimerId = 1;
  const rafs = new Map();
  const cancelledRafs = [];
  let nextRafId = 1;
  const sockets = [];
  const announcements = [];
  const toasts = [];
  const historyCalls = [];
  const revokedUrls = [];
  const createdUrls = [];
  const appendedHeadScripts = [];
  const trackedEvents = [];

  class FakeWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
      this.url = url;
      this.readyState = FakeWebSocket.CONNECTING;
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
      this.readyState = FakeWebSocket.CLOSED;
    }
    emit(type, ev = {}) {
      if (type === 'open') this.readyState = FakeWebSocket.OPEN;
      if (type === 'close') this.readyState = FakeWebSocket.CLOSED;
      for (const fn of [...(this._listeners.get(type) || [])]) fn(ev);
    }
    emitJSON(obj) {
      this.emit('message', { data: JSON.stringify(obj) });
    }
  }

  const localStore = makeStorage(localInit);
  const sessionStore = makeStorage(session ? { sheetquiz_session: JSON.stringify(session) } : {});
  const savedSessions = [];
  const clearedSessions = [];

  const docEl = makeFakeElement('html', 'html');
  docEl.lang = 'en';
  const bodyEl = makeFakeElement('body', 'body');
  const headEl = makeFakeElement('head', 'head');
  const scriptsList = [];
  const origHeadAppend = headEl.appendChild;
  headEl.appendChild = (node) => {
    appendedHeadScripts.push(node);
    scriptsList.push(node);
    return origHeadAppend(node);
  };
  const origHeadRemove = headEl.removeChild;
  headEl.removeChild = (node) => {
    const idx = scriptsList.indexOf(node);
    if (idx !== -1) scriptsList.splice(idx, 1);
    return origHeadRemove(node);
  };

  const docObj = {
    documentElement: docEl,
    body: bodyEl,
    head: headEl,
    scripts: scriptsList,
    visibilityState: 'visible',
    activeElement: null,
    getElementById: (id) => elements.get(id) || null,
    querySelector: (sel) => docQueryMap.get(sel) || null,
    querySelectorAll: () => [],
    createElement: (tag) => makeFakeElement('', tag),
    createTextNode: (t) => ({ nodeType: 3, textContent: String(t) }),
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
    dispatch: (type, ev = {}) => {
      for (const fn of [...(docListeners.get(type) || [])]) fn(ev);
    },
  };

  const windowObj = {
    location: {
      href,
      origin: new URL(href).origin,
      pathname,
      search,
      hash,
    },
    history: {
      replaceState: (_state, _title, nextUrl) => {
        historyCalls.push(String(nextUrl));
      },
    },
    matchMedia: (q) => ({
      matches: q.includes('min-width') ? desktop : false,
      addEventListener: () => {},
    }),
    confirm: confirmImpl,
    localStorage: localStore,
    sessionStorage: sessionStore,
    WebSocket: FakeWebSocket,
    speechSynthesis,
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
      return true;
    },
    SheetQuizI18n: {
      t: (key, vars = {}) => {
        const suffix = Object.keys(vars).length ? `:${JSON.stringify(vars)}` : '';
        return `${key}${suffix}`;
      },
      getLang: () => 'en',
    },
    SheetQuizAudio: audioStub || {
      playJoin: () => {},
      playQuestionCueShort: () => {},
      playQuestionStart: () => {},
      playReveal: () => {},
      playPodium: () => {},
      playTick: () => {},
      playTap: () => {},
    },
    SheetQuizVoice: voiceStub || null,
    SheetQuizAnalytics: {
      track: (name, props) => trackedEvents.push({ name, props }),
    },
    SheetQuiz: {
      esc: (s) => String(s ?? '').replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;').replace(/'/g, '&#39;'),
      setVisible: (el, visible) => {
        if (!el) return;
        el.classList.toggle('hidden', !visible);
      },
      apiUrl: (p) => `/${String(p || '').replace(/^\/+/, '')}`,
      wsUrl: (p) => `wss://quiz.example.test/${String(p || '').replace(/^\/+/, '')}`,
      optionLetter: (i) => ['A', 'B', 'C', 'D'][i] || String(i + 1),
      shapeSVG: () => '<svg></svg>',
      safeImageUrl: (u) => (typeof u === 'string' && /^https:\/\//.test(u) ? u : ''),
      imageFallbackUrl: () => '',
      preloadImage: () => {},
      wireQuestionImage: () => {},
      reconnectDelayWithJitter: (d) => Math.min(d, 10000),
      trapFocusInContainer: (ev) => { ev._trapped = true; },
      wireDialogBackdrop: () => {},
      openShortcutsDialog: () => {},
      toast: (msg, isErr) => toasts.push({ msg, isErr: Boolean(isErr) }),
      announce: (msg) => announcements.push(String(msg)),
      copyText: async () => true,
      loadSession: () => session,
      saveSession: (s) => savedSessions.push(s),
      clearSession: (r) => clearedSessions.push(r),
    },
  };
  windowObj.window = windowObj;

  const FakeDate = function DateShim(...args) {
    if (!args.length) return new Date(fakeNow);
    return new Date(...args);
  };
  FakeDate.now = () => fakeNow;
  FakeDate.UTC = Date.UTC;
  FakeDate.parse = Date.parse;

  const sandbox = {
    window: windowObj,
    document: docObj,
    navigator: { onLine: true },
    localStorage: localStore,
    sessionStorage: sessionStore,
    WebSocket: FakeWebSocket,
    URL,
    URLSearchParams,
    Blob: class FakeBlob { constructor(parts) { this.parts = parts; } },
    Event: class FakeEvent { constructor(type) { this.type = type; } },
    CustomEvent: class FakeCustomEvent { constructor(type, init = {}) { this.type = type; this.detail = init.detail; } },
    Date: FakeDate,
    Math,
    Number,
    String,
    Boolean,
    Array,
    Object,
    JSON,
    Map,
    Set,
    RegExp,
    Error,
    Promise,
    Uint8Array,
    Int16Array,
    DataView,
    ArrayBuffer,
    encodeURIComponent,
    decodeURIComponent,
    fetch: fetchImpl,
    SpeechSynthesisUtterance: SpeechSynthesisUtteranceCtor,
    requestAnimationFrame: (cb) => {
      const id = nextRafId++;
      rafs.set(id, cb);
      return id;
    },
    cancelAnimationFrame: (id) => {
      cancelledRafs.push(id);
      rafs.delete(id);
    },
    setTimeout: (cb, ms = 0) => {
      const id = nextTimerId++;
      timers.set(id, { cb, ms, interval: false });
      return id;
    },
    clearTimeout: (id) => {
      clearedTimers.push(id);
      timers.delete(id);
    },
    setInterval: (cb, ms = 0) => {
      const id = nextTimerId++;
      timers.set(id, { cb, ms, interval: true });
      return id;
    },
    clearInterval: (id) => {
      clearedTimers.push(id);
      timers.delete(id);
    },
    console: { log: () => {}, warn: () => {}, error: () => {} },
  };
  sandbox.URL.createObjectURL = (b) => {
    const u = `blob:fake/${createdUrls.length + 1}`;
    createdUrls.push({ u, b });
    return u;
  };
  sandbox.URL.revokeObjectURL = (u) => revokedUrls.push(u);
  sandbox.globalThis = sandbox;

  const ctx = vm.createContext(sandbox);
  const env = {
    ctx,
    window: windowObj,
    document: docObj,
    elements,
    getEl,
    docQueryMap,
    timers,
    clearedTimers,
    rafs,
    cancelledRafs,
    sockets,
    announcements,
    toasts,
    historyCalls,
    createdUrls,
    revokedUrls,
    appendedHeadScripts,
    scriptsList,
    trackedEvents,
    savedSessions,
    clearedSessions,
    localStore,
    sessionStore,
    advanceNow: (ms) => { fakeNow += ms; },
    flushRaf: (maxSteps = 1) => {
      for (let i = 0; i < maxSteps; i++) {
        const batch = [...rafs.entries()];
        rafs.clear();
        if (!batch.length) break;
        for (const [, cb] of batch) cb(fakeNow);
      }
    },
    fireTimer: (predicate) => {
      for (const [id, t] of [...timers.entries()]) {
        if (predicate(t, id)) {
          if (!t.interval) timers.delete(id);
          t.cb();
        }
      }
    },
    fireAllTimers: () => {
      const list = [...timers.entries()];
      for (const [id, t] of list) {
        if (!t.interval) timers.delete(id);
        t.cb();
      }
    },
    runScript: (file) => vm.runInContext(readWeb(file), ctx, { filename: file }),
    cleanup: () => {
      timers.clear();
      rafs.clear();
      sockets.length = 0;
    },
  };
  activeCleanups.push(env.cleanup);
  return env;
}

const flushMicrotasks = async (n = 4) => {
  for (let i = 0; i < n; i++) await Promise.resolve();
};

describe('SheetQuiz Round 243 Offline Web Hardening Suite', () => {
  describe('host.js Google Drive Picker, OAuth query stripping & IAP gates', () => {
    it('strips oauth_error query param cleanly while preserving pathname and hash', async () => {
      const env = createAppEnv({
        href: 'https://quiz.example.test/host?oauth_error=access_denied&keep=1#host',
        pathname: '/host',
        search: '?oauth_error=access_denied&keep=1',
        hash: '#host',
      });
      env.runScript('host.js');
      await flushMicrotasks();

      assert.match(env.getEl('host-error').textContent, /oauth_callback_err/);
      assert.match(env.getEl('host-error').textContent, /access_denied/);
      assert.deepEqual(env.historyCalls, ['/host?keep=1#host']);
    });

    it('keeps OAuth picker token strictly in memory, deduplicates scripts, evicts failed loads, and clears on sheet edit', async () => {
      const env = createAppEnv({
        fetchImpl: async () => ({
          ok: true,
          status: 200,
          json: async () => ({
            picker_configured: true,
            picker_client_id: 'client-id-123',
            picker_api_key: 'picker-key-placeholder',
            picker_app_id: 'app-id-123',
            iap_required: false,
            is_admin: true,
          }),
        }),
      });
      env.runScript('host.js');
      await flushMicrotasks(6);

      // Should have appended GSI and gapi scripts once each
      assert.equal(env.appendedHeadScripts.length, 2);
      assert.equal(env.getEl('drive-picker-row').classList.contains('hidden'), false);

      // First script fails -> removed from head & cache evicted
      const failedScript = env.appendedHeadScripts[0];
      failedScript.onerror();
      await flushMicrotasks(4);
      assert.equal(env.scriptsList.length, 1);

      // Re-open picker retries failed script only (reusing surviving gapi script)
      env.getEl('drive-picker-btn').dispatch('click');
      await flushMicrotasks(4);
      assert.equal(env.scriptsList.length, 2);

      // Simulate GSI + gapi + Picker ready
      let capturedCallback = null;
      let capturedErrorCallback = null;
      let capturedViewMime = '';
      env.window.gapi = {
        load: (name, opts) => {
          assert.equal(name, 'picker');
          opts.callback();
        },
      };
      env.window.google = {
        accounts: {
          oauth2: {
            initTokenClient: (cfg) => {
              capturedCallback = cfg.callback;
              capturedErrorCallback = cfg.error_callback;
              return { requestAccessToken: () => {} };
            },
          },
        },
        picker: {
          ViewId: { SPREADSHEETS: 'SPREADSHEETS' },
          Action: { PICKED: 'picked', CANCEL: 'cancel' },
          View: class {
            setMimeTypes(m) { capturedViewMime = m; }
          },
          PickerBuilder: class {
            addView() { return this; }
            setLocale() { return this; }
            setOAuthToken() { return this; }
            setDeveloperKey() { return this; }
            setAppId() { return this; }
            setOrigin() { return this; }
            setCallback(fn) { this._cb = fn; return this; }
            build() {
              const cb = this._cb;
              return { setVisible: () => { env._pickerCb = cb; } };
            }
          },
        },
      };

      // Resolve both loaded scripts
      for (const s of [...env.scriptsList]) {
        if (typeof s.onload === 'function') s.onload();
      }
      await flushMicrotasks(6);
      assert.equal(typeof capturedCallback, 'function');

      // Token response -> PICKED action
      capturedCallback({ access_token: 'ephemeral-mem-token' });
      assert.equal(capturedViewMime, 'application/vnd.google-apps.spreadsheet');
      env._pickerCb({
        action: 'picked',
        docs: [{ id: '1AbCdEfGhIjKlMnOpQrStUvWxYz', name: 'Geography Round' }],
      });

      // Token never written to localStorage or sessionStorage
      assert.equal([...env.localStore._map.values()].join(' ').includes('ephemeral-mem-token'), false);
      assert.equal([...env.sessionStore._map.values()].join(' ').includes('ephemeral-mem-token'), false);
      assert.equal(env.getEl('sheet-url-input').value, 'https://docs.google.com/spreadsheets/d/1AbCdEfGhIjKlMnOpQrStUvWxYz/edit');
      assert.equal(env.getEl('drive-picker-status').classList.contains('hidden'), false);
      assert.ok(env.getEl('launch-btn').focusCalls >= 1);

      // Editing sheet URL to a different ID clears picker status
      env.getEl('sheet-url-input').value = 'https://docs.google.com/spreadsheets/d/9ZyXwVuTsRqPoNmLkJiHgFeDcBa/edit';
      env.getEl('sheet-url-input').dispatch('input');
      assert.equal(env.getEl('drive-picker-status').classList.contains('hidden'), true);

      // popup_failed_to_open surfaces dedicated error message
      capturedErrorCallback({ type: 'popup_failed_to_open' });
      assert.equal(env.getEl('host-error').textContent, 'drive_picker_popup_err');

      // access_denied is silent (does not overwrite host-error)
      env.getEl('host-error').textContent = '';
      capturedCallback({ error: 'access_denied' });
      assert.equal(env.getEl('host-error').textContent, '');
    });

    it('hides picker and disables host controls for non-admin when IAP is required', async () => {
      const env = createAppEnv({
        fetchImpl: async () => ({
          ok: true,
          status: 200,
          json: async () => ({
            picker_configured: true,
            iap_required: true,
            is_admin: false,
            authenticated: true,
          }),
        }),
      });
      env.runScript('host.js');
      await flushMicrotasks(6);

      assert.equal(env.getEl('drive-picker-row').classList.contains('hidden'), true);
      assert.equal(env.getEl('drive-picker-btn').disabled, true);
      assert.equal(env.getEl('launch-btn').disabled, true);
      assert.equal(env.getEl('demo-btn').disabled, true);
    });
  });

  describe('host.js nav drawer, merge dialog, CSV export & shortcut guards', () => {
    function bootActiveHost(env, initialState) {
      env.runScript('host.js');
      const ws = env.sockets[0];
      assert.ok(ws, 'host WS should be created');
      ws.emit('open');
      ws.emitJSON(initialState);
      return ws;
    }

    it('toggles aria-modal between desktop dock and mobile overlay and respects open dialog on Escape', () => {
      const desktopEnv = createAppEnv({
        hash: '#host',
        desktop: true,
        session: { role: 'host', room: 'ABCD', token: 'htok-1' },
      });
      const drawerDesktop = desktopEnv.getEl('host-nav-drawer');
      bootActiveHost(desktopEnv, {
        type: 'STATE_SYNC',
        room_code: 'ABCD',
        phase: 'LOBBY',
        question_index: 0,
        total_questions: 2,
        players: [],
        questions: [],
      });

      // Desktop starts docked with navOpen = true and aria-modal removed
      assert.equal(drawerDesktop.classList.contains('open'), true);
      assert.equal(desktopEnv.document.body.classList.contains('host-nav-docked'), true);
      assert.equal(drawerDesktop.hasAttribute('aria-modal'), false);

      // Escape while a dialog is open must NOT close nav drawer
      desktopEnv.docQueryMap.set('dialog[open]', makeFakeElement('dlg', 'dialog'));
      desktopEnv.document.dispatch('keydown', { key: 'Escape', preventDefault: () => {} });
      assert.equal(drawerDesktop.classList.contains('open'), true);

      // Escape with no open dialog closes nav drawer
      desktopEnv.docQueryMap.delete('dialog[open]');
      desktopEnv.document.dispatch('keydown', { key: 'Escape', preventDefault: () => {} });
      assert.equal(drawerDesktop.classList.contains('open'), false);
      assert.equal(desktopEnv.document.body.classList.contains('host-nav-docked'), false);

      // KeyN toggles desktop drawer back open
      desktopEnv.document.dispatch('keydown', { key: 'n', code: 'KeyN', preventDefault: () => {} });
      assert.equal(drawerDesktop.classList.contains('open'), true);

      // Mobile mode keeps aria-modal="true" and traps Tab
      const mobileEnv = createAppEnv({
        hash: '#host',
        desktop: false,
        session: { role: 'host', room: 'ABCD', token: 'htok-1' },
      });
      const drawerMobile = mobileEnv.getEl('host-nav-drawer');
      bootActiveHost(mobileEnv, {
        type: 'STATE_SYNC',
        room_code: 'ABCD',
        phase: 'LOBBY',
        question_index: 0,
        total_questions: 2,
        players: [],
        questions: [],
      });
      mobileEnv.document.dispatch('keydown', { key: 'n', code: 'KeyN', preventDefault: () => {} });
      assert.equal(drawerMobile.getAttribute('aria-modal'), 'true');
      const tabEv = { key: 'Tab', preventDefault: () => {} };
      mobileEnv.document.dispatch('keydown', tabEv);
      assert.equal(tabEv._trapped, true);
    });

    it('gates keyboard shortcuts away from editable elements/modifiers and dispatches exact commands', () => {
      const voiceCalls = [];
      let voiceEnabled = false;
      const env = createAppEnv({
        hash: '#host',
        session: { role: 'host', room: 'ROOM1', token: 'htok-2' },
        voiceStub: {
          init: () => {},
          setRoom: () => {},
          disconnect: () => {},
          stop: () => voiceCalls.push('stop'),
          isEnabled: () => voiceEnabled,
          setEnabled: (v) => { voiceEnabled = Boolean(v); voiceCalls.push(`enabled:${v}`); },
          isAutoRead: () => false,
          isReadOptions: () => true,
          getState: () => ({ enabled: voiceEnabled, autoRead: false, readOptions: true, state: 'idle', transcript: '' }),
          speakQuestion: (_q, idx) => voiceCalls.push(`speakQ:${idx}`),
          speakReveal: (_q, idx) => voiceCalls.push(`speakR:${idx}`),
        },
      });
      const ws = bootActiveHost(env, {
        type: 'STATE_SYNC',
        room_code: 'ROOM1',
        phase: 'QUESTION_ACTIVE',
        question_index: 0,
        total_questions: 3,
        reading: false,
        paused: false,
        locked: false,
        ends_at_unix_ms: Date.now() + 20000,
        question: { prompt: 'Test prompt', options: ['A', 'B'], time_sec: 20 },
        players: [],
        questions: [],
      });

      const sendKey = (extra) => {
        const ev = {
          preventDefault() { this._prevented = true; },
          ...extra,
        };
        env.document.dispatch('keydown', ev);
        return ev;
      };

      // Ignored in INPUT / TEXTAREA / SELECT / contentEditable
      for (const target of [
        { tagName: 'INPUT', closest: () => null },
        { tagName: 'TEXTAREA', closest: () => null },
        { tagName: 'SELECT', closest: () => null },
        { tagName: 'DIV', isContentEditable: true, closest: () => null },
      ]) {
        const ev = sendKey({ key: 'p', code: 'KeyP', target });
        assert.equal(ev._prevented, undefined);
      }
      // Ignored with modifiers
      assert.equal(sendKey({ key: 'p', code: 'KeyP', ctrlKey: true })._prevented, undefined);
      assert.equal(sendKey({ key: 'l', code: 'KeyL', metaKey: true })._prevented, undefined);
      assert.equal(sendKey({ key: '+', altKey: true })._prevented, undefined);
      assert.equal(ws.sent.length, 0);

      // Valid shortcuts dispatch exact payloads
      sendKey({ key: 'p', code: 'KeyP' });
      sendKey({ key: '+' });
      sendKey({ key: 'l', code: 'KeyL' });
      sendKey({ key: 'ArrowRight', code: 'ArrowRight' });
      sendKey({ key: ' ', code: 'Space', repeat: true, target: { closest: () => null } });
      sendKey({ key: 'v', code: 'KeyV' });

      const sentTypes = ws.sent.map((raw) => JSON.parse(raw).type);
      assert.deepEqual(sentTypes, ['HOST_PAUSE', 'HOST_EXTEND_TIMER', 'HOST_LOCK', 'HOST_GOTO']);
      assert.deepEqual(voiceCalls, ['stop', 'enabled:true', 'speakQ:0']);
    });

    it('renders merge button only for disconnected players when roster > 1 and cleans up dialog focus', () => {
      const env = createAppEnv({
        hash: '#host',
        session: { role: 'host', room: 'MRG1', token: 'htok-3' },
      });
      const ws = bootActiveHost(env, {
        type: 'STATE_SYNC',
        room_code: 'MRG1',
        phase: 'LOBBY',
        question_index: 0,
        total_questions: 2,
        players: [
          { id: 'p1', name: 'Player One', score: 100, connected: true },
          { id: 'p2', name: 'Player Two', score: 50, connected: false },
        ],
        questions: [],
      });

      const hostHtml = env.getEl('view-host').innerHTML;
      assert.ok(hostHtml.includes('data-merge-id="p2"'));
      assert.equal(hostHtml.includes('data-merge-id="p1"'), false);

      // Wire fake roster grid and merge dialog elements to exercise openMergePlayerDialog
      const rosterGrid = env.getEl('host-roster-grid');
      const mergeBtn = makeFakeElement('m-btn', 'button');
      mergeBtn.setAttribute('data-merge-id', 'p2');
      mergeBtn.setAttribute('data-merge-name', 'Player Two');
      rosterGrid._setQueryAll('[data-merge-id]', [mergeBtn]);
      rosterGrid._setQueryAll('[data-kick-id]', []);

      const dlg = env.getEl('merge-player-dialog', 'dialog');
      const listEl = env.getEl('merge-target-list');
      const targetBtn = makeFakeElement('t-btn', 'button');
      targetBtn.setAttribute('data-target-id', 'p1');
      targetBtn.setAttribute('data-target-name', 'Player One');
      listEl._setQueryAll('[data-target-id]', [targetBtn]);

      // Trigger LOBBY_UPDATE so wireLobbyRosterEvents runs against our fake DOM nodes
      ws.emitJSON({
        type: 'LOBBY_UPDATE',
        players: [
          { id: 'p1', name: 'Player One', score: 100, connected: true },
          { id: 'p2', name: 'Player Two', score: 50, connected: false },
        ],
      });

      env.document.activeElement = mergeBtn;
      mergeBtn.dispatch('click');
      assert.equal(dlg.showModalCalls, 1);
      assert.equal(listEl.innerHTML.includes('data-target-id="p1"'), true);
      assert.equal(listEl.innerHTML.includes('data-target-id="p2"'), false);

      targetBtn.dispatch('click');
      assert.equal(dlg.closeCalls, 1);
      assert.equal(mergeBtn.focusCalls, 1);
      const mergePayload = JSON.parse(ws.sent[0]);
      assert.deepEqual(mergePayload, {
        type: 'HOST_MERGE_PLAYER',
        source_player_id: 'p2',
        target_player_id: 'p1',
      });
    });

    it('sanitizes CSV filename, attaches bearer header, detaches anchor even on throw, and revokes blob URL', async () => {
      let capturedUrl = '';
      let capturedHeaders = null;
      const env = createAppEnv({
        hash: '#host',
        session: { role: 'host', room: '../RM/99', token: 'bearer-tok-9' },
        fetchImpl: async (url, opts) => {
          capturedUrl = url;
          capturedHeaders = opts && opts.headers;
          return {
            ok: true,
            status: 200,
            blob: async () => ({ size: 12 }),
          };
        },
      });
      const origCreate = env.document.createElement;
      let createdAnchor = null;
      env.document.createElement = (tag) => {
        const el = origCreate(tag);
        if (tag === 'a') {
          el._onClick = () => { throw new Error('download blocked'); };
          createdAnchor = el;
        }
        return el;
      };

      const exportBtn = env.getEl('host-export-csv-btn', 'button');
      bootActiveHost(env, {
        type: 'STATE_SYNC',
        room_code: '../RM/99',
        phase: 'PODIUM',
        question_index: 1,
        total_questions: 2,
        players: [],
        questions: [],
        leaderboard: [],
      });
      exportBtn.dispatch('click');
      await flushMicrotasks(8);

      assert.equal(capturedUrl, '/api/rooms/..%2FRM%2F99/export.csv');
      assert.equal(capturedHeaders.Authorization, 'Bearer bearer-tok-9');
      assert.ok(createdAnchor);
      assert.equal(createdAnchor.download, 'sheetquiz-RM99-results.csv');
      assert.equal(createdAnchor.parentNode, null);
      assert.ok(env.toasts.some((item) => item.isErr && item.msg === 'host_export_csv_err'));
      env.fireTimer((t) => t.ms === 1000);
      assert.deepEqual(env.revokedUrls, ['blob:fake/1']);
    });
  });

  describe('host.js voice reading failsafe, sq:voicefinished & assertive error state', () => {
    it('arms failsafe on reading QUESTION_ACTIVE, ignores stale voicefinished, starts timer on valid completion, and clears on transition', () => {
      let voiceState = { enabled: true, autoRead: true, readOptions: true, state: 'idle', transcript: '' };
      const env = createAppEnv({
        hash: '#host',
        session: { role: 'host', room: 'VC01', token: 'htok-v' },
        voiceStub: {
          init: () => {},
          setRoom: () => {},
          disconnect: () => {},
          stop: () => {},
          isEnabled: () => voiceState.enabled,
          isAutoRead: () => voiceState.autoRead,
          isReadOptions: () => voiceState.readOptions,
          getState: () => voiceState,
          speakQuestion: () => {},
          speakReveal: () => {},
        },
      });
      env.runScript('host.js');
      const ws = env.sockets[0];
      ws.emit('open');
      ws.emitJSON({
        type: 'STATE_SYNC',
        room_code: 'VC01',
        phase: 'QUESTION_ACTIVE',
        question_index: 2,
        total_questions: 5,
        reading: true,
        question: { prompt: 'Capital?', options: ['X', 'Y'], time_sec: 15 },
        players: [],
        questions: [],
      });

      // 45s reading failsafe timer is armed
      assert.ok([...env.timers.values()].some((t) => t.ms === 45000));

      // Stale / invalid sq:voicefinished events must NOT schedule timer start
      for (const detail of [
        { isReveal: true, reason: 'completed', questionIndex: 2 },
        { isReveal: false, reason: 'cancelled', questionIndex: 2 },
        { isReveal: false, reason: 'completed', questionIndex: 1 },
      ]) {
        env.window.dispatchEvent({ type: 'sq:voicefinished', detail });
      }
      assert.equal([...env.timers.values()].some((t) => t.ms === 250), false);

      // Matching completion schedules 250ms delay and fires HOST_START_TIMER
      env.window.dispatchEvent({
        type: 'sq:voicefinished',
        detail: { isReveal: false, reason: 'completed', questionIndex: 2 },
      });
      assert.equal([...env.timers.values()].some((t) => t.ms === 250), true);
      env.fireTimer((t) => t.ms === 250);
      assert.deepEqual(JSON.parse(ws.sent[0]), {
        type: 'HOST_START_TIMER',
        expected_question_index: 2,
      });

      // Transition reading true -> false clears 45s failsafe & announces timer start
      ws.emitJSON({
        type: 'STATE_SYNC',
        room_code: 'VC01',
        phase: 'QUESTION_ACTIVE',
        question_index: 2,
        total_questions: 5,
        reading: false,
        ends_at_unix_ms: Date.now() + 15000,
        question: { prompt: 'Capital?', options: ['X', 'Y'], time_sec: 15 },
        players: [],
        questions: [],
      });
      assert.equal([...env.timers.values()].some((t) => t.ms === 45000), false);
      assert.ok(env.announcements.includes('announce_timer_started'));

      // Voice error switches #host-voice-status to assertive alert
      const statusEl = env.getEl('host-voice-status');
      voiceState = { ...voiceState, state: 'error' };
      env.window.dispatchEvent({ type: 'sq:voicestate' });
      assert.equal(statusEl.getAttribute('role'), 'alert');
      assert.equal(statusEl.getAttribute('aria-live'), 'assertive');

      voiceState = { ...voiceState, state: 'speaking' };
      env.window.dispatchEvent({ type: 'sq:voicestate' });
      assert.equal(statusEl.getAttribute('role'), 'status');
      assert.equal(statusEl.getAttribute('aria-live'), 'polite');
    });
  });

  describe('host.js & player.js timer, reconnect, offline & beforeunload edges', () => {
    it('handles paused/reading/invalid-time timers, announces 5s warning once, and cancels when detached', () => {
      const env = createAppEnv({
        session: { role: 'player', room: 'TM01', token: 'ptok-1', name: 'P1' },
        search: '?room=TM01',
      });
      env.runScript('player.js');
      const ws = env.sockets[0];
      ws.emit('open');

      const fill = env.getEl('player-timer-fill');
      const secEl = env.getEl('player-timer-sec');

      // Paused with 4200ms remaining and invalid negative time_sec (defaults to 15s)
      ws.emitJSON({
        type: 'STATE_SYNC',
        room_code: 'TM01',
        phase: 'QUESTION_ACTIVE',
        question_index: 0,
        total_questions: 1,
        paused: true,
        remaining_ms: 4200,
        server_now_unix_ms: Date.now(),
        question: { prompt: 'Q?', options: ['A', 'B'], time_sec: -5 },
        self: { name: 'P1', score: 0 },
      });
      assert.equal(fill.classList.contains('paused'), true);
      assert.equal(fill.classList.contains('urgent'), true);
      assert.match(secEl.textContent, /player_seconds_left/);

      // Live countdown crossing 5s announces exactly once
      const now = Date.now();
      ws.emitJSON({
        type: 'STATE_SYNC',
        room_code: 'TM01',
        phase: 'QUESTION_ACTIVE',
        question_index: 0,
        total_questions: 1,
        paused: false,
        ends_at_unix_ms: now + 5000,
        server_now_unix_ms: now,
        question: { prompt: 'Q?', options: ['A', 'B'], time_sec: 15 },
        self: { name: 'P1', score: 0 },
      });
      env.flushRaf(1);
      env.advanceNow(400);
      env.flushRaf(1);
      const fiveWarnings = env.announcements.filter((m) => m.includes('"s":5'));
      assert.equal(fiveWarnings.length, 1);

      // Detached elements stop rAF loop cleanly
      fill.isConnected = false;
      secEl.isConnected = false;
      env.flushRaf(1);
      assert.equal(env.rafs.size, 0);
    });

    it('reconnects on visibilitychange/online/bfcache only when closed, updates offline pill, and guards kicked/beforeunload', () => {
      const env = createAppEnv({
        session: { role: 'player', room: 'RC01', token: 'ptok-r', name: 'Runner' },
        search: '?room=RC01',
      });
      env.runScript('player.js');
      assert.equal(env.sockets.length, 1);
      const ws1 = env.sockets[0];
      ws1.emit('open');
      ws1.emitJSON({
        type: 'STATE_SYNC',
        room_code: 'RC01',
        phase: 'QUESTION_ACTIVE',
        question_index: 0,
        total_questions: 2,
        question: { prompt: 'Q?', options: ['A', 'B'], time_sec: 15 },
        self: { name: 'Runner', score: 10 },
      });

      // While OPEN, online/visibilitychange/pageshow do NOT spawn duplicate sockets
      env.window.dispatchEvent({ type: 'online' });
      env.document.dispatch('visibilitychange');
      env.window.dispatchEvent({ type: 'pageshow', persisted: true });
      assert.equal(env.sockets.length, 1);

      // beforeunload warns during active phase
      const unloadEv = { type: 'beforeunload', preventDefault() { this._prevented = true; }, returnValue: undefined };
      env.window.dispatchEvent(unloadEv);
      assert.equal(unloadEv._prevented, true);

      // offline updates banner slot with assertive alert
      const bannerSlot = env.getEl('player-ws-banner-slot');
      env.window.dispatchEvent({ type: 'offline' });
      assert.ok(bannerSlot.innerHTML.includes('role="alert"'));
      assert.ok(bannerSlot.innerHTML.includes('ws_offline'));

      // Once closed, pageshow with persisted=false does NOT reconnect, persisted=true DOES
      ws1.emit('close', { code: 1006 });
      env.window.dispatchEvent({ type: 'pageshow', persisted: false });
      assert.equal(env.sockets.length, 1);
      env.window.dispatchEvent({ type: 'pageshow', persisted: true });
      assert.equal(env.sockets.length, 2);

      // After KICKED, reconnect is permanently suppressed and beforeunload is silent
      const ws2 = env.sockets[1];
      ws2.emit('open');
      ws2.emitJSON({ type: 'KICKED' });
      ws2.emit('close', { code: 4003 });
      env.window.dispatchEvent({ type: 'online' });
      assert.equal(env.sockets.length, 2);
      const unloadKicked = { type: 'beforeunload', preventDefault() { this._prevented = true; } };
      env.window.dispatchEvent(unloadKicked);
      assert.equal(unloadKicked._prevented, undefined);
    });
  });

  describe('player.js join guards, open-answer validation, draft preservation & leave cleanup', () => {
    it('prevents double-submit, marks aria-invalid on empty fields, and rejects malformed join payloads', async () => {
      let resolveFetch;
      const env = createAppEnv({
        fetchImpl: () => new Promise((res) => { resolveFetch = res; }),
      });
      env.runScript('player.js');

      const form = env.getEl('player-join-form');
      const code = env.getEl('join-code-input');
      const name = env.getEl('join-name-input');
      const btn = env.getEl('join-btn');

      // Empty submit sets aria-invalid on both
      form.dispatch('submit', { preventDefault: () => {} });
      assert.equal(code.getAttribute('aria-invalid'), 'true');
      assert.equal(name.getAttribute('aria-invalid'), 'true');

      // Valid submit sets aria-busy and blocks concurrent double submit
      code.value = 'ab12';
      name.value = 'Quizzer';
      form.dispatch('submit', { preventDefault: () => {} });
      form.dispatch('submit', { preventDefault: () => {} });
      assert.equal(btn.getAttribute('aria-busy'), 'true');
      assert.equal(btn.disabled, true);

      // Malformed non-token response surfaces error and resets loading state
      resolveFetch({ ok: true, status: 200, json: async () => ({ room_code: 'AB12', player_token: 999 }) });
      await flushMicrotasks(8);
      assert.equal(btn.hasAttribute('aria-busy'), false);
      assert.equal(btn.disabled, false);
      assert.equal(env.getEl('player-error').textContent, 'err_join_room');
    });

    it('preserves open-answer draft across sq:langchange, rejects whitespace submit, and cleans up on leave', () => {
      const env = createAppEnv({
        session: { role: 'player', room: 'DR01', token: 'ptok-d', name: 'DraftUser' },
        search: '?room=DR01',
      });
      env.runScript('player.js');
      const ws = env.sockets[0];
      ws.emit('open');

      const openInput = env.getEl('player-open-input', 'input');
      const openForm = env.getEl('player-open-form', 'form');

      ws.emitJSON({
        type: 'STATE_SYNC',
        room_code: 'DR01',
        phase: 'QUESTION_ACTIVE',
        question_index: 0,
        total_questions: 2,
        reading: false,
        paused: false,
        question: { type: 'text', prompt: 'Name the ocean', time_sec: 20 },
        self: { name: 'DraftUser', score: 0 },
      });

      // Whitespace-only submit rejected with aria-invalid + announcement
      openInput.value = '   ';
      openForm.dispatch('submit', { preventDefault: () => {} });
      assert.equal(openInput.getAttribute('aria-invalid'), 'true');
      assert.ok(env.announcements.includes('answer_rejected_empty'));

      // Language change preserves draft and restores focus only when previously focused
      openInput.value = 'Pacific';
      env.document.activeElement = openInput;
      env.window.dispatchEvent({ type: 'sq:langchange' });
      assert.equal(openInput.value, 'Pacific');
      assert.ok(openInput.focusCalls >= 1);

      // Move to PODIUM and click leave button -> clears timers, session, and closes WS
      const leaveBtn = env.getEl('player-leave-btn', 'button');
      ws.emitJSON({
        type: 'STATE_SYNC',
        room_code: 'DR01',
        phase: 'PODIUM',
        question_index: 1,
        total_questions: 2,
        leaderboard: [],
        self: { name: 'DraftUser', score: 250, rank: 1 },
      });
      leaveBtn.dispatch('click');
      assert.equal(ws.closed, true);
      assert.deepEqual(env.clearedSessions, ['DR01']);
    });
  });

  describe('voice.js local script, SpeechSynthesis fallback & cancellation fencing', () => {
    it('selects locale-matched voice, truncates long scripts, handles throwing cancel(), and fences late onend', async () => {
      const spoken = [];
      const cancelCalls = [];
      const synth = {
        getVoices: () => [
          { name: 'EN-US', lang: 'en-US' },
          { name: 'FR-BE', lang: 'fr_BE' },
        ],
        cancel: () => {
          cancelCalls.push(1);
          throw new Error('synth busy');
        },
        speak: (utt) => spoken.push(utt),
      };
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

      const finished = [];
      const env = createAppEnv({
        localInit: { sheetquiz_voice_enabled: 'on' },
        speechSynthesis: synth,
        SpeechSynthesisUtteranceCtor: FakeUtterance,
        fetchImpl: async () => ({
          ok: true,
          status: 200,
          json: async () => ({ gemini_live_enabled: false }),
        }),
      });
      env.window.addEventListener('sq:voicefinished', (ev) => finished.push(ev.detail));
      env.runScript('voice.js');
      const voice = env.window.SheetQuizVoice;
      voice.init();
      await flushMicrotasks(6);

      // Practice FR question with huge prompt -> truncated & selects fr_BE voice
      await voice.speakQuestion(
        { practice: true, prompt: 'A'.repeat(2500), options: ['One', 'Two'] },
        0,
        5,
        'fr'
      );
      assert.equal(spoken.length, 1);
      assert.equal(spoken[0].lang, 'fr-FR');
      assert.equal(spoken[0].voice.name, 'FR-BE');
      assert.ok(spoken[0].text.length <= 2000);
      assert.ok(spoken[0].text.startsWith("Question d'essai"));
      assert.ok(cancelCalls.length >= 1);

      // Disable mid-utterance -> stale onend must NOT emit 'completed'
      const utt1 = spoken[0];
      voice.setEnabled(false);
      if (typeof utt1.onend === 'function') utt1.onend();
      assert.equal(finished.some((d) => d.reason === 'completed'), false);

      // Numeric reveal with out-of-range correct_index falls back to correct_answer
      voice.setEnabled(true);
      await voice.speakReveal(
        { type: 'mcq', options: ['Ten', 'Twenty'], correct_index: 99, correct_answer: 42 },
        1,
        5,
        'en'
      );
      assert.equal(spoken.length, 2);
      assert.match(spoken[1].text, /The correct answer is: 42/);
      spoken[1].onend();
      assert.ok(finished.some((d) => d.reason === 'completed' && d.isReveal === true && d.questionIndex === 1));
    });

    it('emits error and stays idle when SpeechSynthesis API is completely unavailable', async () => {
      const finished = [];
      const env = createAppEnv({
        localInit: { sheetquiz_voice_enabled: 'on' },
        speechSynthesis: null,
        SpeechSynthesisUtteranceCtor: null,
        fetchImpl: async () => ({
          ok: true,
          status: 200,
          json: async () => ({ gemini_live_enabled: false }),
        }),
      });
      env.window.addEventListener('sq:voicefinished', (ev) => finished.push(ev.detail));
      env.runScript('voice.js');
      const voice = env.window.SheetQuizVoice;
      voice.init();
      await flushMicrotasks(6);

      await voice.speakQuestion({ prompt: 'Hello?', options: ['A', 'B'] }, 0, 1, 'en');
      assert.equal(voice.getState().state, 'idle');
      assert.ok(finished.some((d) => d.reason === 'error' && d.questionIndex === 0));
    });
  });

  describe('web/ static a11y reference integrity & secret/LAN-IP hygiene', () => {
    it('validates aria-controls, aria-labelledby, aria-describedby, dialog names, and external link rels in index.html', () => {
      const html = readWeb('index.html');
      const ids = new Set();
      for (const m of html.matchAll(/\bid="([^"]+)"/g)) ids.add(m[1]);

      const checkRefs = (attr) => {
        const re = new RegExp(`\\b${attr}="([^"]+)"`, 'g');
        for (const m of html.matchAll(re)) {
          for (const ref of m[1].trim().split(/\s+/)) {
            assert.ok(ids.has(ref), `${attr} references missing id "${ref}"`);
          }
        }
      };
      checkRefs('aria-controls');
      checkRefs('aria-labelledby');
      checkRefs('aria-describedby');

      // Every <dialog> must have aria-label or aria-labelledby
      for (const m of html.matchAll(/<dialog\b([^>]*)>/gi)) {
        const attrs = m[1];
        assert.ok(
          /\baria-label(?:ledby)?="[^"]+"/i.test(attrs),
          `dialog missing accessible name: <dialog${attrs}>`
        );
      }

      // Every target="_blank" must include noopener
      for (const m of html.matchAll(/<a\b[^>]*target="_blank"[^>]*>/gi)) {
        assert.match(m[0], /\brel="[^"]*\bnoopener\b[^"]*"/i, `unsafe target=_blank link: ${m[0]}`);
      }
    });

    it('contains zero hardcoded API key prefixes, private key blocks, or RFC1918 LAN IPs in web/ sources', () => {
      const googlePrefix = 'AIza' + 'Sy';
      const ghPrefix = 'gh' + 'p_';
      const skPrefix = 's' + 'k-' + '[A-Za-z0-9]{16,}';
      const pemHeader = '-----BEGIN ' + '[A-Z0-9 ]*' + 'PRIVATE KEY-----';
      const lanIpRe = /\b(?:10\.\d{1,3}\.\d{1,3}\.\d{1,3}|192\.168\.\d{1,3}\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])\.\d{1,3}\.\d{1,3})\b/;
      const secretRes = [
        new RegExp(googlePrefix),
        new RegExp(ghPrefix),
        new RegExp(skPrefix),
        new RegExp(pemHeader),
        lanIpRe,
      ];

      const entries = fs.readdirSync(webDir).filter((f) => /\.(?:js|mjs|html|css)$/.test(f));
      for (const file of entries) {
        const content = readWeb(file);
        for (const re of secretRes) {
          assert.equal(re.test(content), false, `unexpected match ${re} in web/${file}`);
        }
      }
    });
  });
});
