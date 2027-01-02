import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

function makeStorage(initial = {}, { throwOnGet = false, throwOnSet = false } = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem(k) {
      if (throwOnGet) {
        const err = new Error('SecurityError');
        err.name = 'SecurityError';
        throw err;
      }
      return map.has(k) ? map.get(k) : null;
    },
    setItem(k, v) {
      if (throwOnSet) {
        const err = new Error('QuotaExceededError');
        err.name = 'QuotaExceededError';
        throw err;
      }
      map.set(k, String(v));
    },
    removeItem(k) {
      map.delete(k);
    },
    clear() {
      map.clear();
    },
    _map: map,
  };
}

function makeFakeElement(tag = 'div', id = '') {
  const listeners = new Map();
  const attrs = new Map();
  const classes = new Set();
  const children = [];
  let html = '';
  let text = '';
  let rect = { left: 100, top: 100, right: 400, bottom: 300 };
  const el = {
    tagName: tag.toUpperCase(),
    id,
    nodeType: 1,
    className: '',
    value: '',
    type: '',
    src: '',
    alt: '',
    lang: '',
    content: '',
    disabled: false,
    hidden: false,
    inert: false,
    open: false,
    tabIndex: 0,
    complete: false,
    naturalWidth: 100,
    offsetParent: {},
    isConnected: true,
    parentNode: null,
    dataset: {},
    style: {},
    focusCalls: 0,
    showModalCalls: 0,
    closeCalls: 0,
    _listeners: listeners,
    _attrs: attrs,
    _children: children,
    get innerHTML() { return html; },
    set innerHTML(v) { html = String(v ?? ''); },
    get textContent() {
      if (children.length > 0 && text === '') {
        return children.map((c) => c.textContent ?? '').join('');
      }
      return text;
    },
    set textContent(v) {
      children.length = 0;
      text = String(v ?? '');
    },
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
    setAttribute(k, v) {
      const sv = String(v);
      attrs.set(k, sv);
      if (k === 'id') el.id = sv;
      if (k === 'src') el.src = sv;
      if (k === 'alt') el.alt = sv;
      if (k === 'hidden') el.hidden = true;
      if (k === 'inert') el.inert = true;
    },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    removeAttribute(k) {
      attrs.delete(k);
      if (k === 'src') el.src = '';
      if (k === 'hidden') el.hidden = false;
      if (k === 'inert') el.inert = false;
    },
    hasAttribute(k) { return attrs.has(k); },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      if (!listeners.has(type)) return;
      listeners.set(type, listeners.get(type).filter((f) => f !== fn));
    },
    dispatchEvent(ev) {
      const type = ev && ev.type;
      for (const fn of (listeners.get(type) || []).slice()) {
        fn(ev);
      }
      return true;
    },
    appendChild(child) {
      if (child && typeof child === 'object') {
        if (child.parentNode && child.parentNode !== el && typeof child.parentNode.removeChild === 'function') {
          child.parentNode.removeChild(child);
        }
        child.parentNode = el;
      }
      children.push(child);
      return child;
    },
    removeChild(child) {
      const idx = children.indexOf(child);
      if (idx >= 0) children.splice(idx, 1);
      if (child && typeof child === 'object') child.parentNode = null;
      return child;
    },
    replaceChildren(...items) {
      children.length = 0;
      text = '';
      items.forEach((it) => el.appendChild(it));
    },
    contains(target) {
      if (target === el) return true;
      for (const c of children) {
        if (c === target) return true;
        if (c && typeof c.contains === 'function' && c.contains(target)) return true;
      }
      return false;
    },
    closest(selector) {
      let cur = el;
      while (cur) {
        if (selector === '.hidden' && cur.classList && cur.classList.contains('hidden')) return cur;
        if (selector === '[hidden], [inert]' && (cur.hidden || cur.inert || cur.hasAttribute('hidden') || cur.hasAttribute('inert'))) return cur;
        if (selector === '[data-nd-consent]' && cur.hasAttribute && cur.hasAttribute('data-nd-consent')) return cur;
        if (selector === '.question-img-btn' && cur.classList && cur.classList.contains('question-img-btn')) return cur;
        cur = cur.parentNode;
      }
      return null;
    },
    querySelector(sel) {
      const matchData = sel.match(/^\[data-nd-action="([^"]+)"\]$/);
      for (const c of children) {
        if (matchData && c.getAttribute && c.getAttribute('data-nd-action') === matchData[1]) return c;
        if (c && typeof c.querySelector === 'function') {
          const nested = c.querySelector(sel);
          if (nested) return nested;
        }
      }
      return null;
    },
    querySelectorAll() { return []; },
    getBoundingClientRect() { return rect; },
    _setRect(next) { rect = next; },
    focus() { el.focusCalls++; },
    select() {},
    showModal() {
      el.showModalCalls++;
      el.open = true;
    },
    close() {
      el.closeCalls++;
      el.open = false;
      el.dispatchEvent({ type: 'close' });
    },
  };
  return el;
}

