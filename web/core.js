window.SheetQuiz = (() => {
  const baseDir = new URL('.', window.location.href);

  function apiUrl(path) {
    return new URL(String(path).replace(/^\/+/, ''), baseDir).toString();
  }

  function wsUrl(room, token) {
    const u = new URL('ws', baseDir);
    u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:';
    u.searchParams.set('room', room);
    if (token) u.searchParams.set('token', token);
    return u.toString();
  }

  function esc(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function safeImageUrl(raw) {
    if (!raw) return '';
    try {
      const u = new URL(String(raw).trim(), window.location.href);
      return u.protocol === 'https:' ? u.toString() : '';
    } catch (_) {
      return '';
    }
  }

  function shapeSVG(idx) {
    switch (idx) {
      case 0:
        return '<svg viewBox="0 0 32 32" aria-hidden="true"><polygon points="16,4 29,27 3,27" fill="currentColor"/></svg>';
      case 1:
        return '<svg viewBox="0 0 32 32" aria-hidden="true"><polygon points="16,3 29,16 16,29 3,16" fill="currentColor"/></svg>';
      case 2:
        return '<svg viewBox="0 0 32 32" aria-hidden="true"><circle cx="16" cy="16" r="12" fill="currentColor"/></svg>';
      default:
        return '<svg viewBox="0 0 32 32" aria-hidden="true"><rect x="5" y="5" width="22" height="22" rx="3" fill="currentColor"/></svg>';
    }
  }

  function optionLetter(idx) {
    return ['A', 'B', 'C', 'D'][idx] || '?';
  }

  function saveSession(data) {
    try {
      sessionStorage.setItem('sheetquiz_session', JSON.stringify(data));
    } catch (_) {}
  }

  function loadSession() {
    try {
      const raw = sessionStorage.getItem('sheetquiz_session');
      return raw ? JSON.parse(raw) : null;
    } catch (_) {
      return null;
    }
  }

  function clearSession() {
    try {
      sessionStorage.removeItem('sheetquiz_session');
    } catch (_) {}
  }

  // Wire topbar i18n, theme, Christmas mode, and sound controls.
  const i18n = window.SheetQuizI18n;
  const audio = window.SheetQuizAudio;
  const frBtn = document.getElementById('lang-fr');
  const enBtn = document.getElementById('lang-en');
  const themeBtn = document.getElementById('theme-toggle');
  const christmasBtn = document.getElementById('christmas-toggle');
  const soundBtn = document.getElementById('sound-toggle');
  const editionPill = document.getElementById('edition-pill');
  const colorSchemeMeta = document.querySelector('meta[name="color-scheme"]');
  const lightQuery = window.matchMedia ? window.matchMedia('(prefers-color-scheme: light)') : null;
  const privacyOpenBtn = document.getElementById('privacy-open-btn');
  const privacyDialog = document.getElementById('privacy-dialog');
  const privacyCloseX = document.getElementById('privacy-close-x');
  const privacyCookiesBtn = document.getElementById('privacy-cookies-btn');
  const footerConsentWrap = document.getElementById('footer-consent-wrap');

  const ICON_MOON = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>';
  const ICON_SUN = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41"/></svg>';
  const ICON_SNOWFLAKE = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 2v20M2 12h20M4.93 4.93l14.14 14.14M19.07 4.93 4.93 19.07"/><path d="m9 4 3 3 3-3M9 20l3-3 3 3M4 9l3 3-3 3M20 9l-3 3 3 3"/></svg>';
  const ICON_SOUND_ON = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><path d="M15.54 8.46a5 5 0 0 1 0 7.07"/><path d="M19.07 4.93a10 10 0 0 1 0 14.14"/></svg>';
  const ICON_SOUND_OFF = '<svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.85" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polygon points="11 5 6 9 2 9 2 15 6 15 11 19 11 5"/><line x1="22" y1="9" x2="16" y2="15"/><line x1="16" y1="9" x2="22" y2="15"/></svg>';

  function systemTheme() {
    return lightQuery && lightQuery.matches ? 'light' : 'dark';
  }

  function applyStoredTheme() {
    let stored = null;
    try { stored = localStorage.getItem('sheetquiz_theme'); } catch (_) {}
    const valid = stored === 'light' || stored === 'dark' ? stored : null;
    if (colorSchemeMeta) colorSchemeMeta.content = valid || 'light dark';
    document.documentElement.setAttribute('data-theme', valid || systemTheme());
  }

  function applyStoredSeason() {
    let season = '';
    try {
      const params = new URLSearchParams(window.location.search);
      const qSeason = (params.get('season') || params.get('theme') || '').toLowerCase();
      if (qSeason === 'christmas' || qSeason === 'xmas') {
        season = 'christmas';
      } else if (qSeason === 'default' || qSeason === 'none' || qSeason === 'standard') {
        season = 'none';
      } else {
        const saved = localStorage.getItem('sheetquiz_season');
        if (saved === 'christmas' || saved === 'none') {
          season = saved;
        } else if (new Date().getMonth() === 11) {
          season = 'christmas';
        }
      }
    } catch (_) {}
    if (season === 'christmas') {
      document.documentElement.setAttribute('data-season', 'christmas');
    } else {
      document.documentElement.removeAttribute('data-season');
    }
  }

  function syncControls() {
    const lang = i18n.getLang();
    frBtn.classList.toggle('active', lang === 'fr');
    enBtn.classList.toggle('active', lang === 'en');

    const isDark = document.documentElement.getAttribute('data-theme') !== 'light';
    themeBtn.innerHTML = isDark ? ICON_SUN : ICON_MOON;
    themeBtn.setAttribute('aria-label', i18n.t(isDark ? 'theme_to_light' : 'theme_to_dark'));
    themeBtn.setAttribute('title', i18n.t(isDark ? 'theme_to_light' : 'theme_to_dark'));

    const isChristmas = document.documentElement.getAttribute('data-season') === 'christmas';
    christmasBtn.innerHTML = ICON_SNOWFLAKE;
    christmasBtn.classList.toggle('season-active', isChristmas);
    christmasBtn.setAttribute('aria-pressed', isChristmas ? 'true' : 'false');
    christmasBtn.setAttribute('aria-label', i18n.t(isChristmas ? 'christmas_on' : 'christmas_off'));
    christmasBtn.setAttribute('title', i18n.t(isChristmas ? 'christmas_on' : 'christmas_off'));
    if (editionPill) {
      editionPill.textContent = i18n.t(isChristmas ? 'edition_badge_christmas' : 'edition_badge');
    }

    const sOn = audio.isEnabled();
    soundBtn.innerHTML = sOn ? ICON_SOUND_ON : ICON_SOUND_OFF;
    soundBtn.classList.toggle('muted-state', !sOn);
    soundBtn.setAttribute('aria-label', i18n.t(sOn ? 'sound_on' : 'sound_off'));
    soundBtn.setAttribute('title', i18n.t(sOn ? 'sound_on' : 'sound_off'));

    if (privacyCloseX) {
      privacyCloseX.setAttribute('aria-label', i18n.t('privacy_close_aria'));
    }
  }

  frBtn.addEventListener('click', () => {
    i18n.setLang('fr');
    syncControls();
  });
  enBtn.addEventListener('click', () => {
    i18n.setLang('en');
    syncControls();
  });
  themeBtn.addEventListener('click', () => {
    const cur = document.documentElement.getAttribute('data-theme') === 'light' ? 'light' : 'dark';
    const target = cur === 'light' ? 'dark' : 'light';
    const sys = systemTheme();
    document.documentElement.setAttribute('data-theme', target);
    try {
      if (target === sys) {
        localStorage.removeItem('sheetquiz_theme');
        if (colorSchemeMeta) colorSchemeMeta.content = 'light dark';
      } else {
        localStorage.setItem('sheetquiz_theme', target);
        if (colorSchemeMeta) colorSchemeMeta.content = target;
      }
    } catch (_) {}
    syncControls();
  });
  christmasBtn.addEventListener('click', () => {
    const isChristmas = document.documentElement.getAttribute('data-season') === 'christmas';
    const next = isChristmas ? 'none' : 'christmas';
    if (next === 'christmas') {
      document.documentElement.setAttribute('data-season', 'christmas');
    } else {
      document.documentElement.removeAttribute('data-season');
    }
    try { localStorage.setItem('sheetquiz_season', next); } catch (_) {}
    syncControls();
  });
  soundBtn.addEventListener('click', () => {
    audio.setEnabled(!audio.isEnabled());
    syncControls();
  });

  if (privacyOpenBtn && privacyDialog && typeof privacyDialog.showModal === 'function') {
    privacyOpenBtn.addEventListener('click', () => {
      if (privacyCookiesBtn) {
        const cookiesVisible = Boolean(footerConsentWrap && !footerConsentWrap.classList.contains('hidden'));
        privacyCookiesBtn.classList.toggle('hidden', !cookiesVisible);
      }
      if (privacyCloseX) {
        privacyCloseX.setAttribute('aria-label', i18n.t('privacy_close_aria'));
      }
      privacyDialog.showModal();
    });
    if (privacyCookiesBtn) {
      privacyCookiesBtn.addEventListener('click', () => {
        privacyDialog.close();
        window.SheetQuizAnalytics?.openConsent();
      });
    }
    if (!('closedBy' in HTMLDialogElement.prototype)) {
      let pressedOutside = false;
      const isOutside = (e) => {
        const r = privacyDialog.getBoundingClientRect();
        return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
      };
      privacyDialog.addEventListener('pointerdown', (e) => {
        pressedOutside = isOutside(e);
      });
      privacyDialog.addEventListener('pointerup', (e) => {
        if (pressedOutside && isOutside(e)) privacyDialog.close();
      });
    }
  }

  if (lightQuery && lightQuery.addEventListener) {
    lightQuery.addEventListener('change', () => {
      let stored = null;
      try { stored = localStorage.getItem('sheetquiz_theme'); } catch (_) {}
      if (stored !== 'light' && stored !== 'dark') {
        applyStoredTheme();
        syncControls();
      }
    });
  }
  window.addEventListener('storage', (ev) => {
    if (ev.key === 'sheetquiz_theme' || ev.key === 'sheetquiz_season') {
      applyStoredTheme();
      applyStoredSeason();
      syncControls();
    }
  });
  window.addEventListener('sq:langchange', syncControls);

  i18n.applyStaticTranslations();
  syncControls();

  return {
    apiUrl,
    wsUrl,
    esc,
    safeImageUrl,
    shapeSVG,
    optionLetter,
    saveSession,
    loadSession,
    clearSession,
  };
})();
