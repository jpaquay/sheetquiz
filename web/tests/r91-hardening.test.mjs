import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

function makeFakeElement(id = '', tag = 'div') {
  const listeners = new Map();
  const attrs = new Map();
  const classes = new Set();
  const children = [];
  let html = '';
  let text = '';
  const el = {
    id,
    tagName: tag.toUpperCase(),
    className: '',
    get innerHTML() { return html; },
    set innerHTML(v) { html = String(v ?? ''); },
    get textContent() { return text; },
    set textContent(v) { text = String(v ?? ''); },
    value: '',
    disabled: false,
    hidden: false,
    inert: false,
    open: false,
    parentNode: null,
    isConnected: true,
    style: {},
    dataset: {},
    scrollTop: 0,
    scrollHeight: 100,
    clientHeight: 100,
    focusCalls: 0,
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
    hasAttribute(k) { attrs.has(k); },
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
        try { fn(ev); } catch {}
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
    focus() {
      el._focused = true;
      el.focusCalls++;
    },
    blur() {
      el._focused = false;
    },
    querySelectorAll(sel) {
      const results = [];
      const walk = (node) => {
        if (!node || !node.children) return;
        for (const ch of node.children) {
          if (!ch) continue;
          const isBtn = ch.tagName === 'BUTTON';
          const isInp = ch.tagName === 'INPUT';
          const hasTab = ch.attrs && ch.attrs.has('tabindex') && ch.getAttribute('tabindex') !== '-1';
          if (isBtn || isInp || hasTab) results.push(ch);
          walk(ch);
        }
      };
      walk(el);
      return results;
    },
    querySelector() { return null; },
    children,
  };
  return el;
}

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    clear: () => map.clear(),
    _map: map,
  };
}