function makeFakeWindow({
  href = 'https://quiz.example.test/',
  storage,
  sessionStorage,
  elements = {},
  metaTags = {},
  navigatorOverrides = {},
  matchMediaMatches = false,
  withClosedBy = false,
  clipboard,
  execCommand,
  cookieStore,
  WebSocketCtor,
  AudioContextCtor,
  fetchFn,
  speechSynthesis,
  nowDate,
} = {}) {
  const parsedUrl = new URL(href);
  const winListeners = new Map();
  const docListeners = new Map();
  const docEl = makeFakeElement('html', 'html');
  const head = makeFakeElement('head', 'head');
  const body = makeFakeElement('body', 'body');
  const elMap = new Map(Object.entries(elements));
  const queryMap = new Map();
  let mediaChangeListener = null;

  for (const [name, content] of Object.entries(metaTags)) {
    const m = makeFakeElement('meta');
    m.setAttribute('name', name);
    m.content = content;
    m.setAttribute('content', content);
    queryMap.set(`meta[name="${name}"]`, m);
  }

  const loc = {
    href: parsedUrl.toString(),
    origin: parsedUrl.origin,
    protocol: parsedUrl.protocol,
    hostname: parsedUrl.hostname,
    host: parsedUrl.host,
    pathname: parsedUrl.pathname,
    search: parsedUrl.search,
    hash: parsedUrl.hash,
  };

  const hist = {
    calls: [],
    replaceState(state, title, url) {
      hist.calls.push({ state, title, url });
      const next = new URL(url, loc.origin);
      loc.href = next.toString();
      loc.pathname = next.pathname;
      loc.search = next.search;
      loc.hash = next.hash;
    },
  };

  const doc = {
    readyState: 'complete',
    title: 'SheetQuiz Test',
    documentElement: docEl,
    head,
    body,
    activeElement: null,
    createElement(tag) { return makeFakeElement(tag); },
    createTextNode(txt) { return { nodeType: 3, textContent: String(txt) }; },
    getElementById(id) { return elMap.has(id) ? elMap.get(id) : null; },
    querySelector(sel) {
      if (queryMap.has(sel)) return queryMap.get(sel);
      if (sel === '[data-nd-consent]') {
        return [...elMap.values()].find((e) => e.hasAttribute && e.hasAttribute('data-nd-consent')) || null;
      }
      return null;
    },
    querySelectorAll(sel) {
      if (sel === '[data-i18n]') {
        return [...elMap.values()].filter((e) => e.hasAttribute && e.hasAttribute('data-i18n'));
      }
      if (sel === '[data-i18n-placeholder]') {
        return [...elMap.values()].filter((e) => e.hasAttribute && e.hasAttribute('data-i18n-placeholder'));
      }
      return [];
    },
    addEventListener(type, fn) {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      if (!docListeners.has(type)) return;
      docListeners.set(type, docListeners.get(type).filter((f) => f !== fn));
    },
    dispatchEvent(ev) {
      const type = ev && ev.type;
      for (const fn of (docListeners.get(type) || []).slice()) fn(ev);
    },
    execCommand: execCommand || (() => false),
  };

  if (cookieStore) {
    Object.defineProperty(doc, 'cookie', {
      configurable: true,
      get: () => cookieStore.get(),
      set: (v) => cookieStore.set(v),
    });
  }

  let currentMediaMatches = matchMediaMatches;
  const mqObj = {
    get matches() { return currentMediaMatches; },
    addEventListener(type, fn) { if (type === 'change') mediaChangeListener = fn; },
    removeEventListener(type, fn) { if (type === 'change' && mediaChangeListener === fn) mediaChangeListener = null; },
  };

  const win = {
    location: loc,
    history: hist,
    document: doc,
    localStorage: storage || makeStorage(),
    sessionStorage: sessionStorage || makeStorage(),
    navigator: { language: 'en-US', languages: ['en-US'], clipboard, ...navigatorOverrides },
    matchMedia: () => mqObj,
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, []);
      winListeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      if (!winListeners.has(type)) return;
      winListeners.set(type, winListeners.get(type).filter((f) => f !== fn));
    },
    dispatchEvent(ev) {
      const type = ev && ev.type;
      for (const fn of (winListeners.get(type) || []).slice()) fn(ev);
      return true;
    },
    WebSocket: WebSocketCtor,
    AudioContext: AudioContextCtor,
    speechSynthesis,
    URL,
    URLSearchParams,
    CustomEvent: class CustomEvent {
      constructor(type, init = {}) {
        this.type = type;
        this.detail = init.detail;
      }
    },
    Image: class Image {
      constructor() { this.referrerPolicy = ''; this.decoding = ''; this.src = ''; }
    },
    HTMLDialogElement: withClosedBy ? function HTMLDialogElement() {} : undefined,
    setTimeout: (fn, ms, ...args) => {
      const id = setTimeout(fn, ms, ...args);
      if (id && typeof id.unref === 'function') id.unref();
      return id;
    },
    clearTimeout,
    setInterval: (fn, ms, ...args) => {
      const id = setInterval(fn, ms, ...args);
      if (id && typeof id.unref === 'function') id.unref();
      return id;
    },
    clearInterval,
    Date: nowDate || Date,
    fetch: fetchFn,
  };
  if (withClosedBy) {
    win.HTMLDialogElement.prototype.closedBy = 'any';
  }
  win.window = win;

  const sandbox = {
    window: win,
    document: doc,
    navigator: win.navigator,
    localStorage: win.localStorage,
    sessionStorage: win.sessionStorage,
    URL,
    URLSearchParams,
    CustomEvent: win.CustomEvent,
    Image: win.Image,
    WebSocket: WebSocketCtor,
    HTMLDialogElement: win.HTMLDialogElement,
    setTimeout: win.setTimeout,
    clearTimeout,
    setInterval: win.setInterval,
    clearInterval,
    Date: win.Date,
    fetch: win.fetch,
    console,
    _setMediaMatches(v) {
      currentMediaMatches = Boolean(v);
      if (mediaChangeListener) mediaChangeListener({ matches: currentMediaMatches });
    },
    _winListeners: winListeners,
    _docListeners: docListeners,
    _docEl: docEl,
    _queryMap: queryMap,
    _elMap: elMap,
    _hist: hist,
  };
  return vm.createContext(sandbox);
}

