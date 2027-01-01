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
    focusCalls: 0,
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
    contains: (target) => {
      if (target === node) return true;
      return children.some((c) => c === target || (typeof c.contains === 'function' && c.contains(target)));
    },
    querySelector: (sel) => {
      const m = /^\[([a-z0-9-]+)="([^"]*)"\]$/i.exec(sel);
      if (!m) return null;
      const walk = (n) => {
        for (const ch of n.children || []) {
          if (typeof ch.getAttribute === 'function' && ch.getAttribute(m[1]) === m[2]) return ch;
          const found = walk(ch);
          if (found) return found;
        }
        return null;
      };
      return walk(node);
    },
    querySelectorAll: () => [],
    focus: () => {
      node.focusCalls++;
      if (node._onFocus) node._onFocus();
    },
  };
  return node;
}

function makeAnalyticsSandbox({
  href = 'https://quiz.example.test/host',
  hostname = 'quiz.example.test',
  protocol = 'https:',
  pathname = '/host',
  origin = 'https://quiz.example.test',
  initialCookie = '',
  persistCookie = true,
  gaId = 'G-TEST123456',
  gaDomain = 'example.test',
  body = makeNode('body'),
  i18n = null,
} = {}) {
  let cookieJar = initialCookie;
  const writtenCookies = [];
  const docListeners = new Map();
  const winListeners = new Map();
  const appendedScripts = [];
  const historyCalls = [];
  const head = makeNode('head');
  const consentBtn = makeNode('button');
  consentBtn.setAttribute('data-nd-consent', '');

  const doc = {
    readyState: 'complete',
    title: 'SheetQuiz',
    head,
    body,
    activeElement: consentBtn,
    get cookie() {
      return cookieJar;
    },
    set cookie(val) {
      const str = String(val);
      writtenCookies.push(str);
      if (!persistCookie) return;
      const first = str.split(';')[0];
      const eq = first.indexOf('=');
      const name = eq === -1 ? first.trim() : first.slice(0, eq).trim();
      const map = new Map();
      for (const p of (cookieJar ? cookieJar.split(';') : [])) {
        const idx = p.indexOf('=');
        if (idx === -1) continue;
        map.set(p.slice(0, idx).trim(), p.slice(idx + 1).trim());
      }
      if (/Max-Age=0/i.test(str)) {
        map.delete(name);
      } else if (eq !== -1) {
        map.set(name, first.slice(eq + 1).trim());
      }
      cookieJar = [...map.entries()].map(([k, v]) => `${k}=${v}`).join('; ');
    },
    addEventListener: (t, fn) => {
      const list = docListeners.get(t) || [];
      list.push(fn);
      docListeners.set(t, list);
    },
    getElementById: () => null,
    querySelector: (sel) => {
      if (sel === 'meta[name="sq-ga-id"]') return { getAttribute: () => gaId };
      if (sel === 'meta[name="sq-ga-domain"]') return { getAttribute: () => gaDomain };
      if (sel === '[data-nd-consent]') return consentBtn;
      return null;
    },
    createElement: (tag) => {
      const el = makeNode(tag);
      if (tag === 'script') appendedScripts.push(el);
      return el;
    },
  };

  const sandbox = {
    URL,
    window: {
      location: { href, hostname, protocol, pathname, origin, search: '', hash: '' },
      history: {
        replaceState: (...args) => historyCalls.push(args),
      },
      dataLayer: [],
      addEventListener: (t, fn) => {
        const list = winListeners.get(t) || [];
        list.push(fn);
        winListeners.set(t, list);
      },
      SheetQuizI18n: i18n || undefined,
    },
    document: doc,
  };
  sandbox.window.window = sandbox.window;
  vm.createContext(sandbox);
  vm.runInContext(readWeb('analytics.js'), sandbox);
  return { sandbox, doc, body, consentBtn, docListeners, winListeners, appendedScripts, writtenCookies, historyCalls };
}

