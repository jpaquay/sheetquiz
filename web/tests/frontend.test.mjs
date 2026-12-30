import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

describe('SheetQuiz Frontend Contract Tests (QB-W3A)', () => {
  it('i18n.js has EN/FR key parity and updated voice/answer keys', () => {
    const src = readWeb('i18n.js');
    const enMatch = src.match(/en:\s*\{([\s\S]*?)\n\s*\},\s*\n\s*fr:/);
    const frMatch = src.match(/fr:\s*\{([\s\S]*?)\n\s*\},?\s*\n\s*\}/);
    assert.ok(enMatch && frMatch, 'Expected both en and fr dictionaries in i18n.js');
    const extractKeys = (block) => [...block.matchAll(/^\s*([a-z0-9_]+):/gm)].map((m) => m[1]);
    const enKeys = new Set(extractKeys(enMatch[1]));
    const frKeys = new Set(extractKeys(frMatch[1]));
    const missingInFr = [...enKeys].filter((k) => !frKeys.has(k));
    const missingInEn = [...frKeys].filter((k) => !enKeys.has(k));
    assert.deepEqual(missingInFr, [], `Missing in fr: ${missingInFr.join(', ')}`);
    assert.deepEqual(missingInEn, [], `Missing in en: ${missingInEn.join(', ')}`);
    assert.equal(enKeys.has('tap_shape'), false, 'tap_shape should be removed');
    assert.equal(enKeys.has('answer_rejected'), true, 'answer_rejected must exist');
    assert.equal(enKeys.has('voice_select_aria'), true, 'voice_select_aria must exist');
  });

  it('index.html has zero inline executable scripts, lean 4-item OSS footer, skip-link, and h2 dialog title', () => {
    const html = readWeb('index.html');
    const inlineScripts = [...html.matchAll(/<script(?![^>]*\bsrc=)[^>]*>([\s\S]*?)<\/script>/gi)]
      .filter((m) => m[1].trim().length > 0);
    assert.equal(inlineScripts.length, 0, 'index.html must not contain inline scripts (strict CSP)');
    assert.ok(html.includes('href="#main-content" class="skip-link"'), 'Skip-to-content link must be present');
    assert.ok(html.includes('https://github.com/jpaquay/sheetquiz'), 'GitHub link must be present');
    assert.ok(html.includes('https://web3.netdev.be/'), 'Made with ❤️ by web3.netdev.be link must be present');
    assert.ok(html.includes('id="privacy-open-btn"'), 'Privacy button must be present');
    assert.ok(html.includes('data-nd-consent'), 'Cookies consent button must be present and visible');
    assert.equal(html.includes('CC BY-NC-SA 4.0'), false, 'Footer must strictly contain the lean 4-item OSS links');
    assert.ok(html.includes('GAESA'), 'Privacy dialog must note essential GAESA cookie');
    assert.ok(html.includes('<h2 id="privacy-dialog-title"'), 'Privacy dialog title must be h2');
    assert.ok(html.includes('id="live-announcer"'), 'Compact live-announcer region must be present');
    assert.ok(!html.includes('<section id="view-host" class="view hidden" aria-live="polite"'), 'Host view must not spam aria-live');
  });

  it('analytics.js defaults consent to denied (explicit opt-in) and uses subpath-safe host detection', () => {
    const src = readWeb('analytics.js');
    assert.ok(src.includes("setCookie(CONSENT_COOKIE, 'denied', CONSENT_DAYS)"), 'Consent must default to denied');
    assert.ok(!src.includes("setCookie(CONSENT_COOKIE, 'granted', CONSENT_DAYS);\n    }\n    bootGtag()"), 'Must not auto-grant consent');
    assert.ok(src.includes("/(?:^|\\/)host\\/?$/.test(p)"), 'resolvePageContext must be subpath-safe');
    assert.ok(src.includes('site_host: host'), 'analytics.js must attach site_host: host');
    assert.ok(src.includes('content_group: host'), 'analytics.js must attach content_group: host');
    assert.ok(src.includes("gtag('set', buildBaseParams())"), 'analytics.js must call gtag set with base params');
    assert.ok(src.includes('cfg.send_page_view = false'), 'analytics.js must disable auto page_view');
  });

  it('sound.js resumes iOS interrupted AudioContext', () => {
    const src = readWeb('sound.js');
    assert.ok(src.includes("ctx.state === 'interrupted'"), 'sound.js must handle iOS interrupted state');
  });

  it('host.js and player.js handle CONNECTING state and fatal close codes', () => {
    for (const file of ['host.js', 'player.js']) {
      const src = readWeb(file);
      assert.ok(src.includes('WebSocket.CONNECTING'), `${file} must guard WebSocket.CONNECTING on reconnect`);
      assert.ok(src.includes('ev.code === 4001') && src.includes('ev.code === 4004'), `${file} must stop reconnect on fatal close codes`);
    }
    const player = readWeb('player.js');
    assert.ok(player.includes('msg.accepted === false'), 'player.js must handle ANSWER_ACK{accepted: false}');
    assert.ok(player.includes('savedDraft'), 'player.js must preserve draft input across sq:langchange');
    const host = readWeb('host.js');
    assert.ok(host.includes("/(?:^|\\/)host\\/?$/.test(window.location.pathname)"), 'isHostRoute must be subpath-safe');
  });

  it('voice.js throttles emitState on PCM frames and sets turnStartTimer', () => {
    const src = readWeb('voice.js');
    assert.ok(src.includes('emitStateThrottled()'), 'voice.js must throttle emitState on binary PCM chunks');
    assert.ok(src.includes('armTurnStartTimer()'), 'voice.js must arm a turn-start timeout');
  });

  it('all web/*.js files parse cleanly in vm.Script', () => {
    for (const name of fs.readdirSync(webDir).filter((f) => f.endsWith('.js'))) {
      new vm.Script(readWeb(name), { filename: name });
    }
  });

  it('strict CSP hygiene: zero inline event handlers, zero inline style attributes, and OAuth picker token stays in memory', () => {
    const html = readWeb('index.html');
    assert.equal(/\son[a-z]+\s*=/i.test(html), false, 'index.html must not contain on*= inline handlers');
    assert.equal(/\sstyle\s*=/i.test(html), false, 'index.html must not contain inline style= attributes');

    for (const name of fs.readdirSync(webDir).filter((f) => f.endsWith('.js'))) {
      const src = readWeb(name);
      assert.equal(/<[a-z][^>]*\sstyle\s*=/i.test(src), false, `${name} must not emit inline style= HTML attributes`);
      assert.equal(/<[a-z][^>]*\son[a-z]+\s*=/i.test(src), false, `${name} must not emit inline on*= HTML attributes`);
      assert.equal(/(?:local|session)Storage\.setItem\([^)]*(?:pickerToken|google_access_token|accessToken)/i.test(src), false, `${name} must never persist OAuth tokens to Web Storage`);
    }
  });

  it('index.html includes image-lightbox, shortcuts-dialog, and toast-region', () => {
    const html = readWeb('index.html');
    assert.ok(html.includes('<dialog id="image-lightbox"'), 'image-lightbox dialog must exist');
    assert.ok(html.includes('<dialog id="shortcuts-dialog"'), 'shortcuts-dialog must exist');
    assert.ok(html.includes('id="toast-region"'), 'toast-region must exist');
  });

  it('core.js exports toast, announce, copyText, openImageLightbox, reconnectDelayWithJitter, trapFocusInContainer, preloadImage', () => {
    const src = readWeb('core.js');
    for (const fn of ['toast', 'announce', 'copyText', 'openImageLightbox', 'openShortcutsDialog', 'reconnectDelayWithJitter', 'trapFocusInContainer', 'preloadImage']) {
      assert.ok(src.includes(`${fn},`) || src.includes(`${fn}:`), `core.js must export ${fn}`);
    }
  });

  it('host.js and player.js implement non-destructive updates, paused timer, KICKED, lightbox, and host controls', () => {
    const host = readWeb('host.js');
    assert.ok(host.includes('renderLobbyRoster('), 'host.js must update LOBBY_UPDATE roster in-place');
    assert.ok(host.includes('patchActiveHostDOM('), 'host.js must patch active-question STATE_SYNC in-place');
    assert.ok(host.includes('reconnectDelayWithJitter('), 'host.js must use jittered WS reconnect backoff');
    assert.ok(host.includes("addEventListener('pageshow'"), 'host.js must handle pageshow bfcache restore');
    assert.ok(host.includes("t('voice_select_aria')"), 'host.js must use localized voice_select_aria');
    assert.ok(host.includes('HOST_PAUSE') && host.includes('HOST_EXTEND_TIMER') && host.includes('HOST_LOCK') && host.includes('HOST_KICK') && host.includes('HOST_OVERRIDE_ANSWER'), 'host.js must wire host moderation & timer controls');
    assert.ok(host.includes('HOST_START_TIMER') && host.includes('HOST_CONFIG') && host.includes('HOST_MERGE_PLAYER'), 'host.js must wire wait-for-read, room config, and player merge');
    assert.ok(host.includes('sq:voicefinished') && host.includes('practice_count'), 'host.js must trigger timer on sq:voicefinished and support practice_count');
    assert.ok(host.includes('export.csv'), 'host.js must wire CSV export');
    assert.ok(host.includes('trapFocusInContainer('), 'host.js must trap focus inside undocked drawer');
    assert.ok(host.includes('class="nav-q-main"'), 'host.js must split nav-q-item into sibling buttons (no nested interactive elements)');

    const player = readWeb('player.js');
    assert.ok(player.includes("msg.type === 'KICKED'"), 'player.js must handle KICKED');
    assert.ok(player.includes('patchActivePlayerDOM('), 'player.js must patch active-question STATE_SYNC without wiping open-text input');
    assert.ok(player.includes('syncPlayerConnUI('), 'player.js must update WS status without destroying active input');
    assert.ok(player.includes('reconnectDelayWithJitter('), 'player.js must use jittered WS reconnect backoff');
    assert.ok(player.includes('s.paused'), 'player.js must handle paused timers');
    assert.ok(player.includes('s.reading') && player.includes('/session') && player.includes('beforeunload'), 'player.js must handle reading phase, session resume, and beforeunload guard');
    assert.ok(player.includes('wireQuestionImage('), 'player.js must wire question image fallback and lightbox on tap');
    assert.ok(player.includes('rankDeltaBadgeHTML('), 'player.js must display rank_delta');
    assert.ok(player.includes('q.explanation'), 'player.js must display q.explanation on reveal');
    assert.ok(player.includes('loading="eager"'), 'player.js must eagerly load active question images');
  });

  it('voice.js limits gesture unlock to host mode, caps suspended PCM queue, and clears turnStartTimer', () => {
    const src = readWeb('voice.js');
    assert.ok(src.includes('if (!roomCode || !hostToken) return;'), 'voice.js must only unlock AudioContext for host sessions');
    assert.ok(src.includes("ctx.state !== 'running'") && src.includes('activeSources.size >= 12'), 'voice.js must cap suspended PCM queue');
    assert.ok(src.includes('src.onended = null'), 'voice.js must clear onended before stopping flushed sources');
    assert.ok(src.includes('sq:voicefinished') && src.includes('read_options'), 'voice.js must emit sq:voicefinished and pass read_options');
  });

  it('runtime helpers: i18n.t, core.esc, core.safeImageUrl, and core.reconnectDelayWithJitter behave accurately', () => {
    const noop = () => {};
    const makeEl = () => ({
      classList: { toggle: noop, add: noop, remove: noop, contains: () => false },
      setAttribute: noop,
      getAttribute: () => '',
      addEventListener: noop,
      removeAttribute: noop,
      querySelectorAll: () => [],
      textContent: '',
      innerHTML: '',
    });
    const sandbox = {
      window: {
        location: { href: 'https://quiz.netdev.be/host', search: '' },
        addEventListener: noop,
        dispatchEvent: noop,
        matchMedia: () => ({ matches: false, addEventListener: noop }),
      },
      document: {
        documentElement: { lang: 'en', setAttribute: noop, getAttribute: () => 'dark', removeAttribute: noop },
        getElementById: () => makeEl(),
        querySelector: () => makeEl(),
        querySelectorAll: () => [],
        createElement: () => makeEl(),
      },
      navigator: { language: 'en-US' },
      localStorage: { getItem: () => null, setItem: noop, removeItem: noop },
      sessionStorage: { getItem: () => null, setItem: noop, removeItem: noop },
      HTMLDialogElement: { prototype: { closedBy: '' } },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      URL,
      Image: class {},
      setTimeout,
      clearTimeout,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    const { SheetQuiz: SQ, SheetQuizI18n: i18n } = sandbox.window;
    assert.equal(SQ.esc('<script>"&\'</script>'), '&lt;script&gt;&quot;&amp;&#39;&lt;/script&gt;');
    assert.equal(SQ.safeImageUrl('https://example.com/a.png'), 'https://example.com/a.png');
    assert.equal(SQ.safeImageUrl('http://example.com/a.png'), '');
    assert.equal(SQ.safeImageUrl('javascript:alert(1)'), '');
    assert.equal(SQ.safeImageUrl('data:image/png;base64,AAA'), '');

    // Q5 Drive / GCS / Dropbox / =IMAGE(...) normalization & fallback
    assert.equal(
      SQ.safeImageUrl('https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQrStUvWxYz123/view?usp=sharing'),
      'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz123&sz=w1600'
    );
    assert.equal(
      SQ.safeImageUrl('https://drive.google.com/file/u/1/d/1AbCdEfGhIjKlMnOpQrStUvWxYz123/view?resourcekey=0-abc'),
      'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz123&sz=w1600&resourcekey=0-abc'
    );
    assert.equal(
      SQ.safeImageUrl('https://drive.usercontent.google.com/download?id=1AbCdEfGhIjKlMnOpQrStUvWxYz123&export=view'),
      'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz123&sz=w1600'
    );
    assert.equal(
      SQ.safeImageUrl('=IMAGE("https://drive.google.com/open?id=1AbCdEfGhIjKlMnOpQrStUvWxYz123")'),
      'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz123&sz=w1600'
    );
    assert.equal(
      SQ.safeImageUrl('gs://my-bucket/folder/pic.png'),
      'https://storage.googleapis.com/my-bucket/folder/pic.png'
    );
    assert.equal(
      SQ.safeImageUrl('https://storage.cloud.google.com/my-bucket/pic.png?authuser=1'),
      'https://storage.googleapis.com/my-bucket/pic.png'
    );
    const signedGcs = 'https://storage.googleapis.com/my-bucket/pic.png?X-Goog-Algorithm=GOOG4-RSA-SHA256&X-Goog-Signature=deadbeef';
    assert.equal(SQ.safeImageUrl(signedGcs), signedGcs);
    assert.equal(
      SQ.safeImageUrl('https://www.dropbox.com/s/abcdef12345/photo.jpg?dl=0'),
      'https://www.dropbox.com/s/abcdef12345/photo.jpg?raw=1'
    );
    assert.equal(
      SQ.imageFallbackUrl('https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz123&sz=w1600&resourcekey=0-abc'),
      'https://lh3.googleusercontent.com/d/1AbCdEfGhIjKlMnOpQrStUvWxYz123=w1600?resourcekey=0-abc'
    );
    assert.equal(
      SQ.imageFallbackUrl('https://lh3.googleusercontent.com/d/1AbCdEfGhIjKlMnOpQrStUvWxYz123=w1600'),
      'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz123&sz=w1600'
    );

    const html = readWeb('index.html');
    assert.ok(html.includes('referrerpolicy="no-referrer"'), 'lightbox img must use referrerpolicy="no-referrer"');
    assert.ok(readWeb('host.js').includes('referrerpolicy="no-referrer"') && readWeb('host.js').includes('wireQuestionImage('));
    assert.ok(readWeb('player.js').includes('referrerpolicy="no-referrer"') && readWeb('player.js').includes('wireQuestionImage('));

    const d = SQ.reconnectDelayWithJitter(1000, 10000);
    assert.ok(d.waitMs >= 750 && d.waitMs <= 1250, `Expected jittered waitMs in [750, 1250], got ${d.waitMs}`);
    assert.equal(d.nextDelay, 2000);

    // Holiday season extends Dec 1 through Jan 15
    assert.equal(SQ.isHolidaySeason(new Date(2026, 11, 1)), true);
    assert.equal(SQ.isHolidaySeason(new Date(2026, 11, 25)), true);
    assert.equal(SQ.isHolidaySeason(new Date(2027, 0, 1)), true);
    assert.equal(SQ.isHolidaySeason(new Date(2027, 0, 15)), true);
    assert.equal(SQ.isHolidaySeason(new Date(2026, 10, 30)), false);
    assert.equal(SQ.isHolidaySeason(new Date(2027, 0, 16)), false);
    assert.equal(SQ.isHolidaySeason(new Date(2026, 6, 1)), false);

    i18n.setLang('fr');
    assert.equal(i18n.t('rank_up', { n: 3 }), '▲ +3');
    i18n.setLang('en');
    assert.equal(i18n.t('kicked_title'), 'Removed from Room');
  });

  it('hidden-but-focusable regression check: closed drawers and hidden containers cannot be focused via Tab', () => {
    const html = readWeb('index.html');
    const hostJs = readWeb('host.js');
    const playerJs = readWeb('player.js');
    const coreJs = readWeb('core.js');
    const css = readWeb('styles.css');

    assert.match(
      html,
      /<div\b[^>]*id="host-nav-root"[^>]*class="[^"]*\bhidden\b[^"]*"[^>]*\binert\b/,
      'index.html #host-nav-root must carry inert while hidden'
    );
    assert.match(
      html,
      /<div\b[^>]*id="drive-picker-row"[^>]*class="[^"]*\bhidden\b[^"]*"[^>]*\bhidden\b[^>]*\binert\b/,
      'index.html #drive-picker-row must carry hidden and inert until picker is configured'
    );
    assert.match(
      html,
      /<button\b[^>]*id="drive-picker-btn"[^>]*\bdisabled\b/,
      'index.html #drive-picker-btn must start disabled while hidden'
    );
    assert.match(
      hostJs,
      /SQ\.setVisible\(drivePickerRow,\s*show\)/,
      'host.js syncDrivePickerUI() must toggle hidden & inert on #drive-picker-row'
    );
    assert.match(
      hostJs,
      /<aside\b[^>]*id="host-nav-drawer"[^>]*\baria-hidden="true"[^>]*\binert\b/,
      'host.js must render #host-nav-drawer with aria-hidden="true" and inert when closed'
    );
    assert.match(
      hostJs,
      /drawer\.inert\s*=\s*!navOpen/,
      'host.js setNavOpen() must sync drawer.inert = !navOpen'
    );
    assert.match(
      hostJs,
      /navRoot\.inert\s*=\s*true/,
      'host.js renderNavDrawer() must set navRoot.inert = true when hiding navRoot'
    );
    assert.match(
      css,
      /\.hidden\s*\{[^}]*display:\s*none\s*!important;/s,
      'styles.css .hidden must use display: none !important'
    );
    assert.match(
      css,
      /\.host-nav-drawer\s*\{[^}]*visibility:\s*hidden;/s,
      'styles.css .host-nav-drawer must set visibility: hidden when closed'
    );
    assert.match(
      css,
      /\.host-nav-drawer\.open\s*\{[^}]*visibility:\s*visible;/s,
      'styles.css .host-nav-drawer.open must restore visibility: visible'
    );
    assert.match(
      css,
      /\.host-nav-backdrop\s*\{[^}]*visibility:\s*hidden;/s,
      'styles.css .host-nav-backdrop must set visibility: hidden when closed'
    );

    // Ensure no aria-hidden="true" block in HTML/JS templates contains interactive elements without inert/hidden.
    const interactiveTagRe = /<(?:a\b[^>]*href=|button\b|input\b|select\b|textarea\b)/i;
    for (const [fname, src] of [
      ['index.html', html],
      ['host.js', hostJs],
      ['player.js', playerJs],
      ['core.js', coreJs],
    ]) {
      const ariaHiddenOpeners = [...src.matchAll(/<([a-z0-9-]+)\b([^>]*\baria-hidden="true"[^>]*)>/gi)];
      for (const m of ariaHiddenOpeners) {
        const tag = m[1].toLowerCase();
        const attrs = m[2];
        if (tag === 'svg' || tag === 'span' || tag === 'div' || tag === 'i') {
          const closeTag = `</${tag}>`;
          const start = m.index + m[0].length;
          const end = src.indexOf(closeTag, start);
          if (end !== -1 && !/\binert\b/.test(attrs) && !/\bhidden\b/.test(attrs)) {
            const inner = src.slice(start, end);
            assert.equal(
              interactiveTagRe.test(inner),
              false,
              `${fname} has interactive control inside non-inert aria-hidden="true" <${tag}>`
            );
          }
        } else if (tag === 'aside') {
          assert.ok(/\binert\b/.test(attrs), `${fname} aria-hidden="true" <aside> must have inert`);
        }
      }
    }
  });

  it('starter template buttons expose separate FR and EN Google Sheet copy and preview links', () => {
    const html = readWeb('index.html');
    const i18nSrc = readWeb('i18n.js');
    const frId = '1TVxBDtvx5xJ1eq-OB8CXi-aP7pm4umwuxCwnUrnAWV0';
    const enId = '1AXxYWGHUJilOYuYwrY0fQiL3w2qCTSR2AfHJGr7Eo9Y';

    assert.match(
      html,
      new RegExp(`<a\\b[^>]*id="starter-sheet-fr-btn"[^>]*href="https://docs\\.google\\.com/spreadsheets/d/${frId}/copy"[^>]*target="_blank"[^>]*rel="noopener noreferrer"[^>]*data-i18n="starter_sheet_fr_btn"`),
      'index.html must expose #starter-sheet-fr-btn pointing to FR /copy URL'
    );
    assert.match(
      html,
      new RegExp(`<a\\b[^>]*id="starter-sheet-en-btn"[^>]*href="https://docs\\.google\\.com/spreadsheets/d/${enId}/copy"[^>]*target="_blank"[^>]*rel="noopener noreferrer"[^>]*data-i18n="starter_sheet_en_btn"`),
      'index.html must expose #starter-sheet-en-btn pointing to EN /copy URL'
    );
    const guideMatch = html.match(/<details\b[^>]*id="host-guide"[\s\S]*?<\/details>/);
    assert.ok(guideMatch, 'index.html must contain #host-guide');
    const guideHtml = guideMatch[0];
    for (const [label, url] of [
      ['FR copy', `https://docs.google.com/spreadsheets/d/${frId}/copy`],
      ['FR preview', `https://docs.google.com/spreadsheets/d/${frId}/edit?usp=sharing`],
      ['EN copy', `https://docs.google.com/spreadsheets/d/${enId}/copy`],
      ['EN preview', `https://docs.google.com/spreadsheets/d/${enId}/edit?usp=sharing`],
    ]) {
      assert.ok(guideHtml.includes(`href="${url}"`), `#host-guide must include ${label} link (${url})`);
    }

    const enMatch = i18nSrc.match(/en:\s*\{([\s\S]*?)\n\s*\},\s*\n\s*fr:/);
    const frMatch = i18nSrc.match(/fr:\s*\{([\s\S]*?)\n\s*\},?\s*\n\s*\}/);
    assert.ok(enMatch && frMatch, 'Expected both en and fr dictionaries in i18n.js');
    for (const key of ['starter_sheet_fr_btn', 'starter_sheet_en_btn', 'guide_template_fr_copy', 'guide_template_en_copy']) {
      assert.match(enMatch[1], new RegExp(`^\\s*${key}:`, 'm'), `i18n en missing ${key}`);
      assert.match(frMatch[1], new RegExp(`^\\s*${key}:`, 'm'), `i18n fr missing ${key}`);
    }
  });

  it('Google Picker styles and multi-account URL extraction keep strict CSP and Sheets MIME filtering', () => {
    const css = readWeb('styles.css');
    for (const cls of ['.picker-dialog-frame', '.picker-dialog-bg', '.picker-dialog', '.picker-dialog-content']) {
      assert.ok(css.includes(cls), `styles.css must define ${cls} for strict CSP Google Picker rendering`);
    }

    const hostJs = readWeb('host.js');
    assert.ok(
      hostJs.includes("setMimeTypes('application/vnd.google-apps.spreadsheet')"),
      'host.js must filter Google Picker SPREADSHEETS view to native Google Sheets MIME type'
    );
    assert.ok(
      hostJs.includes('(?:u\\/\\d+\\/)?d\\/'),
      'host.js extractSheetID must support /spreadsheets/u/<index>/d/<id> URLs'
    );
    assert.ok(
      hostJs.includes('requestPickerTokenAndShow()'),
      'host.js openGoogleDrivePicker must call requestPickerTokenAndShow synchronously when ready'
    );
  });

  it('WCAG 2.2 AA contrast ratios >= 4.5:1 across all 4 CSS themes and reduced-motion/skip-link rules hold', () => {
    const css = readWeb('styles.css');
    const hexToRgb = (hex) => {
      const clean = hex.replace('#', '');
      const full = clean.length === 3 ? clean.split('').map((c) => c + c).join('') : clean;
      return [
        parseInt(full.slice(0, 2), 16) / 255,
        parseInt(full.slice(2, 4), 16) / 255,
        parseInt(full.slice(4, 6), 16) / 255,
      ];
    };
    const luminance = (hex) => {
      const [r, g, b] = hexToRgb(hex).map((v) => (v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4)));
      return 0.2126 * r + 0.7152 * g + 0.0722 * b;
    };
    const contrast = (hex1, hex2) => {
      const l1 = luminance(hex1);
      const l2 = luminance(hex2);
      return (Math.max(l1, l2) + 0.05) / (Math.min(l1, l2) + 0.05);
    };
    const extractBlock = (marker) => {
      const idx = css.indexOf(marker);
      assert.notEqual(idx, -1, `Missing theme selector ${marker}`);
      const start = css.indexOf('{', idx);
      const end = css.indexOf('}', start);
      const vars = {};
      for (const m of css.slice(start, end).matchAll(/(--[a-z0-9-]+):\s*(#[0-9a-fA-F]{3,6})\s*;/g)) {
        vars[m[1]] = m[2];
      }
      return vars;
    };

    const baseDark = extractBlock(':root,\n[data-theme="dark"]');
    const baseLight = extractBlock('[data-theme="light"] {');
    const xmasDark = { ...baseDark, ...extractBlock('[data-theme="dark"][data-season="christmas"]') };
    const xmasLight = { ...baseLight, ...extractBlock('[data-theme="light"][data-season="christmas"]') };

    for (const [name, vars] of [
      ['dark', baseDark],
      ['light', baseLight],
      ['christmas-dark', xmasDark],
      ['christmas-light', xmasLight],
    ]) {
      assert.ok(contrast(vars['--text'], vars['--bg']) >= 4.5, `${name}: skip-link / text vs bg contrast < 4.5`);
      assert.ok(contrast(vars['--primary'], '#ffffff') >= 4.5, `${name}: --primary vs #fff contrast < 4.5`);
      assert.ok(contrast(vars['--accent'], '#ffffff') >= 4.5, `${name}: --accent vs #fff contrast < 4.5`);
      assert.ok(contrast(vars['--gold-btn-bg'], vars['--gold-btn-fg']) >= 4.5, `${name}: --gold-btn-bg vs --gold-btn-fg contrast < 4.5`);
      for (let i = 0; i <= 3; i++) {
        assert.ok(contrast(vars[`--opt-${i}`], '#ffffff') >= 4.5, `${name}: --opt-${i} vs #fff contrast < 4.5`);
      }
    }
    assert.ok(css.includes('outline: 2px solid transparent;'), 'styles.css .field input must preserve forced-colors focus outline');
    assert.ok(css.includes('.snowflakes {\n    display: none !important;'), 'prefers-reduced-motion must disable snowflakes');
  });

  it('adversarial security, a11y, and perf contracts hold across index/analytics/core/host/player', () => {
    const html = readWeb('index.html');
    const analytics = readWeb('analytics.js');
    const core = readWeb('core.js');
    const host = readWeb('host.js');
    const player = readWeb('player.js');

    // Performance: body scripts deferred, 60fps timers gate textContent writes cleanly.
    for (const scriptName of ['i18n.js', 'sound.js', 'core.js', 'voice.js', 'host.js', 'player.js']) {
      assert.ok(html.includes(`<script defer src="./${scriptName}">`), `${scriptName} must be loaded with defer`);
    }
    assert.ok(host.includes('lastShownSec') && player.includes('lastShownSec'), 'timer loops must only update DOM textContent when integer seconds change');

    // Privacy: fail-closed consent state.
    assert.ok(analytics.includes("return getCookie(CONSENT_COOKIE) === 'granted' ? 'granted' : 'denied';"), 'analytics.js getConsentState must fail closed to denied');

    // Security: cookie-first WS URLs with role isolation (token omitted until fallback).
    assert.ok(core.includes("if (role) u.searchParams.set('role', role);"), 'core.js wsUrl must support role hint');
    assert.ok(host.includes("SQ.wsUrl(roomCode, wsUseTokenFallback ? hostToken : '', 'host')"), 'host.js must prefer cookie auth over ?token= WS URL');
    assert.ok(player.includes("SQ.wsUrl(roomCode, wsUseTokenFallback ? playerToken : '', 'player')"), 'player.js must prefer cookie auth over ?token= WS URL');

    // Accessibility: lang aria-pressed sync, backdrop guard, open input sr-only label, inert landing host card, H1 headings.
    assert.ok(core.includes("frBtn.setAttribute('aria-pressed'"), 'core.js must sync aria-pressed on language buttons');
    assert.ok(core.includes("dialogEl.dataset?.backdropWired === '1'"), 'core.js wireDialogBackdrop must be idempotent');
    assert.ok(player.includes('<span class="sr-only">${SQ.esc(t(\'open_placeholder\'))}</span>'), 'player.js open-ended input must have an accessible label');
    assert.ok(player.includes('SQ.setVisible(hostCard, false)'), 'player.js must use SQ.setVisible(hostCard, false) on room link landing');
    assert.ok(host.includes('<h1 class="view-title">') && player.includes('<h1 class="view-title">'), 'host and player views must expose top-level H1 headings');
  });

  it('WCAG 2.1 AA landmarks, aria-live regions, explicit labels, and :focus-visible outlines hold', () => {
    const html = readWeb('index.html');
    const css = readWeb('styles.css');
    const host = readWeb('host.js');
    const player = readWeb('player.js');

    // Named landmarks & polite status regions in index.html
    assert.ok(html.includes('id="topbar-meta" role="status" aria-live="polite"'), 'topbar-meta must expose polite status live region');
    assert.ok(html.includes('id="view-landing" class="view" aria-labelledby="landing-hero-title"'), 'view-landing must be labelled by landing-hero-title');
    assert.ok(html.includes('id="landing-hero-title"'), 'landing hero h1 must have id landing-hero-title');
    assert.ok(html.includes('id="drive-picker-status" class="drive-picker-status hidden" role="status" aria-live="polite"'), 'drive-picker-status must expose polite live region');
    assert.ok(html.includes('id="view-host" class="view hidden" aria-label="Host projector view"'), 'view-host must expose an explicit landmark label');
    assert.ok(html.includes('id="view-player" class="view hidden" aria-label="Player buzzer view"'), 'view-player must expose an explicit landmark label');

    // Strong :focus-visible outlines across controls and option pads
    assert.ok(css.includes('outline: 3px solid var(--gold);'), 'styles.css must define high-visibility 3px :focus-visible outline');
    assert.ok(css.includes('.pad-btn:focus-visible') && css.includes('outline: 3px solid var(--text);'), 'player pad buttons must define high-contrast :focus-visible outline');
    assert.ok(css.includes('.host-nav-tab:focus-visible') && css.includes('.player-kick-btn:focus-visible'), 'styles.css must cover nav tab and icon action buttons with :focus-visible');

    // Host live regions, landmarks, timer role, and milestone announcement
    assert.ok(host.includes('id="host-nav-tab" aria-expanded="false" aria-controls="host-nav-drawer" aria-labelledby="nav-tab-label nav-tab-count"'), 'host nav tab must have composite accessible name');
    assert.ok(host.includes('id="host-nav-quick" role="group"'), 'host nav quick controls must be grouped');
    assert.ok(host.includes('id="host-nav-scores" role="status" aria-live="polite"'), 'host nav scores must expose polite live region');
    assert.ok(host.includes('id="host-nav-list" role="region" aria-labelledby="host-nav-title"'), 'host nav list must be a labelled region');
    assert.ok(host.includes('id="host-voice-status" role="status" aria-live="polite"'), 'host voice status must expose polite live region');
    assert.ok(host.includes('id="host-ws-pill" role="status" aria-live="polite"'), 'host WS pill must expose polite live region');
    assert.ok(host.includes('id="host-roster-grid" role="region" aria-live="polite"'), 'host roster grid must expose polite live region');
    assert.ok(host.includes('id="host-timer-sec" role="timer" aria-live="off"'), 'host timer must expose role="timer" without per-second spam');
    assert.ok(host.includes('id="host-answer-counter" role="status" aria-live="polite"'), 'host answer counter must expose polite live region');
    assert.ok(host.includes('if (secLeft === 5)'), 'host timer must announce 5-second milestone');

    // Player live regions, landmarks, timer role, and explicit answer pad labels
    assert.ok(player.includes('class="player-mini-lb" role="region"'), 'player mini leaderboard must expose a region landmark');
    assert.ok(player.includes('id="player-ws-pill" role="status" aria-live="polite"'), 'player WS pill must expose polite live region');
    assert.ok(player.includes('id="player-paused-pill" role="status" aria-live="polite"'), 'player paused pill must expose polite live region');
    assert.ok(player.includes('id="player-reading-banner" role="status" aria-live="polite"'), 'player reading banner must expose polite live region');
    assert.ok(player.includes('id="player-timer-sec" role="timer" aria-live="off"'), 'player timer must expose role="timer" without per-second spam');
    assert.ok(player.includes('id="player-score-pill" role="status" aria-live="polite"'), 'player score pill must expose polite live region');
    assert.ok(player.includes('aria-label="${SQ.esc(SQ.optionLetter(idx))}: ${SQ.esc(opt)}"'), 'player pad buttons must have explicit aria-label');
    assert.ok(player.includes('class="player-pad" role="group"'), 'player answer pad must be a labelled group');
    assert.ok(player.includes('class="player-reveal-score" aria-live="polite"'), 'player reveal score must expose polite live region');
    assert.ok(player.includes('class="player-standing-pts" aria-live="polite"'), 'player standing score must expose polite live region');
    assert.ok(player.includes('secLeft === 5 && !announcedFiveSec'), 'player timer must announce 5-second milestone once');
  });

  it('graceful fallback when AudioContext, speechSynthesis, WebSocket, and HTMLDialogElement are unavailable or throw', async () => {
    const noop = () => {};
    const events = [];
    const makeEl = () => ({
      classList: { toggle: noop, add: noop, remove: noop, contains: () => false },
      setAttribute: noop,
      getAttribute: () => '',
      addEventListener: noop,
      removeAttribute: noop,
      querySelectorAll: () => [],
      textContent: '',
      innerHTML: '',
    });

    const sandbox = {
      window: {
        location: { href: 'https://quiz.netdev.be/host', search: '' },
        addEventListener: noop,
        dispatchEvent: (ev) => events.push(ev),
        matchMedia: () => ({ matches: false, addEventListener: noop }),
        // AudioContext throws unconditionally (restricted browser policy / exhausted contexts)
        AudioContext: class { constructor() { throw new Error('AudioContext blocked'); } },
        // speechSynthesis present as null (sandboxed iframe / stub)
        speechSynthesis: null,
      },
      document: {
        documentElement: { lang: 'en', setAttribute: noop, getAttribute: () => 'dark', removeAttribute: noop },
        getElementById: () => makeEl(),
        querySelector: () => makeEl(),
        querySelectorAll: () => [],
        createElement: () => makeEl(),
      },
      navigator: { language: 'en-US' },
      localStorage: { getItem: () => null, setItem: noop, removeItem: noop },
      sessionStorage: { getItem: () => null, setItem: noop, removeItem: noop },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      URL,
      Image: class {},
      fetch: async () => ({ ok: false }),
      setTimeout,
      clearTimeout,
      setInterval,
      clearInterval,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    vm.runInContext(readWeb('voice.js'), sandbox);

    const { SheetQuiz: SQ, SheetQuizAudio: audio, SheetQuizVoice: voice } = sandbox.window;

    // sound.js must not throw when AudioContext constructor throws
    assert.doesNotThrow(() => {
      audio.setEnabled(true);
      audio.playJoin();
      audio.playQuestionStart();
      audio.playQuestionCueShort();
      audio.playTick(true);
      audio.playTap();
      audio.playReveal(true);
      audio.playReveal(false);
      audio.playPodium();
    });

    // core.js rejects userinfo URLs and handles missing HTMLDialogElement
    assert.equal(SQ.safeImageUrl('https://user:pass@example.com/pic.png'), '');
    assert.doesNotThrow(() => SQ.wireDialogBackdrop(makeEl()));

    // voice.js degrades cleanly when AudioContext throws, speechSynthesis is null, and WebSocket is missing
    assert.doesNotThrow(() => {
      voice.setEnabled(true);
      voice.stop();
    });
    await voice.speakQuestion({ type: 'mcq', prompt: 'Hi?', options: ['A', 'B'] }, 0, 1, 'en');
    const finished = events.find((e) => e.type === 'sq:voicefinished');
    assert.ok(finished, 'voice.js must emit sq:voicefinished even when TTS is unavailable');
    assert.equal(finished.detail.reason, 'error');
    assert.equal(voice.getState().state, 'idle');
  });

  it('i18n.js, analytics.js, and theme-init.js enforce prototype safety, safe DOM rendering, and fail-closed cookie parsing', () => {
    const noop = () => {};
    const makeNode = (tagName = '') => {
      const attrs = new Map();
      const children = [];
      const node = {
        tagName,
        children,
        attrs,
        textContent: '',
        innerHTML: '',
        classList: { toggle: noop, add: noop, remove: noop, contains: () => false },
        setAttribute: (k, v) => attrs.set(k, String(v)),
        getAttribute: (k) => (attrs.has(k) ? attrs.get(k) : null),
        hasAttribute: (k) => attrs.has(k),
        removeAttribute: (k) => attrs.delete(k),
        appendChild: (ch) => {
          children.push(ch);
          return ch;
        },
        replaceChildren: (...next) => {
          children.length = 0;
          children.push(...next);
        },
        addEventListener: noop,
        querySelectorAll: () => [],
      };
      return node;
    };

    const htmlEl = makeNode('p');
    htmlEl.setAttribute('data-i18n', 'privacy_p4');
    htmlEl.setAttribute('data-i18n-html', '');

    const unknownHtmlEl = makeNode('p');
    unknownHtmlEl.setAttribute('data-i18n', '<img src=x onerror=alert(1)>');
    unknownHtmlEl.setAttribute('data-i18n-html', '');

    const rootAttrs = new Map();
    const metaEl = { content: '' };
    const sandbox = {
      window: {
        location: { href: 'https://quiz.netdev.be/?season=christmas', hostname: 'quiz.netdev.be', protocol: 'https:', pathname: '/', search: '?season=christmas', origin: 'https://quiz.netdev.be', hash: '' },
        addEventListener: noop,
        dispatchEvent: noop,
        matchMedia: () => ({ matches: true, addEventListener: noop }),
        history: { replaceState: noop },
      },
      document: {
        readyState: 'complete',
        cookie: 'nd_consent=%E0%A4%A; nd_internal=1',
        addEventListener: noop,
        documentElement: {
          lang: 'en',
          setAttribute: (k, v) => rootAttrs.set(k, v),
          getAttribute: (k) => rootAttrs.get(k) || null,
          removeAttribute: (k) => rootAttrs.delete(k),
        },
        head: makeNode('head'),
        body: makeNode('body'),
        getElementById: () => makeNode('div'),
        querySelector: (sel) => {
          if (sel === 'meta[name="color-scheme"]') return metaEl;
          if (sel === 'meta[name="sq-ga-id"]') return { getAttribute: () => 'G-TEST1234' };
          return null;
        },
        querySelectorAll: (sel) => (sel === '[data-i18n]' ? [htmlEl, unknownHtmlEl] : []),
        createElement: (tag) => makeNode(tag),
        createTextNode: (text) => ({ nodeType: 3, textContent: String(text) }),
      },
      navigator: { language: 'en-US' },
      localStorage: {
        getItem: () => { throw new Error('SecurityError'); },
        setItem: () => { throw new Error('SecurityError'); },
      },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      URL,
      URLSearchParams,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('theme-init.js'), sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('analytics.js'), sandbox);

    // theme-init.js still applies prefers-color-scheme and allowlisted ?season when localStorage throws
    assert.equal(rootAttrs.get('data-theme'), 'light');
    assert.equal(rootAttrs.get('data-season'), 'christmas');

    // analytics.js fails closed on malformed percent-encoded cookie instead of throwing
    assert.equal(sandbox.window.SheetQuizAnalytics.getConsent(), 'denied');
    assert.doesNotThrow(() => sandbox.window.SheetQuizAnalytics.track('constructor', { toString: 1 }));

    // i18n.js avoids prototype lookups and double-interpolation
    const i18n = sandbox.window.SheetQuizI18n;
    assert.equal(i18n.t('toString'), 'toString');
    assert.equal(i18n.t('constructor'), 'constructor');
    assert.equal(i18n.t('__proto__'), '__proto__');
    assert.equal(i18n.t('room_line', { code: '{title}', title: 'Real Title' }), 'Room <strong>{title}</strong> — Real Title');
    assert.equal(i18n.t('rank_up', { n: '{toString}' }), '▲ +{toString}');

    // i18n.js applyStaticTranslations builds <strong>/<code> DOM nodes without innerHTML and treats unknown keys as text
    i18n.applyStaticTranslations();
    assert.equal(htmlEl.innerHTML, '', 'applyStaticTranslations must not assign innerHTML');
    assert.ok(htmlEl.children.some((c) => c.tagName === 'strong'), 'strong tag must be rendered as DOM element');
    assert.ok(htmlEl.children.some((c) => c.tagName === 'code' && c.children[0]?.textContent === 'GAESA'), 'code tag must be rendered as DOM element');
    assert.equal(unknownHtmlEl.innerHTML, '', 'unknown data-i18n-html key must never assign innerHTML');
    assert.equal(unknownHtmlEl.textContent, '<img src=x onerror=alert(1)>');
  });

  it('voice.js barge-in flush, epoch fencing, double-stop, closed AudioContext, and bounded WS reconnect', async () => {
    const noop = () => {};
    const events = [];
    const createdSockets = [];
    const createdSources = [];
    const scheduledTimers = new Map();
    let nextTimerId = 1;
    let fakeCtxState = 'running';

    class FakeAudioParam {
      constructor(val = 1) { this.value = val; }
      setValueAtTime(v) { this.value = v; }
      linearRampToValueAtTime(v) { this.value = v; }
      cancelScheduledValues() {}
    }

    class FakeGainNode {
      constructor() {
        this.gain = new FakeAudioParam(1);
        this.disconnected = false;
      }
      connect() {}
      disconnect() { this.disconnected = true; }
    }

    class FakeBufferSource {
      constructor() {
        this.buffer = null;
        this.onended = null;
        this.started = false;
        this.stopped = false;
        this.disconnected = false;
        createdSources.push(this);
      }
      connect() {}
      start() { this.started = true; }
      stop() { this.stopped = true; }
      disconnect() { this.disconnected = true; }
    }

    class FakeAudioContext {
      constructor() {
        this.sampleRate = 24000;
        this.currentTime = 0;
        this.destination = {};
      }
      get state() { return fakeCtxState; }
      resume() { return Promise.resolve(); }
      createGain() { return new FakeGainNode(); }
      createBuffer(_ch, len, rate) {
        const data = new Float32Array(len);
        return {
          duration: len / rate,
          getChannelData: () => data,
        };
      }
      createBufferSource() { return new FakeBufferSource(); }
    }

    class FakeWebSocket {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSING = 2;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = FakeWebSocket.CONNECTING;
        this.binaryType = 'blob';
        this.sent = [];
        this.listeners = new Map();
        this.closed = false;
        createdSockets.push(this);
      }
      addEventListener(type, fn) {
        const list = this.listeners.get(type) || [];
        list.push(fn);
        this.listeners.set(type, list);
      }
      dispatch(type, ev = {}) {
        for (const fn of [...(this.listeners.get(type) || [])]) {
          fn(ev);
        }
      }
      send(data) { this.sent.push(JSON.parse(data)); }
      close() {
        this.closed = true;
        this.readyState = FakeWebSocket.CLOSED;
      }
      simulateOpen() {
        this.readyState = FakeWebSocket.OPEN;
        this.dispatch('open');
      }
      simulateMessage(data) {
        this.dispatch('message', { data });
      }
      simulateClose() {
        this.readyState = FakeWebSocket.CLOSED;
        this.dispatch('close');
      }
    }

    const fakeSetTimeout = (fn, ms) => {
      const id = nextTimerId++;
      scheduledTimers.set(id, { fn, ms });
      return id;
    };
    const fakeClearTimeout = (id) => {
      scheduledTimers.delete(id);
    };
    const flushTimers = () => {
      const entries = [...scheduledTimers.entries()];
      scheduledTimers.clear();
      for (const [, t] of entries) t.fn();
    };

    const makeEl = () => ({
      classList: { toggle: noop, add: noop, remove: noop, contains: () => false },
      setAttribute: noop,
      getAttribute: () => '',
      addEventListener: noop,
      removeAttribute: noop,
      querySelectorAll: () => [],
      textContent: '',
      innerHTML: '',
    });

    const sandbox = {
      window: {
        location: { href: 'https://quiz.netdev.be/host', origin: 'https://quiz.netdev.be', protocol: 'https:', hostname: 'quiz.netdev.be', pathname: '/host', search: '' },
        addEventListener: noop,
        dispatchEvent: (ev) => events.push(ev),
        matchMedia: () => ({ matches: false, addEventListener: noop }),
        AudioContext: FakeAudioContext,
        speechSynthesis: null,
      },
      document: {
        documentElement: { lang: 'en', setAttribute: noop, getAttribute: () => 'dark', removeAttribute: noop },
        getElementById: () => makeEl(),
        querySelector: () => makeEl(),
        querySelectorAll: () => [],
        createElement: () => makeEl(),
      },
      navigator: { language: 'en-US' },
      localStorage: { getItem: () => null, setItem: noop, removeItem: noop },
      sessionStorage: { getItem: () => null, setItem: noop, removeItem: noop },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      WebSocket: FakeWebSocket,
      URL,
      Uint8Array,
      DataView,
      ArrayBuffer,
      Image: class {},
      fetch: async () => ({
        ok: true,
        json: async () => ({
          gemini_live_enabled: true,
          model: 'gemini-4-live',
          default_voice: 'Puck',
          available_voices: ['Puck', 'Aoede'],
          sample_rate: 24000,
        }),
      }),
      setTimeout: fakeSetTimeout,
      clearTimeout: fakeClearTimeout,
      setInterval: () => 1,
      clearInterval: noop,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    vm.runInContext(readWeb('voice.js'), sandbox);

    const voice = sandbox.window.SheetQuizVoice;
    voice.setRoom('ABCD', 'host-token-1');

    // 1. Start turn 1 and open the mocked WS.
    const speak1Promise = voice.speakQuestion({ type: 'mcq', prompt: 'Q1?', options: ['A', 'B'] }, 0, 2, 'en');
    for (let i = 0; i < 20 && createdSockets.length === 0; i++) {
      await Promise.resolve();
    }
    assert.equal(createdSockets.length, 1, 'expected first Voice WS dial');
    const ws1 = createdSockets[0];
    ws1.simulateOpen();
    await speak1Promise;

    const req1 = ws1.sent.find((m) => m.type === 'SPEAK_QUESTION');
    assert.ok(req1 && req1.request_id > 0, 'expected SPEAK_QUESTION with positive request_id');
    const id1 = req1.request_id;

    // Late/mismatched SPEAKING_START must be ignored.
    ws1.simulateMessage(JSON.stringify({ type: 'SPEAKING_START', request_id: id1 + 99 }));
    assert.equal(voice.getState().state, 'connecting');

    // Valid SPEAKING_START + PCM frame starts playback.
    ws1.simulateMessage(JSON.stringify({ type: 'SPEAKING_START', request_id: id1 }));
    assert.equal(voice.getState().state, 'speaking');
    const pcm1 = new ArrayBuffer(8);
    ws1.simulateMessage(pcm1);
    assert.equal(createdSources.length, 1, 'expected first PCM frame scheduled');
    const staleSource = createdSources[0];
    const staleOnEnded = staleSource.onended;

    // 2. Barge-in / stop() flushes queued audio and ignores late PCM/TRANSCRIPT/onended.
    voice.stop();
    assert.equal(voice.getState().state, 'idle');
    assert.ok(ws1.sent.some((m) => m.type === 'STOP'), 'stop() must send STOP on open WS');

    // Second immediate stop() is idempotent and clears pending fade-out sources immediately.
    assert.doesNotThrow(() => voice.stop());
    assert.equal(staleSource.stopped, true, 'flushed AudioBufferSourceNode must be stopped');
    assert.equal(staleSource.disconnected, true, 'flushed AudioBufferSourceNode must be disconnected');

    // Late binary PCM chunk and late transcript from superseded epoch 1 must be ignored.
    const countBeforeLate = createdSources.length;
    ws1.simulateMessage(new ArrayBuffer(8));
    assert.equal(createdSources.length, countBeforeLate, 'late PCM after stop() must be ignored');
    ws1.simulateMessage(JSON.stringify({ type: 'TRANSCRIPT', text: 'stale text', request_id: id1 }));
    assert.equal(voice.getState().transcript, '', 'late transcript after stop() must be ignored');

    // 3. Start turn 2, fire stale onended from turn 1 (must NOT complete turn 2).
    await voice.speakQuestion({ type: 'mcq', prompt: 'Q2?', options: ['C', 'D'] }, 1, 2, 'en');
    const req2 = ws1.sent.filter((m) => m.type === 'SPEAK_QUESTION')[1];
    assert.ok(req2 && req2.request_id > id1, 'turn 2 request_id must advance monotonically');
    const id2 = req2.request_id;
    ws1.simulateMessage(JSON.stringify({ type: 'SPEAKING_START', request_id: id2 }));
    ws1.simulateMessage(new ArrayBuffer(8));
    ws1.simulateMessage(JSON.stringify({ type: 'TURN_COMPLETE', request_id: id1 }));
    assert.equal(voice.getState().state, 'speaking', 'stale TURN_COMPLETE must be ignored');
    ws1.simulateMessage(JSON.stringify({ type: 'STATUS', state: 'resuming' }));
    assert.equal(voice.getState().state, 'resuming', 'STATUS resuming should update state cleanly');
    ws1.simulateMessage(new ArrayBuffer(8));
    assert.equal(voice.getState().state, 'speaking');
    if (typeof staleOnEnded === 'function') staleOnEnded();
    assert.equal(voice.getState().state, 'speaking', 'stale onended callback must not end new turn');

    // 4. Unexpected WS close mid-speech emits sq:voicefinished(error) and schedules bounded reconnect.
    events.length = 0;
    ws1.simulateClose();
    const fin = events.find((e) => e.type === 'sq:voicefinished');
    assert.ok(fin && fin.detail.reason === 'error', 'unexpected mid-speech close must emit sq:voicefinished error');
    assert.equal(voice.getState().state, 'reconnecting', 'unexpected close should enter reconnecting');

    // Retry 1 succeeds and resets state to idle.
    flushTimers();
    const recoveredSock = createdSockets[createdSockets.length - 1];
    assert.ok(recoveredSock && recoveredSock !== ws1);
    recoveredSock.simulateOpen();
    assert.equal(voice.getState().state, 'idle', 'reconnected socket should return to idle');

    // Fresh drop where all 3 retries fail before open must exhaust budget and settle in error.
    recoveredSock.simulateClose();
    for (let i = 0; i < 3; i++) {
      assert.equal(voice.getState().state, 'reconnecting', `retry ${i + 1} should be reconnecting`);
      flushTimers();
      const retrySock = createdSockets[createdSockets.length - 1];
      retrySock.simulateClose();
      await Promise.resolve();
      await Promise.resolve();
    }
    assert.equal(voice.getState().state, 'error', 'exhausted reconnect budget must settle in error state');

    // 5. Closed AudioContext during stop() / disconnect() must never throw.
    fakeCtxState = 'closed';
    assert.doesNotThrow(() => {
      voice.stop();
      voice.disconnect();
    });
    assert.equal(voice.getState().state, 'idle');
  });

  it('core.js helper sanitization, URL normalization, session TTL, preload LRU, copyText, and focus trap edge cases', async () => {
    const noop = () => {};
    const makeStorage = () => {
      const map = new Map();
      return {
        getItem: (k) => (map.has(k) ? map.get(k) : null),
        setItem: (k, v) => map.set(k, String(v)),
        removeItem: (k) => map.delete(k),
        _map: map,
      };
    };
    const makeEl = () => ({
      classList: { toggle: noop, add: noop, remove: noop, contains: () => false },
      setAttribute: noop,
      getAttribute: () => '',
      addEventListener: noop,
      removeAttribute: noop,
      querySelectorAll: () => [],
      textContent: '',
      innerHTML: '',
    });

    const localStore = makeStorage();
    const sessionStore = makeStorage();
    const createdImages = [];
    const appendedNodes = [];
    let execCopyResult = true;
    let clipboardImpl = null;
    let activeEl = null;

    const sandbox = {
      window: {
        location: { href: 'http://localhost:8080/app/host', origin: 'http://localhost:8080', search: '' },
        addEventListener: noop,
        dispatchEvent: noop,
        matchMedia: () => ({ matches: false, addEventListener: noop }),
      },
      document: {
        documentElement: { lang: 'en', setAttribute: noop, getAttribute: () => 'dark', removeAttribute: noop },
        body: {
          appendChild: (el) => appendedNodes.push(el),
          removeChild: noop,
        },
        get activeElement() { return activeEl; },
        getElementById: () => makeEl(),
        querySelector: () => makeEl(),
        querySelectorAll: () => [],
        createElement: (tag) => {
          const el = makeEl();
          el.tagName = tag;
          el.select = noop;
          return el;
        },
        execCommand: () => execCopyResult,
      },
      navigator: {
        language: 'en-US',
        get clipboard() { return clipboardImpl; },
      },
      localStorage: localStore,
      sessionStorage: sessionStore,
      HTMLDialogElement: { prototype: { closedBy: '' } },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      URL,
      URLSearchParams,
      Image: class {
        constructor() { createdImages.push(this); }
      },
      Date,
      setTimeout,
      clearTimeout,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    const SQ = sandbox.window.SheetQuiz;

    // apiUrl / wsUrl subpath & protocol handling
    assert.equal(SQ.apiUrl('///api/rooms'), 'http://localhost:8080/app/api/rooms');
    assert.equal(SQ.apiUrl('api/healthz?v=1'), 'http://localhost:8080/app/api/healthz?v=1');
    assert.equal(SQ.wsUrl('AB12', '', ''), 'ws://localhost:8080/app/ws?room=AB12');
    assert.equal(SQ.wsUrl('AB12', 'tok', 'player'), 'ws://localhost:8080/app/ws?room=AB12&role=player&token=tok');

    // esc handles nullish, primitives, and full XSS payloads
    assert.equal(SQ.esc(null), '');
    assert.equal(SQ.esc(undefined), '');
    assert.equal(SQ.esc(42), '42');
    assert.equal(SQ.esc('<img src="x" onerror=\'alert(1)&x\'>'), '&lt;img src=&quot;x&quot; onerror=&#39;alert(1)&amp;x&#39;&gt;');

    // unwrapImageInput wrappers & malformed gs:// URIs
    assert.equal(SQ.unwrapImageInput('   '), '');
    assert.equal(SQ.unwrapImageInput('<https://example.com/a.png>'), 'https://example.com/a.png');
    assert.equal(SQ.unwrapImageInput('"https://example.com/b.png"'), 'https://example.com/b.png');
    assert.equal(SQ.unwrapImageInput("'https://example.com/c.png'"), 'https://example.com/c.png');
    assert.equal(SQ.unwrapImageInput("=IMAGE('https://example.com/d.png', 2)"), 'https://example.com/d.png');
    assert.equal(SQ.unwrapImageInput('gs://bucket/path/to/img.png'), 'https://storage.googleapis.com/bucket/path/to/img.png');
    assert.equal(SQ.unwrapImageInput('gs://bucket'), 'gs://bucket');
    assert.equal(SQ.unwrapImageInput('gs://bucket/'), 'gs://bucket/');

    // safeImageUrl same-origin HTTP allowed, cross-origin HTTP & dangerous schemes blocked
    assert.equal(SQ.safeImageUrl('http://localhost:8080/assets/q.png'), 'http://localhost:8080/assets/q.png');
    assert.equal(SQ.safeImageUrl('/assets/q.png'), 'http://localhost:8080/assets/q.png');
    assert.equal(SQ.safeImageUrl('http://evil.example/q.png'), '');
    for (const bad of [
      '',
      '   ',
      'javascript:alert(1)',
      'vbscript:msgbox(1)',
      'data:image/svg+xml,<svg/>',
      'ftp://example.com/a.png',
      'file:///etc/passwd',
      'blob:https://example.com/1234',
      'https://user:secret@example.com/a.png',
      'gs://bucket-only',
      'gs://bucket-only/',
      'http://[::1',
    ]) {
      assert.equal(SQ.safeImageUrl(bad), '', `expected safeImageUrl(${JSON.stringify(bad)}) to be rejected`);
    }

    // Drive, Dropbox, and GCS edge cases
    assert.equal(
      SQ.safeImageUrl('https://www.drive.google.com/uc?id=1AbCdEfGhIjKlMnOpQrStUvWxYz'),
      'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz&sz=w1600'
    );
    assert.equal(
      SQ.safeImageUrl('https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz&sz=w800'),
      'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz&sz=w800'
    );
    // Short Drive ID (<10 chars) is not rewritten to thumbnail URL
    assert.equal(
      SQ.safeImageUrl('https://drive.google.com/open?id=short'),
      'https://drive.google.com/open?id=short'
    );
    assert.equal(
      SQ.safeImageUrl('https://dropbox.com/scl/fi/xyz123/img.png?dl=1'),
      'https://dropbox.com/scl/fi/xyz123/img.png?raw=1'
    );
    const signedCloudGcs = 'https://storage.cloud.google.com/bkt/a.png?Signature=abc';
    assert.equal(SQ.safeImageUrl(signedCloudGcs), signedCloudGcs);
    assert.equal(
      SQ.safeImageUrl('https://storage.cloud.google.com/bkt/a.png?authuser=2'),
      'https://storage.googleapis.com/bkt/a.png'
    );

    // imageFallbackUrl edge cases
    assert.equal(SQ.imageFallbackUrl(''), '');
    assert.equal(SQ.imageFallbackUrl('https://example.com/a.png'), '');
    assert.equal(SQ.imageFallbackUrl('https://drive.google.com/thumbnail?id=short'), '');
    assert.equal(SQ.imageFallbackUrl('http://[::1'), '');
    assert.equal(
      SQ.imageFallbackUrl('https://lh3.googleusercontent.com/d/1AbCdEfGhIjKlMnOpQrStUvWxYz=w1600?resourcekey=0-rk'),
      'https://drive.google.com/thumbnail?id=1AbCdEfGhIjKlMnOpQrStUvWxYz&sz=w1600&resourcekey=0-rk'
    );

    // optionLetter and shapeSVG fallbacks
    assert.deepEqual([0, 1, 2, 3, -1, 4, null].map((i) => SQ.optionLetter(i)), ['A', 'B', 'C', 'D', '?', '?', '?']);
    assert.ok(SQ.shapeSVG(0).includes('<polygon'));
    assert.ok(SQ.shapeSVG(1).includes('<polygon'));
    assert.ok(SQ.shapeSVG(2).includes('<circle'));
    assert.ok(SQ.shapeSVG(99).includes('<rect'));

    // reconnectDelayWithJitter bounds
    const low = SQ.reconnectDelayWithJitter(50, 1000);
    assert.ok(low.waitMs >= 188 && low.waitMs <= 313, `low waitMs out of range: ${low.waitMs}`);
    assert.equal(low.nextDelay, 500);
    const capped = SQ.reconnectDelayWithJitter(8000, 10000);
    assert.equal(capped.nextDelay, 10000);

    // Session persistence, case-insensitivity, TTL eviction, and corrupt JSON resilience
    const staleEntry = { room: 'OLD1', role: 'player', token: 'old-tok', savedAt: Date.now() - (25 * 60 * 60 * 1000) };
    localStore.setItem('sheetquiz_player_sessions', JSON.stringify({ OLD1: staleEntry }));
    SQ.saveSession({ room: 'ab12', role: 'player', token: 'p-tok' });
    SQ.saveSession({ room: 'zz99', role: 'host', token: 'h-tok' });
    assert.equal(SQ.loadSession('OLD1').room, 'zz99', 'expired localStorage session must be evicted');
    assert.equal(SQ.loadSession('AB12').token, 'p-tok', 'player session lookup must be case-insensitive');
    assert.equal(SQ.loadSession('ZZ99').role, 'host');
    const persistedAll = JSON.parse(localStore.getItem('sheetquiz_player_sessions'));
    assert.equal(Object.hasOwn(persistedAll, 'ZZ99'), false, 'host session must not be persisted to localStorage');
    assert.equal(Object.hasOwn(persistedAll, 'OLD1'), false, 'stale entry must be pruned on save');
    SQ.clearSession('ab12');
    assert.equal(JSON.parse(localStore.getItem('sheetquiz_player_sessions')).AB12, undefined);
    sessionStore.setItem('sheetquiz_session', '{corrupt-json');
    localStore.setItem('sheetquiz_player_sessions', '{corrupt-json');
    assert.equal(SQ.loadSession('AB12'), null, 'corrupt storage JSON must return null cleanly');

    // preloadImage deduplicates, ignores unsafe URLs, and bounds cache size
    SQ.preloadImage('javascript:alert(1)');
    assert.equal(createdImages.length, 0);
    for (let i = 0; i < 40; i++) {
      SQ.preloadImage(`https://example.com/img-${i}.png`);
    }
    SQ.preloadImage('https://example.com/img-39.png'); // duplicate -> ignored
    assert.equal(createdImages.length, 40);
    SQ.preloadImage('https://example.com/img-0.png'); // evicted from LRU cap (>32) -> re-preloaded
    assert.equal(createdImages.length, 41);

    // copyText: empty, clipboard API success, clipboard rejection fallback to execCommand
    assert.equal(await SQ.copyText(''), false);
    clipboardImpl = { writeText: async () => {} };
    assert.equal(await SQ.copyText('hello'), true);
    clipboardImpl = { writeText: async () => { throw new Error('denied'); } };
    execCopyResult = true;
    assert.equal(await SQ.copyText('fallback'), true);
    assert.equal(appendedNodes.length, 1);
    execCopyResult = false;
    assert.equal(await SQ.copyText('fallback-fail'), false);

    // trapFocusInContainer wraps Tab and Shift+Tab across visible focusables only
    const focusCalls = [];
    const mkFocusable = (id, hidden = false) => ({
      id,
      offsetParent: hidden ? null : {},
      classList: { contains: (cls) => hidden && cls === 'hidden' },
      focus: () => focusCalls.push(id),
    });
    const first = mkFocusable('first');
    const last = mkFocusable('last');
    const hidden = mkFocusable('hidden', true);
    const container = { querySelectorAll: () => [first, hidden, last] };
    let prevented = 0;
    activeEl = first;
    SQ.trapFocusInContainer({ key: 'Enter', preventDefault: () => prevented++ }, container);
    assert.equal(prevented, 0);
    SQ.trapFocusInContainer({ key: 'Tab', shiftKey: true, preventDefault: () => prevented++ }, container);
    assert.equal(prevented, 1);
    assert.deepEqual(focusCalls, ['last']);
    activeEl = last;
    SQ.trapFocusInContainer({ key: 'Tab', shiftKey: false, preventDefault: () => prevented++ }, container);
    assert.equal(prevented, 2);
    assert.deepEqual(focusCalls, ['last', 'first']);
  });

  it('keyboard a11y: dialog Escape precedence, shortcut guards, and shortcuts dialog contract hold', () => {
    const html = readWeb('index.html');
    const host = readWeb('host.js');
    const analytics = readWeb('analytics.js');

    // host.js must check open <dialog> BEFORE closing navOpen on Escape so modal dialogs close first on desktop.
    const openDialogIdx = host.indexOf("const openDialog = document.querySelector('dialog[open]');");
    const escapeNavIdx = host.indexOf("if (e.key === 'Escape' && navOpen && !openDialog)");
    assert.ok(openDialogIdx !== -1 && escapeNavIdx !== -1, 'host.js must guard Escape drawer close with !openDialog');
    assert.ok(openDialogIdx < escapeNavIdx, 'host.js must query dialog[open] before Escape drawer handler');

    // host.js shortcut handler guards editable targets, dialogs, modifiers, and interactive controls.
    assert.ok(
      host.includes("tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (target && target.isContentEditable)"),
      'host.js must ignore shortcuts inside editable fields'
    );
    assert.ok(
      host.includes("if (openDialog && e.key !== '?')"),
      'host.js must ignore non-help shortcuts while a modal dialog is open'
    );
    assert.ok(
      host.includes("!(target && target.closest('button, a, summary, [role=\"button\"]'))"),
      'host.js must not intercept Space/Enter on interactive controls'
    );
    for (const keyCheck of ["e.key === '?'", "e.code === 'KeyN'", "e.code === 'KeyP'", "e.code === 'KeyL'", "e.code === 'ArrowLeft'", "e.code === 'ArrowRight'"]) {
      assert.ok(host.includes(keyCheck), `host.js must handle keyboard shortcut ${keyCheck}`);
    }

    // #shortcuts-dialog must expose accessible name, light-dismiss, autofocus button, and complete legend.
    const dlgMatch = html.match(/<dialog id="shortcuts-dialog"[\s\S]*?<\/dialog>/);
    assert.ok(dlgMatch, 'index.html must define #shortcuts-dialog');
    const dlg = dlgMatch[0];
    assert.ok(dlg.includes('closedby="any"') && dlg.includes('aria-labelledby="shortcuts-dialog-title"'), 'shortcuts-dialog must support closedby and aria-labelledby');
    assert.ok(dlg.includes('aria-label="Close keyboard shortcuts"'), 'shortcuts-dialog close button must have aria-label');
    assert.ok(dlg.includes('autofocus'), 'shortcuts-dialog must provide an autofocus dismiss button');
    for (const legend of ['<kbd>Space</kbd>', '<kbd>→</kbd>', '<kbd>←</kbd>', '<kbd>N</kbd>', '<kbd>V</kbd>', '<kbd>P</kbd>', '<kbd>+</kbd>', '<kbd>L</kbd>', '<kbd>?</kbd>', '<kbd>Esc</kbd>']) {
      assert.ok(dlg.includes(legend), `shortcuts-dialog must document ${legend}`);
    }

    // analytics.js consent banner supports Escape dismissal.
    assert.ok(analytics.includes("if (e.key === 'Escape' && bannerEl)"), 'analytics.js must dismiss consent banner on Escape');
  });

  it('host/player live-region error states expose assertive alerts, aria-describedby, and aria-invalid', () => {
    const html = readWeb('index.html');
    const host = readWeb('host.js');
    const player = readWeb('player.js');

    // Form errors must expose assertive atomic alert regions linked from inputs via aria-describedby.
    assert.ok(
      html.includes('id="host-error" role="alert" aria-live="assertive" aria-atomic="true"'),
      'index.html #host-error must expose assertive atomic alert region'
    );
    assert.ok(
      html.includes('id="player-error" role="alert" aria-live="assertive" aria-atomic="true"'),
      'index.html #player-error must expose assertive atomic alert region'
    );
    assert.match(html, /id="sheet-url-input"[^>]*aria-describedby="host-error"/, '#sheet-url-input must reference #host-error');
    assert.match(html, /id="join-code-input"[^>]*aria-describedby="player-error"/, '#join-code-input must reference #player-error');
    assert.match(html, /id="join-name-input"[^>]*aria-describedby="player-error"/, '#join-name-input must reference #player-error');

    // host.js and player.js must sync aria-invalid when setting/clearing validation errors.
    assert.ok(host.includes('function setHostError(') && host.includes("setAttribute('aria-invalid', 'true')"), 'host.js must toggle aria-invalid via setHostError');
    assert.ok(player.includes('function setPlayerError(') && player.includes("setAttribute('aria-invalid', 'true')"), 'player.js must toggle aria-invalid via setPlayerError');

    // WS offline banner must escalate to role="alert" aria-live="assertive", while reconnecting stays polite status.
    for (const [name, src] of [['host.js', host], ['player.js', player]]) {
      assert.ok(src.includes("const roleAttr = isOffline ? 'alert' : 'status';"), `${name} must escalate offline WS banner role to alert`);
      assert.ok(src.includes("const liveAttr = isOffline ? 'assertive' : 'polite';"), `${name} must escalate offline WS banner aria-live to assertive`);
      assert.ok(src.includes('class="ws-reconnect-banner" role="${roleAttr}" aria-live="${liveAttr}" aria-atomic="true"'), `${name} WS banner must bind role, aria-live, and aria-atomic`);
    }

    // Host voice error state must escalate #host-voice-status to assertive alert.
    assert.ok(host.includes("statusEl.setAttribute('role', isVoiceErr ? 'alert' : 'status');"), 'host.js must escalate voice error status role to alert');
    assert.ok(host.includes("statusEl.setAttribute('aria-live', isVoiceErr ? 'assertive' : 'polite');"), 'host.js must escalate voice error status aria-live to assertive');

    // Host/player media fallback & pause/reading banners must expose polite live regions.
    assert.ok(host.includes('id="host-qr-fallback" role="status" aria-live="polite" aria-atomic="true"'), 'host QR fallback must expose polite live region');
    assert.ok(host.includes('id="host-img-fallback" role="status" aria-live="polite" aria-atomic="true"'), 'host image fallback must expose polite live region');
    assert.ok(host.includes('id="host-reading-pill" role="status" aria-live="polite"'), 'host reading pill must expose polite live region');
    assert.ok(host.includes('id="host-paused-pill" role="status" aria-live="polite"'), 'host paused pill must expose polite live region');
    assert.ok(player.includes('id="player-img-fallback" role="status" aria-live="polite" aria-atomic="true"'), 'player image fallback must expose polite live region');
    assert.ok(player.includes('class="status-banner bad" role="alert" aria-live="assertive" aria-atomic="true"'), 'player kicked banner must expose assertive atomic alert region');
  });

  it('mobile & keyboard focus a11y: join hints, open-input aria-describedby, focus guards, and phase focus management', () => {
    const html = readWeb('index.html');
    const player = readWeb('player.js');

    // Mobile room-code and nickname inputs prevent autocorrect corruption and declare enterkeyhint.
    assert.match(html, /id="join-code-input"[^>]*autocorrect="off"[^>]*spellcheck="false"[^>]*enterkeyhint="next"/, '#join-code-input must disable autocorrect/spellcheck and set enterkeyhint="next"');
    assert.match(html, /id="join-name-input"[^>]*enterkeyhint="go"/, '#join-name-input must set enterkeyhint="go"');

    // Join validation moves keyboard focus to the first invalid input.
    assert.ok(player.includes('const firstInvalid = !code ? codeInput : nameInput;'), 'joinForm validation must focus the first invalid field');

    // Open-ended input links hint/tolerance via aria-describedby and guards numeric keyboard flags.
    assert.ok(player.includes('const describedBy = hasTol ? \'player-open-hint player-open-tol\' : \'player-open-hint\';'), 'open input must link hint and optional tolerance via aria-describedby');
    assert.ok(player.includes('aria-describedby="${describedBy}"'), 'open input must render aria-describedby');
    assert.ok(player.includes("const numAttrs = isNum ? 'autocapitalize=\"none\" autocorrect=\"off\" spellcheck=\"false\"' : '';"), 'numeric inputs must disable autocapitalize/autocorrect/spellcheck');

    // Whitespace-only submit announces error, sets aria-invalid, and restores focus.
    assert.ok(player.includes("inputEl.setAttribute('aria-invalid', 'true');"), 'empty open answer submit must set aria-invalid');
    assert.ok(player.includes("SQ.announce(t('answer_rejected_empty'));"), 'empty open answer submit must announce error');

    // Open input autofocus cancels on re-render/kick and never steals focus from disabled inputs or open dialogs.
    assert.ok(player.includes('clearTimeout(openFocusTimer);'), 'renderPlayer/KICKED must cancel pending openFocusTimer');
    assert.ok(player.includes("!openInput.disabled && !document.querySelector('dialog[open]')"), 'open input autofocus must guard disabled state and open dialogs');
    assert.ok(player.includes('if (!openInput.isConnected || openInput.disabled || document.querySelector(\'dialog[open]\')) return;'), 'openFocusTimer callback must re-check connectivity, disabled state, and open dialogs');

    // Phase changes, answer lock, and kicked screen keep keyboard focus on a tabindex="-1" heading.
    assert.ok(player.includes('<h1 class="view-title" tabindex="-1">'), 'player phase headings must allow programmatic focus');
    assert.ok(player.includes('<h1 class="player-question-prompt" tabindex="-1">'), 'player question heading must allow programmatic focus');
  });

  it('ARIA toggle/current state parity: sound-toggle, nav quick phases, active nav item, and override chips', () => {
    const html = readWeb('index.html');
    const core = readWeb('core.js');
    const host = readWeb('host.js');

    // Sound toggle exposes aria-pressed in markup and syncControls().
    assert.match(html, /<button[^>]*id="sound-toggle"[^>]*aria-pressed="true"/, 'index.html #sound-toggle must declare initial aria-pressed');
    assert.ok(core.includes("soundBtn.setAttribute('aria-pressed', sOn ? 'true' : 'false');"), 'core.js syncControls must update #sound-toggle aria-pressed');

    // Host navigator quick phase jump buttons expose aria-pressed.
    for (const phase of ['LOBBY', 'LEADERBOARD', 'PODIUM']) {
      assert.ok(
        host.includes(`data-phase="${phase}" aria-pressed="\${s.phase === '${phase}' ? 'true' : 'false'}"`),
        `host.js quick phase button ${phase} must expose aria-pressed`
      );
    }

    // Active question in host navigator drawer declares aria-current="true".
    assert.ok(
      host.includes(`data-goto-idx="\${q.index}"\${isCurrent ? ' aria-current="true"' : ''}`),
      'host.js active nav question button must set aria-current="true"'
    );

    // Open-ended override toggle chips expose aria-pressed.
    assert.ok(
      host.includes(`data-override-next="\${a.correct ? '0' : '1'}" aria-pressed="\${a.correct ? 'true' : 'false'}"`),
      'host.js open-override-btn chips must expose aria-pressed'
    );
  });

  it('focus recovery and fatal WS close session cleanup across core.js, host.js, and player.js', () => {
    const core = readWeb('core.js');
    const host = readWeb('host.js');
    const player = readWeb('player.js');

    // Runtime test: trapFocusInContainer redirects focus back inside when activeElement is outside container.
    const noop = () => {};
    const makeEl = () => ({
      classList: { toggle: noop, add: noop, remove: noop, contains: () => false },
      setAttribute: noop,
      getAttribute: () => '',
      addEventListener: noop,
      removeAttribute: noop,
      querySelectorAll: () => [],
      textContent: '',
      innerHTML: '',
    });
    let activeEl = null;
    const sandbox = {
      window: {
        location: { href: 'http://localhost:8080/host', origin: 'http://localhost:8080', search: '' },
        addEventListener: noop,
        dispatchEvent: noop,
        matchMedia: () => ({ matches: false, addEventListener: noop }),
      },
      document: {
        documentElement: { lang: 'en', setAttribute: noop, getAttribute: () => 'dark', removeAttribute: noop },
        get activeElement() { return activeEl; },
        getElementById: () => makeEl(),
        querySelector: () => makeEl(),
        querySelectorAll: () => [],
        createElement: () => makeEl(),
      },
      navigator: { language: 'en-US' },
      localStorage: { getItem: () => null, setItem: noop, removeItem: noop },
      sessionStorage: { getItem: () => null, setItem: noop, removeItem: noop },
      HTMLDialogElement: { prototype: { closedBy: '' } },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      URL,
      Image: class {},
      setTimeout,
      clearTimeout,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);

    const SQ = sandbox.window.SheetQuiz;
    const focusLog = [];
    const mkBtn = (id) => ({ id, offsetParent: {}, classList: { contains: () => false }, focus: () => focusLog.push(id) });
    const first = mkBtn('first');
    const last = mkBtn('last');
    const outside = mkBtn('outside');
    const container = { querySelectorAll: () => [first, last] };
    let prevented = 0;

    // Focus escaped outside container -> Tab moves to first, Shift+Tab moves to last.
    activeEl = outside;
    SQ.trapFocusInContainer({ key: 'Tab', shiftKey: false, preventDefault: () => prevented++ }, container);
    assert.equal(prevented, 1);
    assert.deepEqual(focusLog, ['first']);
    SQ.trapFocusInContainer({ key: 'Tab', shiftKey: true, preventDefault: () => prevented++ }, container);
    assert.equal(prevented, 2);
    assert.deepEqual(focusLog, ['first', 'last']);

    // Dialog close handlers guard detached trigger elements before restoring focus.
    assert.ok(core.includes('lastLightboxTrigger.isConnected !== false'), 'imageLightbox must guard detached trigger on close');
    assert.ok(core.includes('lastShortcutsTrigger.isConnected !== false'), 'shortcutsDialog must guard detached trigger on close');
    assert.ok(host.includes('opener.isConnected !== false'), 'openMergePlayerDialog must guard detached opener on close');
    assert.ok(host.includes("const fallback = document.getElementById('host-next-btn');"), 'openMergePlayerDialog must fall back to host-next-btn if opener detached');

    // Host drawer and roster re-renders preserve keyboard focus.
    assert.ok(host.includes('savedQuickFocus') && host.includes('savedListFocus'), 'host.js renderNavDrawer must preserve focus across re-renders');
    assert.ok(host.includes('savedRosterFocus'), 'host.js renderLobbyRoster must preserve focus across re-renders');
    assert.ok(host.includes("else if (!navOpen && drawer && drawer.contains(document.activeElement) && tab)"), 'host.js setNavOpen must move focus off inert drawer');
    assert.ok(host.includes("drawer.contains(document.activeElement) || !document.querySelector('dialog[open]')"), 'host.js Tab trap must recover focus when mobile drawer is open');

    // Fatal WS close guards empty roomCode, cleans timers/session, and avoids dead retry buttons.
    assert.ok(host.includes('if (!roomCode) return;'), 'host.js connectWS must guard empty roomCode');
    assert.ok(player.includes('if (!roomCode) return;'), 'player.js connectWS must guard empty roomCode');
    assert.ok(host.includes('clearReadingTimers();\n        cancelAnimationFrame(timerRaf);\n        SQ.clearSession();'), 'host.js fatal close must clear timers and session');
    assert.ok(player.includes('cancelAnimationFrame(timerRaf);\n        clearTimeout(openFocusTimer);\n        clearTimeout(reconnectTimer);\n        SQ.clearSession(roomCode);'), 'player.js fatal close must clear timers and session');
    assert.ok(host.includes("const retryBtn = roomCode\n      ? `<button type=\"button\" class=\"btn btn-secondary btn-compact\" id=\"host-ws-retry-btn\">"), 'host.js must omit retry button when roomCode is cleared');
    assert.ok(player.includes("const retryBtn = roomCode\n      ? `<button type=\"button\" class=\"btn btn-secondary btn-compact\" id=\"player-ws-retry-btn\">"), 'player.js must omit retry button when roomCode is cleared');
    assert.ok(host.includes("clearTimeout(reconnectTimer);\n        clearReadingTimers();\n        cancelAnimationFrame(timerRaf);"), 'host.js reset button must clear pending timers before leaving');
  });

  it('hardening edge cases: control-char sanitization, reconnect ceiling, prototype-safe sessions, and malformed WS JSON guards', async () => {
    const noop = () => {};
    const makeStorage = () => {
      const map = new Map();
      return {
        getItem: (k) => (map.has(k) ? map.get(k) : null),
        setItem: (k, v) => map.set(k, String(v)),
        removeItem: (k) => map.delete(k),
      };
    };
    const makeEl = () => ({
      classList: { toggle: noop, add: noop, remove: noop, contains: () => false },
      setAttribute: noop,
      getAttribute: () => '',
      addEventListener: noop,
      removeAttribute: noop,
      querySelectorAll: () => [],
      textContent: '',
      innerHTML: '',
    });

    const localStore = makeStorage();
    const sessionStore = makeStorage();
    const createdSockets = [];
    class FakeWS {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSED = 3;
      constructor(url) {
        this.url = url;
        this.readyState = FakeWS.CONNECTING;
        this.listeners = new Map();
        createdSockets.push(this);
      }
      addEventListener(type, fn) {
        const list = this.listeners.get(type) || [];
        list.push(fn);
        this.listeners.set(type, list);
      }
      dispatch(type, ev = {}) {
        for (const fn of [...(this.listeners.get(type) || [])]) fn(ev);
      }
      send() {}
      close() { this.readyState = FakeWS.CLOSED; }
      simulateOpen() { this.readyState = FakeWS.OPEN; this.dispatch('open'); }
      simulateMessage(data) { this.dispatch('message', { data }); }
    }

    const sandbox = {
      window: {
        location: { href: 'https://quiz.netdev.be/host', origin: 'https://quiz.netdev.be', protocol: 'https:', hostname: 'quiz.netdev.be', pathname: '/host', search: '' },
        addEventListener: noop,
        dispatchEvent: noop,
        matchMedia: () => ({ matches: false, addEventListener: noop }),
      },
      document: {
        documentElement: { lang: 'en', setAttribute: noop, getAttribute: () => 'dark', removeAttribute: noop },
        getElementById: () => makeEl(),
        querySelector: () => makeEl(),
        querySelectorAll: () => [],
        createElement: () => makeEl(),
      },
      navigator: { language: 'en-US' },
      localStorage: localStore,
      sessionStorage: sessionStore,
      HTMLDialogElement: { prototype: { closedBy: '' } },
      CustomEvent: class { constructor(type, init) { this.type = type; this.detail = init?.detail; } },
      WebSocket: FakeWS,
      URL,
      Uint8Array,
      DataView,
      ArrayBuffer,
      Image: class {},
      fetch: async () => ({
        ok: true,
        json: async () => ({ gemini_live_enabled: true, model: 'gemini-4-live', default_voice: 'Puck', available_voices: ['Puck'], sample_rate: 24000 }),
      }),
      setTimeout,
      clearTimeout,
      setInterval: () => 1,
      clearInterval: noop,
    };
    sandbox.window.window = sandbox.window;
    vm.createContext(sandbox);
    vm.runInContext(readWeb('i18n.js'), sandbox);
    vm.runInContext(readWeb('sound.js'), sandbox);
    vm.runInContext(readWeb('core.js'), sandbox);
    vm.runInContext(readWeb('voice.js'), sandbox);

    const { SheetQuiz: SQ, SheetQuizVoice: voice } = sandbox.window;

    // Control characters stripped by esc() while preserving tab/newline/CR.
    assert.equal(SQ.esc('A\x00\x07\x1b\x7fB\t\nC'), 'AB\t\nC');

    // Control characters rejected by safeImageUrl() including GCS URLs.
    assert.equal(SQ.safeImageUrl('https://storage.googleapis.com/bkt/a\x00.png'), '');
    assert.equal(SQ.safeImageUrl('https://example.com/a\nb.png'), '');

    // reconnectDelayWithJitter strictly respects maxDelay and non-finite/negative inputs.
    for (let i = 0; i < 20; i++) {
      const capped = SQ.reconnectDelayWithJitter(50000, 4000);
      assert.ok(Number.isFinite(capped.waitMs) && capped.waitMs >= 3000 && capped.waitMs <= 4000, `unexpected waitMs=${capped.waitMs}`);
      assert.equal(capped.nextDelay, 4000);
    }
    const inf = SQ.reconnectDelayWithJitter(Infinity, 5000);
    assert.ok(Number.isFinite(inf.waitMs) && inf.waitMs <= 5000 && inf.nextDelay <= 5000);
    const negCap = SQ.reconnectDelayWithJitter(1000, -50);
    assert.ok(negCap.waitMs >= 750 && negCap.waitMs <= 1250 && negCap.nextDelay === 2000);

    // Prototype-pollution resilience in session storage helpers.
    localStore.setItem('sheetquiz_player_sessions', '{"__proto__":{"token":"evil"},"constructor":{"token":"evil"},"GOOD":{"token":"ok-tok"},"BAD":{"token":123},"FUTURE":{"token":"x","savedAt":null}}');
    assert.equal(SQ.loadSession('__proto__'), null);
    assert.equal(SQ.loadSession('constructor'), null);
    assert.equal(SQ.loadSession('toString'), null);
    assert.equal(SQ.loadSession('BAD'), null);
    assert.equal(SQ.loadSession('GOOD').token, 'ok-tok');
    localStore.setItem('sheetquiz_player_sessions', '["not-an-object"]');
    assert.equal(SQ.loadSession('GOOD'), null);
    sessionStore.setItem('sheetquiz_session', '"string-session"');
    assert.equal(SQ.loadSession('GOOD'), null);

    // trapFocusInContainer handles null event safely.
    assert.doesNotThrow(() => SQ.trapFocusInContainer(null, { querySelectorAll: () => [] }));

    // host.js, player.js, and voice.js guard non-object WS JSON payloads.
    for (const file of ['host.js', 'player.js', 'voice.js']) {
      assert.ok(readWeb(file).includes("if (!msg || typeof msg !== 'object') return;"), `${file} must ignore non-object WS JSON payloads`);
    }

    // voice.js handles JSON null, non-string TRANSCRIPT.text, and non-string ERROR.error without throwing.
    voice.setRoom('TEST', 'tok-1');
    const p = voice.speakQuestion({ type: 'mcq', prompt: 'Q?', options: ['A', 'B'] }, 0, 1, 'en');
    for (let i = 0; i < 20 && createdSockets.length === 0; i++) await Promise.resolve();
    const sock = createdSockets[0];
    sock.simulateOpen();
    await p;
    assert.doesNotThrow(() => {
      sock.simulateMessage('null');
      sock.simulateMessage('123');
      sock.simulateMessage(JSON.stringify({ type: 'SPEAKING_START', request_id: 1 }));
      sock.simulateMessage(JSON.stringify({ type: 'TRANSCRIPT', text: 42, request_id: 1 }));
      sock.simulateMessage(JSON.stringify({ type: 'ERROR', error: { nested: true } }));
    });
    assert.equal(voice.getState().transcript, '');
    assert.equal(voice.getState().state, 'idle');
  });
});
