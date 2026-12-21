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

  it('index.html has zero inline executable scripts, CC BY-NC-SA 4.0 license, and h2 dialog title', () => {
    const html = readWeb('index.html');
    const inlineScripts = [...html.matchAll(/<script(?![^>]*\bsrc=)[^>]*>([\s\S]*?)<\/script>/gi)]
      .filter((m) => m[1].trim().length > 0);
    assert.equal(inlineScripts.length, 0, 'index.html must not contain inline scripts (strict CSP)');
    assert.ok(html.includes('CC BY-NC-SA 4.0'), 'License must be CC BY-NC-SA 4.0');
    assert.ok(html.includes('<h2 id="privacy-dialog-title"'), 'Privacy dialog title must be h2');
    assert.ok(html.includes('id="live-announcer"'), 'Compact live-announcer region must be present');
    assert.ok(!html.includes('<section id="view-host" class="view hidden" aria-live="polite"'), 'Host view must not spam aria-live');
  });

  it('analytics.js defaults consent to denied (explicit opt-in) and uses subpath-safe host detection', () => {
    const src = readWeb('analytics.js');
    assert.ok(src.includes("setCookie(CONSENT_COOKIE, 'denied', CONSENT_DAYS)"), 'Consent must default to denied');
    assert.ok(!src.includes("setCookie(CONSENT_COOKIE, 'granted', CONSENT_DAYS);\n    }\n    bootGtag()"), 'Must not auto-grant consent');
    assert.ok(src.includes("/(?:^|\\/)host\\/?$/.test(p)"), 'resolvePageContext must be subpath-safe');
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
});