describe('SheetQuiz Round 240 Offline Web Hardening Suite', () => {
  describe('core.js image normalization, fallback & lightbox lifecycle', () => {
    it('unwraps quoted, bracketed, formula, and gs:// inputs and enforces length cap', () => {
      const ctx = makeFakeWindow({ href: 'https://quiz.example.test/app/' });
      vm.runInContext(readWeb('core.js'), ctx);
      const SQ = ctx.window.SheetQuiz;

      assert.equal(
        SQ.unwrapImageInput('  <https://cdn.example.test/a.png>  '),
        'https://cdn.example.test/a.png',
      );
      assert.equal(
        SQ.unwrapImageInput(`=IMAGE('https://cdn.example.test/b.png', 1)`),
        'https://cdn.example.test/b.png',
      );
      assert.equal(
        SQ.unwrapImageInput('gs://demo-bucket/folder/pic.webp'),
        'https://storage.googleapis.com/demo-bucket/folder/pic.webp',
      );
      assert.equal(SQ.unwrapImageInput('gs://onlybucket/'), 'gs://onlybucket/');
      assert.equal(SQ.unwrapImageInput('https://cdn.example.test/' + 'a'.repeat(4096)), '');
      assert.equal(SQ.unwrapImageInput(Symbol('x')), '');
    });

    it('rewrites cloud storage, Drive, and Dropbox URLs while rejecting unsafe schemes', () => {
      const ctx = makeFakeWindow({ href: 'https://quiz.example.test/' });
      vm.runInContext(readWeb('core.js'), ctx);
      const SQ = ctx.window.SheetQuiz;

      assert.equal(
        SQ.safeImageUrl('https://storage.cloud.google.com/bkt/img.png?authuser=2'),
        'https://storage.googleapis.com/bkt/img.png',
      );
      const signed = 'https://storage.cloud.google.com/bkt/img.png?X-Goog-Signature=deadbeef&authuser=0';
      assert.equal(SQ.safeImageUrl(signed), signed);

      assert.equal(
        SQ.safeImageUrl('https://drive.google.com/file/u/2/d/AbCdEf123456/view?resourcekey=rk-99'),
        'https://drive.google.com/thumbnail?id=AbCdEf123456&sz=w1600&resourcekey=rk-99',
      );
      assert.equal(
        SQ.safeImageUrl('https://drive.usercontent.google.com/download?id=ZyXwVu987654&sz=w800'),
        'https://drive.google.com/thumbnail?id=ZyXwVu987654&sz=w1600',
      );
      assert.equal(
        SQ.safeImageUrl('https://www.dropbox.com/scl/fi/item123/photo.png?dl=0'),
        'https://www.dropbox.com/scl/fi/item123/photo.png?raw=1',
      );
      assert.equal(SQ.safeImageUrl('https://user:pass@cdn.example.test/x.png'), '');
      assert.equal(SQ.safeImageUrl('http://cdn.example.test/insecure.png'), '');
      assert.equal(SQ.safeImageUrl('data:image/svg+xml,<svg/>'), '');
      assert.equal(SQ.safeImageUrl('javascript:alert(1)'), '');
    });

    it('provides bidirectional Drive/lh3 fallback URLs and guards lightbox open on broken images', () => {
      const lightbox = makeFakeElement('dialog', 'image-lightbox');
      const lightboxImg = makeFakeElement('img', 'image-lightbox-img');
      const lightboxCap = makeFakeElement('p', 'image-lightbox-caption');
      const lightboxClose = makeFakeElement('button', 'image-lightbox-close');
      const ctx = makeFakeWindow({
        href: 'https://quiz.example.test/',
        elements: {
          'image-lightbox': lightbox,
          'image-lightbox-img': lightboxImg,
          'image-lightbox-caption': lightboxCap,
          'image-lightbox-close': lightboxClose,
        },
      });
      vm.runInContext(readWeb('core.js'), ctx);
      const SQ = ctx.window.SheetQuiz;

      const driveThumb = 'https://drive.google.com/thumbnail?id=FileId1234567&sz=w1600&resourcekey=rkA';
      assert.equal(
        SQ.imageFallbackUrl(driveThumb),
        'https://lh3.googleusercontent.com/d/FileId1234567=w1600?resourcekey=rkA',
      );
      assert.equal(
        SQ.imageFallbackUrl('https://lh3.googleusercontent.com/d/FileId1234567=w800?resourcekey=rkA'),
        'https://drive.google.com/thumbnail?id=FileId1234567&sz=w1600&resourcekey=rkA',
      );
      assert.equal(SQ.imageFallbackUrl('http://drive.google.com/thumbnail?id=FileId1234567'), '');
      assert.equal(SQ.imageFallbackUrl('https://u:p@drive.google.com/thumbnail?id=FileId1234567'), '');

      const wrapper = makeFakeElement('button');
      wrapper.classList.add('question-img-btn');
      wrapper.setAttribute('data-zoom-alt', 'Zoomed diagram');
      const img = makeFakeElement('img');
      img.src = driveThumb;
      img.complete = true;
      img.naturalWidth = 0;
      wrapper.appendChild(img);
      const fallback = makeFakeElement('div');
      fallback.classList.add('hidden');

      SQ.wireQuestionImage(img, fallback);
      // First broken state triggers single fallback swap instead of hiding immediately.
      assert.equal(img.dataset.fallbackTried, '1');
      assert.equal(img.src, 'https://lh3.googleusercontent.com/d/FileId1234567=w1600?resourcekey=rkA');
      assert.equal(wrapper.classList.contains('hidden'), false);

      // Clicking while naturalWidth === 0 must not open the lightbox.
      wrapper.dispatchEvent({ type: 'click' });
      assert.equal(lightbox.showModalCalls, 0);

      // Second error hides image trigger and reveals fallback.
      img.dispatchEvent({ type: 'error' });
      assert.equal(wrapper.classList.contains('hidden'), true);
      assert.equal(fallback.classList.contains('hidden'), false);

      // Successful load restores visibility and enables lightbox open + close cleanup.
      img.naturalWidth = 640;
      img.dispatchEvent({ type: 'load' });
      assert.equal(wrapper.classList.contains('hidden'), false);
      assert.equal(fallback.classList.contains('hidden'), true);

      wrapper.dispatchEvent({ type: 'click' });
      assert.equal(lightbox.showModalCalls, 1);
      assert.equal(lightboxImg.src, img.src);
      assert.equal(lightboxCap.textContent, 'Zoomed diagram');

      lightbox.close();
      assert.equal(lightboxImg.hasAttribute('src'), false);
      assert.equal(wrapper.focusCalls, 1);
    });
  });

  describe('core.js dialogs, focus trap, sessions & clipboard fallback', () => {
    it('wires backdrop click-outside cleanly and skips wiring when closedBy is supported', () => {
      const ctxNoClosedBy = makeFakeWindow({ withClosedBy: false });
      vm.runInContext(readWeb('core.js'), ctxNoClosedBy);
      const dlg = makeFakeElement('dialog');
      dlg.open = true;
      dlg._setRect({ left: 100, top: 100, right: 300, bottom: 300 });
      ctxNoClosedBy.window.SheetQuiz.wireDialogBackdrop(dlg);
      assert.equal(dlg.dataset.backdropWired, '1');

      // Right-click outside must not close.
      dlg.dispatchEvent({ type: 'pointerdown', pointerType: 'mouse', button: 2, clientX: 10, clientY: 10 });
      dlg.dispatchEvent({ type: 'pointerup', clientX: 10, clientY: 10 });
      assert.equal(dlg.closeCalls, 0);

      // pointercancel clears pressedOutside.
      dlg.dispatchEvent({ type: 'pointerdown', pointerType: 'mouse', button: 0, clientX: 10, clientY: 10 });
      dlg.dispatchEvent({ type: 'pointercancel' });
      dlg.dispatchEvent({ type: 'pointerup', clientX: 10, clientY: 10 });
      assert.equal(dlg.closeCalls, 0);

      // Press inside + release outside must not close.
      dlg.dispatchEvent({ type: 'pointerdown', pointerType: 'mouse', button: 0, clientX: 150, clientY: 150 });
      dlg.dispatchEvent({ type: 'pointerup', clientX: 10, clientY: 10 });
      assert.equal(dlg.closeCalls, 0);

      // Press outside + release outside closes.
      dlg.dispatchEvent({ type: 'pointerdown', pointerType: 'mouse', button: 0, clientX: 10, clientY: 10 });
      dlg.dispatchEvent({ type: 'pointerup', clientX: 400, clientY: 400 });
      assert.equal(dlg.closeCalls, 1);

      const ctxClosedBy = makeFakeWindow({ withClosedBy: true });
      vm.runInContext(readWeb('core.js'), ctxClosedBy);
      const nativeDlg = makeFakeElement('dialog');
      ctxClosedBy.window.SheetQuiz.wireDialogBackdrop(nativeDlg);
      assert.equal(nativeDlg.dataset.backdropWired, undefined);
    });

    it('traps Tab focus while skipping hidden, inert, and unrendered controls', () => {
      const ctx = makeFakeWindow();
      vm.runInContext(readWeb('core.js'), ctx);
      const SQ = ctx.window.SheetQuiz;

      const btnFirst = makeFakeElement('button', 'b1');
      const btnHiddenClass = makeFakeElement('button', 'b2');
      btnHiddenClass.classList.add('hidden');
      const inertParent = makeFakeElement('div');
      inertParent.inert = true;
      const btnInert = makeFakeElement('button', 'b3');
      inertParent.appendChild(btnInert);
      const btnZeroLayout = makeFakeElement('button', 'b4');
      btnZeroLayout.offsetParent = null;
      const btnLast = makeFakeElement('button', 'b5');

      const container = makeFakeElement('div');
      container.querySelectorAll = () => [btnFirst, btnHiddenClass, btnInert, btnZeroLayout, btnLast];

      // Focus outside container -> forward Tab lands on first, Shift+Tab lands on last.
      ctx.document.activeElement = null;
      let prevented = 0;
      SQ.trapFocusInContainer({ key: 'Tab', shiftKey: false, preventDefault: () => { prevented++; } }, container);
      assert.equal(prevented, 1);
      assert.equal(btnFirst.focusCalls, 1);

      SQ.trapFocusInContainer({ key: 'Tab', shiftKey: true, preventDefault: () => { prevented++; } }, container);
      assert.equal(prevented, 2);
      assert.equal(btnLast.focusCalls, 1);

      // Wrap from last -> first and first -> last.
      ctx.document.activeElement = btnLast;
      SQ.trapFocusInContainer({ key: 'Tab', shiftKey: false, preventDefault: () => { prevented++; } }, container);
      assert.equal(btnFirst.focusCalls, 2);

      ctx.document.activeElement = btnFirst;
      SQ.trapFocusInContainer({ key: 'Tab', shiftKey: true, preventDefault: () => { prevented++; } }, container);
      assert.equal(btnLast.focusCalls, 2);
    });

    it('enforces session TTL, clock-skew guard, 32-room eviction, and prototype-safe keys', () => {
      const storage = makeStorage();
      const sessionStorage = makeStorage();
      let nowMs = 1_700_000_000_000;
      class FakeDate extends Date {
        static now() { return nowMs; }
      }
      const ctx = makeFakeWindow({ storage, sessionStorage, nowDate: FakeDate });
      vm.runInContext(readWeb('core.js'), ctx);
      const SQ = ctx.window.SheetQuiz;

      // Seed expired, far-future, and prototype-key records.
      storage.setItem('sheetquiz_player_sessions', JSON.stringify({
        OLD111: { role: 'player', room: 'OLD111', token: 'tok-old', savedAt: nowMs - 25 * 3600 * 1000 },
        FUT222: { role: 'player', room: 'FUT222', token: 'tok-fut', savedAt: nowMs + 10 * 60 * 1000 },
        '__proto__': { role: 'player', room: '__proto__', token: 'tok-proto', savedAt: nowMs },
        constructor: { role: 'player', room: 'constructor', token: 'tok-ctor', savedAt: nowMs },
        OK0000: { role: 'player', room: 'OK0000', token: 'tok-ok', savedAt: nowMs - 1000 },
      }));

      // Save 32 more rooms -> total valid would be 33, so oldest (OK0000) is evicted.
      for (let i = 1; i <= 32; i++) {
        nowMs += 100;
        const code = `RM${String(i).padStart(4, '0')}`;
        SQ.saveSession({ role: 'player', room: code, token: `tok-${i}` });
      }
      const persisted = JSON.parse(storage.getItem('sheetquiz_player_sessions'));
      assert.equal(Object.keys(persisted).length, 32);
      assert.equal(persisted.OLD111, undefined);
      assert.equal(persisted.FUT222, undefined);
      assert.equal(persisted.OK0000, undefined);
      assert.equal(persisted.RM0032.token, 'tok-32');
      assert.equal(({}).token, undefined);

      // clearSession() with host sessionStorage must not wipe a player local entry.
      sessionStorage.setItem('sheetquiz_session', JSON.stringify({ role: 'host', room: 'RM0032', token: 'host-tok' }));
      SQ.clearSession();
      assert.equal(sessionStorage.getItem('sheetquiz_session'), null);
      assert.equal(SQ.loadSession('RM0032').token, 'tok-32');

      // clearSession() with player sessionStorage removes that player's local entry.
      sessionStorage.setItem('sheetquiz_session', JSON.stringify({ role: 'player', room: 'RM0032', token: 'tok-32' }));
      SQ.clearSession();
      const afterClear = JSON.parse(storage.getItem('sheetquiz_player_sessions'));
      assert.equal(afterClear.RM0032, undefined);
    });

    it('copyText falls back to textarea execCommand and cleans up even on throw', async () => {
      let execCalls = 0;
      const ctx = makeFakeWindow({
        clipboard: { writeText: async () => { throw new Error('denied'); } },
        execCommand: (cmd) => {
          execCalls++;
          assert.equal(cmd, 'copy');
          throw new Error('exec boom');
        },
      });
      vm.runInContext(readWeb('core.js'), ctx);
      const ok = await ctx.window.SheetQuiz.copyText('ROOM42');
      assert.equal(ok, false);
      assert.equal(execCalls, 1);
      assert.equal(ctx.document.body._children.length, 0);
    });

    it('privacyDialog skips focus restoration when opening consent banner and shortcutsDialog toggles', () => {
      const privacyBtn = makeFakeElement('button', 'privacy-open-btn');
      const privacyDlg = makeFakeElement('dialog', 'privacy-dialog');
      const privacyCookies = makeFakeElement('button', 'privacy-cookies-btn');
      const footerConsent = makeFakeElement('button');
      footerConsent.setAttribute('data-nd-consent', '');
      const shortcutsDlg = makeFakeElement('dialog', 'shortcuts-dialog');

      const ctx = makeFakeWindow({
        elements: {
          'privacy-open-btn': privacyBtn,
          'privacy-dialog': privacyDlg,
          'privacy-cookies-btn': privacyCookies,
          'footer-consent': footerConsent,
          'shortcuts-dialog': shortcutsDlg,
        },
      });
      let consentOpened = 0;
      ctx.window.SheetQuizAnalytics = { openConsent: () => { consentOpened++; } };
      vm.runInContext(readWeb('core.js'), ctx);

      // Normal close restores focus to trigger.
      ctx.document.activeElement = privacyBtn;
      privacyBtn.dispatchEvent({ type: 'click' });
      assert.equal(privacyDlg.open, true);
      assert.equal(privacyCookies.classList.contains('hidden'), false);
      privacyDlg.close();
      assert.equal(privacyBtn.focusCalls, 1);

      // Opening consent skips restoring focus back to privacyBtn.
      privacyBtn.dispatchEvent({ type: 'click' });
      privacyCookies.dispatchEvent({ type: 'click' });
      assert.equal(consentOpened, 1);
      assert.equal(privacyBtn.focusCalls, 1);

      // Shortcuts dialog toggles open/closed.
      ctx.window.SheetQuiz.openShortcutsDialog(privacyBtn);
      assert.equal(shortcutsDlg.open, true);
      ctx.window.SheetQuiz.openShortcutsDialog(privacyBtn);
      assert.equal(shortcutsDlg.open, false);
    });
  });

  describe('theme-init.js & core.js theme/season precedence and cross-tab sync', () => {
    it('applies URL > localStorage > calendar holiday precedence and survives SecurityError', () => {
      // Jan 15 is inside holiday window; Jan 16 is outside.
      const jan15 = class extends Date {
        getMonth() { return 0; }
        getDate() { return 15; }
      };
      const jan16 = class extends Date {
        getMonth() { return 0; }
        getDate() { return 16; }
      };

      const ctxHoliday = makeFakeWindow({ nowDate: jan15, storage: makeStorage({}, { throwOnGet: true }), matchMediaMatches: true, metaTags: { 'color-scheme': '' } });
      vm.runInContext(readWeb('theme-init.js'), ctxHoliday);
      assert.equal(ctxHoliday._docEl.getAttribute('data-theme'), 'light');
      assert.equal(ctxHoliday._queryMap.get('meta[name="color-scheme"]').content, 'light dark');
      assert.equal(ctxHoliday._docEl.getAttribute('data-season'), 'christmas');

      const ctxPostHoliday = makeFakeWindow({ nowDate: jan16, storage: makeStorage({ sheetquiz_theme: 'dark' }), metaTags: { 'color-scheme': '' } });
      vm.runInContext(readWeb('theme-init.js'), ctxPostHoliday);
      assert.equal(ctxPostHoliday._docEl.getAttribute('data-theme'), 'dark');
      assert.equal(ctxPostHoliday._queryMap.get('meta[name="color-scheme"]').content, 'dark');
      assert.equal(ctxPostHoliday._docEl.getAttribute('data-season'), null);

      const ctxOverride = makeFakeWindow({
        href: 'https://quiz.example.test/?season=standard',
        nowDate: jan15,
        storage: makeStorage({ sheetquiz_season: 'christmas' }),
      });
      vm.runInContext(readWeb('theme-init.js'), ctxOverride);
      assert.equal(ctxOverride._docEl.getAttribute('data-season'), null);

      const ctxXmas = makeFakeWindow({
        href: 'https://quiz.example.test/?theme=xmas',
        nowDate: jan16,
        storage: makeStorage({ sheetquiz_season: 'none' }),
      });
      vm.runInContext(readWeb('theme-init.js'), ctxXmas);
      assert.equal(ctxXmas._docEl.getAttribute('data-season'), 'christmas');
    });

    it('syncs theme, christmas edition pill, sound, storage events, and matchMedia changes', () => {
      const storage = makeStorage();
      const themeBtn = makeFakeElement('button', 'theme-toggle');
      const christmasBtn = makeFakeElement('button', 'christmas-toggle');
      const soundBtn = makeFakeElement('button', 'sound-toggle');
      const editionPill = makeFakeElement('span', 'edition-pill');
      const ctx = makeFakeWindow({
        storage,
        metaTags: { 'color-scheme': 'light dark' },
        elements: {
          'theme-toggle': themeBtn,
          'christmas-toggle': christmasBtn,
          'sound-toggle': soundBtn,
          'edition-pill': editionPill,
        },
      });
      vm.runInContext(readWeb('i18n.js'), ctx);
      vm.runInContext(readWeb('sound.js'), ctx);
      vm.runInContext(readWeb('core.js'), ctx);

      // Click theme toggle: switches dark -> light and stores explicit override.
      themeBtn.dispatchEvent({ type: 'click' });
      assert.equal(ctx._docEl.getAttribute('data-theme'), 'light');
      assert.equal(storage.getItem('sheetquiz_theme'), 'light');

      // matchMedia change must NOT override explicit stored theme.
      ctx._setMediaMatches(true);
      assert.equal(ctx._docEl.getAttribute('data-theme'), 'light');

      // Cross-tab storage event updates theme & season & edition pill.
      storage.setItem('sheetquiz_theme', 'dark');
      storage.setItem('sheetquiz_season', 'christmas');
      ctx.window.dispatchEvent({ type: 'storage', key: 'sheetquiz_season' });
      assert.equal(ctx._docEl.getAttribute('data-theme'), 'dark');
      assert.equal(ctx._docEl.getAttribute('data-season'), 'christmas');
      assert.equal(christmasBtn.getAttribute('aria-pressed'), 'true');
      assert.ok(editionPill.textContent.length > 0);
      assert.notEqual(editionPill.textContent, 'edition_badge_christmas');

      // Toggle sound button updates aria-pressed & muted-state class.
      assert.equal(soundBtn.getAttribute('aria-pressed'), 'true');
      soundBtn.dispatchEvent({ type: 'click' });
      assert.equal(soundBtn.getAttribute('aria-pressed'), 'false');
      assert.equal(soundBtn.classList.contains('muted-state'), true);
    });
  });

  describe('i18n.js dictionary parity, inline HTML safety & language detection', () => {
    it('resolves every data-i18n and data-i18n-placeholder key from index.html in both FR and EN', () => {
      const html = readWeb('index.html');
      const staticKeys = [...new Set([...html.matchAll(/data-i18n="([^"]+)"/g)].map((m) => m[1]))];
      const placeholderKeys = [...new Set([...html.matchAll(/data-i18n-placeholder="([^"]+)"/g)].map((m) => m[1]))];
      const htmlKeys = [...new Set([...html.matchAll(/data-i18n="([^"]+)"[^>]*data-i18n-html/g)].map((m) => m[1]))];

      assert.ok(staticKeys.length >= 25);
      assert.ok(htmlKeys.length >= 5);

      const els = {};
      for (const k of htmlKeys) {
        const el = makeFakeElement('p', `html-${k}`);
        el.setAttribute('data-i18n', k);
        el.setAttribute('data-i18n-html', '');
        els[`html-${k}`] = el;
      }

      const ctx = makeFakeWindow({
        navigatorOverrides: { language: '   ', languages: ['', 'fr-BE', 'en-US'] },
        elements: els,
      });
      vm.runInContext(readWeb('i18n.js'), ctx);
      const I18n = ctx.window.SheetQuizI18n;
      assert.equal(I18n.getLang(), 'fr');

      const langEvents = [];
      ctx.window.addEventListener('sq:langchange', (ev) => langEvents.push(ev.detail.lang));
      I18n.setLang('de');
      assert.equal(I18n.getLang(), 'fr');
      assert.equal(langEvents.length, 0);

      for (const lang of ['fr', 'en']) {
        I18n.setLang(lang);
        for (const key of [...staticKeys, ...placeholderKeys]) {
          const val = I18n.t(key);
          assert.notEqual(val, key, `missing ${lang} translation for ${key}`);
          assert.ok(val.trim().length > 0, `empty ${lang} translation for ${key}`);
        }
        // Verify rendered inline HTML only contains STRONG, CODE, or text nodes.
        for (const key of htmlKeys) {
          const el = els[`html-${key}`];
          const stack = [...el._children];
          while (stack.length) {
            const node = stack.pop();
            if (node.nodeType === 3) continue;
            assert.ok(
              node.tagName === 'STRONG' || node.tagName === 'CODE',
              `unexpected tag <${node.tagName}> in ${lang}:${key}`,
            );
            assert.equal(node._attrs.size, 0, `unexpected attributes in ${lang}:${key}`);
            stack.push(...node._children);
          }
        }
      }

      // Prototype properties must not be interpolated by t().
      const out = I18n.t('room_line', { code: 'ROOM42' });
      assert.equal(out.includes('ROOM42'), true);
      const protoOut = I18n.t('hello {toString} {__proto__}', {});
      assert.equal(protoOut, 'hello {toString} {__proto__}');
    });

    it('falls back to plain decoded text when replaceChildren is unavailable', () => {
      const el = makeFakeElement('p', 'no-rc');
      el.setAttribute('data-i18n', 'host_desc');
      el.setAttribute('data-i18n-html', '');
      delete el.replaceChildren;

      const ctx = makeFakeWindow({ elements: { 'no-rc': el } });
      vm.runInContext(readWeb('i18n.js'), ctx);
      ctx.window.SheetQuizI18n.applyStaticTranslations();
      assert.equal(el.textContent.includes('<strong>'), false);
      assert.equal(el.textContent.includes('</strong>'), false);
      assert.ok(el.textContent.length > 10);
    });
  });

  describe('sound.js Web Audio node cap, resume retry & dispose safety', () => {
    it('caps active oscillators at 24, recreates closed context, and safely disposes rejecting close()', async () => {
      const instances = [];
      let shouldRejectResume = true;
      class FakeAudioContext {
        constructor() {
          this.state = 'suspended';
          this.currentTime = 0;
          this.destination = {};
          this.createdOscs = [];
          this.closed = false;
          this.resumeCalls = 0;
          instances.push(this);
        }
        resume() {
          this.resumeCalls++;
          if (shouldRejectResume) {
            return Promise.reject(new Error('autoplay blocked'));
          }
          this.state = 'running';
          return Promise.resolve();
        }
        close() {
          this.closed = true;
          this.state = 'closed';
          return Promise.reject(new Error('close error'));
        }
        createOscillator() {
          const osc = {
            type: 'sine',
            stopped: false,
            stoppedImmediately: false,
            disconnected: false,
            onended: null,
            frequency: { setValueAtTime() {} },
            connect() {},
            start() {},
            stop(...args) {
              this.stopped = true;
              if (args.length === 0) this.stoppedImmediately = true;
            },
            disconnect() { this.disconnected = true; },
          };
          this.createdOscs.push(osc);
          return osc;
        }
        createGain() {
          return {
            gain: {
              setValueAtTime() {},
              exponentialRampToValueAtTime() {},
            },
            connect() {},
            disconnect() {},
          };
        }
      }

      const storage = makeStorage();
      const ctx = makeFakeWindow({ storage, AudioContextCtor: FakeAudioContext });
      vm.runInContext(readWeb('sound.js'), ctx);
      const audio = ctx.window.SheetQuizAudio;

      // Rejected resume resets resumePending so next call retries resume.
      audio.playTick(false);
      assert.equal(instances.length, 1);
      await new Promise((r) => setImmediate(r));
      shouldRejectResume = false;
      audio.playTick(true);
      assert.equal(instances[0].resumeCalls, 2);

      // Fire 5 podium fanfares (60 oscillator tones) -> active pool capped at 24, oldest stopped & disconnected.
      for (let i = 0; i < 5; i++) audio.playPodium();
      const totalOsc = instances[0].createdOscs.length;
      const stoppedNow = instances[0].createdOscs.filter((o) => o.stoppedImmediately).length;
      const liveOsc = instances[0].createdOscs.filter((o) => !o.disconnected).length;
      assert.ok(totalOsc > 24);
      assert.equal(totalOsc - stoppedNow, 24);
      assert.equal(liveOsc, 24);

      // setEnabled(false) stops all active nodes and persists 'off'.
      audio.setEnabled(false);
      assert.equal(storage.getItem('sheetquiz_sound'), 'off');
      assert.equal(instances[0].createdOscs.every((o) => o.stoppedImmediately && o.disconnected), true);

      // Closed context is replaced on next enable.
      instances[0].state = 'closed';
      audio.setEnabled(true);
      assert.equal(storage.getItem('sheetquiz_sound'), 'on');
      assert.equal(instances.length, 2);

      // dispose() removes window gesture listeners and handles rejecting close().
      audio.dispose();
      assert.equal(instances[1].closed, true);
      assert.equal((ctx._winListeners.get('pointerdown') || []).length, 0);
      assert.equal((ctx._winListeners.get('keydown') || []).length, 0);
      await new Promise((r) => setImmediate(r));
    });
  });

  describe('analytics.js consent gating, domain scoping, allowlist & banner focus', () => {
    it('stays noop on malformed GA ID or loopback without nd_debug=1', () => {
      const ctxBadId = makeFakeWindow({
        href: 'https://quiz.example.test/',
        metaTags: { 'sq-ga-id': 'NOT-A-GA-ID' },
      });
      vm.runInContext(readWeb('analytics.js'), ctxBadId);
      assert.equal(ctxBadId.window.SheetQuizAnalytics.getConsent(), 'denied');
      assert.equal(ctxBadId.window.dataLayer, undefined);

      const ctxLoop = makeFakeWindow({
        href: 'https://127.0.0.1/host/',
        metaTags: { 'sq-ga-id': 'G-TEST123456' },
      });
      vm.runInContext(readWeb('analytics.js'), ctxLoop);
      assert.equal(ctxLoop.window.SheetQuizAnalytics.getConsent(), 'denied');
      assert.equal(ctxLoop.document.head._children.length, 0);
    });

    it('enforces lookalike domain rejection, param allowlist, GA cookie purge, and banner focus sync', () => {
      const writtenCookies = [];
      let cookieHeader = '_ga=GA1.1.1; _ga_ABC=GS1.1; _gid=GA1.2.2; _gat_foo=1; app_pref=keep; nd_consent=granted';
      const cookieStore = {
        get: () => cookieHeader,
        set: (str) => {
          writtenCookies.push(str);
          const pair = str.split(';')[0];
          const eq = pair.indexOf('=');
          const k = pair.slice(0, eq).trim();
          const v = pair.slice(eq + 1).trim();
          const entries = cookieHeader
            ? cookieHeader.split(';').map((p) => p.trim()).filter(Boolean)
            : [];
          const filtered = entries.filter((p) => !p.startsWith(`${k}=`));
          if (!/Max-Age=0\b/i.test(str) && v) {
            filtered.push(`${k}=${v}`);
          }
          cookieHeader = filtered.join('; ');
        },
      };

      const consentTrigger = makeFakeElement('button', 'consent-btn');
      consentTrigger.setAttribute('data-nd-consent', '');
      const ctx = makeFakeWindow({
        href: 'https://evil-example.test/app?nd_internal=1&room=ROOM42',
        metaTags: { 'sq-ga-id': 'G-TEST123456', 'sq-ga-domain': 'example.test' },
        elements: { 'consent-btn': consentTrigger },
        cookieStore,
      });
      vm.runInContext(readWeb('analytics.js'), ctx);

      // nd_internal param stripped from URL and no Domain=example.test cookie emitted on lookalike host.
      assert.equal(ctx._hist.calls.length, 1);
      assert.equal(ctx.window.location.search, '?room=ROOM42');
      assert.equal(writtenCookies.some((c) => /Domain=example\.test/i.test(c)), false);

      // safeTrack filters disallowed events/params, clamps numbers, and skips throwing getters.
      const beforeEvents = ctx.window.dataLayer.filter((e) => e[0] === 'event').length;
      ctx.window.SheetQuizAnalytics.track('disallowed_event', { source: 'x' });
      assert.equal(ctx.window.dataLayer.filter((e) => e[0] === 'event').length, beforeEvents);

      const badParams = {
        source: '  Demo Quiz! ',
        question_count: 999999,
        player_count: true,
        scoring_mode: Symbol('bad'),
        dropped_secret: 'should-not-appear',
      };
      Object.defineProperty(badParams, 'via', {
        enumerable: true,
        get() { throw new Error('getter boom'); },
      });
      ctx.window.SheetQuizAnalytics.track('quiz_room_created', badParams);
      const tracked = ctx.window.dataLayer.filter((e) => e[0] === 'event' && e[1] === 'quiz_room_created');
      assert.equal(tracked.length, 1);
      const payload = tracked[0][2];
      assert.equal(payload.source, 'demo-quiz');
      assert.equal(payload.question_count, 100000);
      assert.equal(payload.player_count, undefined);
      assert.equal(payload.scoring_mode, undefined);
      assert.equal(payload.dropped_secret, undefined);
      assert.equal(payload.via, undefined);
      assert.equal(payload.page_context, 'player');

      // Open consent banner, focus decline button, emit sq:langchange -> focus stays on decline.
      ctx.document.activeElement = consentTrigger;
      ctx.window.SheetQuizAnalytics.openConsent();
      assert.equal(consentTrigger.getAttribute('aria-expanded'), 'true');
      const banner = ctx.document.body._children[0];
      const declineBtn = banner.querySelector('[data-nd-action="decline"]');
      ctx.document.activeElement = declineBtn;
      ctx.window.dispatchEvent({ type: 'sq:langchange' });
      const newDeclineBtn = banner.querySelector('[data-nd-action="decline"]');
      assert.equal(newDeclineBtn.focusCalls, 1);

      // Clicking Decline purges all GA cookies while preserving unrelated cookies.
      newDeclineBtn.dispatchEvent({ type: 'click' });
      assert.equal(ctx.window.SheetQuizAnalytics.getConsent(), 'denied');
      assert.equal(cookieHeader.includes('app_pref=keep'), true);
      assert.equal(/(?:^|;\s*)(?:_ga|_gid|_gat)/.test(cookieHeader), false);
      assert.equal(consentTrigger.getAttribute('aria-expanded'), 'false');
      assert.equal(consentTrigger.focusCalls, 1);
    });

    it('does not boot GA when browser blocks storing nd_consent cookie on Accept', () => {
      const cookieStore = { get: () => '', set: () => {} };
      const ctx = makeFakeWindow({
        href: 'https://quiz.example.test/',
        metaTags: { 'sq-ga-id': 'G-TEST999999' },
        cookieStore,
      });
      vm.runInContext(readWeb('analytics.js'), ctx);
      ctx.window.SheetQuizAnalytics.openConsent();
      const banner = ctx.document.body._children[0];
      const acceptBtn = banner.querySelector('[data-nd-action="accept"]');
      acceptBtn.dispatchEvent({ type: 'click' });
      assert.equal(ctx.window[`ga-disable-G-TEST999999`], true);
      assert.equal(ctx.document.head._children.length, 0);
    });
  });

  describe('voice.js PCM carry stitching, turn protocol & subpath ws URL', () => {
    it('rewrites subpath /ws -> /ws/voice, stitches odd-byte PCM frames, caps transcript, and emits sq:voicefinished', async () => {
      const sockets = [];
      class FakeWS {
        static OPEN = 1;
        static CONNECTING = 0;
        constructor(url) {
          this.url = url;
          this.readyState = FakeWS.CONNECTING;
          this.sent = [];
          this.listeners = new Map();
          sockets.push(this);
        }
        addEventListener(t, fn) {
          if (!this.listeners.has(t)) this.listeners.set(t, []);
          this.listeners.get(t).push(fn);
        }
        removeEventListener(t, fn) {
          if (!this.listeners.has(t)) return;
          this.listeners.set(t, this.listeners.get(t).filter((f) => f !== fn));
        }
        emit(t, ev) {
          for (const fn of (this.listeners.get(t) || []).slice()) fn(ev);
        }
        send(data) { this.sent.push(data); }
        close() { this.readyState = 3; }
      }

      const scheduledSamples = [];
      const createdSources = [];
      class FakeVoiceAudioCtx {
        constructor() {
          this.state = 'running';
          this.currentTime = 0;
          this.destination = {};
        }
        resume() { return Promise.resolve(); }
        close() { this.state = 'closed'; return Promise.resolve(); }
        createGain() {
          return {
            gain: {
              value: 1,
              setValueAtTime() {},
              linearRampToValueAtTime() {},
            },
            connect() {},
            disconnect() {},
          };
        }
        createBuffer(ch, len, rate) {
          const data = new Float32Array(len);
          return {
            duration: len / rate,
            getChannelData: () => data,
          };
        }
        createBufferSource() {
          const src = {
            buffer: null,
            onended: null,
            connect() {},
            disconnect() {},
            start() {
              createdSources.push(src);
              if (src.buffer) {
                scheduledSamples.push(...src.buffer.getChannelData(0));
              }
            },
            stop() {},
          };
          return src;
        }
      }

      const ctx = makeFakeWindow({
        href: 'https://quiz.example.test/quiz/',
        WebSocketCtor: FakeWS,
        AudioContextCtor: FakeVoiceAudioCtx,
        fetchFn: async () => ({
          ok: true,
          json: async () => ({
            gemini_live_enabled: true,
            model: 'voice-test-model',
            sample_rate: 24000,
            default_voice: 'VoiceA',
            available_voices: ['VoiceA', 'VoiceB'],
          }),
        }),
      });
      vm.runInContext(readWeb('core.js'), ctx);
      vm.runInContext(readWeb('voice.js'), ctx);
      const voice = ctx.window.SheetQuizVoice;

      const finished = [];
      ctx.window.addEventListener('sq:voicefinished', (ev) => finished.push(ev.detail));

      try {
        // setVoice strips control/bidi chars, collapses whitespace, ignores empty input, and caps length at 64.
        voice.setVoice('  Voice\u0007  B\u202e ');
        assert.equal(voice.getVoice(), 'Voice B');
        voice.setVoice('   \u0000\u0007  ');
        assert.equal(voice.getVoice(), 'Voice B');
        voice.setVoice('V'.repeat(80));
        assert.equal(voice.getVoice().length, 64);
        voice.setVoice('VoiceB');
        assert.equal(voice.getVoice(), 'VoiceB');

        voice.setRoom('ROOM42', 'host-tok-xyz');
        const speakPromise = voice.speakQuestion(
          { type: 'mcq', text: 'Capital of Belgium?', options: ['Brussels', 'Bruges'] },
          0,
          5,
          'en',
        );

        // Wait until socket is created, then open it.
        for (let i = 0; i < 10 && sockets.length === 0; i++) {
          await new Promise((r) => setImmediate(r));
        }
        assert.equal(sockets.length, 1);
        const wsUrl = new URL(sockets[0].url);
        assert.equal(wsUrl.pathname, '/quiz/ws/voice');
        assert.equal(wsUrl.searchParams.has('token'), false);

        sockets[0].readyState = FakeWS.OPEN;
        sockets[0].emit('open', {});
        await speakPromise;

        const sentCmd1 = JSON.parse(sockets[0].sent[sockets[0].sent.length - 1]);
        assert.equal(sentCmd1.type, 'SPEAK_QUESTION');
        const reqId1 = sentCmd1.request_id;

        // Reject stale request_id SPEAKING_START.
        sockets[0].emit('message', { data: JSON.stringify({ type: 'SPEAKING_START', request_id: reqId1 + 99 }) });
        assert.notEqual(voice.getState().state, 'speaking');

        // Accept matching SPEAKING_START.
        sockets[0].emit('message', { data: JSON.stringify({ type: 'SPEAKING_START', request_id: reqId1 }) });
        assert.equal(voice.getState().state, 'speaking');

        // Send 3-byte chunk + 1-byte chunk -> stitches into 2 aligned Int16 samples.
        const chunk1 = new Uint8Array([0x00, 0x40, 0x00]); // 16384, carry 0x00
        const chunk2 = new Uint8Array([0xc0]); // -16384
        sockets[0].emit('message', { data: chunk1.buffer });
        sockets[0].emit('message', { data: chunk2.buffer });
        assert.equal(scheduledSamples.length, 2);
        assert.ok(Math.abs(scheduledSamples[0] - 0.5) < 1e-4);
        assert.ok(Math.abs(scheduledSamples[1] - (-0.5)) < 1e-4);

        // Transcript ignores wrong request_id and appends valid sanitized text.
        sockets[0].emit('message', { data: JSON.stringify({ type: 'TRANSCRIPT', request_id: reqId1 + 99, text: 'ignore' }) });
        sockets[0].emit('message', { data: JSON.stringify({ type: 'TRANSCRIPT', request_id: reqId1, text: 'Hello\u0007world' }) });
        assert.equal(voice.getState().transcript.includes('ignore'), false);
        assert.equal(voice.getState().transcript.includes('\u0007'), false);
        assert.ok(voice.getState().transcript.includes('Hello'));

        // TURN_COMPLETE waits until active sources finish before emitting sq:voicefinished.
        sockets[0].emit('message', { data: JSON.stringify({ type: 'TURN_COMPLETE', request_id: reqId1 }) });
        assert.equal(finished.length, 0);
        for (const s of createdSources) s.onended && s.onended();
        assert.equal(finished.length, 1);
        assert.equal(finished[0].reason, 'completed');

        // INTERRUPTED flushes without emitting sq:voicefinished.
        const speak2 = voice.speakReveal(
          { type: 'mcq', text: 'Next?', options: ['A', 'B'], correct_index: 0 },
          1,
          5,
          'en',
        );
        await speak2;
        const sentCmd2 = JSON.parse(sockets[0].sent[sockets[0].sent.length - 1]);
        assert.equal(sentCmd2.type, 'SPEAK_REVEAL');
        const reqId2 = sentCmd2.request_id;
        sockets[0].emit('message', { data: JSON.stringify({ type: 'SPEAKING_START', request_id: reqId2 }) });
        sockets[0].emit('message', { data: JSON.stringify({ type: 'INTERRUPTED', request_id: reqId2 }) });
        assert.equal(finished.length, 1);
        assert.equal(voice.getState().state, 'idle');
      } finally {
        voice.dispose();
      }
    });
  });

  describe('index.html & web/*.js static security and accessibility invariants', () => {
    it('enforces safe external links, dialog semantics, unique IDs, script order, and no secret prefixes', () => {
      const html = readWeb('index.html');

      // Every target="_blank" link must include rel="noopener noreferrer".
      for (const match of html.matchAll(/<a\b[^>]*target="_blank"[^>]*>/gi)) {
        assert.match(match[0], /rel="noopener noreferrer"/i, `missing noopener noreferrer: ${match[0]}`);
      }

      // Unique IDs across index.html.
      const ids = [...html.matchAll(/\bid="([^"]+)"/g)].map((m) => m[1]);
      assert.equal(ids.length, new Set(ids).size, 'duplicate id attributes in index.html');
      const idSet = new Set(ids);

      // Every <dialog> must declare closedby="any" and valid aria-labelledby.
      const dialogs = [...html.matchAll(/<dialog\b[^>]*>/gi)].map((m) => m[0]);
      assert.ok(dialogs.length >= 4);
      for (const tag of dialogs) {
        assert.match(tag, /closedby="any"/i, `dialog missing closedby="any": ${tag}`);
        const lb = tag.match(/aria-labelledby="([^"]+)"/i);
        assert.ok(lb && idSet.has(lb[1]), `dialog aria-labelledby target missing: ${tag}`);
      }

      // Every aria-describedby target must exist.
      for (const m of html.matchAll(/aria-describedby="([^"]+)"/g)) {
        for (const ref of m[1].trim().split(/\s+/)) {
          assert.ok(idSet.has(ref), `aria-describedby target missing: ${ref}`);
        }
      }

      // Script load order invariant.
      const scripts = [...html.matchAll(/<script\b[^>]*src="\.\/([^"]+)"[^>]*>/gi)].map((m) => m[1]);
      assert.deepEqual(scripts, [
        'theme-init.js',
        'i18n.js',
        'sound.js',
        'core.js',
        'voice.js',
        'host.js',
        'player.js',
      ]);

      // Ensure no literal token prefixes exist in web JS sources or this test.
      const forbidden = ['AIza' + 'Sy', 'ghp' + '_', 'sk' + '-'];
      for (const file of fs.readdirSync(webDir).filter((f) => f.endsWith('.js'))) {
        const content = readWeb(file);
        for (const prefix of forbidden) {
          assert.equal(content.includes(prefix), false, `unexpected prefix ${prefix} in web/${file}`);
        }
      }
    });
  });
});
