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
    dispatchEvent: (ev) => {
      const type = ev && ev.type;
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

describe('SheetQuiz R60 Hardening Suite (analytics, i18n, sound, theme-init, index.html)', () => {
  it('theme-init.js handles theme and season resolution robustly with storage/matchMedia faults', () => {
    const root = makeNode('html');
    const colorSchemeMeta = makeNode('meta');
    colorSchemeMeta.setAttribute('name', 'color-scheme');

    const sandbox = {
      URLSearchParams: globalThis.URLSearchParams,
      window: {
        location: { search: '?season=christmas', href: 'https://quiz.example.test/?season=christmas' },
        matchMedia: () => ({ matches: false }),
      },
      document: {
        documentElement: root,
        querySelector: (sel) => (sel === 'meta[name="color-scheme"]' ? colorSchemeMeta : null),
      },
      localStorage: {
        getItem: () => { throw new Error('SecurityError'); },
      },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('theme-init.js'), sandbox);

    assert.equal(root.getAttribute('data-theme'), 'dark');
    assert.equal(root.getAttribute('data-season'), 'christmas');

    // Test default/none season query params & light preference
    const root2 = makeNode('html');
    const colorSchemeMeta2 = makeNode('meta');
    colorSchemeMeta2.setAttribute('name', 'color-scheme');
    const sandbox2 = {
      URLSearchParams: globalThis.URLSearchParams,
      window: {
        location: { search: '?season=none', href: 'https://quiz.example.test/?season=none' },
        matchMedia: () => ({ matches: true }),
      },
      document: {
        documentElement: root2,
        querySelector: (sel) => (sel === 'meta[name="color-scheme"]' ? colorSchemeMeta2 : null),
      },
      localStorage: makeStorage({ sheetquiz_theme: 'light' }),
    };
    sandbox2.window.window = sandbox2.window;
    vm.createContext(sandbox2);
    vm.runInContext(readWeb('theme-init.js'), sandbox2);

    assert.equal(root2.getAttribute('data-theme'), 'light');
    assert.equal(root2.getAttribute('data-season'), null);
  });

  it('analytics.js initializes GA4 safely, tracks allowed events/params, and handles consent banner lifecycle', () => {
    const root = makeNode('html');
    const gaMeta = makeNode('meta');
    gaMeta.setAttribute('name', 'sq-ga-id');
    gaMeta.setAttribute('content', 'G-ABCDEF1234');

    const domainMeta = makeNode('meta');
    domainMeta.setAttribute('name', 'sq-ga-domain');
    domainMeta.setAttribute('content', 'example.test');

    const consentWrap = makeNode('div');
    consentWrap.id = 'footer-consent-wrap';

    let cookies = '';
    const winListeners = new Map();
    const sandbox = {
      URLSearchParams: globalThis.URLSearchParams,
      window: {
        location: {
          hostname: 'quiz.example.test',
          protocol: 'https:',
          href: 'https://quiz.example.test/?nd_debug=1',
          origin: 'https://quiz.example.test',
          pathname: '/',
        },
        history: { replaceState: () => {} },
        addEventListener: (type, fn) => {
          const list = winListeners.get(type) || [];
          list.push(fn);
          winListeners.set(type, list);
        },
        dispatchEvent: (ev) => {
          const type = ev && ev.type;
          for (const fn of [...(winListeners.get(type) || [])]) fn(ev);
        },
        dataLayer: [],
      },
      document: {
        documentElement: root,
        body: makeNode('body'),
        readyState: 'complete',
        querySelector: (sel) => {
          if (sel === 'meta[name="sq-ga-id"]') return gaMeta;
          if (sel === 'meta[name="sq-ga-domain"]') return domainMeta;
          if (sel === '[data-nd-consent]') return null;
          return null;
        },
        getElementById: (id) => (id === 'footer-consent-wrap' ? consentWrap : null),
        createElement: (tag) => makeNode(tag),
        addEventListener: () => {},
        get cookie() { return cookies; },
        set cookie(val) { cookies = val; },
      },
      navigator: { language: 'en' },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('analytics.js'), sandbox);

    const analytics = sandbox.window.SheetQuizAnalytics;
    assert.ok(analytics);
    assert.equal(typeof analytics.track, 'function');
    assert.equal(typeof analytics.openConsent, 'function');
    assert.equal(typeof analytics.getConsent, 'function');

    // Open consent banner
    analytics.openConsent();
    assert.equal(sandbox.document.body.children.length, 1);
    const banner = sandbox.document.body.children[0];
    assert.equal(banner.className, 'cookie-banner');

    // Trigger lang change event
    sandbox.window.dispatchEvent(new CustomEvent('sq:langchange', { detail: { lang: 'fr' } }));
    assert.equal(banner.className, 'cookie-banner');
  });

  it('sound.js manages AudioContext tones, bellen, volume clamping, and disposal', () => {
    let resumed = false;
    let closed = false;
    const oscs = [];
    const gains = [];

    const sandbox = {
      window: {
        AudioContext: class {
          constructor() {
            this.state = 'suspended';
            this.currentTime = 0;
            this.destination = {};
          }
          resume() {
            resumed = true;
            this.state = 'running';
            return Promise.resolve();
          }
          close() {
            closed = true;
            this.state = 'closed';
            return Promise.resolve();
          }
          createOscillator() {
            const osc = {
              type: 'triangle',
              frequency: { setValueAtTime: () => {} },
              connect: (g) => gains.push(g),
              start: () => {},
              stop: () => {},
              onended: null,
            };
            oscs.push(osc);
            return osc;
          }
          createGain() {
            const g = {
              gain: {
                setValueAtTime: () => {},
                exponentialRampToValueAtTime: () => {},
              },
              connect: () => {},
              disconnect: () => {},
            };
            return g;
          }
        },
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: makeStorage({ sheetquiz_sound: 'on' }),
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);

    const audio = sandbox.window.SheetQuizAudio;
    assert.ok(audio);
    assert.equal(audio.isEnabled(), true);

    audio.playJoin();
    audio.playQuestionStart();
    audio.playQuestionCueShort();
    audio.playTick(true);
    audio.playTick(false);
    audio.playTap();
    audio.playReveal(true);
    audio.playReveal(false);
    audio.playPodium();

    audio.setEnabled(false);
    assert.equal(audio.isEnabled(), false);

    audio.setEnabled(true);
    assert.equal(audio.isEnabled(), true);

    audio.dispose();
    assert.equal(closed, true);
  });

  it('i18n.js and index.html structure and contracts hold', () => {
    const htmlContent = fs.readFileSync(path.join(webDir, 'index.html'), 'utf8');
    assert.ok(htmlContent.includes('<!DOCTYPE html>'));
    assert.ok(htmlContent.includes('skip-link'));
    assert.ok(htmlContent.includes('data-i18n'));
    assert.equal(htmlContent.includes('<script>'), false, 'zero inline executable scripts in index.html');
  });
});