describe('Round 63 Deep-Audit Hardening', () => {
  it('analytics.js safely handles Symbol/throwing/boolean/empty numeric params in safeTrack', () => {
    const { sandbox } = makeAnalyticsSandbox({ initialCookie: 'nd_consent=granted' });
    const analytics = sandbox.window.SheetQuizAnalytics;
    const before = sandbox.window.dataLayer.length;

    assert.doesNotThrow(() => {
      analytics.track('quiz_completed', {
        player_count: Symbol('bad'),
        question_count: { valueOf() { throw new Error('boom'); } },
        scoring_mode: 'speed',
      });
    });
    const ev1 = sandbox.window.dataLayer[before][2];
    assert.equal(ev1.player_count, undefined);
    assert.equal(ev1.question_count, undefined);
    assert.equal(ev1.scoring_mode, 'speed');

    analytics.track('quiz_completed', { player_count: '', question_count: null });
    const ev2 = sandbox.window.dataLayer[before + 1][2];
    assert.equal(ev2.player_count, undefined, 'empty string must not coerce to 0');
    assert.equal(ev2.question_count, undefined, 'null must not coerce to 0');

    analytics.track('quiz_completed', { player_count: false, question_count: true });
    const ev3 = sandbox.window.dataLayer[before + 2][2];
    assert.equal(ev3.player_count, undefined, 'false must not coerce to 0');
    assert.equal(ev3.question_count, undefined, 'true must not coerce to 1');

    analytics.track('quiz_completed', { player_count: '  42  ', question_count: 10.9 });
    const ev4 = sandbox.window.dataLayer[before + 3][2];
    assert.equal(ev4.player_count, 42);
    assert.equal(ev4.question_count, 10);
  });

  it('analytics.js parses cookies without space after semicolon and filters invalid GA cookie names on purge', () => {
    const { sandbox, body, writtenCookies } = makeAnalyticsSandbox({
      initialCookie: 'foo=1;nd_consent=granted;_ga=GA1.1.123;_ga_TEST123=ok;_ga_bad name=x;_gid=1',
    });
    assert.equal(sandbox.window.SheetQuizAnalytics.getConsent(), 'granted');

    sandbox.window.SheetQuizAnalytics.openConsent();
    const banner = body.children[0];
    const declineBtn = banner.querySelector('[data-nd-action="decline"]');
    assert.ok(declineBtn);
    declineBtn.dispatch('click');

    assert.ok(writtenCookies.some((c) => c.startsWith('_ga=')), 'valid _ga cookie must be purged');
    assert.ok(writtenCookies.some((c) => c.startsWith('_ga_TEST123=')), 'valid _ga_* cookie must be purged');
    assert.ok(writtenCookies.some((c) => c.startsWith('_gid=')), 'valid _gid cookie must be purged');
    assert.equal(
      writtenCookies.some((c) => c.startsWith('_ga_bad name=')),
      false,
      'malformed GA cookie name must not be written back'
    );
  });

  it('analytics.js fails closed when cookie writes are blocked on Accept and skips nd_internal on loopback', () => {
    const blocked = makeAnalyticsSandbox({ initialCookie: '', persistCookie: false });
    blocked.sandbox.window.SheetQuizAnalytics.openConsent();
    const acceptBtn = blocked.body.children[0].querySelector('[data-nd-action="accept"]');
    assert.ok(acceptBtn);
    acceptBtn.dispatch('click');
    assert.equal(blocked.appendedScripts.length, 0, 'must not load gtag when consent cookie failed to persist');
    assert.equal(blocked.sandbox.window['ga-disable-G-TEST123456'], true);

    const loopback = makeAnalyticsSandbox({
      href: 'https://app.localhost/?nd_internal=1',
      hostname: 'app.localhost',
      origin: 'https://app.localhost',
    });
    assert.equal(loopback.writtenCookies.length, 0, 'loopback host without nd_debug must not set cookies');
    assert.equal(loopback.historyCalls.length, 0, 'loopback host without nd_debug must not rewrite history');
  });

  it('analytics.js guards detached Escape focus restore, null body openConsent, throwing i18n, and restores focus on langchange', () => {
    let i18nShouldThrow = true;
    const { sandbox, doc, body, consentBtn, docListeners, winListeners } = makeAnalyticsSandbox({
      initialCookie: 'nd_consent=denied',
      i18n: {
        t: (k) => {
          if (i18nShouldThrow) throw new Error('i18n boom');
          return `FR:${k}`;
        },
      },
    });

    assert.doesNotThrow(() => sandbox.window.SheetQuizAnalytics.openConsent());
    const banner = body.children[0];
    assert.ok(banner);

    // Focus Accept button, then trigger langchange — focus should stay on new Accept button
    const acceptBtn = banner.querySelector('[data-nd-action="accept"]');
    doc.activeElement = acceptBtn;
    i18nShouldThrow = false;
    for (const fn of winListeners.get('sq:langchange') || []) fn({ type: 'sq:langchange' });
    const newAcceptBtn = banner.querySelector('[data-nd-action="accept"]');
    assert.ok(newAcceptBtn && newAcceptBtn !== acceptBtn);
    assert.equal(newAcceptBtn.focusCalls, 1, 'focused consent action button must regain focus after langchange');

    // Escape with defaultPrevented must not close banner
    for (const fn of docListeners.get('keydown') || []) fn({ key: 'Escape', defaultPrevented: true });
    assert.equal(body.children.length, 1);

    // Externally detached banner must not steal focus on Escape
    banner.isConnected = false;
    body.children.length = 0;
    const prevFocus = consentBtn.focusCalls;
    for (const fn of docListeners.get('keydown') || []) fn({ key: 'Escape' });
    assert.equal(consentBtn.focusCalls, prevFocus, 'detached banner must not steal focus on Escape');

    // openConsent when document.body is missing must not throw or leave banner mounted
    doc.body = null;
    assert.doesNotThrow(() => sandbox.window.SheetQuizAnalytics.openConsent());
  });

  it('i18n.js normalizes stored lang, falls back to navigator.languages, handles missing document, and keeps deep nesting balanced', () => {
    const htmlEl = makeNode('p');
    htmlEl.setAttribute('data-i18n', 'privacy_p1');
    htmlEl.setAttribute('data-i18n-html', '');

    const sandbox = {
      window: { dispatchEvent: () => {} },
      document: undefined,
      navigator: { language: '', languages: ['fr-BE', 'en-US'] },
      localStorage: { getItem: () => '  EN  ', setItem: () => {} },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    assert.equal(sandbox.window.SheetQuizI18n.getLang(), 'en', 'trimmed uppercase stored lang must normalize');
    assert.doesNotThrow(() => sandbox.window.SheetQuizI18n.setLang('fr'));
    assert.doesNotThrow(() => sandbox.window.SheetQuizI18n.applyStaticTranslations());

    // navigator.languages fallback when navigator.language is empty
    const sandbox2 = {
      window: { dispatchEvent: () => {} },
      document: {
        documentElement: { lang: 'en' },
        querySelectorAll: () => [],
      },
      navigator: { language: '   ', languages: ['fr-CA', 'en'] },
      localStorage: { getItem: () => { throw new Error('SecurityError'); }, setItem: () => {} },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
    };
    sandbox2.window.window = sandbox2.window;
    vm.createContext(sandbox2);
    vm.runInContext(readWeb('i18n.js'), sandbox2);
    assert.equal(sandbox2.window.SheetQuizI18n.getLang(), 'fr');

    // Deep nesting in renderSafeInlineHTML keeps outer tags balanced
    const testEl = makeNode('div');
    const src = readWeb('i18n.js').replace(
      'window.SheetQuizI18n =',
      'window.__renderSafeInlineHTML = renderSafeInlineHTML; window.SheetQuizI18n ='
    );
    const sandbox3 = {
      window: { dispatchEvent: () => {} },
      document: {
        documentElement: { lang: 'en' },
        querySelectorAll: () => [],
        createElement: (tag) => makeNode(tag),
        createTextNode: (t) => ({ nodeType: 3, textContent: String(t) }),
      },
      navigator: { language: 'en' },
      localStorage: { getItem: () => null, setItem: () => {} },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
    };
    sandbox3.window.window = sandbox3.window;
    vm.createContext(sandbox3);
    vm.runInContext(src, sandbox3);
    const deep = '<strong>'.repeat(5) + 'inner' + '</strong>'.repeat(5) + 'tail';
    sandbox3.window.__renderSafeInlineHTML(testEl, deep);
    assert.equal(testEl.children.length, 2, 'tail text node must sit outside the outer <strong>');
    assert.equal(testEl.children[0].tagName, 'strong');
    assert.equal(testEl.children[1].textContent, 'tail');
  });

  it('sound.js deduplicates in-flight resume(), clamps negative currentTime, stops osc on stop() failure, and handles missing listeners', () => {
    let resumeCalls = 0;
    let resolveResume;
    const oscs = [];
    let throwOnStop = false;
    let throwOnCreateGain = false;

    class FakeCtx {
      constructor() {
        this.state = 'suspended';
        this.currentTime = -2;
        this.destination = {};
      }
      resume() {
        resumeCalls++;
        return new Promise((res) => {
          resolveResume = () => {
            this.state = 'running';
            res();
          };
        });
      }
      close() {
        this.state = 'closed';
        return Promise.resolve();
      }
      createOscillator() {
        const osc = {
          type: '',
          frequency: { setValueAtTime: (v, t) => { osc.freqTime = t; } },
          onended: null,
          stopped: 0,
          disconnected: 0,
          connect() {},
          disconnect() { osc.disconnected++; },
          start(t) { osc.startTime = t; },
          stop(t) {
            osc.stopped++;
            if (throwOnStop && t !== undefined) throw new Error('stop range error');
          },
        };
        oscs.push(osc);
        return osc;
      }
      createGain() {
        if (throwOnCreateGain) {
          throwOnCreateGain = false;
          throw new Error('gain error');
        }
        return {
          gain: {
            setValueAtTime: () => {},
            exponentialRampToValueAtTime: () => {},
          },
          connect() {},
          disconnect() {},
        };
      }
    }

    const sandbox = {
      window: {
        AudioContext: FakeCtx,
        // intentionally omit addEventListener/removeEventListener
      },
      localStorage: { getItem: () => 'on', setItem: () => {} },
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    assert.doesNotThrow(() => vm.runInContext(readWeb('sound.js'), sandbox));

    const audio = sandbox.window.SheetQuizAudio;
    // Burst of 12 tones must trigger only one in-flight resume()
    audio.playPodium();
    assert.equal(resumeCalls, 1, 'in-flight resume() must not be spammed during burst');
    assert.ok(oscs[0].startTime >= 0, 'negative currentTime must clamp to >= 0');
    resolveResume();

    // If createGain() throws, the already-created oscillator is still disconnected
    const beforeGainFail = oscs.length;
    throwOnCreateGain = true;
    assert.doesNotThrow(() => audio.playTick(false));
    assert.equal(oscs[beforeGainFail].disconnected, 1);

    // If scheduled stop(t) throws after start(), stopEntry stops and disconnects the oscillator
    const beforeStopFail = oscs.length;
    throwOnStop = true;
    assert.doesNotThrow(() => audio.playTick(true));
    assert.ok(oscs[beforeStopFail].stopped >= 2, 'fallback osc.stop() must be called when scheduled stop fails');
    assert.equal(oscs[beforeStopFail].disconnected, 1);
    throwOnStop = false;

    assert.doesNotThrow(() => audio.dispose());
  });

  it('theme-init.js applies stored theme even if matchMedia throws, trims season params, and clears stale data-season', () => {
    const root1 = makeNode('html');
    const meta1 = makeNode('meta');
    const sb1 = {
      URLSearchParams,
      window: {
        location: { search: '?season=%20%20&theme=christmas', href: 'https://quiz.example.test/?season=%20%20&theme=christmas' },
        matchMedia: () => { throw new Error('matchMedia broken'); },
      },
      document: {
        documentElement: root1,
        querySelector: (sel) => (sel === 'meta[name="color-scheme"]' ? meta1 : null),
      },
      localStorage: {
        getItem: (k) => (k === 'sheetquiz_theme' ? '  LIGHT ' : null),
      },
    };
    sb1.window.window = sb1.window;
    vm.createContext(sb1);
    vm.runInContext(readWeb('theme-init.js'), sb1);
    assert.equal(root1.getAttribute('data-theme'), 'light');
    assert.equal(meta1.content, 'light');
    assert.equal(root1.getAttribute('data-season'), 'christmas');

    // Stale data-season is cleared when ?season=none
    const root2 = makeNode('html');
    root2.setAttribute('data-season', 'christmas');
    const sb2 = {
      URLSearchParams,
      window: {
        location: { search: '?season=none', href: 'https://quiz.example.test/?season=none' },
        matchMedia: () => null, // null return must not throw
      },
      document: {
        documentElement: root2,
        querySelector: () => { throw new Error('querySelector broken'); },
      },
      localStorage: { getItem: () => null },
    };
    sb2.window.window = sb2.window;
    vm.createContext(sb2);
    vm.runInContext(readWeb('theme-init.js'), sb2);
    assert.equal(root2.getAttribute('data-theme'), 'dark');
    assert.equal(root2.getAttribute('data-season'), null);
  });

  it('index.html avoids empty image src, links merge dialog description, and enforces safe external links/CSP hygiene', () => {
    const html = readWeb('index.html');
    assert.equal(/<img[^>]*\ssrc=""/.test(html), false, 'index.html must not contain empty img src=""');
    assert.ok(
      html.includes('id="merge-player-dialog"') && html.includes('aria-describedby="merge-dialog-desc"'),
      'merge-player-dialog must link aria-describedby="merge-dialog-desc"'
    );
    assert.equal(/<script(?![^>]*\bsrc=)[^>]*>/i.test(html), false, 'zero inline scripts in index.html');
    assert.equal(/\son[a-z]+\s*=/i.test(html), false, 'zero inline event handlers in index.html');
    for (const m of html.matchAll(/<a\b[^>]*target="_blank"[^>]*>/gi)) {
      assert.ok(
        /rel="[^"]*noopener[^"]*noreferrer[^"]*"/i.test(m[0]),
        `target=_blank link missing rel="noopener noreferrer": ${m[0]}`
      );
    }
  });
});
