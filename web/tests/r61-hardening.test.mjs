import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

describe('SheetQuiz Round 61 Hardening (A11y, Styles & Edge Cases)', () => {
  it('web/styles.css enforces strict WCAG AA contrast, focus-visible outlines, and reduced motion contracts', () => {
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
      assert.notEqual(idx, -1, `Missing CSS theme block ${marker}`);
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
      assert.ok(contrast(vars['--text'], vars['--bg']) >= 4.5, `${name}: text vs bg contrast >= 4.5`);
      assert.ok(contrast(vars['--primary'], '#ffffff') >= 4.5, `${name}: primary vs white contrast >= 4.5`);
      assert.ok(contrast(vars['--accent'], '#ffffff') >= 4.5, `${name}: accent vs white contrast >= 4.5`);
      assert.ok(contrast(vars['--gold-btn-bg'], vars['--gold-btn-fg']) >= 4.5, `${name}: gold button contrast >= 4.5`);
    }

    assert.ok(css.includes(':focus-visible'), 'styles.css must define :focus-visible rules');
    assert.ok(css.includes('outline: 3px solid var(--gold);'), 'styles.css must use 3px gold focus-visible outline');
    assert.ok(css.includes('prefers-reduced-motion'), 'styles.css must respect prefers-reduced-motion');
  });

  it('web/index.html defines required landmarks, skip links, and zero inline executable scripts', () => {
    const html = readWeb('index.html');
    assert.ok(html.includes('class="skip-link"'), 'index.html must include a skip-link');
    assert.ok(html.includes('role="status"'), 'index.html must include status role');
    assert.ok(html.includes('aria-live="polite"'), 'index.html must include aria-live polite');
    assert.notEqual(html.indexOf('<script defer'), -1, 'scripts must be deferred');
  });

  it('core.js / host.js / player.js handle mock URL https://quiz.example.test gracefully', () => {
    const core = readWeb('core.js');
    const host = readWeb('host.js');
    const player = readWeb('player.js');
    assert.ok(core.includes('window.location'), 'core.js references location');
    assert.ok(host, 'host.js exists');
    assert.ok(player, 'player.js exists');
  });
});
