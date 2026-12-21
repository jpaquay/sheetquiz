(() => {
  const SQ = window.SheetQuiz;
  const i18n = window.SheetQuizI18n;
  const audio = window.SheetQuizAudio;
  const voice = window.SheetQuizVoice;
  const t = (k, v) => i18n.t(k, v);

  function safeNavUrl(raw, fallback) {
    if (!raw || typeof raw !== 'string') return fallback;
    const trimmed = raw.trim();
    if (!trimmed) return fallback;
    try {
      const u = new URL(trimmed, window.location.href);
      if (u.protocol === 'https:' || u.protocol === 'http:') {
        return u.toString();
      }
    } catch (_) {}
    return fallback;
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
  let knownPlayerCount = 0;
  let lastTickSec = -1;
  let navOpen = false;

  let ws = null;
  let roomCode = '';
  let hostToken = '';
  let timerRaf = 0;
  let reconnectTimer = 0;
  let reconnectDelay = 500;
  let clockOffsetMs = 0;

  function syncGuestJoinUI() {
    if (!landingPlayerCard || !toggleGuestJoinBtn) return;
    landingPlayerCard.classList.toggle('hidden', !guestJoinExpanded);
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
    const m = s.match(/\/spreadsheets\/d\/([a-zA-Z0-9-_]+)/);
    if (m) return m[1];
    return /^[a-zA-Z0-9-_]{20,}$/.test(s) ? s : '';
  }

  function syncDrivePickerUI() {
    const show = Boolean(authInfo && authInfo.picker_configured && !(authInfo.iap_required && !authInfo.is_admin));
    if (drivePickerRow) drivePickerRow.classList.toggle('hidden', !show);
    if (drivePickerBtn) {
      drivePickerBtn.disabled = !show || pickerBusy || isCreatingRoom || hostBlockedByIAP;
      drivePickerBtn.textContent = pickerBusy ? t('drive_picker_loading') : t('drive_picker_btn');
    }
    if (drivePickerStatus) {
      if (pickerToken && pickerSheetID) {
        drivePickerStatus.textContent = t('drive_picker_selected', { name: pickerSheetName || pickerSheetID });
        drivePickerStatus.classList.remove('hidden');
      } else {
        drivePickerStatus.textContent = '';
        drivePickerStatus.classList.add('hidden');
      }
    }
  }

  function loadExternalScript(src) {
    if (externalScriptLoads.has(src)) return externalScriptLoads.get(src);
    const p = new Promise((resolve, reject) => {
      const existing = document.querySelector(`script[src="${src}"]`);
      if (existing && existing.dataset.loaded === '1') {
        resolve();
        return;
      }
      const s = document.createElement('script');
      s.src = src;
      s.async = true;
      s.defer = true;
      s.onload = () => {
        s.dataset.loaded = '1';
        resolve();
      };
      s.onerror = () => {
        externalScriptLoads.delete(src);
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

  function openGoogleDrivePicker() {
    if (!authInfo || !authInfo.picker_configured || pickerBusy) return;
    hostError.textContent = '';
    pickerBusy = true;
    syncDrivePickerUI();

    ensurePickerReady()
      .then(() => {
        const tokenClient = window.google.accounts.oauth2.initTokenClient({
          client_id: authInfo.picker_client_id,
          scope: 'https://www.googleapis.com/auth/drive.file',
          callback: (resp) => {
            if (!resp || resp.error || !resp.access_token) {
              pickerBusy = false;
              syncDrivePickerUI();
              if (resp && resp.error && resp.error !== 'access_denied') {
                hostError.textContent = t('drive_picker_load_err');
              }
              return;
            }
            const accessToken = resp.access_token;
            const view = new window.google.picker.View(window.google.picker.ViewId.SPREADSHEETS);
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
                  pickerSheetID = doc.id || '';
                  pickerSheetName = doc.name || doc.id || '';
                  if (sheetInput) {
                    sheetInput.value = doc.url || `https://docs.google.com/spreadsheets/d/${encodeURIComponent(pickerSheetID)}`;
                  }
                  syncDrivePickerUI();
                  if (launchBtn) launchBtn.focus();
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
              hostError.textContent = t('drive_picker_popup_err');
            }
          },
        });
        tokenClient.requestAccessToken({ prompt: '' });
      })
      .catch(() => {
        pickerBusy = false;
        syncDrivePickerUI();
        hostError.textContent = t('drive_picker_load_err');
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
    launchBtn.disabled = disable;
    demoBtn.disabled = disable;
    if (sheetInput) sheetInput.disabled = loading || hostBlockedByIAP;
    syncDrivePickerUI();

    if (loading && action === 'launch') {
      launchBtn.setAttribute('aria-busy', 'true');
      launchBtn.innerHTML = `<span class="btn-spinner" aria-hidden="true"></span><span>${SQ.esc(t('launching_btn'))}</span>`;
    } else {
      launchBtn.removeAttribute('aria-busy');
      launchBtn.textContent = t('launch_btn');
    }

    if (loading && action === 'demo') {
      demoBtn.setAttribute('aria-busy', 'true');
      demoBtn.innerHTML = `<span class="btn-spinner" aria-hidden="true"></span><span>${SQ.esc(t('demo_loading_btn'))}</span>`;
    } else {
      demoBtn.removeAttribute('aria-busy');
      demoBtn.textContent = t('demo_btn');
    }
  }

  function renderAuthBox() {
    if (!hostAuthBox) return;

    if (hasRoomQuery) {
      if (guestJoinWrap) guestJoinWrap.classList.add('hidden');
      if (landingGrid) {
        landingGrid.classList.remove('mode-host-primary', 'mode-player-primary');
        landingGrid.classList.add('mode-player-only');
      }
      return;
    }

    if (authLoadError && !authInfo) {
      hostBlockedByIAP = false;
      if (iapBadge) iapBadge.classList.add('hidden');
      if (hostSigninCompact) hostSigninCompact.classList.add('hidden');
      if (landingHostCard) landingHostCard.classList.remove('card-host-compact');
      if (createForm) createForm.classList.remove('hidden');
      if (hostDesc) hostDesc.classList.remove('hidden');
      if (hostGuide) hostGuide.classList.remove('hidden');
      if (landingGrid) {
        landingGrid.classList.toggle('mode-host-primary', isHostRoute);
        landingGrid.classList.remove('mode-player-primary');
      }
      if (guestJoinWrap) guestJoinWrap.classList.toggle('hidden', !isHostRoute);
      if (isHostRoute) {
        syncGuestJoinUI();
      } else if (landingPlayerCard) {
        landingPlayerCard.classList.remove('hidden');
      }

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
      iapBadge.textContent = t('admin_verified', { email: info.email });
      iapBadge.classList.remove('hidden');
    } else if (iapBadge) {
      iapBadge.classList.add('hidden');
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
      if (landingPlayerCard) landingPlayerCard.classList.remove('hidden');
      if (guestJoinWrap) guestJoinWrap.classList.add('hidden');
      if (createForm) createForm.classList.add('hidden');
      if (hostDesc) hostDesc.classList.add('hidden');
      if (hostGuide) hostGuide.classList.add('hidden');
      if (hostError) hostError.textContent = '';
      hostAuthBox.className = 'host-auth-box hidden';
      hostAuthBox.innerHTML = '';

      if (hostCardTitle) hostCardTitle.textContent = t('host_signin_compact_title');
      if (hostSigninCompact) {
        const hostLoginUrl = safeNavUrl(info.host_url, SQ.apiUrl('host'));
        const msgText = (info.authenticated && info.email)
          ? t('iap_unauthorized_email', { email: info.email })
          : t('host_signin_compact_desc');
        hostSigninCompact.classList.remove('hidden');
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
      hostSigninCompact.classList.add('hidden');
      hostSigninCompact.innerHTML = '';
    }
    if (createForm) createForm.classList.remove('hidden');
    if (hostDesc) {
      hostDesc.classList.remove('hidden');
      hostDesc.innerHTML = info.google_connected ? t('host_desc_oauth') : t('host_desc');
    }
    if (hostGuide) hostGuide.classList.remove('hidden');

    if (prioritizeHostView) {
      if (guestJoinWrap) guestJoinWrap.classList.remove('hidden');
      syncGuestJoinUI();
    } else {
      if (guestJoinWrap) guestJoinWrap.classList.add('hidden');
      if (landingPlayerCard) landingPlayerCard.classList.remove('hidden');
    }

    setCreateLoading(isCreatingRoom, activeCreateAction);

    if (hostBlockedByIAP) {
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
  }

  async function checkAuthStatus() {
    authLoadError = false;
    try {
      const resp = await fetch(SQ.apiUrl('api/auth/me'), { cache: 'no-store' });
      if (!resp.ok) {
        throw new Error(`HTTP ${resp.status}`);
      }
      authInfo = await resp.json();
      authLoadError = false;
      renderAuthBox();
    } catch (_) {
      authLoadError = true;
      renderAuthBox();
    }
  }

  async function createRoom(payload, action) {
    hostError.textContent = '';
    setCreateLoading(true, action);
    try {
      const requestPayload = { ...payload, lang: i18n.getLang() };
      if (!payload.demo && pickerToken && pickerSheetID && extractSheetID(payload.sheet_url) === pickerSheetID) {
        requestPayload.google_access_token = pickerToken;
      }
      const resp = await fetch(SQ.apiUrl('api/rooms'), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(requestPayload),
      });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok) {
        if (resp.status === 401 && data.error === 'google_picker_token_expired') {
          pickerToken = '';
          pickerSheetID = '';
          pickerSheetName = '';
          syncDrivePickerUI();
          hostError.textContent = t('drive_picker_expired');
        } else if (resp.status === 401 && data.error === 'google_oauth_expired') {
          hostError.textContent = t('oauth_expired_err');
          await checkAuthStatus();
        } else if (resp.status === 401 || resp.status === 403) {
          hostError.textContent = t('err_iap_denied');
        } else {
          hostError.textContent = data.error || t('err_create_room');
        }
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
      startHostMode(data.room_code, data.host_token);
    } catch (_) {
      hostError.textContent = t('err_network_create');
    } finally {
      setCreateLoading(false, '');
    }
  }

  createForm.addEventListener('submit', (e) => {
    e.preventDefault();
    const raw = sheetInput.value.trim();
    if (!raw) {
      hostError.textContent = t('err_need_sheet');
      sheetInput.focus();
      return;
    }
    createRoom({ sheet_url: raw }, 'launch');
  });

  demoBtn.addEventListener('click', () => {
    createRoom({ demo: true }, 'demo');
  });

  const isDesktopLayout = () => window.matchMedia('(min-width: 1100px)').matches;

  function startHostMode(code, token) {
    roomCode = code;
    hostToken = token || '';
    navOpen = isDesktopLayout();
    SQ.saveSession({ role: 'host', room: code, token: hostToken });
    window.location.hash = 'host';
    landingView.classList.add('hidden');
    playerView.classList.add('hidden');
    hostView.classList.remove('hidden');
    navRoot.classList.remove('hidden');
    if (voice) {
      voice.setRoom(roomCode, hostToken);
      voice.init();
    }
    connectWS();
  }

  function connectWS() {
    clearTimeout(reconnectTimer);
    if (ws) {
      try { ws.close(); } catch (_) {}
    }
    wsConnState = 'connecting';
    const socket = new WebSocket(SQ.wsUrl(roomCode, hostToken));
    ws = socket;

    socket.addEventListener('open', () => {
      reconnectDelay = 500;
      wsConnState = 'connected';
      if (hostState) renderHost();
    });

    socket.addEventListener('message', (ev) => {
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch (_) {
        return;
      }
      handleServerMessage(msg);
    });

    socket.addEventListener('close', (ev) => {
      if (ws !== socket || !roomCode) return;
      if (ev && (ev.code === 4001 || ev.code === 4004 || ev.code === 1008)) {
        wsConnState = 'offline';
        roomCode = '';
        if (hostState) renderHost();
        return;
      }
      wsConnState = navigator.onLine === false ? 'offline' : 'reconnecting';
      if (hostState) renderHost();
      reconnectTimer = setTimeout(connectWS, reconnectDelay);
      reconnectDelay = Math.min(4000, reconnectDelay * 2);
    });
  }

  function handleServerMessage(msg) {
    switch (msg.type) {
      case 'STATE_SYNC':
        clockOffsetMs = (msg.server_now_unix_ms || Date.now()) - Date.now();
        hostState = msg;
        triggerPhaseAudioAndVoice(msg);
        renderHost();
        renderNavDrawer();
        break;
      case 'LOBBY_UPDATE':
        if (hostState) {
          const prev = knownPlayerCount;
          hostState.players = msg.players || [];
          knownPlayerCount = hostState.players.length;
          if (hostState.phase === 'LOBBY' && knownPlayerCount > prev) {
            audio.playJoin();
          }
          renderHost();
          renderNavDrawer();
        }
        break;
      case 'ANSWER_COUNT':
        if (hostState) {
          hostState.answered = msg.answered;
          hostState.total_connected = msg.total;
          const el = document.getElementById('host-answer-counter');
          if (el) {
            el.textContent = t('answered_of', { answered: msg.answered, total: msg.total });
          }
        }
        break;
      case 'REVEAL':
        if (hostState && hostState.question) {
          hostState.counts = msg.counts;
          hostState.open_answers = msg.open_answers;
          hostState.leaderboard = msg.leaderboard;
          hostState.question.correct_index = msg.correct_index;
          hostState.question.correct_answer = msg.correct_answer;
        }
        break;
    }
  }

  function triggerPhaseAudioAndVoice(msg) {
    if (msg.phase === 'LOBBY') {
      knownPlayerCount = (msg.players || []).length;
    }
    const phaseChanged = msg.phase !== lastPhase || msg.question_index !== lastQuestionIdx;
    if (!phaseChanged) return;

    lastPhase = msg.phase;
    lastQuestionIdx = msg.question_index;
    lastTickSec = -1;

    if (msg.phase === 'QUESTION_ACTIVE') {
      const willAutoSpeak = voice && voice.isEnabled() && voice.isAutoRead();
      if (willAutoSpeak) {
        audio.playQuestionCueShort();
        voice.speakQuestion(msg.question, msg.question_index, msg.total_questions, i18n.getLang());
      } else {
        if (voice) voice.stop();
        audio.playQuestionStart();
      }
    } else if (msg.phase === 'QUESTION_REVEAL') {
      if (voice) voice.stop();
      audio.playReveal(true);
    } else if (msg.phase === 'PODIUM') {
      if (voice) voice.stop();
      audio.playPodium();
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
      ws.send(JSON.stringify(payload));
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
    const docked = Boolean(navOpen && isDesktopLayout() && !hostView.classList.contains('hidden'));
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
    }
    if (backdrop) {
      backdrop.classList.toggle('open', navOpen);
    }
    if (tab) {
      tab.setAttribute('aria-expanded', navOpen ? 'true' : 'false');
      const chev = tab.querySelector('.nav-tab-chevron');
      if (chev) chev.textContent = navOpen ? '›' : '‹';
    }
    hostView.querySelectorAll('[data-open-nav]').forEach((btn) => {
      btn.setAttribute('aria-expanded', navOpen ? 'true' : 'false');
    });
    syncNavDockClass();
    if (!opts.skipFocus) {
      if (navOpen) {
        const closeBtn = document.getElementById('host-nav-close');
        if (closeBtn) closeBtn.focus();
      } else if (tab) {
        tab.focus();
      }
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
      <button type="button" class="host-nav-tab" id="host-nav-tab" aria-expanded="false" aria-controls="host-nav-drawer">
        <span class="nav-tab-chevron" aria-hidden="true">‹</span>
        <span class="nav-tab-label" id="nav-tab-label"></span>
        <span class="nav-tab-count" id="nav-tab-count"></span>
      </button>
      <div class="host-nav-backdrop" id="host-nav-backdrop"></div>
      <aside class="host-nav-drawer" id="host-nav-drawer" role="dialog" aria-modal="true" aria-hidden="true" aria-labelledby="host-nav-title">
        <div class="host-nav-head">
          <div>
            <div class="card-badge" id="host-nav-progress-badge"></div>
            <h3 id="host-nav-title"></h3>
          </div>
          <button type="button" class="icon-btn" id="host-nav-close" aria-label="Close">✕</button>
        </div>
        <div class="host-nav-progress-track"><div class="host-nav-progress-fill" id="host-nav-progress-fill"></div></div>
        <div class="host-nav-quick" id="host-nav-quick"></div>
        <div class="host-nav-scores" id="host-nav-scores"></div>
        <div class="host-nav-list" id="host-nav-list"></div>
      </aside>
    `;

    document.getElementById('host-nav-tab').addEventListener('click', toggleNavDrawer);
    document.getElementById('host-nav-close').addEventListener('click', () => setNavOpen(false));
    document.getElementById('host-nav-backdrop').addEventListener('click', () => setNavOpen(false));
  }

  function renderNavDrawer() {
    if (!hostState || hostView.classList.contains('hidden')) {
      navRoot.classList.add('hidden');
      document.body.classList.remove('host-nav-docked');
      return;
    }
    navRoot.classList.remove('hidden');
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
    if (quickEl) {
      const canPrev = total > 0 && (s.phase !== 'LOBBY' ? s.question_index > 0 : false);
      const canNext = total > 0 && (s.phase === 'LOBBY' || s.question_index + 1 < total);
      quickEl.innerHTML = `
        <div class="nav-quick-row">
          <button type="button" class="btn btn-secondary nav-mini-btn" data-nav-action="prev" ${canPrev ? '' : 'disabled'}>← ${SQ.esc(t('nav_prev_q'))}</button>
          <button type="button" class="btn btn-secondary nav-mini-btn" data-nav-action="next" ${canNext ? '' : 'disabled'}>${SQ.esc(t('nav_next_q'))} →</button>
        </div>
        <div class="nav-quick-phases">
          <button type="button" class="chip-pill ${s.phase === 'LOBBY' ? 'active' : ''}" data-phase="LOBBY">${SQ.esc(t('nav_jump_lobby'))}</button>
          <button type="button" class="chip-pill ${s.phase === 'LEADERBOARD' ? 'active' : ''}" data-phase="LEADERBOARD">${SQ.esc(t('nav_jump_leaderboard'))}</button>
          <button type="button" class="chip-pill ${s.phase === 'PODIUM' ? 'active' : ''}" data-phase="PODIUM">${SQ.esc(t('nav_jump_podium'))}</button>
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
    }

    const scoresEl = document.getElementById('host-nav-scores');
    if (scoresEl) {
      const top3 = (s.players || []).slice(0, 3);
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
      const items = s.questions || [];
      listEl.innerHTML = items.map((q) => {
        const isCurrent = s.phase !== 'LOBBY' && s.phase !== 'PODIUM' && q.index === s.question_index;
        const st = q.status || 'unplayed';
        const statusLabel = st === 'revealed'
          ? `✓ ${t('nav_status_revealed')}`
          : (st === 'active' ? `● ${t('nav_status_active')}` : `○ ${t('nav_status_unplayed')}`);
        const typeKey = q.type === 'number' ? 'nav_type_number' : (q.type === 'text' ? 'nav_type_text' : 'nav_type_mcq');
        const ansBadge = q.answered_count > 0 ? `<span class="nav-q-ans">${SQ.esc(t('nav_answered_badge', { n: q.answered_count }))}</span>` : '';
        const reopenBtn = st === 'revealed'
          ? `<button type="button" class="nav-reopen-btn" data-reopen-idx="${q.index}" title="${SQ.esc(t('nav_reopen_btn'))}">↺</button>`
          : '';
        return `
          <div class="nav-q-item status-${SQ.esc(st)} ${isCurrent ? 'current' : ''}" role="button" tabindex="0" data-goto-idx="${q.index}">
            <div class="nav-q-top">
              <span class="nav-q-num">Q${q.index + 1}</span>
              <span class="nav-q-status status-${SQ.esc(st)}">${SQ.esc(statusLabel)}</span>
              <span class="nav-q-type">${SQ.esc(t(typeKey))}</span>
              ${ansBadge}
              ${reopenBtn}
            </div>
            <div class="nav-q-prompt">${SQ.esc(q.prompt)}</div>
          </div>
        `;
      }).join('');
      listEl.scrollTop = prevScroll;

      listEl.querySelectorAll('[data-goto-idx]').forEach((el) => {
        const idx = Number(el.getAttribute('data-goto-idx'));
        el.addEventListener('click', () => gotoQuestion(idx));
        el.addEventListener('keydown', (e) => {
          if (e.key === 'Enter' || e.key === ' ') {
            e.preventDefault();
            gotoQuestion(idx);
          }
        });
      });
      listEl.querySelectorAll('[data-reopen-idx]').forEach((btn) => {
        btn.addEventListener('click', (e) => {
          e.stopPropagation();
          reopenQuestion(Number(btn.getAttribute('data-reopen-idx')));
        });
      });
    }
  }

  function renderVoiceBarHTML(s) {
    if (!voice) return '';
    const vs = voice.getState();
    const badgeText = vs.geminiLive ? t('voice_gemini_badge') : t('voice_local_badge');
    const isActive = s.phase === 'QUESTION_ACTIVE';
    const isReveal = s.phase === 'QUESTION_REVEAL';
    const showSpeakBtn = isActive || isReveal;
    const isSpeaking = vs.state === 'speaking' || vs.state === 'connecting';

    const voiceSelect = vs.geminiLive && (vs.availableVoices || []).length
      ? `<select id="voice-select" class="voice-select" aria-label="Gemini Voice">
          ${vs.availableVoices.map((v) => `<option value="${SQ.esc(v)}" ${v === vs.voiceName ? 'selected' : ''}>${SQ.esc(v)}</option>`).join('')}
        </select>`
      : '';

    const speakBtn = showSpeakBtn
      ? `<button type="button" class="btn btn-secondary voice-action-btn" id="voice-speak-btn">${SQ.esc(isSpeaking ? t('voice_stop_btn') : (isReveal ? t('voice_read_answer_btn') : t('voice_read_btn')))}</button>`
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
            <span class="voice-eq ${isSpeaking ? 'speaking' : ''}" aria-hidden="true"><i></i><i></i><i></i></span>
            <span>${SQ.esc(badgeText)}</span>
          </span>
          <span class="voice-status-text" id="host-voice-status"></span>
          <div class="voice-controls">
            <button type="button" class="chip-pill ${vs.enabled ? 'active' : ''}" id="voice-toggle-btn" aria-pressed="${vs.enabled ? 'true' : 'false'}">${SQ.esc(vs.enabled ? t('voice_on') : t('voice_off'))}</button>
            <button type="button" class="chip-pill ${vs.autoRead ? 'active' : ''}" id="voice-auto-btn" aria-pressed="${vs.autoRead ? 'true' : 'false'}">${SQ.esc(t('voice_auto_label'))}</button>
            ${voiceSelect}
            ${speakBtn}
          </div>
        </div>
        ${hint}
        ${transcriptHTML}
      </div>
    `;
  }

  function wireVoiceBar(s) {
    if (!voice) return;
    const toggleBtn = document.getElementById('voice-toggle-btn');
    const autoBtn = document.getElementById('voice-auto-btn');
    const voiceSel = document.getElementById('voice-select');
    const speakBtn = document.getElementById('voice-speak-btn');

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
    if (voiceSel) {
      voiceSel.addEventListener('change', () => {
        voice.setVoice(voiceSel.value);
      });
    }
    if (speakBtn) {
      speakBtn.addEventListener('click', () => {
        const vs = voice.getState();
        if (vs.state === 'speaking' || vs.state === 'connecting') {
          voice.stop();
          return;
        }
        if (!voice.isEnabled()) voice.setEnabled(true);
        if (s.phase === 'QUESTION_REVEAL') {
          voice.speakReveal(s.question, s.question_index, s.total_questions, i18n.getLang());
        } else if (s.phase === 'QUESTION_ACTIVE') {
          voice.speakQuestion(s.question, s.question_index, s.total_questions, i18n.getLang());
        }
      });
    }
    updateVoiceUI();
  }

  function updateVoiceUI() {
    if (!voice || !hostState) return;
    const vs = voice.getState();
    const isSpeaking = vs.state === 'speaking' || vs.state === 'connecting';

    const statusEl = document.getElementById('host-voice-status');
    if (statusEl) {
      const key = vs.state === 'connecting'
        ? 'voice_state_connecting'
        : (vs.state === 'speaking' ? 'voice_state_speaking' : (vs.state === 'error' ? 'voice_state_error' : 'voice_state_idle'));
      statusEl.textContent = vs.enabled ? t(key) : t('voice_off');
    }

    const eq = document.querySelector('#host-voice-bar .voice-eq');
    if (eq) eq.classList.toggle('speaking', isSpeaking);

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

    const speakBtn = document.getElementById('voice-speak-btn');
    if (speakBtn) {
      const isReveal = hostState.phase === 'QUESTION_REVEAL';
      speakBtn.textContent = isSpeaking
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
    if (wsConnState === 'connected' || !roomCode) return '';
    const msgKey = wsConnState === 'offline' ? 'ws_offline' : 'ws_reconnecting';
    return `
      <div class="ws-reconnect-banner" role="status" aria-live="polite">
        <span>${SQ.esc(t(msgKey))}</span>
        <button type="button" class="btn btn-secondary btn-compact" id="host-ws-retry-btn">${SQ.esc(t('ws_retry_btn'))}</button>
      </div>
    `;
  }

  function renderHost() {
    cancelAnimationFrame(timerRaf);
    if (!hostState) {
      hostView.innerHTML = `${wsBannerHTML()}<div class="card"><p>${SQ.esc(t('connecting'))}</p></div>`;
      const retryBtn = document.getElementById('host-ws-retry-btn');
      if (retryBtn) {
        retryBtn.addEventListener('click', () => {
          reconnectDelay = 500;
          connectWS();
        });
      }
      return;
    }

    const s = hostState;
    topbarMeta.innerHTML = `<span class="pill">${SQ.esc(t('host_pill', { code: s.room_code }))}</span>`;
    const banner = wsBannerHTML();
    const shortcutsBar = `<p class="host-shortcuts-bar">${SQ.esc(t('host_shortcuts_hint'))}</p>`;

    if (s.phase === 'LOBBY') {
      const qrSrc = SQ.apiUrl(`api/rooms/${encodeURIComponent(s.room_code)}/qr`);
      const joinUrl = new URL(`?room=${encodeURIComponent(s.room_code)}`, new URL('.', window.location.href)).toString();
      const players = s.players || [];
      const badges = players.length
        ? players.map((p) => `<span class="player-badge ${p.connected ? '' : 'offline'}"><span class="dot"></span>${SQ.esc(p.name)}</span>`).join('')
        : `<p class="muted">${SQ.esc(t('waiting_players'))}</p>`;

      const modeLabel = s.scoring_mode === 'standard' ? t('mode_standard') : t('mode_speed');

      hostView.innerHTML = `
        ${banner}
        <div class="host-lobby">
          <div class="qr-panel">
            <div class="card-badge">${SQ.esc(t('scan_to_join'))}</div>
            <div class="room-code-big">${SQ.esc(s.room_code)}</div>
            <div class="qr-frame" id="host-qr-frame">
              <img id="host-qr-img" src="${qrSrc}" alt="QR code ${SQ.esc(s.room_code)}" decoding="async">
            </div>
            <p class="muted small hidden" id="host-qr-fallback">${SQ.esc(t('qr_load_error'))}</p>
            <a class="join-url-pill" href="${SQ.esc(joinUrl)}" target="_blank" rel="noopener noreferrer">${SQ.esc(joinUrl)}</a>
            <button type="button" class="btn btn-secondary btn-compact copy-link-btn" id="copy-join-link-btn" data-copy-url="${SQ.esc(joinUrl)}">${SQ.esc(t('copy_link_btn'))}</button>
          </div>
          <div class="card">
            <div class="host-header">
              <div>
                <div class="card-badge">${SQ.esc(t('mode_questions', { mode: modeLabel, count: s.total_questions }))}</div>
                <h2>🎯 ${SQ.esc(s.quiz_title)}</h2>
              </div>
              <div class="host-header-actions">
                ${navInlineBtnHTML(s)}
                <button class="btn btn-primary" id="host-next-btn">${SQ.esc(t('start_quiz_btn'))}</button>
              </div>
            </div>
            ${renderVoiceBarHTML(s)}
            <h3>${SQ.esc(t('players_count', { count: players.length }))}</h3>
            <div class="roster-grid">${badges}</div>
            ${shortcutsBar}
          </div>
        </div>
      `;
    } else if (s.phase === 'QUESTION_ACTIVE' || s.phase === 'QUESTION_REVEAL') {
      const q = s.question;
      const isReveal = s.phase === 'QUESTION_REVEAL';
      const isOpen = q.type === 'text' || q.type === 'number';
      const safeImg = SQ.safeImageUrl(q.image_url);
      const imgHTML = safeImg
        ? `<div class="question-media"><img class="question-img" id="host-question-img" src="${SQ.esc(safeImg)}" alt="" loading="lazy" decoding="async"><p class="muted small img-fallback hidden" id="host-img-fallback">${SQ.esc(t('image_load_error'))}</p></div>`
        : '';
      const nextLabel = isReveal ? t('show_leaderboard_btn') : t('skip_reveal_btn');

      let bodyHTML = '';
      if (isOpen) {
        const badgeKey = q.type === 'number' ? 'open_badge_number' : 'open_badge_text';
        const tolHint = q.type === 'number' && q.tolerance > 0
          ? `<span class="pill">${SQ.esc(t('open_tolerance', { tol: q.tolerance }))}</span>`
          : '';
        if (isReveal) {
          const answers = s.open_answers || [];
          const chips = answers.length
            ? answers.map((a) => `
                <div class="open-answer-chip ${a.correct ? 'ok' : 'miss'}">
                  <span>${a.correct ? '✓' : '✗'} <strong>${SQ.esc(a.player_name)}</strong></span>
                  <span>${SQ.esc(a.text)}</span>
                </div>
              `).join('')
            : `<p class="muted">${SQ.esc(t('no_open_answers'))}</p>`;
          bodyHTML = `
            <div class="open-reveal-box">
              <div class="open-answer-hero">✓ ${SQ.esc(t('correct_answer_is', { ans: q.correct_answer || '' }))}</div>
              ${tolHint}
              <div class="open-answers-grid">${chips}</div>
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
        const opts = q.options || [];
        const totalOpts = opts.length;
        const counts = s.counts || [];
        const tiles = opts.map((opt, idx) => {
          const isWinner = isReveal && q.correct_index === idx;
          const cls = isReveal ? (isWinner ? 'winner' : 'dimmed') : '';
          const countBadge = isReveal ? `<span class="opt-count">${counts[idx] || 0}</span>` : '';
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

      const timerSecPill = isReveal
        ? ''
        : `<span class="pill player-timer-pill" id="host-timer-sec">⏱ ${SQ.esc(t('player_seconds_left', { s: q.time_sec }))}</span>`;

      hostView.innerHTML = `
        ${banner}
        <div class="card">
          <div class="host-header">
            <div class="host-header-actions">
              <span class="pill">${SQ.esc(t('question_of', { idx: s.question_index + 1, total: s.total_questions }))}</span>
              ${timerSecPill}
              <span class="pill" id="host-answer-counter">${SQ.esc(t('answered_of', { answered: s.answered, total: s.total_connected }))}</span>
            </div>
            <div class="host-header-actions">
              ${navInlineBtnHTML(s)}
              <button class="btn btn-primary" id="host-next-btn">${SQ.esc(nextLabel)}</button>
            </div>
          </div>
          ${renderVoiceBarHTML(s)}
          ${isReveal ? '' : '<div class="timer-track"><div class="timer-fill" id="host-timer-fill"></div></div>'}
          <div class="question-prompt">${SQ.esc(q.prompt)}</div>
          ${imgHTML}
          ${bodyHTML}
          ${shortcutsBar}
        </div>
      `;

      if (!isReveal && s.ends_at_unix_ms) {
        const totalMs = Math.max(1000, q.time_sec * 1000);
        const fill = document.getElementById('host-timer-fill');
        const secEl = document.getElementById('host-timer-sec');
        const tick = () => {
          if (!fill && !secEl) return;
          const serverNow = Date.now() + clockOffsetMs;
          const rem = Math.max(0, s.ends_at_unix_ms - serverNow);
          const ratio = Math.max(0, Math.min(1, rem / totalMs));
          const secLeft = Math.ceil(rem / 1000);
          if (fill) {
            fill.style.transform = `scaleX(${ratio.toFixed(4)})`;
            fill.classList.toggle('urgent', secLeft <= 5 && rem > 0);
          }
          if (secEl) {
            secEl.textContent = `⏱ ${t('player_seconds_left', { s: secLeft })}`;
            secEl.classList.toggle('urgent', secLeft <= 5 && rem > 0);
          }
          if (secLeft > 0 && secLeft <= 5 && secLeft !== lastTickSec) {
            lastTickSec = secLeft;
            audio.playTick(secLeft <= 2);
          }
          if (rem > 0) {
            timerRaf = requestAnimationFrame(tick);
          }
        };
        timerRaf = requestAnimationFrame(tick);
      }
    } else if (s.phase === 'LEADERBOARD') {
      const top5 = (s.leaderboard || []).slice(0, 5);
      const isLast = s.completed_count >= s.total_questions;
      const rows = top5.length
        ? top5.map((p, idx) => `
            <div class="lb-row">
              <span class="lb-rank">#${idx + 1}</span>
              <span>${SQ.esc(p.name)}</span>
              ${p.last_delta > 0 ? `<span class="lb-delta">+${p.last_delta}</span>` : ''}
              <span class="lb-score">${SQ.esc(t('pts', { n: p.score }))}</span>
            </div>
          `).join('')
        : `<p class="muted">${SQ.esc(t('no_scores_yet'))}</p>`;

      hostView.innerHTML = `
        ${banner}
        <div class="card">
          <div class="host-header">
            <div>
              <div class="card-badge">${SQ.esc(t('after_question', { idx: s.question_index + 1, total: s.total_questions }))}</div>
              <h2>${SQ.esc(t('leaderboard_top5'))}</h2>
            </div>
            <div class="host-header-actions">
              ${navInlineBtnHTML(s)}
              <button class="btn btn-primary" id="host-next-btn">${SQ.esc(isLast ? t('show_podium_btn') : t('next_question_btn'))}</button>
            </div>
          </div>
          <div class="lb-list">${rows}</div>
          ${shortcutsBar}
        </div>
      `;
    } else if (s.phase === 'PODIUM') {
      const lb = s.leaderboard || [];
      const medals = [t('medal_1'), t('medal_2'), t('medal_3')];
      const top3 = lb.slice(0, 3).map((p, idx) => `
        <div class="podium-card place-${idx + 1}">
          <div class="podium-medal">${idx === 0 ? '🏆 ' : ''}${SQ.esc(medals[idx])}</div>
          <h3>${SQ.esc(p.name)}</h3>
          <p class="pill">${SQ.esc(t('pts', { n: p.score }))}</p>
        </div>
      `).join('');

      const rest = lb.map((p, idx) => `
        <div class="lb-row">
          <span class="lb-rank">#${idx + 1}</span>
          <span>${SQ.esc(p.name)}</span>
          <span class="lb-score">${SQ.esc(t('pts', { n: p.score }))}</span>
        </div>
      `).join('');

      hostView.innerHTML = `
        ${banner}
        <div class="card">
          <div class="host-header">
            <div>
              <div class="card-badge">${SQ.esc(t('final_results'))}</div>
              <h2>🏆 ${SQ.esc(s.quiz_title)}</h2>
            </div>
            <div class="host-header-actions">
              ${navInlineBtnHTML(s)}
              <button class="btn btn-secondary" id="host-reset-btn">${SQ.esc(t('new_quiz_btn'))}</button>
            </div>
          </div>
          <div class="podium-grid">${top3 || `<p class="muted">${SQ.esc(t('no_players_joined'))}</p>`}</div>
          <h3>${SQ.esc(t('full_standings'))}</h3>
          <div class="lb-list">${rest}</div>
        </div>
      `;
    }

    const wsRetryBtn = document.getElementById('host-ws-retry-btn');
    if (wsRetryBtn) {
      wsRetryBtn.addEventListener('click', () => {
        reconnectDelay = 500;
        connectWS();
      });
    }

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
    if (qImg) {
      qImg.addEventListener('error', () => {
        qImg.classList.add('hidden');
        if (qImgFallback) qImgFallback.classList.remove('hidden');
      });
    }

    const copyBtn = document.getElementById('copy-join-link-btn');
    if (copyBtn) {
      copyBtn.addEventListener('click', async () => {
        const url = copyBtn.getAttribute('data-copy-url') || '';
        let ok = false;
        try {
          if (navigator.clipboard && navigator.clipboard.writeText) {
            await navigator.clipboard.writeText(url);
            ok = true;
          }
        } catch (_) {}
        if (!ok) {
          try {
            const ta = document.createElement('textarea');
            ta.value = url;
            ta.setAttribute('readonly', '');
            ta.className = 'sr-only';
            document.body.appendChild(ta);
            ta.select();
            ok = document.execCommand('copy');
            document.body.removeChild(ta);
          } catch (_) {}
        }
        copyBtn.textContent = t(ok ? 'copy_link_done' : 'copy_link_fail');
        copyBtn.classList.toggle('copied', ok);
        setTimeout(() => {
          const btnNow = document.getElementById('copy-join-link-btn');
          if (btnNow) {
            btnNow.textContent = t('copy_link_btn');
            btnNow.classList.remove('copied');
          }
        }, 2000);
      });
    }

    const nextBtn = document.getElementById('host-next-btn');
    if (nextBtn) nextBtn.addEventListener('click', sendNext);

    hostView.querySelectorAll('[data-open-nav]').forEach((btn) => {
      btn.addEventListener('click', toggleNavDrawer);
    });

    const resetBtn = document.getElementById('host-reset-btn');
    if (resetBtn) {
      resetBtn.addEventListener('click', () => {
        if (voice) voice.disconnect();
        document.body.classList.remove('host-nav-docked');
        SQ.clearSession();
        roomCode = '';
        if (ws) ws.close();
        window.location.href = SQ.apiUrl(isHostRoute ? 'host' : '');
      });
    }

    wireVoiceBar(s);
  }

  document.addEventListener('keydown', (e) => {
    if (hostView.classList.contains('hidden')) return;
    if (e.key === 'Escape' && navOpen) {
      e.preventDefault();
      setNavOpen(false);
      return;
    }

    const target = e.target;
    const tag = target && target.tagName ? target.tagName.toUpperCase() : '';
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || (target && target.isContentEditable)) {
      return;
    }

    if (e.code === 'KeyN' && !e.metaKey && !e.ctrlKey && !e.altKey) {
      e.preventDefault();
      toggleNavDrawer();
      return;
    }

    if ((e.code === 'KeyV' || e.code === 'KeyS') && !e.metaKey && !e.ctrlKey && !e.altKey && hostState && voice) {
      if (hostState.phase === 'QUESTION_ACTIVE' || hostState.phase === 'QUESTION_REVEAL') {
        e.preventDefault();
        const vs = voice.getState();
        if (vs.state === 'speaking' || vs.state === 'connecting') {
          voice.stop();
        } else {
          if (!voice.isEnabled()) voice.setEnabled(true);
          if (hostState.phase === 'QUESTION_REVEAL') {
            voice.speakReveal(hostState.question, hostState.question_index, hostState.total_questions, i18n.getLang());
          } else {
            voice.speakQuestion(hostState.question, hostState.question_index, hostState.total_questions, i18n.getLang());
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

    if ((e.code === 'Space' || e.code === 'Enter') && !(target && target.closest('button, a, summary, [role="button"]'))) {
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

  window.addEventListener('online', reconnectHostIfNeeded);
  window.addEventListener('offline', () => {
    if (roomCode && hostState) {
      wsConnState = 'offline';
      renderHost();
    }
  });

  window.addEventListener('resize', () => {
    if (!hostView.classList.contains('hidden')) {
      syncNavDockClass();
    }
  });

  window.addEventListener('sq:voicestate', () => {
    if (!hostView.classList.contains('hidden')) {
      updateVoiceUI();
    }
  });

  window.addEventListener('sq:langchange', () => {
    syncDrivePickerUI();
    checkAuthStatus();
    if (!hostView.classList.contains('hidden')) {
      renderHost();
      renderNavDrawer();
    }
  });

  const urlParams = new URLSearchParams(window.location.search);
  const oauthErr = urlParams.get('oauth_error');
  if (oauthErr) {
    hostError.textContent = t('oauth_callback_err', { err: oauthErr });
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
