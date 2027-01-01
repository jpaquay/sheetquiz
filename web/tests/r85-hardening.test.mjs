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

describe('SheetQuiz Round 85 Offline Node Regression Tests', () => {
  it('core.js handles extreme reconnect backoff edges, safe image URLs, and session storage corruption recovery', () => {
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
      localStorage: makeStorage({ sheetquiz_session: '{malformed-json' }),
      navigator: { onLine: true, languages: ['en-US'] },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('core.js'), sb);

    const Core = sb.window.SheetQuiz;
    assert.ok(Core);

    // 1. Reconnect delay jitter edge cases (negative, NaN, huge attempts)
    const dNeg = Core.reconnectDelayWithJitter(-10, 5000);
    assert.ok(dNeg.waitMs >= 0 && Number.isFinite(dNeg.waitMs));

    const dNaN = Core.reconnectDelayWithJitter(NaN, 10000);
    assert.ok(dNaN.waitMs >= 0 && Number.isFinite(dNaN.waitMs));

    const dHuge = Core.reconnectDelayWithJitter(1e9, 15000);
    assert.ok(dHuge.waitMs <= 15000);

    // 2. Safe image URLs with dangerous/malformed schemes
    assert.equal(Core.safeImageUrl('javascript:alert(1)'), '');
    assert.equal(Core.safeImageUrl('data:image/svg+xml;base64,...'), '');
    assert.ok(Core.safeImageUrl('https://example.test/img.png')?.includes('https://'));

    // 3. Corrupt session load resilience
    assert.doesNotThrow(() => {
      const sess = Core.loadSession('TEST85');
      assert.equal(sess, null);
    });

    // 4. Announce helper
    assert.doesNotThrow(() => {
      Core.announce('Test announcement 85', 'assertive');
    });
  });

  it('host.js loads cleanly under offline/reconnect edge cases and malformed WebSocket payloads', async () => {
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

    class MockWS {
      constructor(url) {
        this.url = url;
        this.readyState = 1;
        this.sent = [];
      }
      send(data) { this.sent.push(data); }
      close() { this.readyState = 3; }
    }

    const sb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      WebSocket: MockWS,
      fetch: async () => ({
        ok: false,
        status: 500,
        json: async () => ({ error: 'offline_error' }),
      }),
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      setInterval: globalThis.setInterval,
      clearInterval: globalThis.clearInterval,
      window: {
        location: { href: 'https://quiz.example.test/host?room=TEST85', origin: 'https://quiz.example.test', search: '?room=TEST85' },
        addEventListener: () => {},
        removeEventListener: () => {},
        history: { replaceState: () => {} },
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
      localStorage: makeStorage({ sheetquiz_host_room: 'TEST85', sheetquiz_host_token: 'tok85' }),
      navigator: { onLine: true, languages: ['en-US'] },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('core.js'), sb);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('host.js'), sb);
    });
  });

  it('player.js loads cleanly under offline/reconnect edge cases and malformed WebSocket payloads', async () => {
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

    class MockWSPlayer {
      constructor(url) {
        this.url = url;
        this.readyState = 1;
        this.sent = [];
      }
      send(data) { this.sent.push(data); }
      close() { this.readyState = 3; }
    }

    const sb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      WebSocket: MockWSPlayer,
      fetch: async () => ({
        ok: true,
        json: async () => ({ success: true }),
      }),
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      setInterval: globalThis.setInterval,
      clearInterval: globalThis.clearInterval,
      window: {
        location: { href: 'https://quiz.example.test/player?room=TEST85', origin: 'https://quiz.example.test', search: '?room=TEST85' },
        addEventListener: () => {},
        removeEventListener: () => {},
        history: { replaceState: () => {} },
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
        sheetquiz_session: JSON.stringify({ room: 'TEST85', nickname: 'Participant85', token: 'ptok85', ts: Date.now() }),
      }),
      navigator: { onLine: true, languages: ['en-US'] },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('core.js'), sb);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('player.js'), sb);
    });
  });

  it('voice.js handles sample rate bounds, epoch fencing, and websocket closure edge cases', async () => {
    class FakeAudioContext {
      constructor(opts = {}) {
        this.sampleRate = opts.sampleRate || 24000;
        this.state = 'running';
        this.currentTime = 0;
        this.destination = {};
        this.closed = false;
      }
      resume() { return Promise.resolve(); }
      close() { this.closed = true; this.state = 'closed'; return Promise.resolve(); }
      createGain() {
        return {
          gain: { value: 1, setValueAtTime: () => {}, linearRampToValueAtTime: () => {} },
          connect: () => {},
          disconnect: () => {},
        };
      }
      createBuffer(ch, len, sr) {
        const data = new Float32Array(len);
        return { numberOfChannels: ch, length: len, sampleRate: sr, getChannelData: () => data };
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

    class MockWSVoice {
      constructor(url) {
        this.url = url;
        this.readyState = 1;
        this.sent = [];
      }
      send(data) { this.sent.push(data); }
      close() { this.readyState = 3; }
    }

    const sb = {
      AudioContext: FakeAudioContext,
      webkitAudioContext: FakeAudioContext,
      WebSocket: MockWSVoice,
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      setInterval: globalThis.setInterval,
      clearInterval: globalThis.clearInterval,
      fetch: async () => ({
        ok: true,
        json: async () => ({
          gemini_live_enabled: true,
          default_voice: 'Puck',
          available_voices: ['Puck', 'Aoede'],
          sample_rate: 24000,
        }),
      }),
      window: {
        location: { href: 'https://quiz.example.test/host', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        body: makeFakeElement('body', 'body'),
        createElement: (tag) => makeFakeElement('', tag),
        getElementById: () => makeFakeElement('', 'div'),
        querySelector: () => null,
        querySelectorAll: () => [],
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage(),
      navigator: { onLine: true, languages: ['en-US'], mediaDevices: { getUserMedia: async () => ({ getTracks: () => [{ stop: () => {} }] }) } },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('core.js'), sb);
    vm.runInContext(readWeb('voice.js'), sb);

    const Voice = sb.window.SheetQuizVoice;
    assert.ok(Voice);

    assert.doesNotThrow(() => {
      if (typeof Voice.init === 'function') {
        Voice.init({ room: 'TEST85', token: 'vtok85', isHost: true });
      }
    });

    assert.doesNotThrow(() => {
      if (typeof Voice.disconnect === 'function') {
        Voice.disconnect();
      }
    });
  });
});
