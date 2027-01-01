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
    className: '',
    tabIndex: 0,
    focusCalls: 0,
    classList: {
      add: (...names) => names.forEach((n) => classes.add(n)),
      remove: (...names) => names.forEach((n) => classes.delete(n)),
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
    dispatch: (type, ev = {}) => {
      for (const fn of [...(listeners.get(type) || [])]) fn(ev);
    },
    contains: (target) => {
      if (target === node) return true;
      return children.some((c) => c === target || (typeof c.contains === 'function' && c.contains(target)));
    },
    querySelector: (sel) => {
      const m = /^\[([a-z0-9-]+)="([^"]*)"\]$/i.exec(sel);
      if (!m) {
        throw new SyntaxError(`Invalid selector: ${sel}`);
      }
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
      if (node._throwOnFocus) throw new Error('focus failed');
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
  gaId = 'G-TEST123456',
  gaDomain = 'example.test',
  readyState = 'complete',
  omitEventListeners = false,
  throwOnI18nGetter = false,
} = {}) {
  let cookieJar = initialCookie;
  const docListeners = new Map();
  const winListeners = new Map();
  const head = makeNode('head');
  const body = makeNode('body');
  const consentBtn = makeNode('button');
  consentBtn.setAttribute('data-nd-consent', '');

  const doc = {
    readyState,
    title: 'SheetQuiz',
    head,
    body,
    activeElement: consentBtn,
    get cookie() {
      return cookieJar;
    },
    set cookie(val) {
      const str = String(val);
      const first = str.split(';')[0];
      const eq = first.indexOf('=');
      const name = eq === -1 ? first.trim() : first.slice(0, eq).trim();
      const map = new Map();
      for (const p of (cookieJar ? cookieJar.split(';') : [])) {
        const idx = p.indexOf('=');
        if (idx === -1) continue;
        map.set(p.slice(0, idx).trim(), p.slice(idx + 1).trim());
      }
      if (/Max-Age=0/i.test(str)) map.delete(name);
      else if (eq !== -1) map.set(name, first.slice(eq + 1).trim());
      cookieJar = [...map.entries()].map(([k, v]) => `${k}=${v}`).join('; ');
    },
    getElementById: () => null,
    querySelector: (sel) => {
      if (sel === 'meta[name="sq-ga-id"]') return { getAttribute: () => gaId };
      if (sel === 'meta[name="sq-ga-domain"]') return { getAttribute: () => gaDomain };
      if (sel === '[data-nd-consent]') return consentBtn;
      return null;
    },
    createElement: (tag) => makeNode(tag),
  };

  if (!omitEventListeners) {
    doc.addEventListener = (t, fn) => {
      const list = docListeners.get(t) || [];
      list.push(fn);
      docListeners.set(t, list);
    };
  }

  const win = {
    location: { href, hostname, protocol, pathname, origin, search: '', hash: '' },
    history: { replaceState: () => {} },
    dataLayer: [],
  };
  if (!omitEventListeners) {
    win.addEventListener = (t, fn) => {
      const list = winListeners.get(t) || [];
      list.push(fn);
      winListeners.set(t, list);
    };
  }
  if (throwOnI18nGetter) {
    Object.defineProperty(win, 'SheetQuizI18n', {
      get() {
        throw new Error('i18n getter boom');
      },
    });
  }
  win.window = win;

  const sandbox = { URL, window: win, document: doc };
  vm.createContext(sandbox);
  vm.runInContext(readWeb('analytics.js'), sandbox);
  return { sandbox, doc, body, consentBtn, docListeners, winListeners };
}

function parseHex(h) {
  let clean = h.replace('#', '');
  if (clean.length === 3) clean = clean.split('').map((c) => c + c).join('');
  return [
    parseInt(clean.slice(0, 2), 16),
    parseInt(clean.slice(2, 4), 16),
    parseInt(clean.slice(4, 6), 16),
  ];
}

function lum([r, g, b]) {
  const f = (c) => {
    const n = c / 255;
    return n <= 0.03928 ? n / 12.92 : ((n + 0.055) / 1.055) ** 2.4;
  };
  return 0.2126 * f(r) + 0.7152 * f(g) + 0.0722 * f(b);
}

function contrast(a, b) {
  const la = lum(parseHex(a));
  const lb = lum(parseHex(b));
  return (Math.max(la, lb) + 0.05) / (Math.min(la, lb) + 0.05);
}

