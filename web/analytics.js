(() => {
  'use strict';

  const CONSENT_COOKIE = 'nd_consent';
  const INTERNAL_COOKIE = 'nd_internal';
  const CONSENT_DAYS = 180;
  const INTERNAL_DAYS = 400;

  const ALLOWED_EVENTS = {
    quiz_room_created: 1,
    quiz_player_joined: 1,
    quiz_completed: 1,
  };

  const ALLOWED_PARAMS = {
    source: 'str',
    scoring_mode: 'str',
    question_count: 'num',
    player_count: 'num',
    via: 'str',
    lang: 'str',
    site_surface: 'str',
    site_host: 'str',
    content_group: 'str',
    page_context: 'str',
    estate_section: 'str',
  };

  let lastTriggerEl = null;

  function noop() {}
  window.SheetQuizAnalytics = {
    track: noop,
    openConsent: noop,
    getConsent: () => 'denied',
  };

  function safeString(val) {
    if (val === undefined || val === null || typeof val === 'symbol') return '';
    try {
      return String(val);
    } catch (_) {
      return '';
    }
  }

  function safeNumber(val) {
    if (val === undefined || val === null || typeof val === 'boolean' || typeof val === 'symbol') {
      return NaN;
    }
    if (typeof val === 'number') {
      return Number.isFinite(val) ? val : NaN;
    }
    if (typeof val === 'string') {
      const trimmed = val.trim();
      if (!trimmed) return NaN;
      const n = Number(trimmed);
      return Number.isFinite(n) ? n : NaN;
    }
    return NaN;
  }

  function readMeta(name) {
    if (typeof document.querySelector !== 'function') return '';
    const el = document.querySelector(`meta[name="${name}"]`);
    return el && typeof el.getAttribute === 'function' ? safeString(el.getAttribute('content')).trim() : '';
  }

  function cleanVal(val) {
    if (val === undefined || val === null) return '';
    return safeString(val)
      .toLowerCase()
      .replace(/[^a-z0-9_./:-]/g, '-')
      .replace(/-+/g, '-')
      .replace(/^-|-$/g, '')
      .slice(0, 64);
  }

  const gaId = readMeta('sq-ga-id').toUpperCase();
  if (!/^G-[A-Z0-9]{6,14}$/.test(gaId)) {
    return;
  }

  const DOMAIN_RE = /^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]*[a-z0-9])?)*$/;
  const host = safeString(window.location.hostname).toLowerCase().replace(/\.$/, '');
  const rawDomain = readMeta('sq-ga-domain').toLowerCase().replace(/^\./, '');
  const cookieDomain =
    rawDomain && DOMAIN_RE.test(rawDomain) && (host === rawDomain || host.endsWith('.' + rawDomain))
      ? rawDomain
      : '';

  const isLoopback =
    !host ||
    host === 'localhost' ||
    host.endsWith('.localhost') ||
    host === '127.0.0.1' ||
    /^127(?:\.\d{1,3}){3}$/.test(host) ||
    host === '::1' ||
    host === '[::1]' ||
    /^\[?::ffff:127(?:\.\d{1,3}){3}\]?$/.test(host) ||
    host === '0.0.0.0' ||
    host.endsWith('.local');

  const isHttps = window.location.protocol === 'https:';

  function readCookieHeader() {
    try {
      const raw = document.cookie;
      return typeof raw === 'string' ? raw : '';
    } catch (_) {
      return '';
    }
  }

  function writeCookieHeader(str) {
    try {
      document.cookie = str;
    } catch (_) {}
  }

  function getCookie(name) {
    const rawCookie = readCookieHeader();
    if (!rawCookie || !name) return null;
    const parts = rawCookie.split(';');
    for (let i = 0; i < parts.length; i++) {
      const part = parts[i];
      const eq = part.indexOf('=');
      if (eq === -1) continue;
      const cname = part.slice(0, eq).trim();
      if (cname === name) {
        try {
          return decodeURIComponent(part.slice(eq + 1).trim());
        } catch (_) {
          return null;
        }
      }
    }
    return null;
  }

  function clearHostCookie(name) {
    let str = `${name}=; Path=/; Max-Age=0; SameSite=Lax`;
    if (isHttps) str += '; Secure';
    writeCookieHeader(str);
  }

  function setCookie(name, value, days) {
    if (cookieDomain) {
      clearHostCookie(name);
    }
    const maxAge = !Number.isFinite(days) || days <= 0 ? 0 : Math.round(days * 86400);
    let str = `${name}=${encodeURIComponent(safeString(value))}`;
    if (cookieDomain) str += `; Domain=${cookieDomain}`;
    str += `; Path=/; Max-Age=${maxAge}; SameSite=Lax`;
    if (isHttps) str += '; Secure';
    writeCookieHeader(str);
  }

  const GA_COOKIE_RE = /^(?:_ga(?:_[A-Za-z0-9_-]+)?|_gid|_gat(?:_[A-Za-z0-9_-]+)?)$/;

  function purgeGaCookies() {
    const rawCookie = readCookieHeader();
    const parts = rawCookie ? rawCookie.split(';') : [];
    const sec = isHttps ? '; Secure' : '';
    for (let i = 0; i < parts.length; i++) {
      const eq = parts[i].indexOf('=');
      const cname = (eq > -1 ? parts[i].slice(0, eq) : parts[i]).trim();
      if (GA_COOKIE_RE.test(cname)) {
        writeCookieHeader(`${cname}=; Path=/; Max-Age=0; SameSite=Lax${sec}`);
        if (cookieDomain) {
          writeCookieHeader(`${cname}=; Domain=${cookieDomain}; Path=/; Max-Age=0; SameSite=Lax${sec}`);
          writeCookieHeader(`${cname}=; Domain=.${cookieDomain}; Path=/; Max-Age=0; SameSite=Lax${sec}`);
        }
      }
    }
  }

  let debugMode = false;
  let hasRoomParam = false;
  try {
    const urlObj = new URL(window.location.href);
    hasRoomParam = urlObj.searchParams.has('room');
    if (urlObj.searchParams.get('nd_debug') === '1') {
      debugMode = true;
    }
    if ((!isLoopback || debugMode) && urlObj.searchParams.has('nd_internal')) {
      const iv = urlObj.searchParams.get('nd_internal');
      if (iv === '1') setCookie(INTERNAL_COOKIE, '1', INTERNAL_DAYS);
      else if (iv === '0') setCookie(INTERNAL_COOKIE, '', -1);
      urlObj.searchParams.delete('nd_internal');
      if (window.history && window.history.replaceState) {
        window.history.replaceState(null, '', urlObj.pathname + (urlObj.search || '') + (urlObj.hash || ''));
      }
    }
  } catch (_) {}

  if (isLoopback && !debugMode) {
    return;
  }

  function deriveSiteSurface() {
    if (cookieDomain) {
      if (host === cookieDomain) return 'apex';
      const sub = host.slice(0, -(cookieDomain.length + 1));
      return cleanVal(sub.replace(/\./g, '-')) || 'app';
    }
    return cleanVal(host.replace(/\./g, '-')) || 'app';
  }

  function resolvePageContext() {
    const p = window.location.pathname;
    if (/(?:^|\/)host\/?$/.test(p)) return 'host';
    if (hasRoomParam) return 'player';
    return 'app';
  }

  const siteSurface = deriveSiteSurface();
  const pageContext = resolvePageContext();
  const estateSection = cookieDomain ? cleanVal(cookieDomain.split('.')[0]) : '';
  const isInternal = getCookie(INTERNAL_COOKIE) === '1';

  let gtagLoaded = false;

  function ensureGtag() {
    if (!Array.isArray(window.dataLayer)) {
      window.dataLayer = [];
    }
    if (typeof window.gtag !== 'function') {
      window.gtag = function () {
        window.dataLayer.push(arguments);
      };
    }
    return window.gtag;
  }

  function buildBaseParams() {
    const p = {
      site_surface: siteSurface,
      site_host: host,
      content_group: host,
      page_context: pageContext,
    };
    if (estateSection) {
      p.estate_section = estateSection;
    }
    return p;
  }

  function bootGtag() {
    if (gtagLoaded) return;
    gtagLoaded = true;
    window[`ga-disable-${gaId}`] = false;

    const gtag = ensureGtag();
    gtag('consent', 'default', {
      ad_storage: 'denied',
      ad_user_data: 'denied',
      ad_personalization: 'denied',
      analytics_storage: 'granted',
      functionality_storage: 'granted',
      security_storage: 'granted',
    });

    gtag('js', new Date());
    gtag('set', buildBaseParams());

    const cfg = buildBaseParams();
    cfg.content_group = host;
    cfg.send_page_view = false;
    cfg.allow_google_signals = false;
    cfg.allow_ad_personalization_signals = false;
    cfg.cookie_domain = cookieDomain || 'auto';
    cfg.cookie_flags = isHttps ? 'SameSite=Lax;Secure' : 'SameSite=Lax';
    cfg.page_location = safeString(window.location.origin) + safeString(window.location.pathname);
    if (isInternal) cfg.traffic_type = 'internal';
    if (debugMode) cfg.debug_mode = true;

    gtag('config', gaId, cfg);
    gtag('event', 'page_view', Object.assign(buildBaseParams(), {
      page_title: safeString(document.title),
      page_location: cfg.page_location,
      page_path: safeString(window.location.pathname),
    }));

    try {
      const s = document.createElement('script');
      s.async = true;
      s.referrerPolicy = 'strict-origin-when-cross-origin';
      s.src = `https://www.googletagmanager.com/gtag/js?id=${encodeURIComponent(gaId)}`;
      const parent = document.head || document.documentElement;
      if (parent && typeof parent.appendChild === 'function') {
        parent.appendChild(s);
      }
    } catch (_) {}
  }

  function getConsentState() {
    return getCookie(CONSENT_COOKIE) === 'granted' ? 'granted' : 'denied';
  }

  function safeTrack(eventName, rawParams) {
    if (!gtagLoaded || getConsentState() === 'denied') return;
    const ename = cleanVal(eventName);
    if (!Object.prototype.hasOwnProperty.call(ALLOWED_EVENTS, ename)) return;

    const clean = buildBaseParams();
    if (rawParams && typeof rawParams === 'object' && !Array.isArray(rawParams)) {
      const keys = Object.keys(rawParams);
      for (let i = 0; i < keys.length; i++) {
        const k = keys[i];
        if (!Object.prototype.hasOwnProperty.call(ALLOWED_PARAMS, k)) continue;
        const kind = ALLOWED_PARAMS[k];
        let rawVal;
        try {
          rawVal = rawParams[k];
        } catch (_) {
          continue;
        }
        if (kind === 'num') {
          const n = safeNumber(rawVal);
          if (Number.isFinite(n) && n >= 0) {
            clean[k] = Math.min(100000, Math.floor(n));
          }
        } else {
          const v = cleanVal(rawVal);
          if (v) clean[k] = v;
        }
      }
    }
    ensureGtag()('event', ename, clean);
  }

  function t(key, fallback, vars) {
    try {
      const i18n = window.SheetQuizI18n;
      if (i18n && typeof i18n.t === 'function') {
        const translated = i18n.t(key, vars);
        if (typeof translated === 'string' && translated && translated !== key) return translated;
      }
    } catch (_) {}
    let out = safeString(fallback || key);
    if (vars && typeof vars === 'object') {
      out = out.replace(/\{([a-zA-Z0-9_]+)\}/g, (match, k) =>
        Object.prototype.hasOwnProperty.call(vars, k) ? safeString(vars[k]) : match
      );
    }
    return out;
  }

  let bannerEl = null;

  function syncTriggerAria(expanded) {
    if (typeof document.querySelector !== 'function') return;
    const btn = document.querySelector('[data-nd-consent]');
    if (!btn || typeof btn.setAttribute !== 'function') return;
    btn.setAttribute('aria-expanded', expanded ? 'true' : 'false');
    const label = t('cookie_settings_label', 'Cookie & analytics settings');
    btn.setAttribute('title', label);
    btn.setAttribute('aria-label', label);
  }

  function hideBanner(restoreFocus) {
    if (bannerEl && bannerEl.parentNode) {
      bannerEl.parentNode.removeChild(bannerEl);
    }
    bannerEl = null;
    syncTriggerAria(false);
    const trigger = lastTriggerEl;
    lastTriggerEl = null;
    if (restoreFocus && trigger && trigger.isConnected !== false && typeof trigger.focus === 'function') {
      try {
        trigger.focus();
      } catch (_) {}
    }
  }

  function renderBannerContent(bar) {
    bar.replaceChildren();
    const state = getConsentState();
    const isGranted = state === 'granted';
    const scope = cookieDomain ? `*.${cookieDomain}` : t('cookie_scope_site', 'this site');

    bar.setAttribute('aria-label', t('cookie_settings_label', 'Cookie & analytics settings'));

    const copy = document.createElement('div');
    copy.className = 'cookie-banner-copy';

    const status = document.createElement('span');
    status.className = `cookie-banner-status ${isGranted ? 'is-on' : 'is-off'}`;
    status.textContent = isGranted
      ? t('cookie_status_on', 'Analytics: Active')
      : t('cookie_status_off', 'Analytics: Declined');

    const msg = document.createElement('p');
    msg.className = 'cookie-banner-msg';
    msg.textContent = t(
      'cookie_banner_msg',
      `Essential cookies keep quiz rooms working. Analytics cookies (GA4, zero ads) measure usage across ${scope} — change anytime.`,
      { scope }
    );

    copy.appendChild(status);
    copy.appendChild(msg);

    const actions = document.createElement('div');
    actions.className = 'cookie-banner-actions';

    const declineBtn = document.createElement('button');
    declineBtn.type = 'button';
    declineBtn.className = `cookie-banner-btn${!isGranted ? ' is-selected' : ''}`;
    declineBtn.setAttribute('data-nd-action', 'decline');
    declineBtn.setAttribute('aria-pressed', !isGranted ? 'true' : 'false');
    declineBtn.textContent = t('cookie_decline', 'Decline');

    const acceptBtn = document.createElement('button');
    acceptBtn.type = 'button';
    acceptBtn.className = `cookie-banner-btn${isGranted ? ' is-selected' : ''}`;
    acceptBtn.setAttribute('data-nd-action', 'accept');
    acceptBtn.setAttribute('aria-pressed', isGranted ? 'true' : 'false');
    acceptBtn.textContent = t('cookie_accept', 'Accept');

    declineBtn.addEventListener('click', () => {
      setCookie(CONSENT_COOKIE, 'denied', CONSENT_DAYS);
      window[`ga-disable-${gaId}`] = true;
      if (gtagLoaded) {
        ensureGtag()('consent', 'update', { analytics_storage: 'denied' });
      }
      purgeGaCookies();
      hideBanner(true);
    });

    acceptBtn.addEventListener('click', () => {
      setCookie(CONSENT_COOKIE, 'granted', CONSENT_DAYS);
      if (getConsentState() !== 'granted') {
        window[`ga-disable-${gaId}`] = true;
        hideBanner(true);
        return;
      }
      window[`ga-disable-${gaId}`] = false;
      if (gtagLoaded) {
        ensureGtag()('consent', 'update', { analytics_storage: 'granted' });
      }
      hideBanner(true);
      bootGtag();
    });

    actions.appendChild(declineBtn);
    actions.appendChild(acceptBtn);
    bar.appendChild(copy);
    bar.appendChild(actions);
  }

  function isBannerMounted() {
    if (bannerEl && bannerEl.isConnected === false) {
      bannerEl = null;
      lastTriggerEl = null;
    }
    return Boolean(bannerEl);
  }

  function showBanner() {
    if (isBannerMounted() || !document.body) return;
    const bar = document.createElement('div');
    bar.className = 'cookie-banner';
    bar.setAttribute('role', 'region');
    bar.setAttribute('data-nd-banner', '1');
    bar.tabIndex = -1;
    renderBannerContent(bar);
    document.body.appendChild(bar);
    bannerEl = bar;
    syncTriggerAria(true);
    try {
      bar.focus({ preventScroll: true });
    } catch (_) {
      try {
        if (typeof bar.focus === 'function') bar.focus();
      } catch (__) {}
    }
  }

  function toggleBanner(triggerEl) {
    if (isBannerMounted()) {
      hideBanner(false);
    } else {
      lastTriggerEl = triggerEl || document.querySelector('[data-nd-consent]');
      showBanner();
    }
  }

  function initConsent() {
    const wrap = document.getElementById('footer-consent-wrap');
    if (wrap) wrap.classList.remove('hidden');
    syncTriggerAria(isBannerMounted());

    const stored = getCookie(CONSENT_COOKIE);
    if (stored === 'granted') {
      bootGtag();
      return;
    }
    window[`ga-disable-${gaId}`] = true;
    if (stored !== 'denied') {
      setCookie(CONSENT_COOKIE, 'denied', CONSENT_DAYS);
    }
  }

  if (typeof document.addEventListener === 'function') {
    document.addEventListener('click', (e) => {
      const target = e && e.target;
      if (!target || typeof target.closest !== 'function') return;
      const trigger = target.closest('[data-nd-consent]');
      if (trigger) {
        if (typeof e.preventDefault === 'function') e.preventDefault();
        toggleBanner(trigger);
      }
    });

    document.addEventListener('keydown', (e) => {
      if (!e) return;
      if (e.key === 'Escape' && bannerEl) {
        if (!e.defaultPrevented && isBannerMounted()) {
          hideBanner(true);
        }
      }
    });
  }

  if (typeof window.addEventListener === 'function') {
    window.addEventListener('sq:langchange', () => {
      const open = isBannerMounted();
      syncTriggerAria(open);
      if (open) {
        const active = document.activeElement;
        const rawAction =
          active &&
          typeof bannerEl.contains === 'function' &&
          bannerEl.contains(active) &&
          typeof active.getAttribute === 'function'
            ? active.getAttribute('data-nd-action')
            : null;
        const focusedAction = rawAction === 'accept' || rawAction === 'decline' ? rawAction : null;
        renderBannerContent(bannerEl);
        if (focusedAction && typeof bannerEl.querySelector === 'function') {
          const nextBtn = bannerEl.querySelector(`[data-nd-action="${focusedAction}"]`);
          if (nextBtn && typeof nextBtn.focus === 'function') {
            try { nextBtn.focus(); } catch (_) {}
          }
        }
      }
    });
  }

  window.SheetQuizAnalytics = {
    track: safeTrack,
    openConsent: () => {
      if (!isBannerMounted() && document.body) {
        lastTriggerEl = document.activeElement;
        showBanner();
      }
    },
    getConsent: getConsentState,
  };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', initConsent);
  } else {
    initConsent();
  }
})();
