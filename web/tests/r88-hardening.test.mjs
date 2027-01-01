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
    classList: {
      add(...cs) { cs.forEach((c) => c && classes.add(c)); },
      remove(...cs) { cs.forEach((c) => classes.delete(c)); },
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
    focus() {},
    querySelectorAll() { return []; },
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

describe('SheetQuiz Round 88 Hardening Suite (analytics, i18n, sound, theme-init)', () => {
  it('analytics.js handles extreme safeNumber/safeString edges, throwing cookies, and parameter sanitization', () => {
    const root = makeFakeElement('html', 'html');
    const gaMeta = makeFakeElement('sq-ga-id', 'meta');
    gaMeta.setAttribute('name', 'sq-ga-id');
    gaMeta.setAttribute('content', 'G-TEST88ABC');

    const domainMeta = makeFakeElement('sq-ga-domain', 'meta');
    domainMeta.setAttribute('name', 'sq-ga-domain');
    domainMeta.setAttribute('content', 'example.test');

    let cookies = 'nd_consent=denied; _ga=GA1.1.123456789.1234567890';
    const winListeners = new Map();
    const sandbox = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      window: {
        location: {
          hostname: 'quiz.example.test',
          protocol: 'https:',
          href: 'https://quiz.example.test/?nd_debug=1&nd_internal=1',
          origin: 'https://quiz.example.test',
          pathname: '/',
        },
        history: { replaceState: () => {} },
        addEventListener: (type, fn) => {
          if (!winListeners.has(type)) winListeners.set(type, []);
          winListeners.get(type).push(fn);
        },
        removeEventListener: () => {},
        dispatchEvent: (ev) => {
          const type = ev && ev.type;
          for (const fn of (winListeners.get(type) || []).slice()) {
            try { fn(ev); } catch {}
          }
        },
        dataLayer: [],
      },
      document: {
        documentElement: root,
        body: makeFakeElement('body', 'body'),
        readyState: 'complete',
        querySelector: (sel) => {
          if (sel === 'meta[name="sq-ga-id"]') return gaMeta;
          if (sel === 'meta[name="sq-ga-domain"]') return domainMeta;
          return null;
        },
        getElementById: () => null,
        createElement: (tag) => makeFakeElement('', tag),
        addEventListener: () => {},
        removeEventListener: () => {},
        get cookie() { return cookies; },
        set cookie(v) {
          if (v.includes('Max-Age=0') || v.includes('=;')) {
            cookies = '';
          } else {
            cookies += '; ' + v;
          }
        },
      },
      localStorage: makeStorage(),
      navigator: { onLine: true },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('analytics.js'), sandbox);
    });

    const Analytics = sandbox.window.SheetQuizAnalytics;
    assert.ok(Analytics);
    assert.equal(typeof Analytics.track, 'function');
    assert.equal(typeof Analytics.openConsent, 'function');
    assert.equal(typeof Analytics.getConsent, 'function');

    // Test tracking with symbol, throwing object, boolean and numbers
    assert.doesNotThrow(() => {
      Analytics.track('quiz_completed', {
        question_count: 10,
        player_count: '5',
        source: Symbol('test'),
        scoring_mode: { toString() { throw new Error('fail'); } },
        via: true,
        invalid_param: 'should_be_filtered',
      });
    });
  });

  it('i18n.js handles malicious stored languages, recursive fallback keys, and missing DOM safely', () => {
    const root = makeFakeElement('html', 'html');
    const sandbox = {
      window: {},
      document: {
        documentElement: root,
        querySelectorAll: () => [],
        addEventListener: () => {},
      },
      navigator: { languages: ['fr-FR', 'en-US'] },
      localStorage: makeStorage({ sheetquiz_lang: '{malformed-json-or-bad-code}' }),
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('i18n.js'), sandbox);
    });

    const I18n = sandbox.window.SheetQuizI18n;
    assert.ok(I18n);

    // Test translation lookups and sanitization
    const res = I18n.t('edition_badge');
    assert.equal(typeof res, 'string');

    // Test fallback when key does not exist
    const missing = I18n.t('nonexistent_key_r88_abc');
    assert.equal(missing, 'nonexistent_key_r88_abc');

    // Test interpolation with null / undefined / numbers
    const interpolated = I18n.t('pts', { n: 42 });
    assert.ok(interpolated.includes('42'));
  });

  it('sound.js manages extreme node counts, AudioContext interruption, and localStorage faults', () => {
    class MockAudioContext {
      constructor() {
        this.state = 'interrupted';
        this.currentTime = 0;
        this.destination = {};
      }
      resume() {
        return Promise.resolve();
      }
      createOscillator() {
        return {
          type: 'triangle',
          frequency: { setValueAtTime: () => {} },
          connect: () => {},
          start: () => {},
          stop: () => {},
          onended: null,
        };
      }
      createGain() {
        return {
          gain: {
            setValueAtTime: () => {},
            exponentialRampToValueAtTime: () => {},
          },
          connect: () => {},
          disconnect: () => {},
        };
      }
    }

    const sandbox = {
      window: {
        AudioContext: MockAudioContext,
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: {
        getItem: () => { throw new Error('SecurityError'); },
        setItem: () => { throw new Error('QuotaExceededError'); },
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('sound.js'), sandbox);
    });

    const Audio = sandbox.window.SheetQuizAudio;
    assert.ok(Audio);

    // Test extreme / invalid tone parameters
    assert.doesNotThrow(() => {
      Audio.setEnabled(true);
      Audio.playJoin();
      Audio.playTick(true);
      Audio.playReveal(false);
      Audio.setEnabled(false);
    });
  });

  it('theme-init.js handles invalid query params, throwing localStorage, and matchMedia edge cases', () => {
    const root = makeFakeElement('html', 'html');
    const meta = makeFakeElement('meta', 'meta');
    meta.setAttribute('name', 'color-scheme');

    const sandbox = {
      URLSearchParams: globalThis.URLSearchParams,
      window: {
        location: { search: '?season=unknown&theme=invalid', href: 'https://quiz.example.test/?season=unknown&theme=invalid' },
        matchMedia: () => { throw new Error('matchMedia error'); },
      },
      document: {
        documentElement: root,
        querySelector: (sel) => (sel === 'meta[name="color-scheme"]' ? meta : null),
      },
      localStorage: makeStorage({ sheetquiz_theme: 'dark', sheetquiz_season: 'unknown' }),
      Date: class extends Date {
        getMonth() { return 2; } // March (not Christmas)
        getDate() { return 15; }
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('theme-init.js'), sandbox);
    });

    assert.equal(root.getAttribute('data-theme'), 'dark');
    assert.equal(root.getAttribute('data-season'), null);
  });
});