function blend(fgStr, bgHex) {
  if (fgStr.startsWith('#')) return fgStr;
  const m = fgStr.match(/rgba?\((\d+),\s*(\d+),\s*(\d+)(?:,\s*([0-9.]+))?\)/);
  assert.ok(m, `unrecognized color: ${fgStr}`);
  const r = Number(m[1]);
  const g = Number(m[2]);
  const b = Number(m[3]);
  const a = m[4] === undefined ? 1 : Number(m[4]);
  const [br, bg, bb] = parseHex(bgHex);
  return (
    '#' +
    [
      Math.round(r * a + br * (1 - a)),
      Math.round(g * a + bg * (1 - a)),
      Math.round(b * a + bb * (1 - a)),
    ]
      .map((x) => x.toString(16).padStart(2, '0'))
      .join('')
  );
}

function extractVars(css, selRe) {
  const blockRe = new RegExp(`${selRe.source}\\s*\\{([^}]+)\\}`);
  const m = css.match(blockRe);
  assert.ok(m, `missing CSS block for ${selRe}`);
  const vars = {};
  for (const vmMatch of m[1].matchAll(/(--[a-z0-9-]+)\s*:\s*([^;]+);/gi)) {
    vars[vmMatch[1]] = vmMatch[2].trim();
  }
  return vars;
}