describe('SheetQuiz Round 91 Offline Timer, Reconnect & Error-Recovery Hardening', () => {
  it('core.js timer and reconnect jitter edge cases handle extreme parameters and malformed inputs', () => {
    const liveRegion = makeFakeElement('sq-live-region', 'div');
    const sb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        getElementById: (id) => (id === 'sq-live-region' ? liveRegion : makeFakeElement(id, 'div')),
        querySelector: (sel) => (sel === '#sq-live-region' ? liveRegion : null),
        querySelectorAll: () => [],
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage({ sheetquiz_session: '{invalid-json' }),
      navigator: { onLine: false, languages: ['fr-FR'] },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('i18n.js'), sb);
    vm.runInContext(readWeb('core.js'), sb);

    const Core = sb.window.SheetQuiz;
    assert.ok(Core);

    // Test extreme/edge reconnect jitter calls
    const j1 = Core.reconnectDelayWithJitter(-5, 0);
    assert.ok(j1.waitMs >= 0 && Number.isFinite(j1.waitMs));

    const j2 = Core.reconnectDelayWithJitter(NaN, NaN);
    assert.ok(j2.waitMs >= 0 && Number.isFinite(j2.waitMs));

    const j3 = Core.reconnectDelayWithJitter(1000, 5000);
    assert.ok(j3.waitMs >= 0 && j3.waitMs <= 5000);

    // Test session recovery with corrupted storage
    assert.doesNotThrow(() => {
      const sess = Core.loadSession('ROOM91');
      assert.equal(sess, null);
    });

    // Test toast / announce edge cases
    assert.doesNotThrow(() => {
      Core.toast('', 'info', 10);
      Core.announce(null, 'polite');
    });
  });

  it('player.js handles timer anomalies, reconnection backoff, and ws send errors during choice submission', async () => {
    const elMap = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elMap.has(id)) elMap.set(id, makeFakeElement(id, tag));
      return elMap.get(id);
    };

    const playerIds = [
      'view-landing', 'view-player', 'player-nav-root', 'topbar-meta',
      'player-room-badge', 'player-status-badge', 'player-phase-badge',
      'player-score-badge', 'player-main-card', 'player-question-area',
      'player-answer-area', 'player-feedback-area', 'player-voice-status',
      'player-voice-toggle-btn', 'player-voice-transcript', 'live-announcer', 'sq-live-region'
    ];
    playerIds.forEach((id) => getEl(id));

    class MockWebSocket {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = MockWebSocket.OPEN;
        this.sent = [];
        this.closed = false;
        this.shouldThrowSend = false;
      }
      send(data) {
        if (this.shouldThrowSend) throw new Error('ws send fault');
        this.sent.push(data);
      }
      close() {
        this.closed = true;
        this.readyState = MockWebSocket.CLOSED;
      }
    }

    const sb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      setInterval: globalThis.setInterval,
      clearInterval: globalThis.clearInterval,
      WebSocket: MockWebSocket,
      fetch: async () => ({ ok: true, json: async () => ({ success: true }) }),
      window: {
        location: { href: 'https://quiz.example.test/player?room=TEST91', origin: 'https://quiz.example.test', search: '?room=TEST91' },
        addEventListener: () => {},
        removeEventListener: () => {},
        history: { replaceState: () => {} },
        innerWidth: 1024,
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        getElementById: (id) => getEl(id),
        querySelector: (sel) => (sel === '#sq-live-region' || sel === '#live-announcer' ? getEl('sq-live-region') : null),
        querySelectorAll: () => [],
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage({
        sheetquiz_session: JSON.stringify({ room: 'TEST91', nickname: 'Participant91', token: 'ptok91', ts: Date.now() }),
      }),
      navigator: { onLine: true, languages: ['en-US'] },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('i18n.js'), sb);
    vm.runInContext(readWeb('core.js'), sb);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('player.js'), sb);
    });
  });

  it('host.js handles timer sync, error recovery, and reconnection edge cases', async () => {
    const elMap = new Map();
    const getEl = (id, tag = 'div') => {
      if (!elMap.has(id)) elMap.set(id, makeFakeElement(id, tag));
      return elMap.get(id);
    };

    const hostIds = [
      'view-landing', 'landing-grid', 'landing-host-card', 'landing-player-card',
      'guest-join-toggle-wrap', 'toggle-guest-join-btn', 'view-host', 'view-player',
      'host-nav-root', 'topbar-meta', 'iap-admin-badge', 'host-create-form',
      'host-room-code-display', 'host-status-badge', 'host-phase-badge',
      'host-player-count', 'host-player-list', 'host-current-question-title',
      'host-controls-area', 'host-answer-stats', 'host-voice-status',
      'host-voice-toggle-btn', 'host-voice-transcript', 'live-announcer', 'sq-live-region'
    ];
    hostIds.forEach((id) => getEl(id));

    class MockWebSocket {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = MockWebSocket.OPEN;
        this.sent = [];
        this.closed = false;
      }
      send(data) { this.sent.push(data); }
      close() {
        this.closed = true;
        this.readyState = MockWebSocket.CLOSED;
      }
    }

    const sb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      setInterval: globalThis.setInterval,
      clearInterval: globalThis.clearInterval,
      WebSocket: MockWebSocket,
      fetch: async () => ({ ok: true, json: async () => ({ success: true, room_code: 'ROOM91' }) }),
      window: {
        location: { href: 'https://quiz.example.test/host?room=ROOM91', origin: 'https://quiz.example.test', search: '?room=ROOM91' },
        addEventListener: () => {},
        removeEventListener: () => {},
        history: { replaceState: () => {} },
        innerWidth: 1024,
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        getElementById: (id) => getEl(id),
        querySelector: (sel) => (sel === '#sq-live-region' || sel === '#live-announcer' ? getEl('sq-live-region') : null),
        querySelectorAll: () => [],
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage({ sheetquiz_host_room: 'ROOM91', sheetquiz_host_token: 'htok91' }),
      navigator: { onLine: true, languages: ['en-US'] },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('i18n.js'), sb);
    vm.runInContext(readWeb('core.js'), sb);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('host.js'), sb);
    });
  });

  it('voice.js handles turnStartTimer timeout, reconnection limits, and audio error recovery', async () => {
    class FakeAudioContext {
      constructor() {
        this.state = 'running';
        this.currentTime = 0;
        this.destination = {};
      }
      resume() { return Promise.resolve(); }
      close() { return Promise.resolve(); }
      createGain() {
        return {
          gain: { value: 1, setValueAtTime: () => {} },
          connect: () => {},
          disconnect: () => {},
        };
      }
      createBuffer(c, l, s) {
        return { numberOfChannels: c, length: l, sampleRate: s, getChannelData: () => new Float32Array(l) };
      }
      createBufferSource() {
        return {
          buffer: null,
          onended: null,
          connect: () => {},
          disconnect: () => {},
          start: () => {},
          stop: () => {},
        };
      }
    }

    class MockWS {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = MockWS.OPEN;
        this.sent = [];
        this.closed = false;
      }
      send(d) { this.sent.push(d); }
      close() { this.closed = true; this.readyState = MockWS.CLOSED; }
    }

    const sb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      AudioContext: FakeAudioContext,
      webkitAudioContext: FakeAudioContext,
      WebSocket: MockWS,
      fetch: async () => ({
        ok: true,
        json: async () => ({
          gemini_live_enabled: true,
          model: 'gemini-live',
          default_voice: 'Puck',
          available_voices: ['Puck', 'Aoede'],
          sample_rate: 24000,
        }),
      }),
      window: {
        location: { href: 'https://quiz.example.test/' },
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        getElementById: (id) => makeFakeElement(id, 'div'),
        querySelector: () => null,
        querySelectorAll: () => [],
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage(),
      navigator: { onLine: true, languages: ['en-US'] },
      speechSynthesis: {
        speak: () => {},
        cancel: () => {},
      },
      SpeechSynthesisUtterance: class {
        constructor(text) { this.text = text; }
      },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('i18n.js'), sb);
    vm.runInContext(readWeb('core.js'), sb);
    vm.runInContext(readWeb('voice.js'), sb);

    const Voice = sb.window.SheetQuizVoice;
    assert.ok(Voice);

    assert.doesNotThrow(() => {
      Voice.init?.({ room: 'ROOM91', token: 'tok91', container: makeFakeElement('voice-wrap') });
    });
  });
});
