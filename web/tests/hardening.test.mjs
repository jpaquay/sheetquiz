import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

function makeNode(tagName = '') {
  const attrs = new Map();
  const children = [];
  const listeners = new Map();
  const classes = new Set();
  const node = {
    tagName,
    children,
    attrs,
    parentNode: null,
    isConnected: true,
    textContent: '',
    innerHTML: '',
    className: '',
    tabIndex: 0,
    dataset: {},
    classList: {
      add: (...names) => names.forEach((n) => classes.add(n)),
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
    setAttribute: (k, v) => attrs.set(k, String(v)),
    getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
    hasAttribute: (k) => attrs.has(k),
    removeAttribute: (k) => attrs.delete(k),
    appendChild: (ch) => {
      ch.parentNode = node;
      children.push(ch);
      return ch;
    },
    removeChild: (ch) => {
      const idx = children.indexOf(ch);
      if (idx !== -1) {
        children.splice(idx, 1);
        ch.parentNode = null;
      }
      return ch;
    },
    replaceChildren: (...next) => {
      for (const ch of children) ch.parentNode = null;
      children.length = 0;
      for (const ch of next) {
        ch.parentNode = node;
        children.push(ch);
      }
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
    querySelectorAll: () => [],
    focus: () => {},
  };
  return node;
}

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    _map: map,
  };
}