describe('Round 72 Deep Web Audit Hardening', () => {
  it('i18n.js skips blank navigator.languages entries, respects first valid non-FR, guards CustomEvent and throwing vars', () => {
    const runI18n = (overrides = {}) => {
      const sb = {
        window: { dispatchEvent: () => {} },
        document: { documentElement: { lang: 'en' }, querySelectorAll: () => [] },
        navigator: { language: '', languages: ['', '  ', 'fr-FR'] },
        localStorage: { getItem: () => null, setItem: () => {} },
        CustomEvent: undefined,
        ...overrides,
      };
      sb.window.window = sb.window;
      vm.createContext(sb);
      vm.runInContext(readWeb('i18n.js'), sb);
      return sb.window.SheetQuizI18n;
    };

    const frI18n = runI18n();
    assert.equal(frI18n.getLang(), 'fr');

    const enI18n = runI18n({
      navigator: { language: '', languages: ['  ', 'de-DE', 'fr-FR'] },
    });
    assert.equal(enI18n.getLang(), 'en');

    // Missing CustomEvent must not throw on setLang
    assert.doesNotThrow(() => frI18n.setLang('en'));
    assert.equal(frI18n.getLang(), 'en');

    // Throwing CustomEvent constructor must not throw on setLang
    const throwingEventI18n = runI18n({
      CustomEvent: class {
        constructor() {
          throw new Error('CustomEvent blocked');
        }
      },
    });
    assert.doesNotThrow(() => throwingEventI18n.setLang('en'));
    assert.equal(throwingEventI18n.getLang(), 'en');

    // Throwing getter inside interpolation vars must preserve placeholder instead of crashing
    const badVars = { scoring: 'speed' };
    Object.defineProperty(badVars, 'code', {
      enumerable: true,
      get() {
        throw new Error('getter boom');
      },
    });
    assert.equal(enI18n.t('host_pill', badVars), 'HOST · Room {code}');
  });

  it('analytics.js guards loopback IPv4-mapped IPv6, throwing param/i18n getters, invalid langchange action, throwing focus, missing listeners, and init aria sync', () => {
    // IPv4-mapped IPv6 loopback must stay disabled (no-op stub)
    const mapped = makeAnalyticsSandbox({
      href: 'https://[::ffff:127.0.0.1]/host',
      hostname: '[::ffff:127.0.0.1]',
      origin: 'https://[::ffff:127.0.0.1]',
      initialCookie: 'nd_consent=granted',
    });
    assert.equal(mapped.sandbox.window.SheetQuizAnalytics.getConsent(), 'denied');
    assert.equal(mapped.sandbox.window.dataLayer.length, 0);

    // Missing event listeners must not throw
    assert.doesNotThrow(() =>
      makeAnalyticsSandbox({
        omitEventListeners: true,
        initialCookie: 'nd_consent=denied',
      })
    );

    // Throwing window.SheetQuizI18n getter and throwing rawParams getter must not crash
    const main = makeAnalyticsSandbox({
      initialCookie: 'nd_consent=granted',
      throwOnI18nGetter: true,
    });
    const badParams = { via: 'web' };
    Object.defineProperty(badParams, 'scoring_mode', {
      enumerable: true,
      get() {
        throw new Error('param boom');
      },
    });
    const beforeLen = main.sandbox.window.dataLayer.length;
    assert.doesNotThrow(() => main.sandbox.window.SheetQuizAnalytics.track('quiz_room_created', badParams));
    const emitted = main.sandbox.window.dataLayer[beforeLen][2];
    assert.equal(emitted.via, 'web');
    assert.equal(emitted.scoring_mode, undefined);

    // Adversarial data-nd-action must not cause querySelector SyntaxError on langchange
    assert.doesNotThrow(() => main.sandbox.window.SheetQuizAnalytics.openConsent());
    const banner = main.body.children[0];
    const acceptBtn = banner.querySelector('[data-nd-action="accept"]');
    acceptBtn.setAttribute('data-nd-action', 'bad"]');
    main.doc.activeElement = acceptBtn;
    assert.doesNotThrow(() => {
      for (const fn of main.winListeners.get('sq:langchange') || []) fn({ type: 'sq:langchange' });
    });

    // Null events must not throw; throwing trigger.focus() must not throw on Escape
    for (const fn of main.docListeners.get('click') || []) {
      assert.doesNotThrow(() => fn(null));
    }
    main.consentBtn._throwOnFocus = true;
    main.sandbox.window.SheetQuizAnalytics.openConsent();
    for (const fn of main.docListeners.get('keydown') || []) {
      assert.doesNotThrow(() => fn(null));
      assert.doesNotThrow(() => fn({ key: 'Escape' }));
    }

    // If openConsent() runs before DOMContentLoaded, initConsent preserves aria-expanded="true"
    const early = makeAnalyticsSandbox({
      readyState: 'loading',
      initialCookie: 'nd_consent=denied',
    });
    early.sandbox.window.SheetQuizAnalytics.openConsent();
    assert.equal(early.consentBtn.getAttribute('aria-expanded'), 'true');
    for (const fn of early.docListeners.get('DOMContentLoaded') || []) fn();
    assert.equal(early.consentBtn.getAttribute('aria-expanded'), 'true');
  });

  it('sound.js guards non-function resume property and then-only close() rejection', () => {
    let rejectedHandled = false;
    class WeirdCtx {
      constructor() {
        this.state = 'suspended';
        this.currentTime = 0;
        this.destination = {};
        this.resume = true; // truthy non-function
      }
      createOscillator() {
        return {
          type: '',
          frequency: { setValueAtTime: () => {} },
          onended: null,
          connect() {},
          disconnect() {},
          start() {},
          stop() {},
        };
      }
      createGain() {
        return {
          gain: { setValueAtTime: () => {}, exponentialRampToValueAtTime: () => {} },
          connect() {},
          disconnect() {},
        };
      }
      close() {
        return {
          then(_onOk, onErr) {
            rejectedHandled = true;
            if (typeof onErr === 'function') onErr(new Error('close failed'));
          },
        };
      }
    }

    const sb = {
      window: { AudioContext: WeirdCtx },
      localStorage: { getItem: () => 'on', setItem: () => {} },
    };
    sb.window.window = sb.window;
    vm.createContext(sb);
    vm.runInContext(readWeb('sound.js'), sb);

    assert.doesNotThrow(() => sb.window.SheetQuizAudio.playTap());
    assert.doesNotThrow(() => sb.window.SheetQuizAudio.dispose());
    assert.equal(rejectedHandled, true, 'then-only close() rejection handler must be attached');
  });

  it('theme-init.js falls back to savedSeason and clears stale data-season if URLSearchParams fails', () => {
    const root1 = makeNode('html');
    const sb1 = {
      URLSearchParams: class {
        constructor() {
          throw new Error('URLSearchParams unavailable');
        }
      },
      window: { location: { search: '?season=none' } },
      document: { documentElement: root1, querySelector: () => null },
      localStorage: { getItem: (k) => (k === 'sheetquiz_season' ? 'christmas' : null) },
    };
    sb1.window.window = sb1.window;
    vm.createContext(sb1);
    vm.runInContext(readWeb('theme-init.js'), sb1);
    assert.equal(root1.getAttribute('data-season'), 'christmas');

    const root2 = makeNode('html');
    root2.setAttribute('data-season', 'christmas');
    const sb2 = {
      URLSearchParams: class {
        constructor() {
          throw new Error('URLSearchParams unavailable');
        }
      },
      window: { location: { search: '?season=christmas' } },
      document: { documentElement: root2, querySelector: () => null },
      localStorage: { getItem: (k) => (k === 'sheetquiz_season' ? 'none' : null) },
    };
    sb2.window.window = sb2.window;
    vm.createContext(sb2);
    vm.runInContext(readWeb('theme-init.js'), sb2);
    assert.equal(root2.getAttribute('data-season'), null);
  });

  it('index.html fallback strings stay synced with i18n.js EN dictionary', () => {
    const html = readWeb('index.html');
    const i18nSrc = readWeb('i18n.js');
    const sb = {
      window: {},
      document: { documentElement: {} },
      navigator: {},
      localStorage: { getItem: () => null },
    };
    vm.runInNewContext(i18nSrc.replace('window.SheetQuizI18n =', 'window.__DICT = DICT; window.SheetQuizI18n ='), sb);
    const en = sb.window.__DICT.en;

    const guideMatch = html.match(/<p[^>]*data-i18n="guide_note"[^>]*>([\s\S]*?)<\/p>/i);
    assert.ok(guideMatch);
    assert.equal(guideMatch[1].trim(), en.guide_note);

    const phMatch = html.match(/id="join-name-input"[^>]*placeholder="([^"]+)"/i);
    assert.ok(phMatch);
    assert.equal(phMatch[1], en.nickname_placeholder);

    const advMatch = html.match(/data-i18n="shortcut_advance">([^<]+)</i);
    assert.ok(advMatch);
    assert.equal(advMatch[1].trim(), en.shortcut_advance);
  });

  it('styles.css disables .open drawer/backdrop transitions under reduced motion, locks lightbox overscroll, and meets WCAG AA badge contrast in all 4 themes', () => {
    const css = readWeb('styles.css');
    const stripped = css.replace(/\/\*[\s\S]*?\*\//g, '');

    const reduceMatch = stripped.match(/@media\s*\(prefers-reduced-motion:\s*reduce\)\s*\{([\s\S]*?)\n\}/);
    assert.ok(reduceMatch);
    assert.ok(reduceMatch[1].includes('.host-nav-backdrop.open'));
    assert.ok(reduceMatch[1].includes('.host-nav-drawer.open'));

    assert.match(stripped, /\.image-lightbox\s*\{[^}]*overflow-y:\s*auto;/s);
    assert.match(stripped, /\.image-lightbox:modal\s*\{[^}]*overscroll-behavior:\s*contain;/s);
    assert.match(stripped, /\.image-lightbox::backdrop\s*\{[^}]*overscroll-behavior:\s*contain;/s);

    assert.match(stripped, /\.nav-reopen-btn:hover\s*\{[^}]*color:\s*var\(--gold-fg\);/s);

    const dark = extractVars(css, /:root,\s*\[data-theme="dark"\]/);
    const light = extractVars(css, /\[data-theme="light"\]/);
    const themes = {
      dark,
      light,
      xmasDark: { ...dark, ...extractVars(css, /\[data-theme="dark"\]\[data-season="christmas"\]/) },
      xmasLight: { ...dark, ...light, ...extractVars(css, /\[data-theme="light"\]\[data-season="christmas"\]/) },
    };

    const downBgMatch = stripped.match(/\.rank-delta\.is-down\s*\{[^}]*background:\s*([^;]+);/s);
    assert.ok(downBgMatch);
    const navBgMatch = stripped.match(/\.nav-q-status\s*\{[^}]*background:\s*([^;]+);/s);
    assert.ok(navBgMatch);

    for (const [name, t] of Object.entries(themes)) {
      const playerBadge = contrast(t['--badge-player-fg'], blend(t['--badge-player-bg'], t['--surface-2']));
      assert.ok(playerBadge >= 4.5, `${name} badge-player contrast ${playerBadge.toFixed(2)} < 4.5`);

      const downRatio = contrast(t['--danger-fg'], blend(downBgMatch[1].trim(), t['--surface-2']));
      assert.ok(downRatio >= 4.5, `${name} rank-delta.is-down contrast ${downRatio.toFixed(2)} < 4.5`);

      const navRatio = contrast(t['--muted'], blend(navBgMatch[1].trim(), t['--surface-2']));
      assert.ok(navRatio >= 4.5, `${name} nav-q-status contrast ${navRatio.toFixed(2)} < 4.5`);

      const reopenRatio = contrast(t['--gold-fg'], t['--surface']);
      assert.ok(reopenRatio >= 4.5, `${name} nav-reopen-btn:hover contrast ${reopenRatio.toFixed(2)} < 4.5`);
    }
  });
});
