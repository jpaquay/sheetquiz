window.SheetQuiz = (() => {
  const baseDir = new URL('.', window.location.href);

  function safeString(val) {
    if (val === null || val === undefined || typeof val === 'symbol') return '';
    try {
      return String(val);
    } catch (_) {
      return '';
    }
  }

  function apiUrl(path) {
    const cleaned = safeString(path)
      .replace(/[\u0000-\u001f\u007f]/g, '')
      .replace(/^\/+/, '');
    try {
      const u = new URL(cleaned, baseDir);
      if (u.origin !== baseDir.origin || (u.protocol !== 'http:' && u.protocol !== 'https:')) {
        return baseDir.toString();
      }
      return u.toString();
    } catch (_) {
      return baseDir.toString();
    }
  }

  function wsUrl(room, token, role) {
    const u = new URL('ws', baseDir);
    u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:';
    u.searchParams.set('room', safeString(room));
    role = safeString(role);
    if (role) u.searchParams.set('role', role);
    if (token) u.searchParams.set('token', safeString(token));
    return u.toString();
  }

  function esc(str) {
    return safeString(str)
      .replace(/[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f\u202a-\u202e\u2066-\u2069]/g, '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  const MAX_IMAGE_URL_LEN = 4096;
  const DRIVE_FILE_PATH_RE = /^\/file\/(?:u\/\d+\/)?d\/([a-zA-Z0-9_-]{10,})(?:\/|$)/;
  const DRIVE_FILE_ID_RE = /^[a-zA-Z0-9_-]{10,}$/;
  const DRIVE_SIZE_RE = /^[a-z0-9-]+$/i;
  const LH3_DRIVE_PATH_RE = /^\/d\/([a-zA-Z0-9_-]{10,})(?:=|$|\/)/;
  const IMAGE_FORMULA_RE = /^=\s*image\s*\(\s*(?:"([^"]+)"|'([^']+)')\s*(?:,.*)?\)$/is;

  function unwrapImageInput(raw) {
    let s = safeString(raw).trim();
    if (!s || s.length > MAX_IMAGE_URL_LEN) return '';
    if (s.length >= 2) {
      const first = s[0];
      const last = s[s.length - 1];
      if ((first === '<' && last === '>') || (first === '"' && last === '"') || (first === "'" && last === "'")) {
        s = s.slice(1, -1).trim();
      }
    }
    const m = s.match(IMAGE_FORMULA_RE);
    if (m) s = (m[1] || m[2] || '').trim();
    if (/^gs:\/\//i.test(s)) {
      const rest = s.slice(5);
      const slash = rest.indexOf('/');
      if (slash > 0 && slash < rest.length - 1) {
        return `https://storage.googleapis.com/${rest.slice(0, slash)}/${rest.slice(slash + 1)}`;
      }
    }
    return s;
  }

  function safeImageUrl(raw) {
    const cleaned = unwrapImageInput(raw);
    if (!cleaned || /[\u0000-\u001f\u007f]/.test(cleaned)) return '';
    try {
      const u = new URL(cleaned, window.location.href);
      if (u.username || u.password) return '';
      const isSameOrigin = (u.protocol === 'http:' || u.protocol === 'https:') && u.origin === window.location.origin;
      if (u.protocol !== 'https:' && !isSameOrigin) return '';
      const host = u.hostname.toLowerCase();
      if (host === 'storage.googleapis.com') {
        return u.protocol === 'https:' || isSameOrigin ? cleaned : '';
      }
      if (host === 'storage.cloud.google.com') {
        if (!u.searchParams.has('X-Goog-Signature') && !u.searchParams.has('Signature')) {
          u.protocol = 'https:';
          u.hostname = 'storage.googleapis.com';
          u.searchParams.delete('authuser');
          return u.toString();
        }
        return u.toString();
      }
      if (host === 'drive.google.com' || host === 'www.drive.google.com' || host === 'drive.usercontent.google.com') {
        let id = '';
        const pm = u.pathname.match(DRIVE_FILE_PATH_RE);
        if (pm) {
          id = pm[1];
        } else {
          const pLower = u.pathname.toLowerCase();
          if (pLower === '/open' || pLower === '/uc' || pLower === '/download' || pLower === '/thumbnail') {
            const cand = (u.searchParams.get('id') || '').trim();
            if (DRIVE_FILE_ID_RE.test(cand)) id = cand;
          }
        }
        if (id) {
          const rawSz = u.pathname.toLowerCase() === '/thumbnail' ? (u.searchParams.get('sz') || '').trim() : '';
          const sz = rawSz && DRIVE_SIZE_RE.test(rawSz) ? rawSz : 'w1600';
          const out = new URL('https://drive.google.com/thumbnail');
          out.searchParams.set('id', id);
          out.searchParams.set('sz', sz);
          const rk = (u.searchParams.get('resourcekey') || '').trim();
          if (rk) out.searchParams.set('resourcekey', rk);
          return out.toString();
        }
      }
      if (host === 'dropbox.com' || host === 'www.dropbox.com') {
        if (u.pathname.startsWith('/s/') || u.pathname.startsWith('/scl/fi/')) {
          u.protocol = 'https:';
          u.searchParams.delete('dl');
          u.searchParams.set('raw', '1');
          return u.toString();
        }
      }
      return u.toString();
    } catch (_) {
      return '';
    }
  }

  function imageFallbackUrl(raw) {
    const s = safeString(raw).trim();
    if (!s || s.length > MAX_IMAGE_URL_LEN || /[\u0000-\u001f\u007f]/.test(s)) return '';
    try {
      const u = new URL(s, window.location.href);
      if (u.username || u.password || u.protocol !== 'https:') return '';
      const host = u.hostname.toLowerCase();
      if (host === 'drive.google.com' && u.pathname.toLowerCase() === '/thumbnail') {
        const id = (u.searchParams.get('id') || '').trim();
        if (DRIVE_FILE_ID_RE.test(id)) {
          const rk = (u.searchParams.get('resourcekey') || '').trim();
          return `https://lh3.googleusercontent.com/d/${encodeURIComponent(id)}=w1600${rk ? `?resourcekey=${encodeURIComponent(rk)}` : ''}`;
        }
      }
      if (host === 'lh3.googleusercontent.com') {
        const m = u.pathname.match(LH3_DRIVE_PATH_RE);
        if (m && DRIVE_FILE_ID_RE.test(m[1])) {
          const out = new URL('https://drive.google.com/thumbnail');
          out.searchParams.set('id', m[1]);
          out.searchParams.set('sz', 'w1600');
          const rk = (u.searchParams.get('resourcekey') || '').trim();
          if (rk) out.searchParams.set('resourcekey', rk);
          return out.toString();
        }
      }
      return '';
    } catch (_) {
      return '';
    }
  }

  function wireQuestionImage(imgEl, fallbackEl) {
    if (!imgEl) return;
    const triggerEl = (typeof imgEl.closest === 'function' && imgEl.closest('.question-img-btn')) || imgEl;
    let fallbackTried = false;
    const showFallback = () => {
      triggerEl.classList.add('hidden');
      if (fallbackEl) fallbackEl.classList.remove('hidden');
    };
    const handleError = () => {
      if (!fallbackTried && (!imgEl.dataset || imgEl.dataset.fallbackTried !== '1')) {
        const nextSrc = safeImageUrl(imageFallbackUrl(imgEl.currentSrc || imgEl.src));
        if (nextSrc && nextSrc !== imgEl.src && nextSrc !== imgEl.currentSrc) {
          fallbackTried = true;
          if (imgEl.dataset) imgEl.dataset.fallbackTried = '1';
          imgEl.src = nextSrc;
          return;
        }
      }
      showFallback();
    };
    imgEl.addEventListener('error', handleError);
    imgEl.addEventListener('load', () => {
      triggerEl.classList.remove('hidden');
      if (fallbackEl) fallbackEl.classList.add('hidden');
    });
    if (imgEl.complete && imgEl.naturalWidth === 0) {
      handleError();
    }
    triggerEl.addEventListener('click', () => {
      if (imgEl.naturalWidth === 0) return;
      const zoomAlt = triggerEl.getAttribute('data-zoom-alt') || imgEl.alt || '';
      openImageLightbox(imgEl.currentSrc || imgEl.src, zoomAlt, triggerEl);
    });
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

  const PLAYER_SESSIONS_KEY = 'sheetquiz_player_sessions';
  const PLAYER_SESSION_TTL_MS = 24 * 60 * 60 * 1000;
  const PLAYER_SESSION_CLOCK_SKEW_MS = 5 * 60 * 1000;
  const MAX_PLAYER_SESSIONS = 32;

  function isSafeSessionKey(key) {
    return Boolean(key) && key !== '__proto__' && key !== 'constructor' && key !== 'prototype';
  }

  function readLocalPlayerSessions() {
    const cleaned = Object.create(null);
    try {
      const raw = localStorage.getItem(PLAYER_SESSIONS_KEY);
      const parsed = raw ? JSON.parse(raw) : null;
      if (!parsed || typeof parsed !== 'object' || Array.isArray(parsed)) return cleaned;
      const now = Date.now();
      for (const [code, entry] of Object.entries(parsed)) {
        if (!isSafeSessionKey(code) || !entry || typeof entry !== 'object' || Array.isArray(entry)) continue;
        if (typeof entry.token !== 'string' || !entry.token) continue;
        const hasValidSavedAt = entry.savedAt == null || (typeof entry.savedAt === 'number' && Number.isFinite(entry.savedAt));
        const withinWindow = entry.savedAt == null ||
          (now - entry.savedAt < PLAYER_SESSION_TTL_MS && entry.savedAt <= now + PLAYER_SESSION_CLOCK_SKEW_MS);
        if (hasValidSavedAt && withinWindow) {
          cleaned[code] = entry;
        }
      }
      return cleaned;
    } catch (_) {
      return cleaned;
    }
  }

  function saveSession(data) {
    try {
      sessionStorage.setItem('sheetquiz_session', JSON.stringify(data));
    } catch (_) {}
    if (data && data.role === 'player' && data.room && typeof data.token === 'string' && data.token) {
      const key = safeString(data.room).toUpperCase();
      if (isSafeSessionKey(key)) {
        try {
          const all = readLocalPlayerSessions();
          all[key] = { ...data, savedAt: Date.now() };
          const entries = Object.entries(all);
          if (entries.length > MAX_PLAYER_SESSIONS) {
            entries.sort((a, b) => (Number(a[1].savedAt) || 0) - (Number(b[1].savedAt) || 0));
            const drop = entries.length - MAX_PLAYER_SESSIONS;
            for (let i = 0; i < drop; i++) {
              delete all[entries[i][0]];
            }
          }
          localStorage.setItem(PLAYER_SESSIONS_KEY, JSON.stringify(all));
        } catch (_) {}
      }
    }
  }

  function loadSession(roomCode) {
    let sess = null;
    try {
      const raw = sessionStorage.getItem('sheetquiz_session');
      const parsed = raw ? JSON.parse(raw) : null;
      sess = parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : null;
    } catch (_) {}
    const safeRoom = safeString(roomCode);
    if (sess && (!safeRoom || (typeof sess.room === 'string' && sess.room.toUpperCase() === safeRoom.toUpperCase()))) {
      return sess;
    }
    if (safeRoom) {
      const all = readLocalPlayerSessions();
      const key = safeRoom.toUpperCase();
      if (isSafeSessionKey(key) && Object.prototype.hasOwnProperty.call(all, key)) return all[key];
    }
    return sess;
  }

  function clearSession(roomCode) {
    let prev = null;
    try {
      const raw = sessionStorage.getItem('sheetquiz_session');
      const parsed = raw ? JSON.parse(raw) : null;
      prev = parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : null;
      sessionStorage.removeItem('sheetquiz_session');
    } catch (_) {}
    const targetRoom = safeString(roomCode) || (prev && prev.role === 'player' ? safeString(prev.room) : '');
    if (targetRoom) {
      const key = targetRoom.toUpperCase();
      if (isSafeSessionKey(key)) {
        try {
          const all = readLocalPlayerSessions();
          delete all[key];
          localStorage.setItem(PLAYER_SESSIONS_KEY, JSON.stringify(all));
        } catch (_) {}
      }
    }
  }

  function reconnectDelayWithJitter(currentDelay, maxDelay = 10000) {
    const cap = Number.isFinite(maxDelay) && maxDelay > 0 ? Math.max(250, maxDelay) : 10000;
    const raw = Number(currentDelay);
    const base = Number.isFinite(raw) && raw > 0 ? Math.min(cap, Math.max(250, raw)) : Math.min(cap, 500);
    const jittered = Math.min(cap, Math.round(base * (0.75 + Math.random() * 0.5)));
    const next = Math.min(cap, Math.round(base * 2));
    return { waitMs: jittered, nextDelay: next };
  }

  const preloadedImages = new Set();
  function preloadImage(rawUrl) {
    const safe = safeImageUrl(rawUrl);
    if (!safe || preloadedImages.has(safe)) return;
    if (preloadedImages.size > 32) {
      const oldest = preloadedImages.values().next().value;
      if (oldest) preloadedImages.delete(oldest);
    }
    preloadedImages.add(safe);
    try {
      const img = new Image();
      img.referrerPolicy = 'no-referrer';
      img.decoding = 'async';
      img.src = safe;
    } catch (_) {}
  }

  const liveAnnouncer = document.getElementById('live-announcer');
  const MAX_ANNOUNCE_LEN = 500;
  let announceTimer = 0;
  function announce(message) {
    if (!liveAnnouncer || !message) return;
    const text = safeString(message).trim().slice(0, MAX_ANNOUNCE_LEN);
    if (!text) return;
    clearTimeout(announceTimer);
    liveAnnouncer.textContent = '';
    announceTimer = setTimeout(() => {
      if (liveAnnouncer.isConnected !== false) {
        liveAnnouncer.textContent = text;
      }
    }, 30);
  }

  const toastRegion = document.getElementById('toast-region');
  let toastTimer = 0;
  function toast(message, isError = false, durationMs = 3200) {
    const text = safeString(message).trim().slice(0, MAX_ANNOUNCE_LEN);
    if (!text) return;
    announce(text);
    if (!toastRegion) return;
    clearTimeout(toastTimer);
    const item = document.createElement('div');
    item.className = `sq-toast ${isError ? 'is-error' : ''}`;
    item.setAttribute('role', isError ? 'alert' : 'status');
    item.textContent = text;
    toastRegion.replaceChildren(item);
    const safeDuration = Number.isFinite(durationMs)
      ? Math.min(15000, Math.max(1200, durationMs))
      : 3200;
    toastTimer = setTimeout(() => {
      if (item.parentNode === toastRegion) {
        toastRegion.removeChild(item);
      }
    }, safeDuration);
  }

  async function copyText(text) {
    const val = safeString(text);
    if (!val) return false;
    try {
      if (navigator.clipboard && navigator.clipboard.writeText) {
        await navigator.clipboard.writeText(val);
        return true;
      }
    } catch (_) {}
    let ta = null;
    try {
      ta = document.createElement('textarea');
      ta.value = val;
      ta.setAttribute('readonly', '');
      ta.className = 'sr-only';
      document.body.appendChild(ta);
      ta.select();
      const ok = document.execCommand('copy');
      return Boolean(ok);
    } catch (_) {
      return false;
    } finally {
      if (ta && document.body && (!ta.parentNode || ta.parentNode === document.body)) {
        try {
          document.body.removeChild(ta);
        } catch (_) {}
      }
    }
  }

  function wireDialogBackdrop(dialogEl) {
    if (
      !dialogEl ||
      typeof dialogEl.getBoundingClientRect !== 'function' ||
      typeof dialogEl.close !== 'function' ||
      dialogEl.dataset?.backdropWired === '1' ||
      (typeof HTMLDialogElement !== 'undefined' && HTMLDialogElement.prototype && 'closedBy' in HTMLDialogElement.prototype)
    ) return;
    if (dialogEl.dataset) dialogEl.dataset.backdropWired = '1';
    let pressedOutside = false;
    const isOutside = (e) => {
      const r = dialogEl.getBoundingClientRect();
      return e.clientX < r.left || e.clientX > r.right || e.clientY < r.top || e.clientY > r.bottom;
    };
    dialogEl.addEventListener('pointerdown', (e) => {
      if (e && e.pointerType === 'mouse' && typeof e.button === 'number' && e.button !== 0) {
        pressedOutside = false;
        return;
      }
      pressedOutside = isOutside(e);
    });
    dialogEl.addEventListener('pointercancel', () => {
      pressedOutside = false;
    });
    dialogEl.addEventListener('pointerup', (e) => {
      const shouldClose = pressedOutside && dialogEl.open !== false && isOutside(e);
      pressedOutside = false;
      if (shouldClose) dialogEl.close();
    });
  }

  function trapFocusInContainer(e, containerEl) {
    if (!e || e.key !== 'Tab' || !containerEl) return;
    const focusables = Array.from(
      containerEl.querySelectorAll('a[href], button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])')
    ).filter((el) => !el.classList.contains('hidden') && el.offsetParent !== null && !(typeof el.closest === 'function' && el.closest('[hidden], [inert]')));
    if (!focusables.length) return;
    const first = focusables[0];
    const last = focusables[focusables.length - 1];
    const active = document.activeElement;
    if (!focusables.includes(active)) {
      e.preventDefault();
      const target = e.shiftKey ? last : first;
      if (typeof target.focus === 'function') target.focus();
    } else if (e.shiftKey && active === first) {
      e.preventDefault();
      if (typeof last.focus === 'function') last.focus();
    } else if (!e.shiftKey && active === last) {
      e.preventDefault();
      if (typeof first.focus === 'function') first.focus();
    }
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
  const footerConsentBtn = document.querySelector('[data-nd-consent]');
  const imageLightbox = document.getElementById('image-lightbox');
  const imageLightboxImg = document.getElementById('image-lightbox-img');
  const imageLightboxCaption = document.getElementById('image-lightbox-caption');
  const imageLightboxClose = document.getElementById('image-lightbox-close');
  const shortcutsDialog = document.getElementById('shortcuts-dialog');
  const shortcutsCloseX = document.getElementById('shortcuts-close-x');
  let lastPrivacyTrigger = null;
  let privacyOpenedConsent = false;
  let lastLightboxTrigger = null;
  let lastShortcutsTrigger = null;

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

  function isHolidaySeason(now = new Date()) {
    const m = now.getMonth();
    const d = now.getDate();
    return m === 11 || (m === 0 && d <= 15);
  }

  function applyStoredSeason() {
    let season = '';
    try {
      const params = new URLSearchParams(window.location.search);
      const qSeason = (params.get('season') || params.get('theme') || '').trim().toLowerCase();
      if (qSeason === 'christmas' || qSeason === 'xmas') {
        season = 'christmas';
      } else if (qSeason === 'default' || qSeason === 'none' || qSeason === 'standard') {
        season = 'none';
      } else {
        const saved = localStorage.getItem('sheetquiz_season');
        if (saved === 'christmas' || saved === 'none') {
          season = saved;
        } else if (isHolidaySeason()) {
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
    if (!i18n) return;
    const lang = i18n.getLang();
    if (frBtn) {
      frBtn.classList.toggle('active', lang === 'fr');
      frBtn.setAttribute('aria-pressed', lang === 'fr' ? 'true' : 'false');
    }
    if (enBtn) {
      enBtn.classList.toggle('active', lang === 'en');
      enBtn.setAttribute('aria-pressed', lang === 'en' ? 'true' : 'false');
    }

    const isDark = document.documentElement.getAttribute('data-theme') !== 'light';
    if (themeBtn) {
      themeBtn.innerHTML = isDark ? ICON_SUN : ICON_MOON;
      themeBtn.setAttribute('aria-label', i18n.t(isDark ? 'theme_to_light' : 'theme_to_dark'));
      themeBtn.setAttribute('title', i18n.t(isDark ? 'theme_to_light' : 'theme_to_dark'));
    }

    const isChristmas = document.documentElement.getAttribute('data-season') === 'christmas';
    if (christmasBtn) {
      christmasBtn.innerHTML = ICON_SNOWFLAKE;
      christmasBtn.classList.toggle('season-active', isChristmas);
      christmasBtn.setAttribute('aria-pressed', isChristmas ? 'true' : 'false');
      christmasBtn.setAttribute('aria-label', i18n.t(isChristmas ? 'christmas_on' : 'christmas_off'));
      christmasBtn.setAttribute('title', i18n.t(isChristmas ? 'christmas_on' : 'christmas_off'));
    }
    if (editionPill) {
      editionPill.textContent = i18n.t(isChristmas ? 'edition_badge_christmas' : 'edition_badge');
    }

    const sOn = Boolean(audio && typeof audio.isEnabled === 'function' && audio.isEnabled());
    if (soundBtn) {
      soundBtn.innerHTML = sOn ? ICON_SOUND_ON : ICON_SOUND_OFF;
      soundBtn.classList.toggle('muted-state', !sOn);
      soundBtn.setAttribute('aria-pressed', sOn ? 'true' : 'false');
      soundBtn.setAttribute('aria-label', i18n.t(sOn ? 'sound_on' : 'sound_off'));
      soundBtn.setAttribute('title', i18n.t(sOn ? 'sound_on' : 'sound_off'));
    }

    if (privacyCloseX) {
      privacyCloseX.setAttribute('aria-label', i18n.t('privacy_close_aria'));
    }
    if (imageLightboxClose) {
      imageLightboxClose.setAttribute('aria-label', i18n.t('img_lightbox_close'));
    }
    if (shortcutsCloseX) {
      shortcutsCloseX.setAttribute('aria-label', i18n.t('shortcuts_close_aria'));
    }
  }

  if (frBtn) {
    frBtn.addEventListener('click', () => {
      if (i18n) i18n.setLang('fr');
      syncControls();
    });
  }
  if (enBtn) {
    enBtn.addEventListener('click', () => {
      if (i18n) i18n.setLang('en');
      syncControls();
    });
  }
  if (themeBtn) {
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
  }
  if (christmasBtn) {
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
  }
  if (soundBtn) {
    soundBtn.addEventListener('click', () => {
      if (audio && typeof audio.setEnabled === 'function') {
        audio.setEnabled(!audio.isEnabled());
      }
      syncControls();
    });
  }

  if (privacyOpenBtn && privacyDialog && typeof privacyDialog.showModal === 'function') {
    privacyOpenBtn.addEventListener('click', () => {
      if (privacyDialog.open) return;
      lastPrivacyTrigger = document.activeElement || privacyOpenBtn;
      privacyOpenedConsent = false;
      if (privacyCookiesBtn) {
        const cookiesVisible = Boolean(footerConsentBtn && !footerConsentBtn.closest('.hidden'));
        privacyCookiesBtn.classList.toggle('hidden', !cookiesVisible);
      }
      if (privacyCloseX && i18n) {
        privacyCloseX.setAttribute('aria-label', i18n.t('privacy_close_aria'));
      }
      privacyDialog.showModal();
    });
    if (privacyCookiesBtn) {
      privacyCookiesBtn.addEventListener('click', () => {
        privacyOpenedConsent = true;
        privacyDialog.close();
        window.SheetQuizAnalytics?.openConsent();
      });
    }
    privacyDialog.addEventListener('close', () => {
      const restore = !privacyOpenedConsent ? lastPrivacyTrigger : null;
      lastPrivacyTrigger = null;
      privacyOpenedConsent = false;
      if (restore && restore.isConnected !== false && typeof restore.focus === 'function') {
        restore.focus();
      }
    });
    wireDialogBackdrop(privacyDialog);
  }

  function openImageLightbox(rawSrc, altText, triggerEl) {
    const safe = safeImageUrl(rawSrc);
    if (!safe || !imageLightbox || !imageLightboxImg || typeof imageLightbox.showModal !== 'function') return;
    if (!imageLightbox.open) {
      lastLightboxTrigger = triggerEl || document.activeElement;
    }
    const cleanAlt = safeString(altText).trim();
    imageLightboxImg.src = safe;
    imageLightboxImg.alt = cleanAlt;
    if (imageLightboxCaption) {
      imageLightboxCaption.textContent = cleanAlt;
      imageLightboxCaption.classList.toggle('hidden', !cleanAlt);
    }
    if (imageLightboxClose && i18n) {
      imageLightboxClose.setAttribute('aria-label', i18n.t('img_lightbox_close'));
    }
    if (!imageLightbox.open) {
      imageLightbox.showModal();
    }
  }

  if (imageLightbox) {
    wireDialogBackdrop(imageLightbox);
    imageLightbox.addEventListener('close', () => {
      if (imageLightboxImg) imageLightboxImg.removeAttribute('src');
      if (lastLightboxTrigger && lastLightboxTrigger.isConnected !== false && typeof lastLightboxTrigger.focus === 'function') {
        lastLightboxTrigger.focus();
      }
      lastLightboxTrigger = null;
    });
  }

  function openShortcutsDialog(triggerEl) {
    if (!shortcutsDialog || typeof shortcutsDialog.showModal !== 'function') return;
    if (shortcutsDialog.open) {
      shortcutsDialog.close();
      return;
    }
    lastShortcutsTrigger = triggerEl || document.activeElement;
    if (shortcutsCloseX && i18n) {
      shortcutsCloseX.setAttribute('aria-label', i18n.t('shortcuts_close_aria'));
    }
    shortcutsDialog.showModal();
  }

  if (shortcutsDialog) {
    wireDialogBackdrop(shortcutsDialog);
    shortcutsDialog.addEventListener('close', () => {
      if (lastShortcutsTrigger && lastShortcutsTrigger.isConnected !== false && typeof lastShortcutsTrigger.focus === 'function') {
        lastShortcutsTrigger.focus();
      }
      lastShortcutsTrigger = null;
    });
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
    if (!ev || ev.key === null || ev.key === 'sheetquiz_theme' || ev.key === 'sheetquiz_season') {
      applyStoredTheme();
      applyStoredSeason();
      syncControls();
    }
  });
  window.addEventListener('sq:langchange', syncControls);

  if (i18n && typeof i18n.applyStaticTranslations === 'function') {
    i18n.applyStaticTranslations();
  }
  syncControls();

  function setVisible(el, visible) {
    if (!el) return;
    el.classList.toggle('hidden', !visible);
    el.hidden = !visible;
    el.inert = !visible;
  }

  return {
    apiUrl,
    wsUrl,
    esc,
    setVisible,
    unwrapImageInput,
    safeImageUrl,
    imageFallbackUrl,
    wireQuestionImage,
    shapeSVG,
    optionLetter,
    saveSession,
    loadSession,
    clearSession,
    reconnectDelayWithJitter,
    preloadImage,
    announce,
    toast,
    copyText,
    wireDialogBackdrop,
    trapFocusInContainer,
    openImageLightbox,
    openShortcutsDialog,
    isHolidaySeason,
  };
})();
