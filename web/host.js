(() => {
  const SQ = window.SheetQuiz;
  const i18n = window.SheetQuizI18n;
  const audio = window.SheetQuizAudio;
  const voice = window.SheetQuizVoice;
  const t = (k, v) => i18n.t(k, v);

  function safeNavUrl(raw, fallback) {
    if (!raw || typeof raw !== 'string') return fallback;
    const trimmed = raw.trim();
    if (!trimmed || /[\u0000-\u001f\u007f]/.test(trimmed)) return fallback;
    try {
      const u = new URL(trimmed, window.location.href);
      if (!u.username && !u.password && (u.protocol === 'https:' || u.protocol === 'http:')) {
        return u.toString();
      }
    } catch (_) {}
    return fallback;
  }

  function normalizeIndex(val) {
    return typeof val === 'number' && Number.isInteger(val) && val >= 0 ? val : -1;
  }

  const landingView = document.getElementById('view-landing');
  const landingGrid = document.getElementById('landing-grid');
  const landingHostCard = document.getElementById('landing-host-card');
  const landingPlayerCard = document.getElementById('landing-player-card');
  const guestJoinWrap = document.getElementById('guest-join-toggle-wrap');
  const toggleGuestJoinBtn = document.getElementById('toggle-guest-join-btn');
  const hostView = document.getElementById('view-host');
  const playerView = document.getElementById('view-player');
  const navRoot = document.getElementById('host-nav-root');
  const topbarMeta = document.getElementById('topbar-meta');
  const iapBadge = document.getElementById('iap-admin-badge');

  const createForm = document.getElementById('host-create-form');
  const sheetInput = document.getElementById('sheet-url-input');
  const drivePickerRow = document.getElementById('drive-picker-row');
  const drivePickerBtn = document.getElementById('drive-picker-btn');
  const drivePickerStatus = document.getElementById('drive-picker-status');
  const demoBtn = document.getElementById('demo-btn');
  const launchBtn = document.getElementById('launch-btn');
  const hostError = document.getElementById('host-error');

  function setHostError(msg, invalidInput = false) {
    const text = String(msg || '');
    if (hostError) hostError.textContent = text;
    if (sheetInput) {
      if (text && invalidInput) {
        sheetInput.setAttribute('aria-invalid', 'true');
      } else {
        sheetInput.removeAttribute('aria-invalid');
      }
    }
  }
  const hostAuthBox = document.getElementById('host-auth-box');
  const hostSigninCompact = document.getElementById('host-signin-compact');
  const hostDesc = document.getElementById('host-desc');
  const hostGuide = document.getElementById('host-guide');
  const hostCardTitle = document.getElementById('host-card-title');

  const isHostRoute = /(?:^|\/)host\/?$/.test(window.location.pathname);
  const hasRoomQuery = new URLSearchParams(window.location.search).has('room');

  let hostState = null;
  let authInfo = null;
  let authLoadError = false;
  let hostBlockedByIAP = false;
  let isCreatingRoom = false;
  let activeCreateAction = '';
  let pickerToken = '';
  let pickerSheetID = '';
  let pickerSheetName = '';
  let pickerBusy = false;
  const externalScriptLoads = new Map();
  let guestJoinExpanded = false;
  let wsConnState = 'connected';
  let lastPhase = '';
  let lastQuestionIdx = -1;
  let lastReading = false;
  let knownPlayerCount = 0;
  let lastTickSec = -1;
  let lastEndsAtMs = 0;
  let navOpen = false;
  let waitForRead = true;
  try {
    if (localStorage.getItem('sheetquiz_wait_for_read') === 'off') waitForRead = false;
  } catch (_) {}
  let autoTimerStartDelay = 0;
  let readingFailsafeTimer = 0;
  let copyLinkTimer = 0;
  let copyCodeTimer = 0;

  function clearCopyTimers() {
    if (copyLinkTimer) { clearTimeout(copyLinkTimer); copyLinkTimer = 0; }
    if (copyCodeTimer) { clearTimeout(copyCodeTimer); copyCodeTimer = 0; }
  }

  let ws = null;
  let wsUseTokenFallback = false;
  let roomCode = '';
  let hostToken = '';
  let timerRaf = 0;
  let reconnectTimer = 0;
  let reconnectDelay = 500;
  let clockOffsetMs = 0;

  function syncGuestJoinUI() {
    if (!landingPlayerCard || !toggleGuestJoinBtn) return;
    SQ.setVisible(landingPlayerCard, guestJoinExpanded);
    toggleGuestJoinBtn.textContent = guestJoinExpanded ? t('guest_join_hide') : t('guest_join_btn');
    toggleGuestJoinBtn.setAttribute('aria-expanded', guestJoinExpanded ? 'true' : 'false');
  }

  if (toggleGuestJoinBtn) {
    toggleGuestJoinBtn.addEventListener('click', () => {
      guestJoinExpanded = !guestJoinExpanded;
      syncGuestJoinUI();
      if (guestJoinExpanded) {
        const codeInput = document.getElementById('join-code-input');
        if (codeInput) codeInput.focus();
      }
    });
  }

  function extractSheetID(raw) {
    const s = String(raw || '').trim();
    const m = s.match(/\/spreadsheets\/(?:u\/\d+\/)?d\/([a-zA-Z0-9-_]+)/);
    if (m) return m[1];
    const idParam = s.match(/[?&]id=([a-zA-Z0-9-_]{20,})/);
    if (idParam) return idParam[1];
    return /^[a-zA-Z0-9-_]{20,}$/.test(s) ? s : '';
  }

  function syncDrivePickerUI() {
    const show = Boolean(authInfo && authInfo.picker_configured && !(authInfo.iap_required && !authInfo.is_admin));
    SQ.setVisible(drivePickerRow, show);
    if (show && !(window.google && window.google.accounts && window.google.accounts.oauth2 && window.google.picker && window.google.picker.PickerBuilder)) {
      ensurePickerReady().catch(() => {});
    }
    if (drivePickerBtn) {
      drivePickerBtn.disabled = !show || pickerBusy || isCreatingRoom || hostBlockedByIAP;
      drivePickerBtn.textContent = pickerBusy ? t('drive_picker_loading') : t('drive_picker_btn');
    }
    if (drivePickerStatus) {
      if (pickerToken && pickerSheetID) {
        drivePickerStatus.textContent = t('drive_picker_selected', { name: pickerSheetName || pickerSheetID });
        SQ.setVisible(drivePickerStatus, true);
      } else {
        drivePickerStatus.textContent = '';
        SQ.setVisible(drivePickerStatus, false);
      }
    }
  }

  function loadExternalScript(src) {
    if (externalScriptLoads.has(src)) return externalScriptLoads.get(src);
    const p = new Promise((resolve, reject) => {
      const existing = Array.from(document.scripts).find((el) => el.getAttribute('src') === src || el.src === src);
      if (existing) {
        if (existing.dataset && existing.dataset.loaded === '1') {
          resolve();
          return;
        }
        existing.addEventListener('load', () => resolve(), { once: true });
        existing.addEventListener('error', () => {
          externalScriptLoads.delete(src);
          reject(new Error('script_load_failed'));
        }, { once: true });
        return;
      }
      const s = document.createElement('script');
      s.src = src;
      s.async = true;
      s.defer = true;
      s.onload = () => {
        if (s.dataset) s.dataset.loaded = '1';
        resolve();
      };
      s.onerror = () => {
        externalScriptLoads.delete(src);
        if (s.parentNode) {
          try { s.parentNode.removeChild(s); } catch (_) {}
        }
        reject(new Error('script_load_failed'));
      };
      document.head.appendChild(s);
    });
    externalScriptLoads.set(src, p);
    return p;
  }

  async function ensurePickerReady() {
    await Promise.all([
      loadExternalScript('https://accounts.google.com/gsi/client'),
      loadExternalScript('https://apis.google.com/js/api.js'),
    ]);
    if (!window.google || !window.google.accounts || !window.google.accounts.oauth2 || !window.gapi) {
      throw new Error('picker_unavailable');
    }
    if (!window.google.picker || !window.google.picker.PickerBuilder) {
      await new Promise((resolve, reject) => {
        window.gapi.load('picker', {
          callback: resolve,
          onerror: () => reject(new Error('picker_load_failed')),
        });
      });
    }
  }

  function requestPickerTokenAndShow() {
    const tokenClient = window.google.accounts.oauth2.initTokenClient({
      client_id: authInfo.picker_client_id,
      scope: 'https://www.googleapis.com/auth/drive.file',
      callback: (resp) => {
        if (!resp || resp.error || !resp.access_token) {
          pickerBusy = false;
          syncDrivePickerUI();
          if (resp && resp.error && resp.error !== 'access_denied') {
            setHostError(t('drive_picker_load_err'));
          }
          return;
        }
        const accessToken = resp.access_token;
        const view = new window.google.picker.View(window.google.picker.ViewId.SPREADSHEETS);
        if (typeof view.setMimeTypes === 'function') {
          view.setMimeTypes('application/vnd.google-apps.spreadsheet');
        }
        const picker = new window.google.picker.PickerBuilder()
          .addView(view)
          .setLocale(i18n.getLang())
          .setOAuthToken(accessToken)
          .setDeveloperKey(authInfo.picker_api_key)
          .setAppId(authInfo.picker_app_id)
          .setOrigin(window.location.origin)
          .setCallback((data) => {
            if (data && data.action === window.google.picker.Action.PICKED && data.docs && data.docs[0]) {
              const doc = data.docs[0];
              pickerToken = accessToken;
              pickerSheetID = doc.id || extractSheetID(doc.url || '');
              pickerSheetName = doc.name || pickerSheetID;
              if (sheetInput && pickerSheetID) {
                sheetInput.value = `https://docs.google.com/spreadsheets/d/${encodeURIComponent(pickerSheetID)}/edit`;
              }
              syncDrivePickerUI();
              if (launchBtn) launchBtn.focus();
            } else if (data && data.action === window.google.picker.Action.CANCEL) {
              if (drivePickerBtn) drivePickerBtn.focus();
            }
          })
          .build();
        pickerBusy = false;
        syncDrivePickerUI();
        picker.setVisible(true);
      },
      error_callback: (err) => {
        pickerBusy = false;
        syncDrivePickerUI();
        if (err && err.type === 'popup_failed_to_open') {
          setHostError(t('drive_picker_popup_err'));
        } else {
          setHostError(t('drive_picker_load_err'));
        }
      },
    });
    tokenClient.requestAccessToken({ prompt: '' });
  }

  function openGoogleDrivePicker() {
    if (!authInfo || !authInfo.picker_configured || pickerBusy) return;
    setHostError('');
    pickerBusy = true;
    syncDrivePickerUI();

    if (window.google && window.google.accounts && window.google.accounts.oauth2 && window.google.picker && window.google.picker.PickerBuilder) {
      try {
        requestPickerTokenAndShow();
      } catch (_) {
        pickerBusy = false;
        syncDrivePickerUI();
        setHostError(t('drive_picker_load_err'));
      }
      return;
    }

    ensurePickerReady()
      .then(() => {
        requestPickerTokenAndShow();
      })
      .catch(() => {
        pickerBusy = false;
        syncDrivePickerUI();
        setHostError(t('drive_picker_load_err'));
      });
  }

  if (drivePickerBtn) {
    drivePickerBtn.addEventListener('click', openGoogleDrivePicker);
  }
  if (sheetInput) {
    sheetInput.addEventListener('input', () => {
      if (pickerSheetID && extractSheetID(sheetInput.value) !== pickerSheetID) {
        pickerToken = '';
        pickerSheetID = '';
        pickerSheetName = '';
        syncDrivePickerUI();
      }
    });
  }

  function setCreateLoading(loading, action) {
    isCreatingRoom = loading;
    activeCreateAction = loading ? action : '';
    const disable = loading || hostBlockedByIAP;
    if (launchBtn) launchBtn.disabled = disable;
    if (demoBtn) demoBtn.disabled = disable;
    if (sheetInput) sheetInput.disabled = loading || hostBlockedByIAP;
    syncDrivePickerUI();

    if (launchBtn) {
      if (loading && action === 'launch') {
        launchBtn.setAttribute('aria-busy', 'true');
        launchBtn.innerHTML = `<span class="btn-spinner" aria-hidden="true"></span><span>${SQ.esc(t('launching_btn'))}</span>`;
      } else {
        launchBtn.removeAttribute('aria-busy');
        launchBtn.textContent = t('launch_btn');
      }
    }

    if (demoBtn) {
      if (loading && action === 'demo') {
        demoBtn.setAttribute('aria-busy', 'true');
        demoBtn.innerHTML = `<span class="btn-spinner" aria-hidden="true"></span><span>${SQ.esc(t('demo_loading_btn'))}</span>`;
      } else {
        demoBtn.removeAttribute('aria-busy');
        demoBtn.textContent = t('demo_btn');
      }
    }
  }

  function renderAuthBox() {
    if (!hostAuthBox) return;

    if (hasRoomQuery) {
      SQ.setVisible(guestJoinWrap, false);
      if (landingGrid) {
        landingGrid.classList.remove('mode-host-primary', 'mode-player-primary');
        landingGrid.classList.add('mode-player-only');
      }
      return;
    }

    if (authLoadError && !authInfo) {
      hostBlockedByIAP = false;
      if (iapBadge) iapBadge.classList.add('hidden');
      SQ.setVisible(hostSigninCompact, false);
      if (landingHostCard) landingHostCard.classList.remove('card-host-compact');
      if (createForm) createForm.classList.remove('hidden');
      if (hostDesc) hostDesc.classList.remove('hidden');
      if (hostGuide) hostGuide.classList.remove('hidden');
      if (landingGrid) {
        landingGrid.classList.toggle('mode-host-primary', isHostRoute);
        landingGrid.classList.remove('mode-player-primary');
      }
      SQ.setVisible(guestJoinWrap, isHostRoute);
      if (isHostRoute) {
        syncGuestJoinUI();
      } else if (landingPlayerCard) {
        SQ.setVisible(landingPlayerCard, true);
      }

      SQ.setVisible(hostAuthBox, true);
      hostAuthBox.className = 'host-auth-box warn';
      hostAuthBox.innerHTML = `
        <span>${SQ.esc(t('auth_check_failed'))}</span>
        <button type="button" class="btn btn-secondary auth-action-btn" id="auth-retry-btn">${SQ.esc(t('auth_retry_btn'))}</button>
      `;
      const retryBtn = document.getElementById('auth-retry-btn');
      if (retryBtn) {
        retryBtn.addEventListener('click', () => {
          retryBtn.disabled = true;
          checkAuthStatus();
        });
      }
      setCreateLoading(isCreatingRoom, activeCreateAction);
      return;
    }

    if (!authInfo) return;
    const info = authInfo;

    if (info.iap_required && info.authenticated && info.email && info.is_admin) {
      if (iapBadge) {
        iapBadge.textContent = t('admin_verified', { email: info.email });
        SQ.setVisible(iapBadge, true);
      }
    } else if (iapBadge) {
      SQ.setVisible(iapBadge, false);
    }

    hostBlockedByIAP = Boolean(info.iap_required && !info.is_admin);
    const showCompactPublicHostCard = Boolean(!isHostRoute && hostBlockedByIAP);
    const prioritizeHostView = Boolean(isHostRoute || info.is_admin);

    if (landingGrid) {
      landingGrid.classList.toggle('mode-player-primary', showCompactPublicHostCard);
      landingGrid.classList.toggle('mode-host-primary', !showCompactPublicHostCard && prioritizeHostView);
    }

    if (showCompactPublicHostCard) {
      if (landingHostCard) landingHostCard.classList.add('card-host-compact');
      SQ.setVisible(landingPlayerCard, true);
      SQ.setVisible(guestJoinWrap, false);
      SQ.setVisible(createForm, false);
      SQ.setVisible(hostDesc, false);
      SQ.setVisible(hostGuide, false);
      setHostError('');
      hostAuthBox.className = 'host-auth-box hidden';
      hostAuthBox.innerHTML = '';
      SQ.setVisible(hostAuthBox, false);

      if (hostCardTitle) hostCardTitle.textContent = t('host_signin_compact_title');
      if (hostSigninCompact) {
        const hostLoginUrl = safeNavUrl(info.host_url, SQ.apiUrl('host'));
        const msgText = (info.authenticated && info.email)
          ? t('iap_unauthorized_email', { email: info.email })
          : t('host_signin_compact_desc');
        SQ.setVisible(hostSigninCompact, true);
        hostSigninCompact.innerHTML = `
          <p class="muted compact-signin-copy">${SQ.esc(msgText)}</p>
          <a class="btn btn-secondary auth-action-btn" href="${SQ.esc(hostLoginUrl)}">${SQ.esc(t('iap_signin_btn'))}</a>
        `;
      }
      setCreateLoading(false, '');
      return;
    }

    // Host route or admin-enabled view
    if (landingHostCard) landingHostCard.classList.remove('card-host-compact');
    if (hostCardTitle) hostCardTitle.textContent = t('host_title');
    if (hostSigninCompact) {
      SQ.setVisible(hostSigninCompact, false);
      hostSigninCompact.innerHTML = '';
    }
    SQ.setVisible(createForm, true);
    if (hostDesc) {
      SQ.setVisible(hostDesc, true);
      hostDesc.innerHTML = info.google_connected ? t('host_desc_oauth') : t('host_desc');
    }
    SQ.setVisible(hostGuide, true);

    if (prioritizeHostView) {
      SQ.setVisible(guestJoinWrap, true);
      syncGuestJoinUI();
    } else {
      SQ.setVisible(guestJoinWrap, false);
      SQ.setVisible(landingPlayerCard, true);
    }

    setCreateLoading(isCreatingRoom, activeCreateAction);

    if (hostBlockedByIAP) {
      SQ.setVisible(hostAuthBox, true);
      hostAuthBox.className = 'host-auth-box warn';
      if (info.authenticated && info.email) {
        hostAuthBox.innerHTML = `<span>${SQ.esc(t('iap_unauthorized_email', { email: info.email }))}</span>`;
      } else {
        const hostLoginUrl = safeNavUrl(info.host_url, SQ.apiUrl('host'));
        hostAuthBox.innerHTML = `
          <span>${SQ.esc(t('iap_signin_prompt'))}</span>
          <a class="btn btn-secondary auth-action-btn" href="${SQ.esc(hostLoginUrl)}">${SQ.esc(t('iap_signin_btn'))}</a>
        `;
      }
      return;
    }

    if (info.oauth_configured) {
      SQ.setVisible(hostAuthBox, true);
      if (info.google_connected) {
        hostAuthBox.className = 'host-auth-box ok';
        hostAuthBox.innerHTML = `
          <span>✓ ${SQ.esc(t('oauth_connected_as', { email: info.google_email || info.email || '' }))}</span>
          <button type="button" class="btn btn-secondary auth-action-btn" id="google-oauth-disconnect">${SQ.esc(t('oauth_disconnect_btn'))}</button>
        `;
        const discBtn = document.getElementById('google-oauth-disconnect');
        if (discBtn) {
          discBtn.addEventListener('click', async () => {
            discBtn.disabled = true;
            try {
              await fetch(SQ.apiUrl('api/oauth/google/disconnect'), { method: 'POST' });
            } catch (_) {}
            await checkAuthStatus();
          });
        }
      } else {
        const ret = isHostRoute ? '/host' : '/';
        const startUrl = SQ.apiUrl(`api/oauth/google/start?return_to=${encodeURIComponent(ret)}`);
        hostAuthBox.className = 'host-auth-box';
        hostAuthBox.innerHTML = `
          <span>${SQ.esc(t('oauth_connect_prompt'))}</span>
          <a class="btn btn-secondary auth-action-btn" href="${SQ.esc(startUrl)}">${SQ.esc(t('oauth_connect_btn'))}</a>
        `;
      }
      return;
    }

    hostAuthBox.className = 'host-auth-box hidden';
    hostAuthBox.innerHTML = '';
    SQ.setVisible(hostAuthBox, false);
  }

  async function checkAuthStatus() {
    authLoadError = false;
    try {
      const resp = await fetch(SQ.apiUrl('api/auth/me'), { cache: 'no-store' });
      if (!resp.ok) {
        throw new Error(`HTTP ${resp.status}`);
      }
      const data = await resp.json();
      if (!data || typeof data !== 'object' || Array.isArray(data)) {
        throw new Error('invalid_auth_payload');
      }
      authInfo = data;
      authLoadError = false;
      renderAuthBox();
    } catch (_) {
      authLoadError = true;
      renderAuthBox();
    }
  }

  async function createRoom(payload, action) {
    setHostError('');
    setCreateLoading(true, action);
    try {
      const requestPayload = { ...payload, lang: i18n.getLang(), wait_for_read: waitForRead };
      if (!payload.demo && pickerToken && pickerSheetID && extractSheetID(payload.sheet_url) === pickerSheetID) {
        requestPayload.google_access_token = pickerToken;
      }
      const resp = await fetch(SQ.apiUrl('api/rooms'), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(requestPayload),
      });
      const rawData = await resp.json().catch(() => null);
      const data = rawData && typeof rawData === 'object' && !Array.isArray(rawData) ? rawData : {};
      if (!resp.ok) {
        if (resp.status === 401 && data.error === 'google_picker_token_expired') {
          pickerToken = '';
          pickerSheetID = '';
          pickerSheetName = '';
          syncDrivePickerUI();
          setHostError(t('drive_picker_expired'));
        } else if (resp.status === 401 && data.error === 'google_oauth_expired') {
          setHostError(t('oauth_expired_err'));
          await checkAuthStatus();
        } else if (resp.status === 401 || resp.status === 403) {
          setHostError(t('err_iap_denied'));
        } else {
          setHostError(data.error || t('err_create_room'), !payload.demo);
        }
        return;
      }
      const createdRoom = typeof data.room_code === 'string' ? data.room_code.trim() : '';
      const createdToken = typeof data.host_token === 'string' ? data.host_token : '';
      if (!createdRoom) {
        setHostError(t('err_create_room'));
        return;
      }
      pickerToken = '';
      pickerSheetID = '';
      pickerSheetName = '';
      syncDrivePickerUI();
      window.SheetQuizAnalytics?.track('quiz_room_created', {
        source: payload.demo ? 'demo' : 'sheet',
        scoring_mode: data.scoring_mode || 'speed',
        question_count: data.question_count || 0,
        lang: i18n.getLang(),
      });
      startHostMode(createdRoom, createdToken);
    } catch (_) {
      setHostError(t('err_network_create'));
    } finally {
      setCreateLoading(false, '');
    }
  }

  if (createForm) {
    createForm.addEventListener('submit', (e) => {
      e.preventDefault();
      const raw = sheetInput ? sheetInput.value.trim() : '';
      if (!raw) {
        setHostError(t('err_need_sheet'), true);
        if (sheetInput) sheetInput.focus();
        return;
      }
      createRoom({ sheet_url: raw }, 'launch');
    });
  }

  if (demoBtn) {
    demoBtn.addEventListener('click', () => {
      createRoom({ demo: true }, 'demo');
    });
  }

  const isDesktopLayout = () => {
    try {
      return Boolean(window.matchMedia && window.matchMedia('(min-width: 1100px)').matches);
    } catch (_) {
      return false;
    }
  };

  function startHostMode(code, token) {
    clearReadingTimers();
    cancelAnimationFrame(timerRaf);
    timerRaf = 0;
    hostState = null;
    lastPhase = '';
    lastQuestionIdx = -1;
    lastReading = false;
    knownPlayerCount = 0;
    lastTickSec = -1;
    lastEndsAtMs = 0;
    reconnectDelay = 500;
    roomCode = code;
    hostToken = token || '';
    wsUseTokenFallback = false;
    navOpen = isDesktopLayout();
    SQ.saveSession({ role: 'host', room: code, token: hostToken });
    window.location.hash = 'host';
    SQ.setVisible(landingView, false);
    SQ.setVisible(playerView, false);
    SQ.setVisible(hostView, true);
    SQ.setVisible(navRoot, true);
    if (voice) {
      voice.setRoom(roomCode, hostToken);
      voice.init();
    }
    connectWS();
  }

  function connectWS() {
    clearTimeout(reconnectTimer);
    reconnectTimer = 0;
    if (!roomCode) return;
    if (ws) {
      try { ws.close(); } catch (_) {}
      ws = null;
    }
    wsConnState = 'connecting';
    let didOpen = false;
    let socket;
    try {
      socket = new WebSocket(SQ.wsUrl(roomCode, wsUseTokenFallback ? hostToken : '', 'host'));
    } catch (_) {
      wsConnState = navigator.onLine === false ? 'offline' : 'reconnecting';
      if (hostState) syncHostConnUI();
      const { waitMs, nextDelay } = SQ.reconnectDelayWithJitter(reconnectDelay, 10000);
      reconnectTimer = setTimeout(() => {
        reconnectTimer = 0;
        connectWS();
      }, waitMs);
      reconnectDelay = nextDelay;
      return;
    }
    ws = socket;

    socket.addEventListener('open', () => {
      if (ws !== socket) return;
      didOpen = true;
      reconnectDelay = 500;
      wsConnState = 'connected';
      if (hostState) syncHostConnUI();
    });

    socket.addEventListener('message', (ev) => {
      if (ws !== socket) return;
      if (!ev || typeof ev.data !== 'string') return;
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch (_) {
        return;
      }
      if (!msg || typeof msg !== 'object') return;
      if (Array.isArray(msg)) return;
      handleServerMessage(msg);
    });

    socket.addEventListener('close', (ev) => {
      if (ws !== socket || !roomCode) return;
      if (ev && (ev.code === 4001 || ev.code === 4004 || ev.code === 1008)) {
        clearCopyTimers();
        clearTimeout(reconnectTimer);
        clearReadingTimers();
        cancelAnimationFrame(timerRaf);
        SQ.clearSession();
        if (voice && typeof voice.disconnect === 'function') voice.disconnect();
        reconnectTimer = 0;
        timerRaf = 0;
        ws = null;
        wsConnState = 'offline';
        roomCode = '';
        SQ.announce(t('ws_offline'));
        if (hostState) syncHostConnUI();
        return;
      }
      if (!didOpen && !wsUseTokenFallback && hostToken) {
        wsUseTokenFallback = true;
        connectWS();
        return;
      }
      wsConnState = navigator.onLine === false ? 'offline' : 'reconnecting';
      if (hostState) syncHostConnUI();
      const { waitMs, nextDelay } = SQ.reconnectDelayWithJitter(reconnectDelay, 10000);
      reconnectTimer = setTimeout(() => {
        reconnectTimer = 0;
        connectWS();
      }, waitMs);
      reconnectDelay = nextDelay;
    });
  }

  function preloadUpcomingImages(msg) {
    const items = msg && msg.questions;
    if (!Array.isArray(items) || !items.length) return;
    let queued = 0;
    const baseIdx = normalizeIndex(msg.question_index);
    const start = Math.max(0, (baseIdx >= 0 ? baseIdx : 0) + 1);
    for (let i = start; i < items.length && queued < 2; i++) {
      if (items[i] && typeof items[i] === 'object' && typeof items[i].image_url === 'string' && items[i].image_url && items[i].status !== 'revealed') {
        SQ.preloadImage(items[i].image_url);
        queued++;
      }
    }
    if (queued === 0) {
      for (let i = 0; i < Math.min(2, items.length); i++) {
        if (items[i] && typeof items[i] === 'object' && typeof items[i].image_url === 'string' && items[i].image_url && items[i].status !== 'revealed') {
          SQ.preloadImage(items[i].image_url);
        }
      }
    }
  }

  function announceHostState(msg, phaseChanged, prevPaused, prevLocked) {
    if (phaseChanged) {
      if (msg.phase === 'LOBBY') {
        SQ.announce(t('announce_phase_lobby', { code: msg.room_code }));
      } else if (msg.phase === 'QUESTION_ACTIVE' && msg.question && typeof msg.question === 'object') {
        SQ.announce(t('announce_phase_question', {
          idx: msg.question_index + 1,
          total: msg.total_questions,
          prompt: msg.question.prompt || '',
        }));
      } else if (msg.phase === 'QUESTION_REVEAL') {
        SQ.announce(t('announce_phase_reveal', { idx: msg.question_index + 1 }));
      } else if (msg.phase === 'LEADERBOARD') {
        SQ.announce(t('announce_phase_leaderboard', { idx: msg.question_index + 1 }));
      } else if (msg.phase === 'PODIUM') {
        SQ.announce(t('announce_phase_podium'));
      }
      return;
    }
    if (Boolean(msg.paused) !== prevPaused) {
      SQ.announce(t(msg.paused ? 'announce_paused' : 'announce_resumed'));
    } else if (Boolean(msg.locked) !== prevLocked) {
      SQ.announce(t(msg.locked ? 'announce_locked' : 'announce_unlocked'));
    }
  }

  function handleServerMessage(msg) {
    switch (msg.type) {
      case 'STATE_SYNC': {
        if (typeof msg.phase !== 'string') return;
        const serverNow = typeof msg.server_now_unix_ms === 'number' && Number.isFinite(msg.server_now_unix_ms)
          ? msg.server_now_unix_ms
          : Date.now();
        clockOffsetMs = serverNow - Date.now();
        const prevPhase = lastPhase;
        const prevQIdx = lastQuestionIdx;
        const prevReading = lastReading;
        const prevPaused = Boolean(hostState && hostState.paused);
        const prevLocked = Boolean(hostState && hostState.locked);
        if (msg.wait_for_read != null) {
          waitForRead = Boolean(msg.wait_for_read);
        }
        const safeEndsAt = typeof msg.ends_at_unix_ms === 'number' && Number.isFinite(msg.ends_at_unix_ms)
          ? msg.ends_at_unix_ms
          : 0;
        if (safeEndsAt && safeEndsAt > lastEndsAtMs) {
          lastTickSec = -1;
        }
        lastEndsAtMs = safeEndsAt;
        const safeQIdx = normalizeIndex(msg.question_index);
        const normalized = {
          ...msg,
          question_index: safeQIdx >= 0 ? safeQIdx : 0,
          ends_at_unix_ms: safeEndsAt,
          question: msg.question && typeof msg.question === 'object' && !Array.isArray(msg.question) ? msg.question : null,
          players: Array.isArray(msg.players) ? msg.players.filter((p) => p && typeof p === 'object') : [],
          questions: Array.isArray(msg.questions) ? msg.questions.filter((q) => q && typeof q === 'object') : [],
          leaderboard: Array.isArray(msg.leaderboard) ? msg.leaderboard.filter((p) => p && typeof p === 'object') : [],
          counts: Array.isArray(msg.counts) ? msg.counts : [],
          open_answers: Array.isArray(msg.open_answers) ? msg.open_answers.filter((a) => a && typeof a === 'object') : [],
        };
        hostState = normalized;
        const phaseChanged = normalized.phase !== prevPhase || normalized.question_index !== prevQIdx;
        const timerJustStarted = !phaseChanged && normalized.phase === 'QUESTION_ACTIVE' && prevReading && !normalized.reading;
        lastReading = Boolean(normalized.reading);
        if (timerJustStarted) {
          clearReadingTimers();
          if (audio && typeof audio.playQuestionStart === 'function') audio.playQuestionStart();
          SQ.announce(t('announce_timer_started'));
        }
        triggerPhaseAudioAndVoice(normalized);
        announceHostState(normalized, phaseChanged, prevPaused, prevLocked);
        preloadUpcomingImages(normalized);
        if (!phaseChanged && normalized.phase === 'QUESTION_ACTIVE' && patchActiveHostDOM(normalized)) {
          renderNavDrawer();
          break;
        }
        if (!phaseChanged && normalized.phase === 'LOBBY' && patchLobbyHeaderDOM(normalized)) {
          renderLobbyRoster(normalized.players);
          renderNavDrawer();
          break;
        }
        renderHost();
        renderNavDrawer();
        break;
      }
      case 'LOBBY_UPDATE':
        if (hostState && Array.isArray(msg.players)) {
          const prev = knownPlayerCount;
          hostState.players = msg.players.filter((p) => p && typeof p === 'object');
          knownPlayerCount = hostState.players.length;
          if (hostState.phase === 'LOBBY' && knownPlayerCount > prev) {
            if (audio && typeof audio.playJoin === 'function') audio.playJoin();
          }
          if (hostState.phase === 'LOBBY' && renderLobbyRoster(hostState.players)) {
            renderNavDrawer();
          } else {
            renderHost();
            renderNavDrawer();
          }
        }
        break;
      case 'ANSWER_COUNT':
        if (hostState) {
          const answered = Number(msg.answered);
          const total = Number(msg.total);
          if (!Number.isFinite(answered) || !Number.isFinite(total) || answered < 0 || total < 0) break;
          hostState.answered = answered;
          hostState.total_connected = total;
          const el = document.getElementById('host-answer-counter');
          if (el) {
            el.textContent = t('answered_of', { answered, total });
          }
        }
        break;
      case 'REVEAL':
        if (hostState && hostState.question && typeof hostState.question === 'object') {
          if (msg.question_index != null && normalizeIndex(msg.question_index) !== hostState.question_index) {
            break;
          }
          if (Array.isArray(msg.counts)) hostState.counts = msg.counts;
          if (Array.isArray(msg.open_answers)) {
            hostState.open_answers = msg.open_answers.filter((a) => a && typeof a === 'object');
          }
          if (Array.isArray(msg.leaderboard)) {
            hostState.leaderboard = msg.leaderboard.filter((p) => p && typeof p === 'object');
          }
          if (msg.question_stats && typeof msg.question_stats === 'object' && !Array.isArray(msg.question_stats)) {
            hostState.question_stats = msg.question_stats;
          }
          if (msg.correct_index == null || Number.isInteger(msg.correct_index)) {
            hostState.question.correct_index = msg.correct_index;
          }
          if (msg.correct_answer == null || typeof msg.correct_answer === 'string') {
            hostState.question.correct_answer = msg.correct_answer;
          }
          if (typeof msg.explanation === 'string' && msg.explanation) {
            hostState.question.explanation = msg.explanation;
          }
        }
        break;
    }
  }

  function clearReadingTimers() {
    if (autoTimerStartDelay) {
      clearTimeout(autoTimerStartDelay);
      autoTimerStartDelay = 0;
    }
    if (readingFailsafeTimer) {
      clearTimeout(readingFailsafeTimer);
      readingFailsafeTimer = 0;
    }
  }

  function triggerPhaseAudioAndVoice(msg) {
    if (msg.phase === 'LOBBY') {
      knownPlayerCount = (msg.players || []).length;
    }
    const phaseChanged = msg.phase !== lastPhase || msg.question_index !== lastQuestionIdx;
    if (!phaseChanged) return;

    clearReadingTimers();
    lastPhase = msg.phase;
    lastQuestionIdx = msg.question_index;
    lastTickSec = -1;

    if (msg.phase === 'QUESTION_ACTIVE') {
      const effectiveLang = msg.quiz_lang || i18n.getLang();
      const willAutoSpeak = voice && voice.isEnabled() && voice.isAutoRead();
      if (willAutoSpeak && msg.question && typeof msg.question === 'object') {
        if (audio && typeof audio.playQuestionCueShort === 'function') audio.playQuestionCueShort();
        voice.speakQuestion(msg.question, msg.question_index, msg.total_questions, effectiveLang);
        if (msg.reading) {
          const armedIdx = msg.question_index;
          readingFailsafeTimer = setTimeout(() => {
            readingFailsafeTimer = 0;
            if (hostState && hostState.phase === 'QUESTION_ACTIVE' && hostState.reading && hostState.question_index === armedIdx) {
              sendCommand({ type: 'HOST_START_TIMER', expected_question_index: armedIdx });
            }
          }, 45000);
        }
      } else {
        if (voice) voice.stop();
        if (!msg.reading) {
          if (audio && typeof audio.playQuestionStart === 'function') audio.playQuestionStart();
        }
      }
    } else if (msg.phase === 'QUESTION_REVEAL') {
      if (voice) voice.stop();
      if (audio && typeof audio.playReveal === 'function') audio.playReveal(true);
    } else if (msg.phase === 'PODIUM') {
      if (voice) voice.stop();
      if (audio && typeof audio.playPodium === 'function') audio.playPodium();
      window.SheetQuizAnalytics?.track('quiz_completed', {
        question_count: msg.total_questions || 0,
        player_count: (msg.players || []).length,
        lang: i18n.getLang(),
      });
    } else {
      if (voice) voice.stop();
    }
  }

  function sendCommand(payload) {
    if (ws && ws.readyState === WebSocket.OPEN) {
      try {
        ws.send(JSON.stringify(payload));
      } catch (_) {}
    }
  }

  function sendNext() {
    sendCommand({ type: 'HOST_NEXT' });
  }

  function gotoQuestion(idx) {
    if (!hostState || idx < 0 || idx >= hostState.total_questions) return;
    sendCommand({ type: 'HOST_GOTO', question_index: idx });
    if (!isDesktopLayout() && navOpen) {
      setNavOpen(false, { skipFocus: true });
    }
  }

  function reopenQuestion(idx) {
    if (!hostState || idx < 0 || idx >= hostState.total_questions) return;
    if (!window.confirm(t('nav_reopen_confirm', { idx: idx + 1 }))) return;
    sendCommand({ type: 'HOST_REOPEN', question_index: idx });
    if (!isDesktopLayout() && navOpen) {
      setNavOpen(false, { skipFocus: true });
    }
  }

  function gotoPhase(phase) {
    sendCommand({ type: 'HOST_PHASE', phase });
    if (!isDesktopLayout() && navOpen) {
      setNavOpen(false, { skipFocus: true });
    }
  }

  function gotoRelativeQuestion(delta) {
    if (!hostState || !hostState.total_questions) return;
    const base = hostState.phase === 'LOBBY' && delta > 0 ? -1 : hostState.question_index;
    const next = Math.max(0, Math.min(hostState.total_questions - 1, base + delta));
    gotoQuestion(next);
  }

  function syncNavDockClass() {
    const docked = Boolean(navOpen && isDesktopLayout() && hostView && !hostView.classList.contains('hidden'));
    document.body.classList.toggle('host-nav-docked', docked);
    const drawer = document.getElementById('host-nav-drawer');
    if (drawer) {
      if (docked) {
        drawer.removeAttribute('aria-modal');
      } else {
        drawer.setAttribute('aria-modal', 'true');
      }
    }
  }

  function setNavOpen(open, opts = {}) {
    navOpen = Boolean(open);
    const drawer = document.getElementById('host-nav-drawer');
    const tab = document.getElementById('host-nav-tab');
    const backdrop = document.getElementById('host-nav-backdrop');
    if (drawer) {
      drawer.classList.toggle('open', navOpen);
      drawer.setAttribute('aria-hidden', navOpen ? 'false' : 'true');
      drawer.inert = !navOpen;
    }
    if (backdrop) {
      backdrop.classList.toggle('open', navOpen);
    }
    if (tab) {
      tab.setAttribute('aria-expanded', navOpen ? 'true' : 'false');
      const chev = tab.querySelector('.nav-tab-chevron');
      if (chev) chev.textContent = navOpen ? '›' : '‹';
    }
    if (hostView) {
      hostView.querySelectorAll('[data-open-nav]').forEach((btn) => {
        btn.setAttribute('aria-expanded', navOpen ? 'true' : 'false');
      });
    }
    syncNavDockClass();
    if (!opts.skipFocus) {
      if (navOpen) {
        const closeBtn = document.getElementById('host-nav-close');
        if (closeBtn) closeBtn.focus();
      } else if (tab) {
        tab.focus();
      }
    } else if (!navOpen && drawer && drawer.contains(document.activeElement) && tab) {
      tab.focus();
    }
  }

  function toggleNavDrawer() {
    setNavOpen(!navOpen);
  }

  function navInlineBtnHTML(s) {
    const total = s.total_questions || (s.questions || []).length || 0;
    const done = s.completed_count || 0;
    return `<button type="button" class="btn btn-secondary host-nav-inline-btn" data-open-nav aria-controls="host-nav-drawer" aria-expanded="${navOpen ? 'true' : 'false'}">☰ ${SQ.esc(t('nav_open_btn', { done, total }))}</button>`;
  }

  function ensureNavShell() {
    if (navRoot.dataset.built === '1') return;
    navRoot.dataset.built = '1';
    navRoot.innerHTML = `
      <button type="button" class="host-nav-tab" id="host-nav-tab" aria-expanded="false" aria-controls="host-nav-drawer" aria-labelledby="nav-tab-label nav-tab-count">
        <span class="nav-tab-chevron" aria-hidden="true">‹</span>
        <span class="nav-tab-label" id="nav-tab-label"></span>
        <span class="nav-tab-count" id="nav-tab-count"></span>
      </button>
      <div class="host-nav-backdrop" id="host-nav-backdrop"></div>
      <aside class="host-nav-drawer" id="host-nav-drawer" role="dialog" aria-modal="true" aria-hidden="true" inert aria-labelledby="host-nav-title">
        <div class="host-nav-head">
          <div>
            <div class="card-badge" id="host-nav-progress-badge"></div>
            <h2 id="host-nav-title"></h2>
          </div>
          <button type="button" class="icon-btn" id="host-nav-close" aria-label="Close">✕</button>
        </div>
        <div class="host-nav-progress-track"><div class="host-nav-progress-fill" id="host-nav-progress-fill"></div></div>
        <div class="host-nav-quick" id="host-nav-quick" role="group" aria-label="Question navigation"></div>
        <div class="host-nav-scores" id="host-nav-scores" role="status" aria-live="polite" aria-atomic="true"></div>
        <div class="host-nav-list" id="host-nav-list" role="region" aria-labelledby="host-nav-title"></div>
      </aside>
    `;

    document.getElementById('host-nav-tab')?.addEventListener('click', toggleNavDrawer);
    document.getElementById('host-nav-close')?.addEventListener('click', () => setNavOpen(false));
    document.getElementById('host-nav-backdrop')?.addEventListener('click', () => setNavOpen(false));
  }

  function renderNavDrawer() {
    if (!navRoot) return;
    if (!hostState || !hostView || hostView.classList.contains('hidden')) {
      navRoot.classList.add('hidden');
      navRoot.inert = true;
      document.body.classList.remove('host-nav-docked');
      return;
    }
    navRoot.classList.remove('hidden');
    navRoot.inert = false;
    ensureNavShell();
    setNavOpen(navOpen, { skipFocus: true });

    const s = hostState;
    const total = s.total_questions || (s.questions || []).length || 0;
    const done = s.completed_count || 0;

    const tabLabel = document.getElementById('nav-tab-label');
    const tabCount = document.getElementById('nav-tab-count');
    if (tabLabel) tabLabel.textContent = t('nav_tab_label');
    if (tabCount) {
      tabCount.textContent = s.phase === 'LOBBY' ? `${done}/${total}` : `Q${s.question_index + 1}/${total}`;
    }

    const titleEl = document.getElementById('host-nav-title');
    const progBadge = document.getElementById('host-nav-progress-badge');
    const progFill = document.getElementById('host-nav-progress-fill');
    const closeBtn = document.getElementById('host-nav-close');
    if (titleEl) titleEl.textContent = t('nav_drawer_title');
    if (progBadge) progBadge.textContent = t('nav_progress', { done, total });
    if (progFill) {
      const ratio = total > 0 ? Math.max(0, Math.min(1, done / total)) : 0;
      progFill.style.transform = `scaleX(${ratio.toFixed(4)})`;
    }
    if (closeBtn) closeBtn.setAttribute('aria-label', t('nav_close'));

    const quickEl = document.getElementById('host-nav-quick');
    const savedQuickFocus = (() => {
      if (!quickEl || !quickEl.contains(document.activeElement)) return null;
      const el = document.activeElement;
      if (el.hasAttribute('data-nav-action')) return { attr: 'data-nav-action', val: el.getAttribute('data-nav-action') };
      if (el.hasAttribute('data-phase')) return { attr: 'data-phase', val: el.getAttribute('data-phase') };
      return null;
    })();
    if (quickEl) {
      const canPrev = total > 0 && (s.phase !== 'LOBBY' ? s.question_index > 0 : false);
      const canNext = total > 0 && (s.phase === 'LOBBY' || s.question_index + 1 < total);
      quickEl.innerHTML = `
        <div class="nav-quick-row">
          <button type="button" class="btn btn-secondary nav-mini-btn" data-nav-action="prev" ${canPrev ? '' : 'disabled'}>← ${SQ.esc(t('nav_prev_q'))}</button>
          <button type="button" class="btn btn-secondary nav-mini-btn" data-nav-action="next" ${canNext ? '' : 'disabled'}>${SQ.esc(t('nav_next_q'))} →</button>
        </div>
        <div class="nav-quick-phases">
          <button type="button" class="chip-pill ${s.phase === 'LOBBY' ? 'active' : ''}" data-phase="LOBBY" aria-pressed="${s.phase === 'LOBBY' ? 'true' : 'false'}">${SQ.esc(t('nav_jump_lobby'))}</button>
          <button type="button" class="chip-pill ${s.phase === 'LEADERBOARD' ? 'active' : ''}" data-phase="LEADERBOARD" aria-pressed="${s.phase === 'LEADERBOARD' ? 'true' : 'false'}">${SQ.esc(t('nav_jump_leaderboard'))}</button>
          <button type="button" class="chip-pill ${s.phase === 'PODIUM' ? 'active' : ''}" data-phase="PODIUM" aria-pressed="${s.phase === 'PODIUM' ? 'true' : 'false'}">${SQ.esc(t('nav_jump_podium'))}</button>
        </div>
      `;
      quickEl.querySelectorAll('[data-nav-action]').forEach((btn) => {
        btn.addEventListener('click', () => {
          const act = btn.getAttribute('data-nav-action');
          gotoRelativeQuestion(act === 'prev' ? -1 : 1);
        });
      });
      quickEl.querySelectorAll('[data-phase]').forEach((btn) => {
        btn.addEventListener('click', () => {
          gotoPhase(btn.getAttribute('data-phase'));
        });
      });
      if (savedQuickFocus) {
        const restoreEl = Array.from(quickEl.querySelectorAll(`[${savedQuickFocus.attr}]`))
          .find((el) => el.getAttribute(savedQuickFocus.attr) === savedQuickFocus.val);
        if (restoreEl && !restoreEl.disabled && typeof restoreEl.focus === 'function') {
          restoreEl.focus();
        }
      }
    }

    const scoresEl = document.getElementById('host-nav-scores');
    if (scoresEl) {
      const top3 = (Array.isArray(s.players) ? s.players : []).filter((p) => p && typeof p === 'object').slice(0, 3);
      const chips = top3.length
        ? top3.map((p, i) => `<span class="nav-score-chip"><strong>#${i + 1}</strong> ${SQ.esc(p.name)} <em>${SQ.esc(t('pts', { n: p.score }))}</em></span>`).join('')
        : `<span class="muted small">${SQ.esc(t('no_scores_yet'))}</span>`;
      scoresEl.innerHTML = `
        <div class="nav-scores-label">${SQ.esc(t('nav_scores_preserved'))}</div>
        <div class="nav-scores-row">${chips}</div>
      `;
    }

    const listEl = document.getElementById('host-nav-list');
    if (listEl) {
      const prevScroll = listEl.scrollTop;
      const savedListFocus = (() => {
        if (!listEl.contains(document.activeElement)) return null;
        const el = document.activeElement;
        if (el.hasAttribute('data-goto-idx')) return { attr: 'data-goto-idx', val: el.getAttribute('data-goto-idx') };
        if (el.hasAttribute('data-reopen-idx')) return { attr: 'data-reopen-idx', val: el.getAttribute('data-reopen-idx') };
        return null;
      })();
      const items = (Array.isArray(s.questions) ? s.questions : [])
        .filter((q) => q && typeof q === 'object' && normalizeIndex(q.index) >= 0);
      listEl.innerHTML = items.map((q) => {
        const isCurrent = s.phase !== 'LOBBY' && s.phase !== 'PODIUM' && q.index === s.question_index;
        const st = q.status === 'revealed' || q.status === 'active' ? q.status : 'unplayed';
        const statusLabel = st === 'revealed'
          ? `✓ ${t('nav_status_revealed')}`
          : (st === 'active' ? `● ${t('nav_status_active')}` : `○ ${t('nav_status_unplayed')}`);
        const typeKey = q.type === 'number' ? 'nav_type_number' : (q.type === 'text' ? 'nav_type_text' : 'nav_type_mcq');
        const practiceTag = q.practice ? `<span class="nav-q-practice">${SQ.esc(t('practice_pill_short'))}</span>` : '';
        const ansCount = Number(q.answered_count);
        const ansBadge = Number.isFinite(ansCount) && ansCount > 0 ? `<span class="nav-q-ans">${SQ.esc(t('nav_answered_badge', { n: ansCount }))}</span>` : '';
        const reopenBtn = st === 'revealed'
          ? `<button type="button" class="nav-reopen-btn" data-reopen-idx="${q.index}" title="${SQ.esc(t('nav_reopen_btn'))}" aria-label="${SQ.esc(t('nav_reopen_btn'))} Q${q.index + 1}">↺</button>`
          : '';
        return `
          <div class="nav-q-item status-${st} ${isCurrent ? 'current' : ''}">
            <button type="button" class="nav-q-main" data-goto-idx="${q.index}"${isCurrent ? ' aria-current="true"' : ''}>
              <div class="nav-q-top">
                <span class="nav-q-num">Q${q.index + 1}</span>
                <span class="nav-q-status status-${st}">${SQ.esc(statusLabel)}</span>
                ${practiceTag}
                <span class="nav-q-type">${SQ.esc(t(typeKey))}</span>
                ${ansBadge}
              </div>
              <div class="nav-q-prompt">${SQ.esc(q.prompt)}</div>
            </button>
            ${reopenBtn}
          </div>
        `;
      }).join('');
      listEl.scrollTop = prevScroll;

      listEl.querySelectorAll('[data-goto-idx]').forEach((el) => {
        const idx = Number(el.getAttribute('data-goto-idx'));
        el.addEventListener('click', () => gotoQuestion(idx));
      });
      listEl.querySelectorAll('[data-reopen-idx]').forEach((btn) => {
        btn.addEventListener('click', () => {
          reopenQuestion(Number(btn.getAttribute('data-reopen-idx')));
        });
      });
      if (savedListFocus) {
        const restoreEl = Array.from(listEl.querySelectorAll(`[${savedListFocus.attr}]`))
          .find((el) => el.getAttribute(savedListFocus.attr) === savedListFocus.val);
        if (restoreEl && !restoreEl.disabled && typeof restoreEl.focus === 'function') {
          restoreEl.focus();
        }
      }
    }
  }

  function renderVoiceBarHTML(s) {
    if (!voice) return '';
    const vs = voice.getState();
    const badgeText = vs.geminiLive ? t('voice_gemini_badge') : t('voice_local_badge');
    const isActive = s.phase === 'QUESTION_ACTIVE';
    const isReveal = s.phase === 'QUESTION_REVEAL';
    const showSpeakBtn = isActive || isReveal;
    const isVoiceBusy = vs.state === 'speaking' || vs.state === 'connecting' || vs.state === 'reconnecting' || vs.state === 'resuming';

    const voiceSelect = vs.geminiLive && (vs.availableVoices || []).length
      ? `<select id="voice-select" class="voice-select" aria-label="${SQ.esc(t('voice_select_aria'))}">
          ${vs.availableVoices.map((v) => `<option value="${SQ.esc(v)}" ${v === vs.voiceName ? 'selected' : ''}>${SQ.esc(v)}</option>`).join('')}
        </select>`
      : '';

    const speakBtn = showSpeakBtn
      ? `<button type="button" class="btn btn-secondary voice-action-btn" id="voice-speak-btn">${SQ.esc(isVoiceBusy ? t('voice_stop_btn') : (isReveal ? t('voice_read_answer_btn') : t('voice_read_btn')))}</button>`
      : '';

    const hint = s.phase === 'LOBBY'
      ? `<p class="muted small voice-lobby-hint">${SQ.esc(vs.geminiLive ? t('voice_lobby_hint') : t('voice_local_hint'))}</p>`
      : '';

    const transcriptHTML = showSpeakBtn
      ? `<div class="voice-transcript ${vs.transcript ? '' : 'empty'}" id="host-voice-transcript">${SQ.esc(vs.transcript || '')}</div>`
      : '';

    return `
      <div class="voice-bar" id="host-voice-bar">
        <div class="voice-bar-row">
          <span class="voice-badge ${vs.geminiLive ? 'gemini' : 'local'}">
            <span class="voice-eq ${isVoiceBusy ? 'speaking' : ''}" aria-hidden="true"><i></i><i></i><i></i></span>
            <span>${SQ.esc(badgeText)}</span>
          </span>
          <span class="voice-status-text" id="host-voice-status" role="status" aria-live="polite" aria-atomic="true"></span>
          <div class="voice-controls">
            <button type="button" class="chip-pill ${vs.enabled ? 'active' : ''}" id="voice-toggle-btn" aria-pressed="${vs.enabled ? 'true' : 'false'}">${SQ.esc(vs.enabled ? t('voice_on') : t('voice_off'))}</button>
            <button type="button" class="chip-pill ${vs.autoRead ? 'active' : ''}" id="voice-auto-btn" aria-pressed="${vs.autoRead ? 'true' : 'false'}">${SQ.esc(t('voice_auto_label'))}</button>
            <button type="button" class="chip-pill ${vs.readOptions ? 'active' : ''}" id="voice-read-opts-btn" aria-pressed="${vs.readOptions ? 'true' : 'false'}">${SQ.esc(t('voice_read_options_label'))}</button>
            <button type="button" class="chip-pill ${waitForRead ? 'active' : ''}" id="voice-wait-read-btn" aria-pressed="${waitForRead ? 'true' : 'false'}">${SQ.esc(t('wait_for_read_label'))}</button>
            ${voiceSelect}
            ${speakBtn}
          </div>
        </div>
        ${hint}
        ${transcriptHTML}
      </div>
    `;
  }

  function renderLobbyConfigHTML(s) {
    if (!s || s.phase !== 'LOBBY') return '';
    const pc = Number(s.practice_count || 0);
    return `
      <div class="lobby-config-bar" id="host-lobby-config">
        <span class="lobby-config-label">${SQ.esc(t('lobby_practice_label'))}</span>
        <div class="lobby-config-chips" role="group" aria-label="${SQ.esc(t('lobby_practice_label'))}">
          <button type="button" class="chip-pill ${pc === 0 ? 'active' : ''}" data-practice-count="0" aria-pressed="${pc === 0 ? 'true' : 'false'}">${SQ.esc(t('lobby_practice_0'))}</button>
          <button type="button" class="chip-pill ${pc === 1 ? 'active' : ''}" data-practice-count="1" aria-pressed="${pc === 1 ? 'true' : 'false'}">${SQ.esc(t('lobby_practice_1'))}</button>
          <button type="button" class="chip-pill ${pc === 2 ? 'active' : ''}" data-practice-count="2" aria-pressed="${pc === 2 ? 'true' : 'false'}">${SQ.esc(t('lobby_practice_2'))}</button>
        </div>
      </div>
    `;
  }

  function wireVoiceBar(s) {
    if (!voice) return;
    const toggleBtn = document.getElementById('voice-toggle-btn');
    const autoBtn = document.getElementById('voice-auto-btn');
    const readOptsBtn = document.getElementById('voice-read-opts-btn');
    const waitReadBtn = document.getElementById('voice-wait-read-btn');
    const voiceSel = document.getElementById('voice-select');
    const speakBtn = document.getElementById('voice-speak-btn');
    const effectiveLang = (s && s.quiz_lang) || i18n.getLang();

    if (toggleBtn) {
      toggleBtn.addEventListener('click', () => {
        voice.setEnabled(!voice.isEnabled());
      });
    }
    if (autoBtn) {
      autoBtn.addEventListener('click', () => {
        voice.setAutoRead(!voice.isAutoRead());
      });
    }
    if (readOptsBtn) {
      readOptsBtn.addEventListener('click', () => {
        voice.setReadOptions(!voice.isReadOptions());
      });
    }
    if (waitReadBtn) {
      waitReadBtn.addEventListener('click', () => {
        waitForRead = !waitForRead;
        try { localStorage.setItem('sheetquiz_wait_for_read', waitForRead ? 'on' : 'off'); } catch (_) {}
        sendCommand({ type: 'HOST_CONFIG', wait_for_read: waitForRead });
        updateVoiceUI();
      });
    }
    if (voiceSel) {
      voiceSel.addEventListener('change', () => {
        voice.setVoice(voiceSel.value);
      });
    }
    if (speakBtn) {
      speakBtn.addEventListener('click', () => {
        const vs = voice.getState();
        if (vs.state === 'speaking' || vs.state === 'connecting' || vs.state === 'reconnecting' || vs.state === 'resuming') {
          voice.stop();
          return;
        }
        if (!voice.isEnabled()) voice.setEnabled(true);
        if (s.phase === 'QUESTION_REVEAL') {
          voice.speakReveal(s.question, s.question_index, s.total_questions, effectiveLang);
        } else if (s.phase === 'QUESTION_ACTIVE') {
          voice.speakQuestion(s.question, s.question_index, s.total_questions, effectiveLang);
        }
      });
    }
    updateVoiceUI();
  }

  function updateVoiceUI() {
    if (!voice || !hostState) return;
    const vs = voice.getState();
    const isVoiceConnecting = vs.state === 'connecting' || vs.state === 'reconnecting' || vs.state === 'resuming';
    const isVoiceBusy = vs.state === 'speaking' || isVoiceConnecting;

    const statusEl = document.getElementById('host-voice-status');
    if (statusEl) {
      const key = isVoiceConnecting
        ? 'voice_state_connecting'
        : (vs.state === 'speaking' ? 'voice_state_speaking' : (vs.state === 'error' ? 'voice_state_error' : 'voice_state_idle'));
      const isVoiceErr = vs.enabled && vs.state === 'error';
      statusEl.setAttribute('role', isVoiceErr ? 'alert' : 'status');
      statusEl.setAttribute('aria-live', isVoiceErr ? 'assertive' : 'polite');
      statusEl.textContent = vs.enabled ? t(key) : t('voice_off');
    }

    const eq = document.querySelector('#host-voice-bar .voice-eq');
    if (eq) eq.classList.toggle('speaking', isVoiceBusy);

    const toggleBtn = document.getElementById('voice-toggle-btn');
    if (toggleBtn) {
      toggleBtn.classList.toggle('active', vs.enabled);
      toggleBtn.setAttribute('aria-pressed', vs.enabled ? 'true' : 'false');
      toggleBtn.textContent = t(vs.enabled ? 'voice_on' : 'voice_off');
    }

    const autoBtn = document.getElementById('voice-auto-btn');
    if (autoBtn) {
      autoBtn.classList.toggle('active', vs.autoRead);
      autoBtn.setAttribute('aria-pressed', vs.autoRead ? 'true' : 'false');
    }

    const readOptsBtn = document.getElementById('voice-read-opts-btn');
    if (readOptsBtn) {
      readOptsBtn.classList.toggle('active', vs.readOptions);
      readOptsBtn.setAttribute('aria-pressed', vs.readOptions ? 'true' : 'false');
    }

    const waitReadBtn = document.getElementById('voice-wait-read-btn');
    if (waitReadBtn) {
      waitReadBtn.classList.toggle('active', waitForRead);
      waitReadBtn.setAttribute('aria-pressed', waitForRead ? 'true' : 'false');
    }

    const speakBtn = document.getElementById('voice-speak-btn');
    if (speakBtn) {
      const isReveal = hostState.phase === 'QUESTION_REVEAL';
      speakBtn.textContent = isVoiceBusy
        ? t('voice_stop_btn')
        : (isReveal ? t('voice_read_answer_btn') : t('voice_read_btn'));
    }

    const trEl = document.getElementById('host-voice-transcript');
    if (trEl) {
      trEl.textContent = vs.transcript || '';
      trEl.classList.toggle('empty', !vs.transcript);
    }
  }

  function wsBannerHTML() {
    if (wsConnState === 'connected') return '';
    if (!roomCode && wsConnState !== 'offline') return '';
    const isOffline = wsConnState === 'offline';
    const msgKey = isOffline ? 'ws_offline' : 'ws_reconnecting';
    const roleAttr = isOffline ? 'alert' : 'status';
    const liveAttr = isOffline ? 'assertive' : 'polite';
    const retryBtn = roomCode
      ? `<button type="button" class="btn btn-secondary btn-compact" id="host-ws-retry-btn">${SQ.esc(t('ws_retry_btn'))}</button>`
      : '';
    return `
      <div class="ws-reconnect-banner" role="${roleAttr}" aria-live="${liveAttr}" aria-atomic="true">
        <span>${SQ.esc(t(msgKey))}</span>
        ${retryBtn}
      </div>
    `;
  }

  function wsStatusPillHTML() {
    const cls = wsConnState === 'offline' ? 'is-offline' : (wsConnState === 'reconnecting' || wsConnState === 'connecting' ? 'is-reconnecting' : 'is-live');
    const key = wsConnState === 'offline' ? 'ws_offline_pill' : (wsConnState === 'reconnecting' || wsConnState === 'connecting' ? 'ws_reconnecting_pill' : 'ws_connected_pill');
    return `<span class="ws-status-pill ${cls}" id="host-ws-pill" role="status" aria-live="polite" aria-atomic="true"><span class="dot" aria-hidden="true"></span><span>${SQ.esc(t(key))}</span></span>`;
  }

  function wireHostRetryBtn() {
    const wsRetryBtn = document.getElementById('host-ws-retry-btn');
    if (wsRetryBtn) {
      wsRetryBtn.addEventListener('click', () => {
        reconnectDelay = 500;
        connectWS();
      });
    }
  }

  function syncHostTopbar(s) {
    if (!s || !topbarMeta) return;
    topbarMeta.innerHTML = `${wsStatusPillHTML()}<span class="pill">${SQ.esc(t('host_pill', { code: s.room_code }))}</span>`;
  }

  function syncHostConnUI() {
    if (!hostState) {
      renderHost();
      return;
    }
    syncHostTopbar(hostState);
    const slot = document.getElementById('host-ws-banner-slot');
    if (slot) {
      slot.innerHTML = wsBannerHTML();
      wireHostRetryBtn();
    }
  }

  function sendPauseToggle() {
    if (!hostState || hostState.phase !== 'QUESTION_ACTIVE') return;
    sendCommand({ type: 'HOST_PAUSE' });
  }

  function sendExtendTimer(seconds = 10) {
    if (!hostState || hostState.phase !== 'QUESTION_ACTIVE') return;
    sendCommand({ type: 'HOST_EXTEND_TIMER', seconds });
  }

  function sendLockToggle() {
    if (!hostState) return;
    sendCommand({ type: 'HOST_LOCK' });
  }

  function kickPlayer(playerID, playerName) {
    if (!playerID) return;
    if (!window.confirm(t('host_kick_confirm', { name: playerName }))) return;
    sendCommand({ type: 'HOST_KICK', target_player_id: playerID });
  }

  function overrideOpenAnswer(qIdx, targetPlayerID, correct) {
    if (!targetPlayerID) return;
    sendCommand({
      type: 'HOST_OVERRIDE_ANSWER',
      question_index: qIdx,
      target_player_id: targetPlayerID,
      correct: Boolean(correct),
    });
  }

  async function exportRoomCSV(code) {
    if (!code) return;
    try {
      const headers = {};
      if (hostToken) headers.Authorization = `Bearer ${hostToken}`;
      const resp = await fetch(SQ.apiUrl(`api/rooms/${encodeURIComponent(code)}/export.csv`), { headers });
      if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
      const blob = await resp.blob();
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      const safeCode = String(code).replace(/[^A-Za-z0-9_-]/g, '');
      a.download = `sheetquiz-${safeCode || 'room'}-results.csv`;
      try {
        document.body.appendChild(a);
        a.click();
      } finally {
        if (a.parentNode) {
          a.parentNode.removeChild(a);
        }
        setTimeout(() => URL.revokeObjectURL(url), 1000);
      }
    } catch (_) {
      SQ.toast(t('host_export_csv_err'), true);
    }
  }

  function lobbyBadgesHTML(players) {
    const list = Array.isArray(players) ? players.filter((p) => p && typeof p === 'object') : [];
    if (!list.length) {
      return `<p class="muted">${SQ.esc(t('waiting_players'))}</p>`;
    }
    const canMerge = list.length > 1;
    return list.map((p) => {
      const mergeBtn = canMerge && !p.connected && p.id
        ? `<button type="button" class="player-merge-btn" data-merge-id="${SQ.esc(p.id)}" data-merge-name="${SQ.esc(p.name)}" aria-label="${SQ.esc(t('host_merge_btn', { name: p.name }))}" title="${SQ.esc(t('host_merge_btn', { name: p.name }))}">⇄</button>`
        : '';
      return `
      <span class="player-badge ${p.connected ? '' : 'offline'}">
        <span class="dot" aria-hidden="true"></span>
        <span>${SQ.esc(p.name)}</span>
        ${mergeBtn}
        <button type="button" class="player-kick-btn" data-kick-id="${SQ.esc(p.id)}" data-kick-name="${SQ.esc(p.name)}" aria-label="${SQ.esc(t('host_kick_btn', { name: p.name }))}" title="${SQ.esc(t('host_kick_btn', { name: p.name }))}">✕</button>
      </span>
    `;
    }).join('');
  }

  function openMergePlayerDialog(srcID, srcName) {
    const dlg = document.getElementById('merge-player-dialog');
    const descEl = document.getElementById('merge-dialog-desc');
    const listEl = document.getElementById('merge-target-list');
    const closeX = document.getElementById('merge-dialog-close-x');
    if (!dlg || !listEl || !hostState || !srcID || typeof dlg.showModal !== 'function' || dlg.open) return;
    const candidates = (Array.isArray(hostState.players) ? hostState.players : []).filter((p) => p && typeof p === 'object' && p.id && p.id !== srcID);
    if (!candidates.length) return;
    if (closeX) closeX.setAttribute('aria-label', t('nav_close'));
    if (descEl) descEl.textContent = t('merge_dialog_desc', { name: srcName });

    listEl.innerHTML = candidates.map((p) => `
      <button type="button" class="merge-target-btn" data-target-id="${SQ.esc(p.id)}" data-target-name="${SQ.esc(p.name)}">
        <span class="dot ${p.connected ? 'is-online' : 'is-offline'}" aria-hidden="true"></span>
        <span><strong>${SQ.esc(p.name)}</strong></span>
        <span class="lb-score">${SQ.esc(t('pts', { n: p.score }))}</span>
      </button>
    `).join('');

    listEl.querySelectorAll('[data-target-id]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const dstID = btn.getAttribute('data-target-id');
        if (!dstID) return;
        const dstName = btn.getAttribute('data-target-name') || '';
        sendCommand({
          type: 'HOST_MERGE_PLAYER',
          source_player_id: srcID,
          target_player_id: dstID,
        });
        dlg.close();
        SQ.toast(t('merge_done_toast', { src: srcName, dst: dstName }));
      });
    });

    const opener = document.activeElement;
    SQ.wireDialogBackdrop(dlg);
    dlg.addEventListener('close', () => {
      if (opener && opener.isConnected !== false && typeof opener.focus === 'function') {
        opener.focus();
      } else {
        const fallback = document.getElementById('host-next-btn');
        if (fallback && typeof fallback.focus === 'function') fallback.focus();
      }
    }, { once: true });
    dlg.showModal();
  }

  function wireLobbyRosterEvents() {
    const grid = document.getElementById('host-roster-grid');
    if (!grid) return;
    grid.querySelectorAll('[data-kick-id]').forEach((btn) => {
      btn.addEventListener('click', () => {
        kickPlayer(btn.getAttribute('data-kick-id'), btn.getAttribute('data-kick-name') || '');
      });
    });
    grid.querySelectorAll('[data-merge-id]').forEach((btn) => {
      btn.addEventListener('click', () => {
        openMergePlayerDialog(btn.getAttribute('data-merge-id'), btn.getAttribute('data-merge-name') || '');
      });
    });
  }

  function renderLobbyRoster(players) {
    const countEl = document.getElementById('host-players-count');
    const gridEl = document.getElementById('host-roster-grid');
    if (!countEl || !gridEl) return false;
    const list = Array.isArray(players) ? players.filter((p) => p && typeof p === 'object') : [];
    const savedRosterFocus = (() => {
      if (!gridEl.contains(document.activeElement)) return null;
      const el = document.activeElement;
      if (el.hasAttribute('data-kick-id')) return { attr: 'data-kick-id', val: el.getAttribute('data-kick-id') };
      if (el.hasAttribute('data-merge-id')) return { attr: 'data-merge-id', val: el.getAttribute('data-merge-id') };
      return null;
    })();
    countEl.textContent = t('players_count', { count: list.length });
    gridEl.innerHTML = lobbyBadgesHTML(list);
    wireLobbyRosterEvents();
    if (savedRosterFocus) {
      const target = Array.from(gridEl.querySelectorAll(`[${savedRosterFocus.attr}]`))
        .find((el) => el.getAttribute(savedRosterFocus.attr) === savedRosterFocus.val);
      if (target && !target.disabled && typeof target.focus === 'function') {
        target.focus();
      }
    }
    return true;
  }

  function patchLobbyHeaderDOM(s) {
    const lockBtn = document.getElementById('host-lock-btn');
    const lockedPill = document.getElementById('host-locked-pill');
    if (!lockBtn && !lockedPill) return false;
    syncHostConnUI();
    if (lockBtn) {
      lockBtn.textContent = t(s.locked ? 'host_unlock_btn' : 'host_lock_btn');
      lockBtn.setAttribute('aria-pressed', s.locked ? 'true' : 'false');
      lockBtn.classList.toggle('is-locked', Boolean(s.locked));
    }
    if (lockedPill) {
      lockedPill.classList.toggle('hidden', !s.locked);
    }
    return true;
  }

  function startHostTimer(s) {
    cancelAnimationFrame(timerRaf);
    timerRaf = 0;
    if (!s || s.phase !== 'QUESTION_ACTIVE' || !s.question || typeof s.question !== 'object') return;
    const rawTimeSec = Number(s.question.time_sec);
    const totalMs = Math.max(1000, (Number.isFinite(rawTimeSec) && rawTimeSec > 0 ? rawTimeSec : 15) * 1000);
    const fill = document.getElementById('host-timer-fill');
    const secEl = document.getElementById('host-timer-sec');

    if (s.reading) {
      const rawRem = Number(s.remaining_ms);
      const rem = Number.isFinite(rawRem) && rawRem > 0 ? rawRem : totalMs;
      const secLeft = Math.ceil(rem / 1000);
      if (fill) {
        fill.style.transform = 'scaleX(1)';
        fill.classList.remove('urgent', 'paused');
        fill.classList.add('reading');
      }
      if (secEl) {
        secEl.textContent = `🔊 ${t('player_reading_pill')} · ${t('player_seconds_left', { s: secLeft })}`;
        secEl.classList.remove('urgent', 'paused');
      }
      return;
    }

    if (fill) fill.classList.remove('reading');

    if (s.paused) {
      const rawRem = Number(s.remaining_ms);
      const rem = Number.isFinite(rawRem) && rawRem > 0 ? rawRem : 0;
      const ratio = Math.max(0, Math.min(1, rem / totalMs));
      const secLeft = Math.ceil(rem / 1000);
      if (fill) {
        fill.style.transform = `scaleX(${ratio.toFixed(4)})`;
        fill.classList.toggle('urgent', secLeft <= 5 && rem > 0);
        fill.classList.add('paused');
      }
      if (secEl) {
        secEl.textContent = `⏸ ${t('player_seconds_left', { s: secLeft })} · ${t('host_paused_badge')}`;
        secEl.classList.toggle('urgent', secLeft <= 5 && rem > 0);
        secEl.classList.add('paused');
      }
      return;
    }

    if (fill) fill.classList.remove('paused');
    if (secEl) secEl.classList.remove('paused');
    if (typeof s.ends_at_unix_ms !== 'number' || !Number.isFinite(s.ends_at_unix_ms) || s.ends_at_unix_ms <= 0) return;

    let lastShownSec = -1;
    let lastUrgent = null;
    const tick = () => {
      const fillAlive = Boolean(fill && fill.isConnected !== false);
      const secAlive = Boolean(secEl && secEl.isConnected !== false);
      if (!fillAlive && !secAlive) {
        timerRaf = 0;
        return;
      }
      const serverNow = Date.now() + clockOffsetMs;
      const rem = Math.max(0, s.ends_at_unix_ms - serverNow);
      const ratio = Math.max(0, Math.min(1, rem / totalMs));
      const secLeft = Math.ceil(rem / 1000);
      const isUrgent = secLeft <= 5 && rem > 0;
      if (fill) {
        fill.style.transform = `scaleX(${ratio.toFixed(4)})`;
        if (isUrgent !== lastUrgent) {
          fill.classList.toggle('urgent', isUrgent);
        }
      }
      if (secEl && (secLeft !== lastShownSec || isUrgent !== lastUrgent)) {
        secEl.textContent = `⏱ ${t('player_seconds_left', { s: secLeft })}`;
        if (isUrgent !== lastUrgent) {
          secEl.classList.toggle('urgent', isUrgent);
        }
      }
      lastShownSec = secLeft;
      lastUrgent = isUrgent;
      if (secLeft > 0 && secLeft <= 5 && secLeft !== lastTickSec) {
        lastTickSec = secLeft;
        if (audio && typeof audio.playTick === 'function') audio.playTick(secLeft <= 2);
        if (secLeft === 5) {
          SQ.announce(t('player_seconds_left', { s: secLeft }));
        }
      }
      if (rem > 0) {
        timerRaf = requestAnimationFrame(tick);
      } else {
        timerRaf = 0;
      }
    };
    timerRaf = requestAnimationFrame(tick);
  }

  function patchActiveHostDOM(s) {
    const fillEl = document.getElementById('host-timer-fill');
    const secEl = document.getElementById('host-timer-sec');
    if (!fillEl && !secEl) return false;
    syncHostConnUI();
    const ansCounter = document.getElementById('host-answer-counter');
    if (ansCounter) {
      ansCounter.textContent = t('answered_of', { answered: s.answered, total: s.total_connected });
    }
    const pauseBtn = document.getElementById('host-pause-btn');
    if (pauseBtn) {
      pauseBtn.disabled = Boolean(s.reading);
      pauseBtn.textContent = s.paused ? `▶ ${t('host_resume_btn')}` : `⏸ ${t('host_pause_btn')}`;
      pauseBtn.setAttribute('aria-pressed', s.paused ? 'true' : 'false');
    }
    const readingPill = document.getElementById('host-reading-pill');
    if (readingPill) {
      readingPill.classList.toggle('hidden', !s.reading);
    }
    const nextBtn = document.getElementById('host-next-btn');
    if (nextBtn) {
      nextBtn.textContent = s.reading ? t('start_timer_btn') : t('skip_reveal_btn');
    }
    const pausedPill = document.getElementById('host-paused-pill');
    if (pausedPill) {
      pausedPill.classList.toggle('hidden', !s.paused);
    }
    const lockBtn = document.getElementById('host-lock-btn');
    if (lockBtn) {
      lockBtn.textContent = t(s.locked ? 'host_unlock_btn' : 'host_lock_btn');
      lockBtn.setAttribute('aria-pressed', s.locked ? 'true' : 'false');
      lockBtn.classList.toggle('is-locked', Boolean(s.locked));
    }
    const lockedPill = document.getElementById('host-locked-pill');
    if (lockedPill) {
      lockedPill.classList.toggle('hidden', !s.locked);
    }
    startHostTimer(s);
    return true;
  }

  function questionStatsHTML(stats, totalConnected) {
    if (!stats || typeof stats !== 'object') return '';
    const chips = [];
    if (typeof stats.answered_count === 'number' && Number.isFinite(stats.answered_count)) {
      chips.push(`<span class="pill">${SQ.esc(t('stats_answered', { answered: stats.answered_count, total: totalConnected || stats.answered_count }))}</span>`);
    }
    if (typeof stats.accuracy_pct === 'number' && Number.isFinite(stats.accuracy_pct)) {
      chips.push(`<span class="pill">${SQ.esc(t('stats_accuracy', { pct: Math.round(stats.accuracy_pct) }))}</span>`);
    }
    if (typeof stats.avg_response_ms === 'number' && Number.isFinite(stats.avg_response_ms) && stats.avg_response_ms > 0) {
      chips.push(`<span class="pill">${SQ.esc(t('stats_avg_time', { sec: (stats.avg_response_ms / 1000).toFixed(1) }))}</span>`);
    }
    if (stats.fastest_correct && typeof stats.fastest_correct === 'object' && stats.fastest_correct.name && typeof stats.fastest_correct.response_ms === 'number' && Number.isFinite(stats.fastest_correct.response_ms)) {
      chips.push(`<span class="pill streak-pill">⚡ ${SQ.esc(t('stats_fastest', { name: stats.fastest_correct.name, sec: (stats.fastest_correct.response_ms / 1000).toFixed(1) }))}</span>`);
    }
    return chips.length ? `<div class="stats-strip">${chips.join('')}</div>` : '';
  }

  function podiumStatsHTML(ps) {
    if (!ps || typeof ps !== 'object') return '';
    const cards = [];
    if (typeof ps.total_questions_played === 'number' && Number.isFinite(ps.total_questions_played) && ps.total_questions_played > 0) {
      const avgPct = typeof ps.avg_accuracy_pct === 'number' && Number.isFinite(ps.avg_accuracy_pct) ? Math.round(ps.avg_accuracy_pct) : 0;
      cards.push(`<div class="podium-stat-card">${SQ.esc(t('podium_best_accuracy', { pct: avgPct, n: ps.total_questions_played }))}</div>`);
    }
    if (ps.fastest_player && typeof ps.fastest_player === 'object' && ps.fastest_player.name && typeof ps.fastest_player.avg_response_ms === 'number' && Number.isFinite(ps.fastest_player.avg_response_ms)) {
      cards.push(`<div class="podium-stat-card">⚡ ${SQ.esc(t('podium_fastest_avg', { name: ps.fastest_player.name, sec: (ps.fastest_player.avg_response_ms / 1000).toFixed(1) }))}</div>`);
    }
    if (ps.longest_streak_player && typeof ps.longest_streak_player === 'object' && ps.longest_streak_player.name && typeof ps.longest_streak_player.streak === 'number' && Number.isFinite(ps.longest_streak_player.streak) && ps.longest_streak_player.streak > 1) {
      cards.push(`<div class="podium-stat-card">🔥 ${SQ.esc(t('podium_longest_streak', { name: ps.longest_streak_player.name, n: ps.longest_streak_player.streak }))}</div>`);
    }
    if (!cards.length) return '';
    return `
      <div class="podium-stats-wrap">
        <h3>${SQ.esc(t('podium_stats_title'))}</h3>
        <div class="podium-stats-grid">${cards.join('')}</div>
      </div>
    `;
  }

  function renderHost() {
    cancelAnimationFrame(timerRaf);
    timerRaf = 0;
    if (!hostView) return;
    if (!hostState) {
      hostView.innerHTML = `<div id="host-ws-banner-slot">${wsBannerHTML()}</div><div class="card"><h1 class="view-title">${SQ.esc(t('connecting'))}</h1></div>`;
      wireHostRetryBtn();
      return;
    }

    const s = hostState;
    syncHostTopbar(s);
    const banner = wsBannerHTML();
    const shortcutsBar = `
      <div class="host-shortcuts-bar">
        <span>${SQ.esc(t('host_shortcuts_hint'))}</span>
        <button type="button" class="btn btn-secondary btn-compact host-shortcuts-btn" id="host-shortcuts-btn">${SQ.esc(t('shortcuts_btn'))}</button>
      </div>
    `;
    const lockBtnHTML = `<button type="button" class="btn btn-secondary btn-compact ${s.locked ? 'is-locked' : ''}" id="host-lock-btn" aria-pressed="${s.locked ? 'true' : 'false'}">${SQ.esc(t(s.locked ? 'host_unlock_btn' : 'host_lock_btn'))}</button>`;
    const lockedPillHTML = `<span class="pill urgent ${s.locked ? '' : 'hidden'}" id="host-locked-pill" role="status" aria-live="polite" aria-atomic="true">🔒 ${SQ.esc(t('host_locked_badge'))}</span>`;

    if (s.phase === 'LOBBY') {
      const qrSrc = SQ.apiUrl(`api/rooms/${encodeURIComponent(s.room_code)}/qr`);
      const joinUrl = new URL(`?room=${encodeURIComponent(s.room_code)}`, new URL('.', window.location.href)).toString();
      const players = s.players || [];
      const badges = lobbyBadgesHTML(players);
      const modeLabel = s.scoring_mode === 'standard' ? t('mode_standard') : t('mode_speed');

      hostView.innerHTML = `
        <div id="host-ws-banner-slot">${banner}</div>
        <div class="host-lobby">
          <div class="qr-panel">
            <div class="card-badge">${SQ.esc(t('scan_to_join'))}</div>
            <button type="button" class="room-code-big room-code-copy-trigger" id="copy-room-code-big" data-copy-code="${SQ.esc(s.room_code)}" aria-label="${SQ.esc(t('copy_code_btn'))}: ${SQ.esc(s.room_code)}" title="${SQ.esc(t('copy_code_btn'))}">${SQ.esc(s.room_code)}</button>
            <div class="qr-frame" id="host-qr-frame">
              <img id="host-qr-img" src="${SQ.esc(qrSrc)}" alt="${SQ.esc(t('qr_alt', { code: s.room_code }))}" decoding="async">
            </div>
            <p class="muted small hidden" id="host-qr-fallback" role="status" aria-live="polite" aria-atomic="true">${SQ.esc(t('qr_load_error'))}</p>
            <a class="join-url-pill" href="${SQ.esc(joinUrl)}" target="_blank" rel="noopener noreferrer">${SQ.esc(joinUrl)}</a>
            <div class="copy-actions-row">
              <button type="button" class="btn btn-secondary btn-compact copy-link-btn" id="copy-room-code-btn" data-copy-code="${SQ.esc(s.room_code)}">${SQ.esc(t('copy_code_btn'))}</button>
              <button type="button" class="btn btn-secondary btn-compact copy-link-btn" id="copy-join-link-btn" data-copy-url="${SQ.esc(joinUrl)}">${SQ.esc(t('copy_link_btn'))}</button>
            </div>
          </div>
          <div class="card">
            <div class="host-header">
              <div>
                <div class="card-badge">${SQ.esc(t('mode_questions', { mode: modeLabel, count: s.total_questions }))}</div>
                <h1 class="view-title">🎯 ${SQ.esc(s.quiz_title)}</h1>
              </div>
              <div class="host-header-actions">
                ${lockedPillHTML}
                ${lockBtnHTML}
                ${navInlineBtnHTML(s)}
                <button type="button" class="btn btn-primary" id="host-next-btn">${SQ.esc(t('start_quiz_btn'))}</button>
              </div>
            </div>
            ${renderVoiceBarHTML(s)}
            ${renderLobbyConfigHTML(s)}
            <h3 id="host-players-count">${SQ.esc(t('players_count', { count: players.length }))}</h3>
            <div class="roster-grid" id="host-roster-grid" role="region" aria-live="polite" aria-labelledby="host-players-count">${badges}</div>
            ${shortcutsBar}
          </div>
        </div>
      `;
    } else if ((s.phase === 'QUESTION_ACTIVE' || s.phase === 'QUESTION_REVEAL') && s.question && typeof s.question === 'object') {
      const q = s.question;
      const isReveal = s.phase === 'QUESTION_REVEAL';
      const isOpen = q.type === 'text' || q.type === 'number';
      const safeImg = SQ.safeImageUrl(q.image_url);
      const imgAlt = q.image_alt || '';
      const imgHTML = safeImg
        ? `<div class="question-media"><button type="button" class="question-img-btn" id="host-question-img-btn" data-zoom-alt="${SQ.esc(imgAlt || q.prompt)}" aria-label="${SQ.esc(t('img_zoom_aria'))}"><img class="question-img" id="host-question-img" src="${SQ.esc(safeImg)}" alt="${SQ.esc(imgAlt)}" referrerpolicy="no-referrer" loading="eager" fetchpriority="high" decoding="async"><span class="img-zoom-chip" aria-hidden="true">🔍 ${SQ.esc(t('img_zoom_hint'))}</span></button><p class="muted small img-fallback hidden" id="host-img-fallback" role="status" aria-live="polite" aria-atomic="true">${SQ.esc(t('image_load_error'))}</p></div>`
        : '';
      const nextLabel = isReveal
        ? (q.practice ? t('practice_next_btn') : t('show_leaderboard_btn'))
        : (s.reading ? t('start_timer_btn') : t('skip_reveal_btn'));
      const practiceBadge = q.practice
        ? `<span class="pill practice-pill">🎯 ${SQ.esc(t('practice_badge'))}</span>`
        : '';
      const readingBadge = !isReveal
        ? `<span class="pill reading-pill ${s.reading ? '' : 'hidden'}" id="host-reading-pill" role="status" aria-live="polite" aria-atomic="true">🔊 ${SQ.esc(t('reading_badge'))}</span>`
        : '';
      const multBadge = q.points_multiplier && q.points_multiplier !== 1
        ? `<span class="pill multiplier-pill">${SQ.esc(t('points_multiplier_badge', { mult: q.points_multiplier }))}</span>`
        : '';
      const pausedPill = isReveal
        ? ''
        : `<span class="pill urgent paused-pill ${s.paused ? '' : 'hidden'}" id="host-paused-pill" role="status" aria-live="polite" aria-atomic="true">⏸ ${SQ.esc(t('host_paused_badge'))}</span>`;

      let bodyHTML = '';
      if (isOpen) {
        const badgeKey = q.type === 'number' ? 'open_badge_number' : 'open_badge_text';
        const tolHint = q.type === 'number' && q.tolerance > 0
          ? `<span class="pill">${SQ.esc(t('open_tolerance', { tol: q.tolerance }))}</span>`
          : '';
        if (isReveal) {
          const answers = Array.isArray(s.open_answers) ? s.open_answers.filter((a) => a && typeof a === 'object') : [];
          const chips = answers.length
            ? answers.map((a) => `
                <button type="button" class="open-answer-chip open-override-btn ${a.correct ? 'ok' : 'miss'}" data-override-player="${SQ.esc(a.player_id)}" data-override-next="${a.correct ? '0' : '1'}" aria-pressed="${a.correct ? 'true' : 'false'}" aria-label="${SQ.esc(t(a.correct ? 'host_override_mark_miss' : 'host_override_mark_ok', { name: a.player_name }))}">
                  <span>${a.correct ? '✓' : '✗'} <strong>${SQ.esc(a.player_name)}</strong></span>
                  <span>${SQ.esc(a.text)}</span>
                </button>
              `).join('')
            : `<p class="muted">${SQ.esc(t('no_open_answers'))}</p>`;
          const overrideHint = answers.length
            ? `<p class="muted small open-override-hint">${SQ.esc(t('host_override_hint'))}</p>`
            : '';
          bodyHTML = `
            <div class="open-reveal-box">
              <div class="open-answer-hero">✓ ${SQ.esc(t('correct_answer_is', { ans: q.correct_answer || '' }))}</div>
              ${tolHint}
              <div class="open-answers-grid">${chips}</div>
              ${overrideHint}
            </div>
          `;
        } else {
          bodyHTML = `
            <div class="open-active-box">
              <span class="card-badge accent">${SQ.esc(t(badgeKey))}</span>
              ${tolHint}
              <p class="muted">${SQ.esc(t('open_waiting_host'))}</p>
            </div>
          `;
        }
      } else {
        const opts = Array.isArray(q.options) ? q.options : [];
        const totalOpts = opts.length;
        const counts = Array.isArray(s.counts) ? s.counts : [];
        const tiles = opts.map((opt, idx) => {
          const isWinner = isReveal && q.correct_index === idx;
          const cls = isReveal ? (isWinner ? 'winner' : 'dimmed') : '';
          const countBadge = isReveal ? `<span class="opt-count">${SQ.esc(counts[idx] || 0)}</span>` : '';
          return `
            <div class="opt-tile opt-${idx} ${cls}">
              <span class="opt-letter">${SQ.optionLetter(idx)}</span>
              ${SQ.shapeSVG(idx)}
              <span>${SQ.esc(opt)}</span>
              ${countBadge}
            </div>
          `;
        }).join('');
        bodyHTML = `
          <div class="options-grid ${totalOpts === 2 ? 'two-opts' : ''}">
            ${tiles}
          </div>
        `;
      }

      const explanationHTML = isReveal && q.explanation
        ? `<div class="explanation-box"><strong>${SQ.esc(t('explanation_label'))}:</strong> ${SQ.esc(q.explanation)}</div>`
        : '';
      const statsHTML = isReveal ? questionStatsHTML(s.question_stats, s.total_connected) : '';
      const timerSecPill = isReveal
        ? ''
        : `<span class="pill player-timer-pill" id="host-timer-sec" role="timer" aria-live="off">⏱ ${SQ.esc(t('player_seconds_left', { s: q.time_sec }))}</span>`;
      const activeControls = isReveal
        ? ''
        : `
          <button type="button" class="btn btn-secondary btn-compact" id="host-pause-btn" aria-pressed="${s.paused ? 'true' : 'false'}" ${s.reading ? 'disabled' : ''}>${SQ.esc(s.paused ? `▶ ${t('host_resume_btn')}` : `⏸ ${t('host_pause_btn')}`)}</button>
          <button type="button" class="btn btn-secondary btn-compact" id="host-extend-btn">${SQ.esc(t('host_extend_btn'))}</button>
        `;

      hostView.innerHTML = `
        <div id="host-ws-banner-slot">${banner}</div>
        <div class="card">
          <div class="host-header">
            <div class="host-header-actions">
              <span class="pill">${SQ.esc(t('question_of', { idx: s.question_index + 1, total: s.total_questions }))}</span>
              ${practiceBadge}
              ${multBadge}
              ${timerSecPill}
              ${readingBadge}
              ${pausedPill}
              ${lockedPillHTML}
              <span class="pill" id="host-answer-counter" role="status" aria-live="polite" aria-atomic="true">${SQ.esc(t('answered_of', { answered: s.answered, total: s.total_connected }))}</span>
            </div>
            <div class="host-header-actions">
              ${activeControls}
              ${lockBtnHTML}
              ${navInlineBtnHTML(s)}
              <button type="button" class="btn btn-primary" id="host-next-btn">${SQ.esc(nextLabel)}</button>
            </div>
          </div>
          ${renderVoiceBarHTML(s)}
          ${isReveal ? '' : '<div class="timer-track" aria-hidden="true"><div class="timer-fill" id="host-timer-fill"></div></div>'}
          <h1 class="question-prompt">${SQ.esc(q.prompt)}</h1>
          ${imgHTML}
          ${bodyHTML}
          ${explanationHTML}
          ${statsHTML}
          ${shortcutsBar}
        </div>
      `;

      startHostTimer(s);
    } else if (s.phase === 'LEADERBOARD') {
      const top5 = (Array.isArray(s.leaderboard) ? s.leaderboard : []).filter((p) => p && typeof p === 'object').slice(0, 5);
      const isLast = s.completed_count >= s.total_questions;
      const rows = top5.length
        ? top5.map((p, idx) => {
            const delta = Number(p.last_delta);
            const deltaHTML = Number.isFinite(delta) && delta > 0 ? `<span class="lb-delta">+${SQ.esc(delta)}</span>` : '';
            return `
            <div class="lb-row">
              <span class="lb-rank">#${idx + 1}</span>
              <span>${SQ.esc(p.name)}</span>
              ${deltaHTML}
              <span class="lb-score">${SQ.esc(t('pts', { n: p.score }))}</span>
            </div>
          `;
          }).join('')
        : `<p class="muted">${SQ.esc(t('no_scores_yet'))}</p>`;

      hostView.innerHTML = `
        <div id="host-ws-banner-slot">${banner}</div>
        <div class="card">
          <div class="host-header">
            <div>
              <div class="card-badge">${SQ.esc(t('after_question', { idx: s.question_index + 1, total: s.total_questions }))}</div>
              <h1 class="view-title">${SQ.esc(t('leaderboard_top5'))}</h1>
            </div>
            <div class="host-header-actions">
              ${lockedPillHTML}
              ${lockBtnHTML}
              ${navInlineBtnHTML(s)}
              <button type="button" class="btn btn-primary" id="host-next-btn">${SQ.esc(isLast ? t('show_podium_btn') : t('next_question_btn'))}</button>
            </div>
          </div>
          <div class="lb-list" role="region" aria-live="polite" aria-label="${SQ.esc(t('leaderboard_top5'))}">${rows}</div>
          ${shortcutsBar}
        </div>
      `;
    } else if (s.phase === 'PODIUM') {
      const lb = (Array.isArray(s.leaderboard) ? s.leaderboard : []).filter((p) => p && typeof p === 'object');
      const medals = [t('medal_1'), t('medal_2'), t('medal_3')];
      const top3 = lb.slice(0, 3).map((p, idx) => `
        <div class="podium-card place-${idx + 1}">
          <div class="podium-medal">${idx === 0 ? '🏆 ' : ''}${SQ.esc(medals[idx])}</div>
          <h3>${SQ.esc(p.name)}</h3>
          <p class="pill">${SQ.esc(t('pts', { n: p.score }))}</p>
        </div>
      `).join('');

      const rest = lb.map((p, idx) => {
        const mergeBtn = lb.length > 1 && p.id
          ? `<button type="button" class="player-merge-btn" data-merge-id="${SQ.esc(p.id)}" data-merge-name="${SQ.esc(p.name)}" aria-label="${SQ.esc(t('host_merge_btn', { name: p.name }))}" title="${SQ.esc(t('host_merge_btn', { name: p.name }))}">⇄</button>`
          : '';
        return `
        <div class="lb-row">
          <span class="lb-rank">#${idx + 1}</span>
          <span>${SQ.esc(p.name)}</span>
          ${mergeBtn}
          <span class="lb-score">${SQ.esc(t('pts', { n: p.score }))}</span>
        </div>
      `;
      }).join('');

      hostView.innerHTML = `
        <div id="host-ws-banner-slot">${banner}</div>
        <div class="card">
          <div class="host-header">
            <div>
              <div class="card-badge">${SQ.esc(t('final_results'))}</div>
              <h1 class="view-title">🏆 ${SQ.esc(s.quiz_title)}</h1>
            </div>
            <div class="host-header-actions">
              ${navInlineBtnHTML(s)}
              <button type="button" class="btn btn-secondary" id="host-export-csv-btn">⬇ ${SQ.esc(t('host_export_csv_btn'))}</button>
              <button type="button" class="btn btn-secondary" id="host-reset-btn">${SQ.esc(t('new_quiz_btn'))}</button>
            </div>
          </div>
          <div class="podium-grid">${top3 || `<p class="muted">${SQ.esc(t('no_players_joined'))}</p>`}</div>
          ${podiumStatsHTML(s.podium_stats)}
          <h3>${SQ.esc(t('full_standings'))}</h3>
          <div class="lb-list" role="region" aria-label="${SQ.esc(t('full_standings'))}">${rest}</div>
        </div>
      `;
    } else {
      hostView.innerHTML = `<div id="host-ws-banner-slot">${banner}</div><div class="card"><h1 class="view-title">${SQ.esc(t('connecting'))}</h1></div>`;
    }

    wireHostRetryBtn();
    wireLobbyRosterEvents();
    hostView.querySelectorAll('.lb-list [data-merge-id]').forEach((btn) => {
      btn.addEventListener('click', () => {
        openMergePlayerDialog(btn.getAttribute('data-merge-id'), btn.getAttribute('data-merge-name') || '');
      });
    });
    hostView.querySelectorAll('[data-practice-count]').forEach((btn) => {
      btn.addEventListener('click', () => {
        const count = Number(btn.getAttribute('data-practice-count'));
        const effectiveLang = (hostState && hostState.quiz_lang) || i18n.getLang();
        sendCommand({ type: 'HOST_CONFIG', practice_count: count, lang: effectiveLang });
      });
    });

    const qrImg = document.getElementById('host-qr-img');
    const qrFrame = document.getElementById('host-qr-frame');
    const qrFallback = document.getElementById('host-qr-fallback');
    if (qrImg) {
      qrImg.addEventListener('error', () => {
        if (qrFrame) qrFrame.classList.add('hidden');
        if (qrFallback) qrFallback.classList.remove('hidden');
      });
    }

    const qImg = document.getElementById('host-question-img');
    const qImgFallback = document.getElementById('host-img-fallback');
    SQ.wireQuestionImage(qImg, qImgFallback);

    const copyBtn = document.getElementById('copy-join-link-btn');
    if (copyBtn) {
      copyBtn.addEventListener('click', async () => {
        const url = copyBtn.getAttribute('data-copy-url') || '';
        const ok = await SQ.copyText(url);
        SQ.toast(t(ok ? 'copy_link_done' : 'copy_link_fail'), !ok);
        copyBtn.textContent = t(ok ? 'copy_link_done' : 'copy_link_fail');
        copyBtn.classList.toggle('copied', ok);
        if (copyLinkTimer) clearTimeout(copyLinkTimer);
        copyLinkTimer = setTimeout(() => {
          copyLinkTimer = 0;
          const btnNow = document.getElementById('copy-join-link-btn');
          if (btnNow) {
            btnNow.textContent = t('copy_link_btn');
            btnNow.classList.remove('copied');
          }
        }, 2000);
      });
    }

    hostView.querySelectorAll('[data-copy-code]').forEach((el) => {
      el.addEventListener('click', async () => {
        const code = el.getAttribute('data-copy-code') || '';
        const ok = await SQ.copyText(code);
        SQ.toast(t(ok ? 'copy_code_done' : 'copy_link_fail'), !ok);
        const codeBtn = document.getElementById('copy-room-code-btn');
        if (codeBtn) {
          codeBtn.textContent = t(ok ? 'copy_code_done' : 'copy_link_fail');
          codeBtn.classList.toggle('copied', ok);
          if (copyCodeTimer) clearTimeout(copyCodeTimer);
          copyCodeTimer = setTimeout(() => {
            copyCodeTimer = 0;
            const btnNow = document.getElementById('copy-room-code-btn');
            if (btnNow) {
              btnNow.textContent = t('copy_code_btn');
              btnNow.classList.remove('copied');
            }
          }, 2000);
        }
      });
    });

    const lockBtn = document.getElementById('host-lock-btn');
    if (lockBtn) lockBtn.addEventListener('click', sendLockToggle);

    const pauseBtn = document.getElementById('host-pause-btn');
    if (pauseBtn) pauseBtn.addEventListener('click', sendPauseToggle);

    const extendBtn = document.getElementById('host-extend-btn');
    if (extendBtn) extendBtn.addEventListener('click', () => sendExtendTimer(10));

    hostView.querySelectorAll('[data-override-player]').forEach((btn) => {
      btn.addEventListener('click', () => {
        overrideOpenAnswer(
          s.question_index,
          btn.getAttribute('data-override-player'),
          btn.getAttribute('data-override-next') === '1'
        );
      });
    });

    const exportBtn = document.getElementById('host-export-csv-btn');
    if (exportBtn) exportBtn.addEventListener('click', () => exportRoomCSV(s.room_code));

    const shortcutsBtn = document.getElementById('host-shortcuts-btn');
    if (shortcutsBtn) {
      shortcutsBtn.addEventListener('click', () => SQ.openShortcutsDialog(shortcutsBtn));
    }

    const nextBtn = document.getElementById('host-next-btn');
    if (nextBtn) nextBtn.addEventListener('click', sendNext);

    hostView.querySelectorAll('[data-open-nav]').forEach((btn) => {
      btn.addEventListener('click', toggleNavDrawer);
    });

    const resetBtn = document.getElementById('host-reset-btn');
    if (resetBtn) {
      resetBtn.addEventListener('click', () => {
        clearCopyTimers();
        clearTimeout(reconnectTimer);
        clearReadingTimers();
        cancelAnimationFrame(timerRaf);
        reconnectTimer = 0;
        timerRaf = 0;
        if (voice) voice.disconnect();
        document.body.classList.remove('host-nav-docked');
        SQ.clearSession();
        roomCode = '';
        if (ws) {
          try { ws.close(); } catch (_) {}
          ws = null;
        }
        window.location.href = SQ.apiUrl(isHostRoute ? 'host' : '');
      });
    }

    wireVoiceBar(s);
  }

  document.addEventListener('keydown', (e) => {
    if (!hostView || hostView.classList.contains('hidden')) return;
    if (e.key === 'Tab' && navOpen && !isDesktopLayout()) {
      const drawer = document.getElementById('host-nav-drawer');
      if (drawer && (drawer.contains(document.activeElement) || !document.querySelector('dialog[open]'))) {
        SQ.trapFocusInContainer(e, drawer);
        return;
      }
    }
    const openDialog = document.querySelector('dialog[open]');
    if (e.key === 'Escape' && navOpen && !openDialog) {
      e.preventDefault();
      setNavOpen(false);
      return;
    }

    const target = e.target;
    const tag = target && target.tagName ? target.tagName.toUpperCase() : '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (target && target.isContentEditable)) {
      return;
    }

    if (openDialog && e.key !== '?') {
      return;
    }

    if (e.key === '?' && !e.metaKey && !e.ctrlKey && !e.altKey) {
      e.preventDefault();
      SQ.openShortcutsDialog(document.getElementById('host-shortcuts-btn'));
      return;
    }

    if (e.code === 'KeyN' && !e.metaKey && !e.ctrlKey && !e.altKey) {
      e.preventDefault();
      toggleNavDrawer();
      return;
    }

    if (e.code === 'KeyP' && !e.metaKey && !e.ctrlKey && !e.altKey && hostState && hostState.phase === 'QUESTION_ACTIVE') {
      e.preventDefault();
      sendPauseToggle();
      return;
    }

    if ((e.key === '+' || e.key === '=') && !e.metaKey && !e.ctrlKey && !e.altKey && hostState && hostState.phase === 'QUESTION_ACTIVE') {
      e.preventDefault();
      sendExtendTimer(10);
      return;
    }

    if (e.code === 'KeyL' && !e.metaKey && !e.ctrlKey && !e.altKey && hostState) {
      e.preventDefault();
      sendLockToggle();
      return;
    }

    if ((e.code === 'KeyV' || e.code === 'KeyS') && !e.metaKey && !e.ctrlKey && !e.altKey && hostState && voice) {
      if (hostState.phase === 'QUESTION_ACTIVE' || hostState.phase === 'QUESTION_REVEAL') {
        e.preventDefault();
        const vs = voice.getState();
        const effectiveLang = (hostState && hostState.quiz_lang) || i18n.getLang();
        if (vs.state === 'speaking' || vs.state === 'connecting' || vs.state === 'reconnecting' || vs.state === 'resuming') {
          voice.stop();
        } else {
          if (!voice.isEnabled()) voice.setEnabled(true);
          if (hostState.phase === 'QUESTION_REVEAL') {
            voice.speakReveal(hostState.question, hostState.question_index, hostState.total_questions, effectiveLang);
          } else {
            voice.speakQuestion(hostState.question, hostState.question_index, hostState.total_questions, effectiveLang);
          }
        }
      }
      return;
    }

    if (e.code === 'ArrowLeft' && !e.metaKey && !e.ctrlKey && !e.altKey) {
      e.preventDefault();
      gotoRelativeQuestion(-1);
      return;
    }

    if (e.code === 'ArrowRight' && !e.metaKey && !e.ctrlKey && !e.altKey) {
      const btn = document.getElementById('host-next-btn');
      if (btn) {
        e.preventDefault();
        sendNext();
      } else {
        e.preventDefault();
        gotoRelativeQuestion(1);
      }
      return;
    }

    if ((e.code === 'Space' || e.code === 'Enter') && !e.repeat && !e.metaKey && !e.ctrlKey && !e.altKey && !(target && target.closest('button, a, summary, [role="button"]'))) {
      const btn = document.getElementById('host-next-btn');
      if (btn) {
        e.preventDefault();
        sendNext();
      }
    }
  });

  function reconnectHostIfNeeded() {
    if (roomCode && (!ws || (ws.readyState !== WebSocket.OPEN && ws.readyState !== WebSocket.CONNECTING))) {
      reconnectDelay = 500;
      connectWS();
    }
  }

  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') {
      reconnectHostIfNeeded();
    }
  });

  window.addEventListener('pageshow', (e) => {
    if (e.persisted) {
      reconnectHostIfNeeded();
    }
  });

  window.addEventListener('online', reconnectHostIfNeeded);
  window.addEventListener('offline', () => {
    if (roomCode && hostState) {
      wsConnState = 'offline';
      syncHostConnUI();
    }
  });

  window.addEventListener('resize', () => {
    if (hostView && !hostView.classList.contains('hidden')) {
      syncNavDockClass();
    }
  });

  window.addEventListener('sq:voicestate', () => {
    if (hostView && !hostView.classList.contains('hidden')) {
      updateVoiceUI();
    }
  });

  window.addEventListener('sq:voicefinished', (ev) => {
    const detail = ev && ev.detail;
    if (!detail || detail.isReveal) return;
    if (detail.reason !== 'completed' && detail.reason !== 'error') return;
    if (!hostState || hostState.phase !== 'QUESTION_ACTIVE' || !hostState.reading) return;
    if (detail.questionIndex !== hostState.question_index) return;

    const targetIdx = hostState.question_index;
    if (autoTimerStartDelay) clearTimeout(autoTimerStartDelay);
    autoTimerStartDelay = setTimeout(() => {
      autoTimerStartDelay = 0;
      if (hostState && hostState.phase === 'QUESTION_ACTIVE' && hostState.reading && hostState.question_index === targetIdx) {
        sendCommand({ type: 'HOST_START_TIMER', expected_question_index: targetIdx });
      }
    }, 250);
  });

  window.addEventListener('sq:langchange', () => {
    syncDrivePickerUI();
    checkAuthStatus();
    if (hostView && !hostView.classList.contains('hidden')) {
      renderHost();
      renderNavDrawer();
    }
  });

  const urlParams = new URLSearchParams(window.location.search);
  const oauthErr = urlParams.get('oauth_error');
  if (oauthErr) {
    setHostError(t('oauth_callback_err', { err: oauthErr }));
    urlParams.delete('oauth_error');
    const cleanQ = urlParams.toString();
    window.history.replaceState({}, '', window.location.pathname + (cleanQ ? '?' + cleanQ : '') + window.location.hash);
  } else if (urlParams.get('oauth') === 'connected') {
    urlParams.delete('oauth');
    const cleanQ = urlParams.toString();
    window.history.replaceState({}, '', window.location.pathname + (cleanQ ? '?' + cleanQ : '') + window.location.hash);
  }

  checkAuthStatus();
  if (voice) voice.init();

  const saved = SQ.loadSession();
  if (saved && saved.role === 'host' && saved.room && window.location.hash === '#host') {
    startHostMode(saved.room, saved.token);
  }
})();
