import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

function hexToLuminance(hex) {
  const clean = hex.replace('#', '');
  const full = clean.length === 3
    ? clean.split('').map((c) => c + c).join('')
    : clean;
  const r = parseInt(full.slice(0, 2), 16) / 255;
  const g = parseInt(full.slice(2, 4), 16) / 255;
  const b = parseInt(full.slice(4, 6), 16) / 255;
  const lin = (c) => (c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4);
  return 0.2126 * lin(r) + 0.7152 * lin(g) + 0.0722 * lin(b);
}

function contrastRatio(a, b) {
  const la = hexToLuminance(a);
  const lb = hexToLuminance(b);
  const lighter = Math.max(la, lb);
  const darker = Math.min(la, lb);
  return (lighter + 0.05) / (darker + 0.05);
}

function extractVars(css, selector) {
  const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const re = new RegExp(`${escaped}\\s*\\{([^}]+)\\}`, 'm');
  const match = css.match(re);
  assert.ok(match, `missing CSS block for ${selector}`);
  const vars = {};
  for (const m of match[1].matchAll(/(--[a-z0-9-]+)\s*:\s*([^;]+);/gi)) {
    vars[m[1]] = m[2].trim();
  }
  return vars;
}

describe('SheetQuiz R64 Deep-Audit Hardening', () => {
  it('web/styles.css .btn-gold uses theme tokens without hardcoded background override and meets WCAG AA on default + hover in all 4 themes', () => {
    const css = readWeb('styles.css');

    // Strip comments to inspect real declarations.
    const stripped = css.replace(/\/\*[\s\S]*?\*\//g, '');
    const btnGoldBlocks = [...stripped.matchAll(/\.btn-gold(?::hover:not\(:disabled\))?\s*\{([^}]+)\}/g)];
    assert.ok(btnGoldBlocks.length >= 2, 'styles.css must define .btn-gold and .btn-gold:hover:not(:disabled)');

    for (const m of btnGoldBlocks) {
      assert.equal(
        /background(?:-color)?\s*:\s*#[0-9a-f]{3,8}/i.test(m[1]),
        false,
        `.btn-gold must not hardcode a hex background override (found: ${m[0]})`
      );
    }
    assert.match(stripped, /\.btn-gold\s*\{[^}]*background:\s*var\(--gold-btn-bg\);[^}]*color:\s*var\(--gold-btn-fg\);/s);
    assert.match(stripped, /\.btn-gold:hover:not\(:disabled\)\s*\{[^}]*background:\s*var\(--gold-btn-hover\);/s);

    const themes = [
      { name: 'dark', selector: ':root,\n[data-theme="dark"]' },
      { name: 'light', selector: '[data-theme="light"]' },
      { name: 'dark-christmas', selector: '[data-theme="dark"][data-season="christmas"]' },
      { name: 'light-christmas', selector: '[data-theme="light"][data-season="christmas"]' },
    ];
    for (const theme of themes) {
      const vars = extractVars(css, theme.selector);
      const defRatio = contrastRatio(vars['--gold-btn-bg'], vars['--gold-btn-fg']);
      const hoverRatio = contrastRatio(vars['--gold-btn-hover'], vars['--gold-btn-fg']);
      assert.ok(
        defRatio >= 4.5,
        `${theme.name} .btn-gold default contrast ${defRatio.toFixed(2)}:1 < 4.5:1`
      );
      assert.ok(
        hoverRatio >= 4.5,
        `${theme.name} .btn-gold hover contrast ${hoverRatio.toFixed(2)}:1 < 4.5:1`
      );
    }
  });

  it('web/styles.css disables all non-snowflake transitions and animations under prefers-reduced-motion: reduce', () => {
    const css = readWeb('styles.css').replace(/\/\*[\s\S]*?\*\//g, '');
    const reduceMatch = css.match(/@media\s*\(prefers-reduced-motion:\s*reduce\)\s*\{([\s\S]*?)\n\}/);
    assert.ok(reduceMatch, 'styles.css must contain @media (prefers-reduced-motion: reduce)');
    const reduceBody = reduceMatch[1];

    // Check explicit footer link/consent transition suppression.
    assert.ok(
      reduceBody.includes('.site-footer .footer-link'),
      'prefers-reduced-motion must disable transitions on .site-footer .footer-link'
    );
    assert.ok(
      reduceBody.includes('.footer-consent-btn'),
      'prefers-reduced-motion must disable transitions on .footer-consent-btn'
    );

    const transitionNoneMatch = reduceBody.match(/([\s\S]*?)\{\s*transition:\s*none;\s*\}/);
    assert.ok(transitionNoneMatch, 'prefers-reduced-motion must contain a transition: none block');
    const disabledTransitionSelectors = new Set(
      transitionNoneMatch[1]
        .replace(/[\s\S]*\}/, '')
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
    );

    const animationNoneMatch = reduceBody.match(/([^{}]+)\{\s*animation:\s*none;\s*\}/);
    assert.ok(animationNoneMatch, 'prefers-reduced-motion must contain an animation: none block');
    const disabledAnimationSelectors = new Set(
      animationNoneMatch[1]
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean)
    );

    // Every selector in the stylesheet that declares a transition must appear in the reduced-motion list.
    for (const m of css.matchAll(/([^{}]+)\{([^{}]*transition:\s*(?!none\b)[^;]+;[^{}]*)\}/g)) {
      const selList = m[1].split(',').map((s) => s.trim().replace(/\.open$/, '')).filter(Boolean);
      for (const sel of selList) {
        if (sel.startsWith('@')) continue;
        assert.ok(
          disabledTransitionSelectors.has(sel),
          `selector "${sel}" declares a transition but is missing from prefers-reduced-motion transition: none`
        );
      }
    }

    // Every selector declaring an animation (outside snowflakes which is display:none !important) must be disabled.
    for (const m of css.matchAll(/([^{}]+)\{([^{}]*animation:\s*(?!none\b)[^;]+;[^{}]*)\}/g)) {
      const selList = m[1].split(',').map((s) => s.trim()).filter(Boolean);
      for (const sel of selList) {
        if (sel.includes('.snowflakes') || sel.startsWith('@')) continue;
        assert.ok(
          disabledAnimationSelectors.has(sel),
          `selector "${sel}" declares an animation but is missing from prefers-reduced-motion animation: none`
        );
      }
    }
  });

  it('web/styles.css maintains visible :focus-visible outlines across interactive controls', () => {
    const css = readWeb('styles.css');
    for (const needle of [
      ':focus-visible {',
      '.pad-btn:focus-visible {',
      '.field input:focus-visible {',
      '.site-footer .footer-link:focus-visible,',
      '.footer-consent-btn:focus-visible {',
      '.cookie-banner-btn:focus-visible {',
    ]) {
      assert.ok(css.includes(needle), `styles.css missing focus-visible rule: ${needle}`);
    }
  });

  it('web/embed.go, web/ directory, and web/index.html local assets have 1:1 parity', () => {
    const embedGo = readWeb('embed.go');
    const embedMatch = embedGo.match(/\/\/go:embed\s+([^\n]+)/);
    assert.ok(embedMatch, 'embed.go must contain //go:embed directive');
    const embedded = new Set(embedMatch[1].trim().split(/\s+/));

    const disk = new Set(
      fs.readdirSync(webDir, { withFileTypes: true })
        .filter((e) => !e.isDirectory() && !e.name.endsWith('.go'))
        .map((e) => e.name)
    );

    for (const name of disk) {
      assert.ok(embedded.has(name), `web/${name} exists on disk but is missing from web/embed.go`);
    }
    for (const name of embedded) {
      assert.ok(disk.has(name), `web/embed.go lists ${name} which does not exist on disk`);
    }

    const indexHtml = readWeb('index.html');
    for (const m of indexHtml.matchAll(/(?:src|href)="\.\/([^"?#]+)"/g)) {
      assert.ok(embedded.has(m[1]), `index.html references ./${m[1]} missing from web/embed.go`);
    }
  });
});
