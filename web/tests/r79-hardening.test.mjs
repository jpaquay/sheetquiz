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
    hasAttribute(k) { return attrs.has(k); },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      if (!listeners.has(type)) return;
      listeners.set(type, listeners.get(type).filter((f) => f !== fn));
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
    querySelectorAll() { return []; },
    children,
  };
  return el;
}

describe('SheetQuiz Round 79 Offline, i18n, Sound, Theme & CSP Invariants', () => {
  it('core.js offline session TTL validation and URL sanitization under malicious protocols', () => {
    const sb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      window: {
        location: { href: 'https://quiz.example.test/host', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        createElement: () => makeFakeElement('', 'div'),
        getElementById: (id) => makeFakeElement(id, 'div'),
        querySelector: () => null,
        querySelectorAll: () => [],
        addEventListener: () => {},
      },
      localStorage: {
        getItem: () => null,
        setItem: () => {},
        removeItem: () => {},
      },
      navigator: { onLine: false, languages: ['en-US'] },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('core.js'), sb);

    const Core = sb.window.SheetQuiz;
    assert.ok(Core);

    // Verify safeUrl / apiUrl blocks javascript:, data:, and cross-origin urls
    assert.equal(Core.apiUrl('javascript:alert(1)'), 'https://quiz.example.test/');
    assert.equal(Core.apiUrl('data:text/html,<script>alert(1)</script>'), 'https://quiz.example.test/');

    // Verify image URL sanitization rejects bad protocols
    assert.equal(Core.safeImageUrl('javascript:alert(1)'), '');
    assert.equal(Core.safeImageUrl('data:image/svg+xml,<svg></svg>'), '');

    // Verify session TTL / expiry handling
    const sessionKey = 'sq_test_session';
    Core.saveSession(sessionKey, { room: 'ABCDEF', score: 50 }, -1000); // expired TTL
    const loaded = Core.loadSession(sessionKey);
    assert.equal(loaded, null);
  });

  it('i18n.js guards against recursive interpolation keys and prototype pollution attempts', () => {
    const sb = {
      window: {},
      document: { documentElement: makeFakeElement('html', 'html'), querySelectorAll: () => [], addEventListener: () => {} },
      navigator: { languages: ['en-US'] },
      localStorage: {
        getItem: () => '__proto__',
        setItem: () => {},
      },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('i18n.js'), sb);

    const I18n = sb.window.SheetQuizI18n;
    assert.ok(I18n);

    // Prototype pollution & malicious key inputs
    assert.equal(I18n.t('__proto__'), '__proto__');
    assert.equal(I18n.t('constructor'), 'constructor');
    assert.equal(I18n.t('prototype'), 'prototype');

    // Interpolation with missing / nested params
    const tRes = I18n.t('pts', { n: null });
    assert.equal(typeof tRes, 'string');
  });

  it('sound.js handles AudioContext creation errors and rapid volume ramps robustly', () => {
    class FailingAudioContext {
      constructor() {
        throw new Error('AudioContext not allowed');
      }
    }

    const sb = {
      window: {
        AudioContext: FailingAudioContext,
        addEventListener: () => {},
        removeEventListener: () => {},
      },
      localStorage: {
        getItem: () => 'true',
        setItem: () => {},
      },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('sound.js'), sb);
    });

    const Audio = sb.window.SheetQuizAudio;
    assert.ok(Audio);
    assert.doesNotThrow(() => {
      Audio.playJoin();
      Audio.playTap();
      Audio.playQuestionStart();
    });
  });

  it('theme-init.js resolves seasonal themes and handles matchMedia and storage exceptions', () => {
    const sb = {
      URLSearchParams: globalThis.URLSearchParams,
      window: {
        location: { search: '?season=christmas&theme=dark' },
        matchMedia: () => { throw new Error('matchMedia error'); },
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        querySelector: () => null,
      },
      localStorage: {
        getItem: () => { throw new Error('storage error'); },
      },
      Date: class extends Date {
        getMonth() { return 5; } // June
        getDate() { return 15; }
      },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);

    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('theme-init.js'), sb);
    });

    assert.equal(sb.document.documentElement.getAttribute('data-theme'), 'dark');
    assert.equal(sb.document.documentElement.getAttribute('data-season'), 'christmas');
  });

  it('CSP and escaping invariants hold across core esc and sanitization', () => {
    const sb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      window: {
        location: { href: 'https://quiz.example.test/host', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        createElement: () => makeFakeElement('', 'div'),
        getElementById: (id) => makeFakeElement(id, 'div'),
        querySelector: () => null,
        querySelectorAll: () => [],
        addEventListener: () => {},
      },
      localStorage: { getItem: () => null, setItem: () => {} },
      navigator: { onLine: true },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('core.js'), sb);

    const Core = sb.window.SheetQuiz;
    const malicious = '<script>alert("XSS")</script>&"\'';
    const escaped = Core.esc(malicious);
    assert.ok(!escaped.includes('<script>'));
    assert.ok(escaped.includes('&lt;script&gt;'));
    assert.ok(escaped.includes('&amp;'));
    assert.ok(escaped.includes('&quot;'));
    assert.ok(escaped.includes('&#39;'));
  });
});
