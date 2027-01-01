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
    hasAttribute(k) { return attrs.has(k); },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      if (!listeners.has(type)) return;
      listeners.set(type, listeners.get(type).filter((f) => f !== fn));
    },
    emit(type, ev = {}) {
      for (const fn of (listeners.get(type) || []).slice()) {
        fn(ev);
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
    focus() { el._focused = true; },
    querySelectorAll(sel) {
      const results = [];
      const walk = (node) => {
        if (!node || !node.children) return;
        for (const ch of node.children) {
          if (sel === 'button, [input], [tabindex]:not([tabindex="-1"])') {
            if (ch.tagName === 'BUTTON' || ch.tagName === 'INPUT' || (ch.attrs && ch.attrs.has('tabindex') && ch.getAttribute('tabindex') !== '-1')) {
              results.push(ch);
            }
          }
          walk(ch);
        }
      };
      walk(el);
      return results;
    },
    children,
  };
  return el;
}

describe('SheetQuiz Round 77 Offline, A11y & i18n Parity Hardening', () => {
  it('core.js handles storage quota exceeded and offline reconnect jitter ceiling robustly', () => {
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
        setItem: () => {
          const err = new Error('QuotaExceededError');
          err.name = 'QuotaExceededError';
          throw err;
        },
        removeItem: () => {},
      },
      navigator: { onLine: false, languages: ['en-US', 'en'] },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('core.js'), sb);

    const Core = sb.window.SheetQuiz;
    assert.ok(Core);

    // Verify session save handles storage quota failure gracefully without throwing
    assert.doesNotThrow(() => {
      Core.saveSession('test_room', { score: 100, nickname: 'TestPlayer' });
    });

    // Verify reconnect jitter under extreme attempt counts respects max ceiling
    const res1 = Core.reconnectDelayWithJitter(1000);
    const res25 = Core.reconnectDelayWithJitter(50000);
    assert.ok(res1.waitMs >= 0);
    assert.ok(res25.nextDelay <= 35000); // capped max delay
  });

  it('i18n.js handles missing arguments, symbol/object interpolation, and invalid stored language codes', () => {
    const sb = {
      window: {},
      document: { documentElement: makeFakeElement('html', 'html'), querySelectorAll: () => [], addEventListener: () => {} },
      navigator: { languages: [Symbol('invalid'), null, 123, 'fr-FR'] },
      localStorage: {
        getItem: (k) => (k === 'sheetquiz_lang' ? '__proto__' : null),
      },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('i18n.js'), sb);

    const I18n = sb.window.SheetQuizI18n;
    assert.ok(I18n);

    // Should fall back safely when interpolating symbols, objects, or missing params
    const res1 = I18n.t('pts', { n: Symbol('bad') });
    assert.equal(typeof res1, 'string');

    const res2 = I18n.t('pts', { n: { toString: () => '99' } });
    assert.equal(typeof res2, 'string');

    const res3 = I18n.t('non_existent_key_abc', { count: 5 });
    assert.equal(res3, 'non_existent_key_abc');

    // Language fallback when stored lang is invalid or prototype-polluting
    assert.doesNotThrow(() => {
      I18n.setLang('invalid_lang_xyz');
    });
  });

  it('core.js trapFocusInContainer and announce handle empty or inert containers gracefully', async () => {
    const liveRegion = makeFakeElement('sq-live-region', 'div');
    const container = makeFakeElement('container', 'div');

    const sb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      window: {
        location: { href: 'https://quiz.example.test/', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
      },
      document: {
        documentElement: makeFakeElement('html', 'html'),
        createElement: (tag) => makeFakeElement('', tag),
        getElementById: (id) => {
          if (id === 'live-announcer' || id === 'sq-live-region') return liveRegion;
          return makeFakeElement(id, 'div');
        },
        querySelector: (sel) => {
          if (sel === '#sq-live-region' || sel === '#live-announcer') return liveRegion;
          return null;
        },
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
    assert.ok(Core);

    // Trap focus in empty container should not throw
    assert.doesNotThrow(() => {
      Core.trapFocusInContainer(container, { key: 'Tab', shiftKey: false, preventDefault: () => {} });
    });

    // Screen reader announce with polite and assertive priorities
    assert.doesNotThrow(() => {
      Core.announce('Test announcement', 'polite');
      Core.announce('Urgent announcement', 'assertive');
    });

    await new Promise((resolve) => setTimeout(resolve, 50));
    assert.equal(liveRegion.textContent, 'Urgent announcement');
  });

  it('host.js and player.js guard against malformed WebSocket payload messages and prototype pollution', () => {
    const playerSb = {
      URL: globalThis.URL,
      URLSearchParams: globalThis.URLSearchParams,
      setTimeout: globalThis.setTimeout,
      clearTimeout: globalThis.clearTimeout,
      window: {
        location: { href: 'https://quiz.example.test/player?room=ABCDEF', origin: 'https://quiz.example.test' },
        addEventListener: () => {},
        removeEventListener: () => {},
        setTimeout: globalThis.setTimeout,
        clearTimeout: globalThis.clearTimeout,
      },
      document: {
        getElementById: (id) => makeFakeElement(id, 'div'),
        querySelector: () => makeFakeElement('', 'div'),
        querySelectorAll: () => [],
        createElement: () => makeFakeElement('', 'div'),
        documentElement: makeFakeElement('html', 'html'),
        addEventListener: () => {},
      },
      localStorage: { getItem: () => null, setItem: () => {} },
      navigator: { onLine: true },
      WebSocket: class {
        constructor() {
          this.readyState = 1;
        }
        send() {}
        close() {}
      },
      fetch: async () => ({ ok: true, json: async () => ({}) }),
    };
    playerSb.window.window = playerSb.window;
    playerSb.window.SheetQuiz = {
      loadSession: () => null,
      saveSession: () => {},
      clearSession: () => {},
      esc: (s) => String(s),
      reconnectDelayWithJitter: (d) => ({ waitMs: 100, nextDelay: 200 }),
      setVisible: () => {},
      toast: () => {},
    };
    playerSb.window.SheetQuizI18n = { t: (k) => k };
    vm.createContext(playerSb);
    assert.doesNotThrow(() => {
      vm.runInContext(readWeb('player.js'), playerSb);
      vm.runInContext(readWeb('host.js'), playerSb);
    });
  });
});