describe('SheetQuiz Web Hardening (i18n, sound, analytics, core)', () => {
  it('i18n.js handles malformed inputs, single-pass entity decoding, and deterministic fallback', () => {
    const htmlEl = makeNode('p');
    htmlEl.setAttribute('data-i18n', '  privacy_p4  ');
    htmlEl.setAttribute('data-i18n-html', '');

    const placeholderEl = makeNode('input');
    placeholderEl.setAttribute('data-i18n-placeholder', '  nickname_placeholder  ');

    const sandbox = {
      window: {
        location: { href: 'https://quiz.netdev.be/' },
        addEventListener: () => {},
        dispatchEvent: () => { throw new Error('dispatch failed'); },
      },
      document: {
        documentElement: { lang: 'en' },
        querySelectorAll: (sel) => {
          if (sel === '[data-i18n]') return [htmlEl];
          if (sel === '[data-i18n-placeholder]') return [placeholderEl];
          return [];
        },
        createElement: (tag) => makeNode(tag),
        createTextNode: (text) => ({ nodeType: 3, textContent: String(text) }),
      },
      navigator: { language: { bad: true } }, // non-string navigator.language
      localStorage: {
        getItem: () => { throw new Error('SecurityError'); },
        setItem: () => { throw new Error('SecurityError'); },
      },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);

    const i18n = sandbox.window.SheetQuizI18n;
    assert.equal(i18n.getLang(), 'en', 'non-string navigator.language must fall back to en');

    // Symbol and null-prototype objects must not throw
    const sym = Symbol('k');
    const nullProto = Object.create(null);
    assert.equal(i18n.t(sym), '');
    assert.equal(i18n.t(nullProto), '');
    assert.equal(i18n.t(null), '');
    assert.equal(i18n.t(undefined), '');
    assert.equal(i18n.t('missing_key_xyz'), 'missing_key_xyz');
    assert.equal(i18n.t('rank_up', { n: sym }), '▲ +');
    assert.equal(i18n.t('rank_up', { n: nullProto }), '▲ +');
    assert.equal(i18n.t('__proto__'), '__proto__');
    assert.equal(i18n.t('constructor'), 'constructor');
    assert.equal(i18n.t('toString'), 'toString');

    // Single-pass entity decoding: &amp;lt; must remain literal &lt; (not double-decoded to <)
    assert.equal(i18n.t('rank_up', { n: '&amp;lt;script&amp;gt;' }), '▲ +&amp;lt;script&amp;gt;');

    // Whitespace-trimmed keys in applyStaticTranslations
    i18n.applyStaticTranslations();
    assert.equal(htmlEl.innerHTML, '');
    assert.ok(htmlEl.children.some((c) => c.tagName === 'strong'));
    assert.ok(htmlEl.children.some((c) => c.tagName === 'code'));
    assert.equal(placeholderEl.getAttribute('placeholder'), 'Your name (e.g. Player 1)');

    // Invalid language ignored; throwing dispatchEvent does not break setLang
    assert.throws(() => i18n.setLang('fr'), /dispatch failed/);
    assert.equal(i18n.getLang(), 'fr');
    i18n.setLang('de');
    assert.equal(i18n.getLang(), 'fr', 'unsupported lang must be ignored');
  });

  it('i18n.js falls back cleanly when createTextNode/createElement are unavailable and bounds nesting', () => {
    const htmlEl = makeNode('p');
    htmlEl.setAttribute('data-i18n', 'privacy_p4');
    htmlEl.setAttribute('data-i18n-html', '');

    const sandbox = {
      window: {
        location: { href: 'https://quiz.netdev.be/' },
        addEventListener: () => {},
        dispatchEvent: () => {},
      },
      document: {
        documentElement: { lang: 'en' },
        querySelectorAll: (sel) => (sel === '[data-i18n]' ? [htmlEl] : []),
        createElement: null,
        createTextNode: null,
      },
      navigator: { language: 'fr-BE' },
      localStorage: makeStorage(),
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);

    const i18n = sandbox.window.SheetQuizI18n;
    assert.equal(i18n.getLang(), 'fr');
    assert.doesNotThrow(() => i18n.applyStaticTranslations());
    assert.equal(htmlEl.innerHTML, '');
    assert.ok(htmlEl.textContent.includes('GAESA'));
    assert.equal(htmlEl.textContent.includes('<strong>'), false);
    assert.equal(htmlEl.textContent.includes('&amp;'), false);
  });

  it('sound.js bounds active AudioContext nodes, disconnects on end, cleans up on disable/dispose, and recovers from errors', () => {
    const createdOsc = [];
    const createdGain = [];
    const contexts = [];
    const winListeners = new Map();
    let throwNextOsc = false;

    class FakeAudioContext {
      constructor() {
        this.state = 'interrupted';
        this.currentTime = 1.5;
        this.destination = {};
        this.resumeCalls = 0;
        this.closed = false;
        contexts.push(this);
      }
      resume() {
        this.resumeCalls++;
        return Promise.reject(new Error('autoplay blocked'));
      }
      close() {
        this.closed = true;
        this.state = 'closed';
        return Promise.reject(new Error('close failed'));
      }
      createOscillator() {
        if (throwNextOsc) {
          throwNextOsc = false;
          throw new Error('osc failed');
        }
        const osc = {
          type: '',
          frequency: { setValueAtTime: () => {} },
          onended: null,
          connected: false,
          disconnected: false,
          started: false,
          stopped: false,
          connect() { this.connected = true; },
          disconnect() { this.disconnected = true; },
          start(t) { this.started = true; this.startTime = t; },
          stop(t) { this.stopped = true; this.stopTime = t; },
        };
        createdOsc.push(osc);
        return osc;
      }
      createGain() {
        const ramps = [];
        const gain = {
          gain: {
            setValueAtTime: (v, t) => ramps.push(['set', v, t]),
            exponentialRampToValueAtTime: (v, t) => ramps.push(['ramp', v, t]),
          },
          ramps,
          disconnected: false,
          connect() {},
          disconnect() { this.disconnected = true; },
        };
        createdGain.push(gain);
        return gain;
      }
    }

    const storage = makeStorage({ sheetquiz_sound: '  OFF  ' });
    const sandbox = {
      window: {
        AudioContext: FakeAudioContext,
        addEventListener: (type, fn) => {
          const list = winListeners.get(type) || [];
          list.push(fn);
          winListeners.set(type, list);
        },
        removeEventListener: (type, fn) => {
          const list = winListeners.get(type) || [];
          winListeners.set(type, list.filter((f) => f !== fn));
        },
      },
      localStorage: storage,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);

    const audio = sandbox.window.SheetQuizAudio;
    assert.equal(audio.isEnabled(), false, 'normalized OFF preference must disable audio');
    audio.playJoin();
    assert.equal(contexts.length, 0, 'disabled audio must not allocate AudioContext');

    // Enabling resumes interrupted context without unhandled rejection
    audio.setEnabled(true);
    assert.equal(contexts.length, 1);
    assert.ok(contexts[0].resumeCalls >= 1);

    // onended disconnects oscillator and gain
    const firstOsc = createdOsc[0];
    const firstGain = createdGain[0];
    assert.ok(typeof firstOsc.onended === 'function');
    firstOsc.onended();
    assert.equal(firstOsc.disconnected, true);
    assert.equal(firstGain.disconnected, true);

    // Concurrent oscillator cap: 3x playPodium() = 36 oscillators -> oldest 12 evicted/stopped/disconnected
    const beforeCap = createdOsc.length;
    audio.playPodium();
    audio.playPodium();
    audio.playPodium();
    const spawned = createdOsc.slice(beforeCap);
    assert.equal(spawned.length, 36);
    const evicted = spawned.slice(0, 12);
    assert.ok(evicted.every((o) => o.stopped && o.disconnected), 'oldest nodes beyond cap must be stopped and disconnected');
    const retained = spawned.slice(12);
    assert.ok(retained.every((o) => !o.disconnected), 'newest 24 nodes remain active until ended/stopped');

    // Mid-setup failure does not throw or corrupt active set
    throwNextOsc = true;
    assert.doesNotThrow(() => audio.playTick(false));

    // Disabling sound stops and disconnects all remaining active nodes
    audio.setEnabled(false);
    assert.ok(retained.every((o) => o.stopped && o.disconnected), 'setEnabled(false) must stop and disconnect active nodes');

    // Closed AudioContext triggers recreation cleanly when re-enabled
    contexts[0].state = 'closed';
    audio.setEnabled(true);
    assert.equal(contexts.length, 2, 'closed AudioContext must be replaced');

    // dispose() removes gesture listeners, stops active nodes, and closes AudioContext safely
    const activeBeforeDispose = createdOsc.slice(-4);
    audio.dispose();
    assert.ok(activeBeforeDispose.every((o) => o.stopped && o.disconnected));
    assert.equal(contexts[1].closed, true);
    assert.equal((winListeners.get('pointerdown') || []).length, 0);
    assert.equal((winListeners.get('keydown') || []).length, 0);
  });

  it('analytics.js handles throwing cookies, invalid domains, non-array dataLayer, array params, and detached banners', () => {
    const docListeners = new Map();
    const winListeners = new Map();
    const appendedScripts = [];
    const body = makeNode('body');
    const head = makeNode('head');
    const consentBtn = makeNode('button');
    consentBtn.setAttribute('data-nd-consent', '');

    let cookieThrows = false;
    let cookieStore = 'nd_consent=granted';
    const sandbox = {
      window: {
        location: {
          href: 'https://quiz.netdev.be/host',
          hostname: 'quiz.netdev.be',
          protocol: 'https:',
          pathname: '/host',
          origin: 'https://quiz.netdev.be',
          search: '',
          hash: '',
        },
        dataLayer: 'corrupted-not-array',
        history: { replaceState: () => {} },
        addEventListener: (t, fn) => {
          const list = winListeners.get(t) || [];
          list.push(fn);
          winListeners.set(t, list);
        },
        SheetQuizI18n: {
          t: (k) => (k === 'cookie_accept' ? 'Accept Now' : k),
        },
      },
      document: {
        readyState: 'complete',
        title: 'SheetQuiz',
        head,
        body,
        get cookie() {
          if (cookieThrows) throw new Error('SecurityError');
          return cookieStore;
        },
        set cookie(v) {
          if (cookieThrows) throw new Error('SecurityError');
          cookieStore = String(v).split(';')[0];
        },
        addEventListener: (t, fn) => {
          const list = docListeners.get(t) || [];
          list.push(fn);
          docListeners.set(t, list);
        },
        getElementById: () => makeNode('div'),
        querySelector: (sel) => {
          if (sel === 'meta[name="sq-ga-id"]') return { getAttribute: () => 'G-ABCDEF12' };
          if (sel === 'meta[name="sq-ga-domain"]') return { getAttribute: () => '-bad..netdev.be' };
          if (sel === '[data-nd-consent]') return consentBtn;
          return null;
        },
        createElement: (tag) => {
          const el = makeNode(tag);
          if (tag === 'script') appendedScripts.push(el);
          return el;
        },
      },
      URL,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('analytics.js'), sandbox);

    // dataLayer repaired to array and gtag script carries referrerPolicy
    assert.ok(Array.isArray(sandbox.window.dataLayer));
    assert.equal(appendedScripts.length, 1);
    assert.equal(appendedScripts[0].referrerPolicy, 'strict-origin-when-cross-origin');

    // Malformed domain rejected so estate_section is omitted
    const analytics = sandbox.window.SheetQuizAnalytics;
    const beforeTrack = sandbox.window.dataLayer.length;
    analytics.track('quiz_room_created', ['not-an-object']);
    assert.equal(sandbox.window.dataLayer.length, beforeTrack + 1);
    const trackedArgs = sandbox.window.dataLayer[beforeTrack];
    assert.equal(trackedArgs[0], 'event');
    assert.equal(trackedArgs[1], 'quiz_room_created');
    assert.equal(trackedArgs[2].estate_section, undefined, 'invalid sq-ga-domain must be ignored');

    // Allowlist and Symbol safety
    analytics.track('quiz_completed', {
      player_count: 99999999,
      question_count: -5,
      source: Symbol('s'),
      nickname_pii: 'alice@example.com',
    });
    const ev2 = sandbox.window.dataLayer[sandbox.window.dataLayer.length - 1][2];
    assert.equal(ev2.player_count, 100000, 'numeric param must be capped at 100000');
    assert.equal(ev2.question_count, undefined, 'negative numeric param must be dropped');
    assert.equal(ev2.source, undefined, 'symbol string param must be dropped');
    assert.equal(ev2.nickname_pii, undefined, 'non-allowlisted PII key must be dropped');

    // Consent banner lifecycle & external detach recovery
    analytics.openConsent();
    assert.equal(body.children.length, 1);
    const firstBanner = body.children[0];
    firstBanner.isConnected = false;
    body.children.length = 0;
    analytics.openConsent();
    assert.equal(body.children.length, 1, 'detached banner must allow reopening');
    for (const fn of docListeners.get('keydown') || []) fn({ key: 'Escape' });
    assert.equal(body.children.length, 0, 'Escape must dismiss consent banner');

    // Failing document.cookie fails closed to denied without throwing
    cookieThrows = true;
    assert.equal(analytics.getConsent(), 'denied');
    assert.doesNotThrow(() => analytics.track('quiz_player_joined', { via: 'qr' }));
  });

  it('core.js hardens apiUrl, image URLs, session bounds/skew, toast timers, copyText cleanup, and minimal DOM', async () => {
    const localStore = makeStorage();
    const sessionStore = makeStorage();
    const timers = new Map();
    let nextId = 1;
    const body = makeNode('body');
    const toastRegion = makeNode('div');
    const liveAnnouncer = makeNode('div');

    let execThrows = false;
    const sandbox = {
      window: {
        location: { href: 'https://quiz.netdev.be/app/host', origin: 'https://quiz.netdev.be', search: '' },
        addEventListener: () => {},
        dispatchEvent: () => {},
        matchMedia: () => ({ matches: false, addEventListener: () => {} }),
      },
      document: {
        documentElement: { lang: 'en', setAttribute: () => {}, getAttribute: () => 'dark', removeAttribute: () => {} },
        body,
        getElementById: (id) => {
          if (id === 'toast-region') return toastRegion;
          if (id === 'live-announcer') return liveAnnouncer;
          // Intentionally return null for topbar controls to verify minimal DOM boot
          return null;
        },
        querySelector: () => null,
        querySelectorAll: () => [],
        createElement: (tag) => {
          const el = makeNode(tag);
          el.select = () => {};
          return el;
        },
        execCommand: () => {
          if (execThrows) throw new Error('execCommand crashed');
          return true;
        },
      },
      navigator: { language: 'en-US' },
      localStorage: localStore,
      sessionStorage: sessionStore,
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      URL,
      URLSearchParams,
      Image: class {},
      Date,
      setTimeout: (fn, ms) => {
        const id = nextId++;
        timers.set(id, { fn, ms });
        return id;
      },
      clearTimeout: (id) => {
        timers.delete(id);
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    assert.doesNotThrow(() => vm.runInContext(readWeb('core.js'), sandbox), 'core.js must boot cleanly with minimal DOM');

    const SQ = sandbox.window.SheetQuiz;
    const sym = Symbol('x');

    // apiUrl rejects cross-origin & dangerous schemes, keeps relative paths
    assert.equal(SQ.apiUrl('https://evil.example/steal'), 'https://quiz.netdev.be/app/');
    assert.equal(SQ.apiUrl('javascript:alert(1)'), 'https://quiz.netdev.be/app/');
    assert.equal(SQ.apiUrl('///api/rooms\x00'), 'https://quiz.netdev.be/app/api/rooms');
    assert.equal(SQ.wsUrl(sym, null, 'host'), 'wss://quiz.netdev.be/app/ws?room=&role=host');

    // esc handles Symbol and null-proto objects
    assert.equal(SQ.esc(sym), '');
    assert.equal(SQ.esc(Object.create(null)), '');

    // Overlong image URLs and malicious Drive sz parameter
    const overlong = 'https://example.com/' + 'a'.repeat(5000) + '.png';
    assert.equal(SQ.unwrapImageInput(overlong), '');
    assert.equal(SQ.safeImageUrl(overlong), '');
    assert.equal(SQ.imageFallbackUrl(overlong), '');
    assert.equal(
      SQ.safeImageUrl('https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz&sz=w100%3Bbad'),
      'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz&sz=w1600'
    );
    assert.equal(SQ.imageFallbackUrl('http://lh3.googleusercontent.com/d/1AbCdEfGhIjKlMnOpQrStUvWxYz=w1600'), '');
    assert.equal(SQ.imageFallbackUrl('https://u:p@lh3.googleusercontent.com/d/1AbCdEfGhIjKlMnOpQrStUvWxYz=w1600'), '');

    // wireQuestionImage works without imgEl.closest
    const imgEl = makeNode('img');
    imgEl.src = 'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz&sz=w1600';
    imgEl.naturalWidth = 10;
    const fbEl = makeNode('div');
    assert.doesNotThrow(() => SQ.wireQuestionImage(imgEl, fbEl));
    imgEl.dispatch('error');
    assert.equal(
      imgEl.src,
      'https://lh3.googleusercontent.com/d/1AbCdEfGhIjKlMnOpQrStUvWxYz=w1600',
      'wireQuestionImage should apply safe fallback URL'
    );

    // Future-skewed savedAt rejected, max 32 sessions retained
    const farFuture = Date.now() + 60 * 60 * 1000;
    localStore.setItem('sheetquiz_player_sessions', JSON.stringify({
      FUTURE: { room: 'FUTURE', role: 'player', token: 'bad-future', savedAt: farFuture },
    }));
    assert.equal(SQ.loadSession('FUTURE'), null, 'future-skewed savedAt must be evicted');
    for (let i = 0; i < 40; i++) {
      SQ.saveSession({ room: `R${String(i).padStart(2, '0')}`, role: 'player', token: `tok-${i}` });
    }
    const storedSessions = JSON.parse(localStore.getItem('sheetquiz_player_sessions'));
    assert.equal(Object.keys(storedSessions).length, 32, 'player sessions must be capped at 32 entries');

    // toast clears previous timer and bounds durationMs
    SQ.toast('First', false, Infinity);
    const firstToastTimerCount = timers.size;
    SQ.toast('Second', true, 9999999);
    const toastTimers = [...timers.values()].filter((t) => t.ms >= 1200);
    assert.equal(toastTimers.length, 1, 'subsequent toast must cancel previous dismissal timer');
    assert.equal(toastTimers[0].ms, 15000, 'toast duration must be capped at 15000ms');
    SQ.toast('Third', false, NaN);
    const toastTimersNaN = [...timers.values()].filter((t) => t.ms >= 1200);
    assert.equal(toastTimersNaN[0].ms, 3200, 'non-finite toast duration must default to 3200ms');
    assert.ok(firstToastTimerCount >= 1);

    // announce truncates long messages and handles Symbol safely
    SQ.announce('A'.repeat(1000));
    const annTimer = [...timers.values()].find((t) => t.ms === 30);
    annTimer.fn();
    assert.equal(liveAnnouncer.textContent.length, 500);
    assert.doesNotThrow(() => SQ.announce(sym));

    // copyText removes temporary textarea even when execCommand throws
    execThrows = true;
    const ok = await SQ.copyText('secret-text');
    assert.equal(ok, false);
    assert.equal(body.children.length, 0, 'copyText must clean up textarea on execCommand error');

    // wireDialogBackdrop safely ignores incomplete objects
    assert.doesNotThrow(() => SQ.wireDialogBackdrop({}));
    assert.doesNotThrow(() => SQ.wireDialogBackdrop(null));
  });
});
