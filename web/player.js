(() => {
  const SQ = window.SheetQuiz;
  const i18n = window.SheetQuizI18n;
  const audio = window.SheetQuizAudio;
  const t = (k, v) => i18n.t(k, v);

  const landingView = document.getElementById('view-landing');
  const hostView = document.getElementById('view-host');
  const playerView = document.getElementById('view-player');
  const topbarMeta = document.getElementById('topbar-meta');

  const joinForm = document.getElementById('player-join-form');
  const codeInput = document.getElementById('join-code-input');
  const nameInput = document.getElementById('join-name-input');
  const joinBtn = document.getElementById('join-btn');
  const playerError = document.getElementById('player-error');

  function setPlayerError(msg, invalidCode = false, invalidName = false) {
    const text = String(msg || '');
    if (playerError) playerError.textContent = text;
    if (codeInput) {
      if (text && invalidCode) codeInput.setAttribute('aria-invalid', 'true');
      else codeInput.removeAttribute('aria-invalid');
    }
    if (nameInput) {
      if (text && invalidName) nameInput.setAttribute('aria-invalid', 'true');
      else nameInput.removeAttribute('aria-invalid');
    }
  }
  const roomPreview = document.getElementById('player-room-preview');
  const hostCard = document.getElementById('landing-host-card');

  let playerState = null;
  let lastPhase = '';
  let lastQuestionIdx = -1;
  let previewInfo = null;
  let wsConnState = 'connected';
  let isKicked = false;

  let ws = null;
  let wsUseTokenFallback = false;
  let roomCode = '';
  let playerToken = '';
  let playerName = '';
  let reconnectTimer = 0;
  let reconnectDelay = 500;
  let timerRaf = 0;
  let openFocusTimer = 0;
  let clockOffsetMs = 0;
  let localLockedRound = -1;
  let localLockedChoice = -1;
  let localLockedText = '';

  codeInput.addEventListener('input', () => {
    codeInput.value = codeInput.value.toUpperCase().replace(/[^A-Z0-9]/g, '');
  });

  async function previewRoom(code) {
    try {
      const resp = await fetch(SQ.apiUrl(`api/rooms/${encodeURIComponent(code)}`));
      if (!resp.ok) return;
      previewInfo = await resp.json();
      renderPreview();
    } catch (_) {}
  }

  function renderPreview() {
    if (!previewInfo) return;
    roomPreview.innerHTML = t('joining_preview', {
      title: SQ.esc(previewInfo.quiz_title),
      count: SQ.esc(previewInfo.question_count),
    });
  }

  function setJoinLoading(loading) {
    joinBtn.disabled = loading;
    if (loading) {
      joinBtn.setAttribute('aria-busy', 'true');
      joinBtn.innerHTML = `<span class="btn-spinner" aria-hidden="true"></span><span>${SQ.esc(t('joining_btn'))}</span>`;
    } else {
      joinBtn.removeAttribute('aria-busy');
      joinBtn.textContent = t('join_btn');
    }
  }

  joinForm.addEventListener('submit', async (e) => {
    e.preventDefault();
    setPlayerError('');
    const code = codeInput.value.trim().toUpperCase();
    const name = nameInput.value.trim();
    if (!code || !name) {
      setPlayerError(t('err_need_code_name'), !code, !name);
      const firstInvalid = !code ? codeInput : nameInput;
      if (firstInvalid) firstInvalid.focus();
      return;
    }

    setJoinLoading(true);
    try {
      const resp = await fetch(SQ.apiUrl(`api/rooms/${encodeURIComponent(code)}/join`), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name }),
      });
      const data = await resp.json().catch(() => ({}));
      if (!resp.ok) {
        setPlayerError(data.error || t('err_join_room'), resp.status === 404, resp.status === 400);
        return;
      }
      audio.playJoin();
      window.SheetQuizAnalytics?.track('quiz_player_joined', {
        via: new URLSearchParams(window.location.search).has('room') ? 'qr_link' : 'code',
        lang: i18n.getLang(),
      });
      if (data.reclaimed) {
        SQ.toast(t('reclaimed_welcome', { name: data.name }));
      }
      startPlayerMode(data.room_code, data.player_token, data.name);
    } catch (_) {
      setPlayerError(t('err_network_join'));
    } finally {
      setJoinLoading(false);
    }
  });

  function startPlayerMode(code, token, name) {
    roomCode = code;
    playerToken = token || '';
    playerName = name || '';
    wsUseTokenFallback = false;
    SQ.saveSession({ role: 'player', room: roomCode, token: playerToken, name: playerName });
    SQ.setVisible(landingView, false);
    SQ.setVisible(hostView, false);
    SQ.setVisible(playerView, true);
    connectWS();
  }

  function connectWS() {
    clearTimeout(reconnectTimer);
    if (!roomCode) return;
    if (ws) {
      try { ws.close(); } catch (_) {}
    }
    wsConnState = 'connecting';
    let didOpen = false;
    const socket = new WebSocket(SQ.wsUrl(roomCode, wsUseTokenFallback ? playerToken : '', 'player'));
    ws = socket;

    socket.addEventListener('open', () => {
      didOpen = true;
      reconnectDelay = 500;
      wsConnState = 'connected';
      if (playerState) syncPlayerConnUI();
    });

    socket.addEventListener('message', (ev) => {
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch (_) {
        return;
      }
      if (!msg || typeof msg !== 'object') return;
      if (msg.type === 'KICKED') {
        isKicked = true;
        cancelAnimationFrame(timerRaf);
        clearTimeout(openFocusTimer);
        clearTimeout(reconnectTimer);
        SQ.clearSession(roomCode);
        roomCode = '';
        wsConnState = 'offline';
        try { socket.close(); } catch (_) {}
        SQ.announce(t('kicked_title'));
        renderPlayer({ focusHeading: true });
        return;
      }
      if (msg.type === 'STATE_SYNC') {
        wsConnState = 'connected';
        clockOffsetMs = (msg.server_now_unix_ms || Date.now()) - Date.now();
        const prevState = playerState;
        const prevPhase = lastPhase;
        const prevQIdx = lastQuestionIdx;
        const prevLocked = Boolean(
          prevState && prevState.phase === 'QUESTION_ACTIVE' &&
          (localLockedRound === prevState.question_index || (prevState.self && prevState.self.has_answered))
        );
        playerState = msg;
        if (msg.self) {
          playerName = msg.self.name;
          if (msg.self.has_answered) {
            localLockedRound = msg.question_index;
            localLockedChoice = msg.self.last_choice;
            localLockedText = msg.self.last_text || '';
          } else if (localLockedRound === msg.question_index) {
            // Host reopened the current question: unlock input cleanly.
            localLockedRound = -1;
            localLockedChoice = -1;
            localLockedText = '';
          }
        }
        const phaseChanged = msg.phase !== prevPhase || msg.question_index !== prevQIdx;
        if (phaseChanged) {
          lastPhase = msg.phase;
          lastQuestionIdx = msg.question_index;
          if (msg.phase === 'QUESTION_REVEAL' && msg.self) {
            audio.playReveal(msg.self.last_delta > 0);
          }
          announcePlayerPhase(msg);
        }

        const nextLocked = Boolean(
          msg.phase === 'QUESTION_ACTIVE' &&
          (localLockedRound === msg.question_index || (msg.self && msg.self.has_answered))
        );
        if (!phaseChanged && msg.phase === 'QUESTION_ACTIVE' && prevLocked === nextLocked && patchActivePlayerDOM(msg)) {
          return;
        }
        renderPlayer({ focusHeading: phaseChanged });
      } else if (msg.type === 'ANSWER_ACK') {
        if (msg.accepted === false) {
          localLockedRound = -1;
          localLockedChoice = -1;
          localLockedText = '';
          const reasonMap = {
            reading: 'answer_rejected_reading',
            paused: 'answer_rejected_paused',
            deadline_passed: 'answer_rejected_late',
            already_answered: 'answer_rejected_duplicate',
            empty_answer: 'answer_rejected_empty',
          };
          const msgText = t(reasonMap[msg.reason] || 'answer_rejected');
          SQ.toast(msgText, true);
          try { if (navigator.vibrate) navigator.vibrate([40, 30, 40]); } catch (_) {}
          renderPlayer();
          return;
        }
        localLockedRound = msg.question_index;
        localLockedChoice = msg.choice;
        localLockedText = msg.text || '';
        SQ.announce(t('announce_answered'));
        try { if (navigator.vibrate) navigator.vibrate(20); } catch (_) {}
        renderPlayer({ focusHeading: true });
      }
    });

    socket.addEventListener('close', (ev) => {
      if (ws !== socket || !roomCode || isKicked) return;
      if (ev && (ev.code === 4001 || ev.code === 4004 || ev.code === 1008)) {
        cancelAnimationFrame(timerRaf);
        clearTimeout(openFocusTimer);
        clearTimeout(reconnectTimer);
        SQ.clearSession(roomCode);
        wsConnState = 'offline';
        roomCode = '';
        if (playerState) syncPlayerConnUI();
        return;
      }
      if (!didOpen && !wsUseTokenFallback && playerToken) {
        wsUseTokenFallback = true;
        connectWS();
        return;
      }
      wsConnState = navigator.onLine === false ? 'offline' : 'reconnecting';
      if (playerState) syncPlayerConnUI();
      const { waitMs, nextDelay } = SQ.reconnectDelayWithJitter(reconnectDelay, 10000);
      reconnectTimer = setTimeout(connectWS, waitMs);
      reconnectDelay = nextDelay;
    });
  }

  function announcePlayerPhase(msg) {
    if (!msg) return;
    if (msg.phase === 'LOBBY') {
      SQ.announce(t('announce_phase_lobby', { code: msg.room_code }));
    } else if (msg.phase === 'QUESTION_ACTIVE' && msg.question) {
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
  }

  function submitChoice(qIdx, choiceIdx) {
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      SQ.toast(t('ws_send_wait'), true);
      return;
    }
    audio.playTap();
    localLockedRound = qIdx;
    localLockedChoice = choiceIdx;
    ws.send(JSON.stringify({
      type: 'PLAYER_ANSWER',
      question_index: qIdx,
      choice: choiceIdx,
    }));
    renderPlayer({ focusHeading: true });
  }

  function submitText(qIdx, textVal, inputEl = null) {
    const clean = textVal.trim();
    if (!clean) {
      if (inputEl) {
        inputEl.setAttribute('aria-invalid', 'true');
        inputEl.focus();
      }
      SQ.announce(t('answer_rejected_empty'));
      SQ.toast(t('answer_rejected_empty'), true);
      return;
    }
    if (!ws || ws.readyState !== WebSocket.OPEN) {
      SQ.toast(t('ws_send_wait'), true);
      return;
    }
    if (inputEl) inputEl.removeAttribute('aria-invalid');
    audio.playTap();
    localLockedRound = qIdx;
    localLockedChoice = -1;
    localLockedText = clean;
    ws.send(JSON.stringify({
      type: 'PLAYER_ANSWER',
      question_index: qIdx,
      text: clean,
    }));
    renderPlayer({ focusHeading: true });
  }

  function formatChoiceLabel(q, choiceIdx) {
    if (choiceIdx == null || choiceIdx < 0) return '';
    const letter = SQ.optionLetter(choiceIdx);
    const opt = q && q.options && q.options[choiceIdx];
    return opt ? `${letter} — ${opt}` : letter;
  }

  function correctAnswerText(q) {
    if (!q) return '';
    if (q.correct_answer) return q.correct_answer;
    if (q.correct_index != null && q.options && q.options[q.correct_index] != null) {
      return `${SQ.optionLetter(q.correct_index)} — ${q.options[q.correct_index]}`;
    }
    return '';
  }

  function miniLeaderboardHTML(lb) {
    const top3 = (lb || []).slice(0, 3);
    if (!top3.length) return '';
    const rows = top3.map((p, idx) => `
      <div class="lb-row">
        <span class="lb-rank">#${idx + 1}</span>
        <span>${SQ.esc(p.name)}</span>
        <span class="lb-score">${SQ.esc(t('pts', { n: p.score }))}</span>
      </div>
    `).join('');
    return `
      <div class="player-mini-lb" role="region" aria-label="${SQ.esc(t('player_top_standings'))}">
        <div class="nav-scores-label">${SQ.esc(t('player_top_standings'))}</div>
        <div class="lb-list player-mini-lb-list">${rows}</div>
      </div>
    `;
  }

  function rankDeltaBadgeHTML(delta) {
    const d = Number(delta || 0);
    if (!d) return '';
    if (d > 0) {
      return `<span class="rank-delta is-up">${SQ.esc(t('rank_up', { n: d }))}</span>`;
    }
    return `<span class="rank-delta is-down">${SQ.esc(t('rank_down', { n: Math.abs(d) }))}</span>`;
  }

  function wsStatusPillHTML() {
    const cls = wsConnState === 'offline' ? 'is-offline' : (wsConnState === 'reconnecting' || wsConnState === 'connecting' ? 'is-reconnecting' : 'is-live');
    const key = wsConnState === 'offline' ? 'ws_offline_pill' : (wsConnState === 'reconnecting' || wsConnState === 'connecting' ? 'ws_reconnecting_pill' : 'ws_connected_pill');
    return `<span class="ws-status-pill ${cls}" id="player-ws-pill" role="status" aria-live="polite" aria-atomic="true"><span class="dot" aria-hidden="true"></span><span>${SQ.esc(t(key))}</span></span>`;
  }

  function wsBannerHTML() {
    if (wsConnState !== 'reconnecting' && wsConnState !== 'offline') return '';
    const isOffline = wsConnState === 'offline';
    const msgKey = isOffline ? 'ws_offline' : 'ws_reconnecting';
    const roleAttr = isOffline ? 'alert' : 'status';
    const liveAttr = isOffline ? 'assertive' : 'polite';
    const retryBtn = roomCode
      ? `<button type="button" class="btn btn-secondary btn-compact" id="player-ws-retry-btn">${SQ.esc(t('ws_retry_btn'))}</button>`
      : '';
    return `
      <div class="ws-reconnect-banner" role="${roleAttr}" aria-live="${liveAttr}" aria-atomic="true">
        <span>${SQ.esc(t(msgKey))}</span>
        ${retryBtn}
      </div>
    `;
  }

  function wirePlayerRetryBtn() {
    const wsRetryBtn = document.getElementById('player-ws-retry-btn');
    if (wsRetryBtn) {
      wsRetryBtn.addEventListener('click', () => {
        reconnectDelay = 500;
        connectWS();
      });
    }
  }

  function syncPlayerConnUI() {
    if (!playerState) {
      renderPlayer();
      return;
    }
    const self = playerState.self || { name: playerName, score: 0 };
    topbarMeta.innerHTML = `${wsStatusPillHTML()}<span class="pill">${SQ.esc(self.name)} &middot; ${SQ.esc(t('pts', { n: self.score }))}</span>`;
    const slot = document.getElementById('player-ws-banner-slot');
    if (slot) {
      slot.innerHTML = wsBannerHTML();
      wirePlayerRetryBtn();
    }
  }

  function startPlayerTimer(s) {
    cancelAnimationFrame(timerRaf);
    if (!s || s.phase !== 'QUESTION_ACTIVE' || !s.question) return;
    const totalMs = Math.max(1000, (s.question.time_sec || 15) * 1000);
    const fill = document.getElementById('player-timer-fill');
    const secEl = document.getElementById('player-timer-sec');

    if (s.reading) {
      if (fill) {
        fill.style.transform = 'scaleX(1)';
        fill.classList.remove('urgent', 'paused');
        fill.classList.add('reading');
      }
      if (secEl) {
        secEl.textContent = `🔊 ${t('player_reading_pill')}`;
        secEl.classList.remove('urgent', 'paused');
      }
      return;
    }

    if (fill) fill.classList.remove('reading');

    if (s.paused) {
      const rem = Math.max(0, s.remaining_ms || 0);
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
    if (!s.ends_at_unix_ms) return;

    let lastShownSec = -1;
    let lastUrgent = null;
    let announcedFiveSec = false;
    const tick = () => {
      if (!fill && !secEl) return;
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
      if (secLeft === 5 && !announcedFiveSec && rem > 0) {
        announcedFiveSec = true;
        SQ.announce(t('player_seconds_left', { s: secLeft }));
      }
      lastShownSec = secLeft;
      lastUrgent = isUrgent;
      if (rem > 0) {
        timerRaf = requestAnimationFrame(tick);
      }
    };
    timerRaf = requestAnimationFrame(tick);
  }

  function patchActivePlayerDOM(s) {
    const secEl = document.getElementById('player-timer-sec');
    const fillEl = document.getElementById('player-timer-fill');
    if (!secEl && !fillEl) return false;
    syncPlayerConnUI();
    const pausedBanner = document.getElementById('player-paused-pill');
    if (pausedBanner) {
      pausedBanner.classList.toggle('hidden', !s.paused);
    }
    const readingBanner = document.getElementById('player-reading-banner');
    if (readingBanner) {
      readingBanner.classList.toggle('hidden', !s.reading);
    }
    const inputDisabled = Boolean(s.paused || s.reading);
    const openInput = document.getElementById('player-open-input');
    const openBtn = document.querySelector('#player-open-form button[type="submit"]');
    if (openInput) openInput.disabled = inputDisabled;
    if (openBtn) openBtn.disabled = inputDisabled;
    playerView.querySelectorAll('.pad-btn').forEach((btn) => {
      btn.disabled = inputDisabled;
    });
    startPlayerTimer(s);
    return true;
  }

  function renderPlayer(opts = {}) {
    cancelAnimationFrame(timerRaf);
    clearTimeout(openFocusTimer);
    const shouldFocusHeading = Boolean(opts && opts.focusHeading);
    const banner = wsBannerHTML();
    if (isKicked) {
      topbarMeta.innerHTML = '';
      playerView.innerHTML = `
        <div class="player-shell">
          <div class="status-banner bad" role="alert" aria-live="assertive" aria-atomic="true">
            <h1 class="view-title" tabindex="-1">${SQ.esc(t('kicked_title'))}</h1>
            <p class="muted">${SQ.esc(t('kicked_desc'))}</p>
            <div class="player-leave-wrap">
              <button type="button" class="btn btn-secondary" id="player-kicked-home-btn">${SQ.esc(t('kicked_home_btn'))}</button>
            </div>
          </div>
        </div>
      `;
      const homeBtn = document.getElementById('player-kicked-home-btn');
      if (homeBtn) {
        homeBtn.addEventListener('click', () => {
          window.location.href = './';
        });
      }
      if (!document.querySelector('dialog[open]')) {
        const kickedHeading = playerView.querySelector('h1.view-title');
        if (kickedHeading) {
          try { kickedHeading.focus({ preventScroll: true }); } catch (_) { kickedHeading.focus(); }
        }
      }
      return;
    }

    if (!playerState) {
      playerView.innerHTML = `<div class="player-shell"><div id="player-ws-banner-slot">${banner}</div><div class="status-banner"><h1 class="view-title">${SQ.esc(t('connecting'))}</h1></div></div>`;
      wirePlayerRetryBtn();
      return;
    }

    const s = playerState;
    const self = s.self || { name: playerName, score: 0, streak: 0, rank: 0, rank_delta: 0, last_delta: 0 };
    topbarMeta.innerHTML = `${wsStatusPillHTML()}<span class="pill">${SQ.esc(self.name)} &middot; ${SQ.esc(t('pts', { n: self.score }))}</span>`;

    let body = '';
    if (s.phase === 'LOBBY') {
      body = `
        <div class="status-banner">
          <div class="card-badge accent">${SQ.esc(t('youre_in'))}</div>
          <h1 class="view-title" tabindex="-1">🎯 ${SQ.esc(self.name)}</h1>
          <p class="muted">${t('room_line', { code: SQ.esc(s.room_code), title: SQ.esc(s.quiz_title) })}</p>
          <p class="muted">${SQ.esc(t('wait_host_start'))}</p>
        </div>
      `;
    } else if (s.phase === 'QUESTION_ACTIVE') {
      const q = s.question;
      const isOpen = q.type === 'text' || q.type === 'number';
      const locked = localLockedRound === s.question_index || self.has_answered;
      const safeImg = SQ.safeImageUrl(q.image_url);
      const imgAlt = q.image_alt || '';
      const imgHTML = safeImg
        ? `<div class="question-media"><button type="button" class="question-img-btn" id="player-question-img-btn" data-zoom-alt="${SQ.esc(imgAlt || q.prompt)}" aria-label="${SQ.esc(t('img_zoom_aria'))}"><img class="player-question-img" id="player-question-img" src="${SQ.esc(safeImg)}" alt="${SQ.esc(imgAlt)}" referrerpolicy="no-referrer" loading="eager" fetchpriority="high" decoding="async"><span class="img-zoom-chip" aria-hidden="true">🔍 ${SQ.esc(t('img_zoom_hint'))}</span></button><p class="muted small img-fallback hidden" id="player-img-fallback" role="status" aria-live="polite" aria-atomic="true">${SQ.esc(t('image_load_error'))}</p></div>`
        : '';
      const practicePill = q.practice
        ? `<span class="pill practice-pill">🎯 ${SQ.esc(t('practice_badge'))}</span>`
        : '';
      const multBadge = q.points_multiplier && q.points_multiplier !== 1
        ? `<span class="pill multiplier-pill">${SQ.esc(t('points_multiplier_badge', { mult: q.points_multiplier }))}</span>`
        : '';
      const pausedPill = `<span class="pill urgent paused-pill ${s.paused ? '' : 'hidden'}" id="player-paused-pill" role="status" aria-live="polite">⏸ ${SQ.esc(t('host_paused_badge'))}</span>`;
      const readingBanner = `<div class="player-reading-banner ${s.reading ? '' : 'hidden'}" id="player-reading-banner" role="status" aria-live="polite">🔊 ${SQ.esc(t('player_reading_banner'))}</div>`;
      const inputDisabled = Boolean(s.paused || s.reading);
      const timerHeader = `
        <div class="host-header">
          <div class="host-header-actions">
            <span class="pill">Q${s.question_index + 1} / ${s.total_questions}</span>
            ${practicePill}
            ${multBadge}
            ${pausedPill}
          </div>
          <div class="host-header-actions">
            <span class="pill player-timer-pill" id="player-timer-sec" role="timer" aria-live="off">⏱ ${SQ.esc(t('player_seconds_left', { s: q.time_sec }))}</span>
            <span class="pill" id="player-score-pill" role="status" aria-live="polite" aria-atomic="true">${SQ.esc(t('pts', { n: self.score }))}</span>
          </div>
        </div>
        <div class="timer-track" aria-hidden="true"><div class="timer-fill" id="player-timer-fill"></div></div>
        ${readingBanner}
      `;

      if (locked) {
        const chosenIdx = localLockedChoice >= 0 ? localLockedChoice : self.last_choice;
        const displayLocked = isOpen
          ? (localLockedText || self.last_text || '')
          : formatChoiceLabel(q, chosenIdx);
        const choiceBadge = !isOpen && chosenIdx >= 0
          ? `<div class="player-locked-pill opt-${chosenIdx}"><span class="opt-letter">${SQ.optionLetter(chosenIdx)}</span>${SQ.shapeSVG(chosenIdx)}<span>${SQ.esc(displayLocked)}</span></div>`
          : (displayLocked ? `<div class="player-locked-pill open-locked">${SQ.esc(t('player_locked_choice', { choice: displayLocked }))}</div>` : '');

        body = `
          <div class="card">
            ${timerHeader}
            <div class="status-banner player-locked-banner">
              <div class="card-badge accent">✓ ${SQ.esc(t('answer_locked'))}</div>
              <h1 class="view-title" tabindex="-1">${SQ.esc(t('waiting_others'))}</h1>
              ${choiceBadge}
              <div class="player-context-box">
                <p class="player-context-prompt">${SQ.esc(q.prompt)}</p>
              </div>
            </div>
          </div>
        `;
      } else if (isOpen) {
        const isNum = q.type === 'number';
        const hintKey = isNum ? 'open_hint_number' : 'open_hint_text';
        const inputMode = isNum ? 'decimal' : 'text';
        const hasTol = isNum && q.tolerance > 0;
        const tol = hasTol
          ? `<p id="player-open-tol" class="muted small">${SQ.esc(t('open_tolerance', { tol: q.tolerance }))}</p>`
          : '';
        const describedBy = hasTol ? 'player-open-hint player-open-tol' : 'player-open-hint';
        const numAttrs = isNum ? 'autocapitalize="none" autocorrect="off" spellcheck="false"' : '';
        body = `
          <div class="card">
            ${timerHeader}
            <h1 class="player-question-prompt" tabindex="-1">${SQ.esc(q.prompt)}</h1>
            ${imgHTML}
            <p id="player-open-hint" class="muted player-open-hint">${SQ.esc(t(hintKey))}</p>
            ${tol}
            <form id="player-open-form" class="stack player-open-form">
              <label class="field">
                <span class="sr-only">${SQ.esc(t('open_placeholder'))}</span>
                <input id="player-open-input" type="text" inputmode="${inputMode}" enterkeyhint="send" maxlength="120" placeholder="${SQ.esc(t('open_placeholder'))}" autocomplete="off" ${numAttrs} aria-describedby="${describedBy}" ${inputDisabled ? 'disabled' : ''} required>
              </label>
              <button type="submit" class="btn btn-accent" ${inputDisabled ? 'disabled' : ''}>${SQ.esc(t('send_answer_btn'))}</button>
            </form>
          </div>
        `;
      } else {
        const buttons = (q.options || []).map((opt, idx) => `
          <button type="button" class="pad-btn opt-${idx}" data-choice="${idx}" aria-label="${SQ.esc(SQ.optionLetter(idx))}: ${SQ.esc(opt)}" ${inputDisabled ? 'disabled' : ''}>
            <span class="pad-badge" aria-hidden="true">${SQ.shapeSVG(idx)}<span>${SQ.optionLetter(idx)}</span></span>
            <span class="pad-text">${SQ.esc(opt)}</span>
          </button>
        `).join('');
        body = `
          <div class="card">
            ${timerHeader}
            <h1 class="player-question-prompt" tabindex="-1">${SQ.esc(q.prompt)}</h1>
            ${imgHTML}
            <p class="muted small player-open-hint">${SQ.esc(t('player_pick_answer'))}</p>
            <div class="player-pad" role="group" aria-label="${SQ.esc(t('player_pick_answer'))}">${buttons}</div>
          </div>
        `;
      }
    } else if (s.phase === 'QUESTION_REVEAL') {
      const q = s.question;
      const isPractice = Boolean(q && q.practice);
      const won = isPractice ? Boolean(self.last_correct) : self.last_delta > 0;
      const cls = isPractice ? (won ? 'good' : '') : (won ? 'good' : 'bad');
      const title = isPractice
        ? (won ? t('practice_correct') : t('practice_done'))
        : (won ? t('correct_bang', { delta: self.last_delta }) : (self.has_answered ? t('incorrect') : t('times_up')));
      const streakText = !isPractice && self.streak > 1 ? `<p class="pill streak-pill">🔥 ${SQ.esc(t('streak_row', { n: self.streak }))}</p>` : '';
      const practicePill = isPractice ? `<div class="card-badge accent">🎯 ${SQ.esc(t('practice_badge'))}</div>` : '';
      const correctTxt = correctAnswerText(q);
      const ansLine = correctTxt
        ? `<p class="player-ans-correct">✓ ${SQ.esc(t('correct_answer_is', { ans: correctTxt }))}</p>`
        : '';

      const isOpen = q && (q.type === 'text' || q.type === 'number');
      const playerAns = self.has_answered
        ? (isOpen ? self.last_text : formatChoiceLabel(q, self.last_choice))
        : '';
      const yourAnsLine = playerAns
        ? `<p class="muted small player-ans-yours">${SQ.esc(t('player_your_answer', { ans: playerAns }))}</p>`
        : '';
      const explanationLine = q && q.explanation
        ? `<div class="explanation-box"><strong>${SQ.esc(t('explanation_label'))}:</strong> ${SQ.esc(q.explanation)}</div>`
        : '';
      const promptRecap = q && q.prompt
        ? `<div class="player-context-box"><p class="player-context-prompt">${SQ.esc(q.prompt)}</p>${ansLine}${yourAnsLine}${explanationLine}</div>`
        : `${ansLine}${explanationLine}`;

      const scoreFooter = isPractice
        ? `<p class="muted player-practice-note">${SQ.esc(t('practice_no_points'))}</p>`
        : `<p class="player-reveal-score" aria-live="polite" aria-atomic="true">${SQ.esc(t('total_score'))} <strong>${SQ.esc(t('pts', { n: self.score }))}</strong>${self.rank ? ` &middot; ${SQ.esc(t('rank_hash', { rank: self.rank }))}` : ''} ${rankDeltaBadgeHTML(self.rank_delta)}</p>`;

      body = `
        <div class="status-banner ${cls}">
          ${practicePill}
          <h1 class="view-title" tabindex="-1">${SQ.esc(title)}</h1>
          ${promptRecap}
          ${streakText}
          ${scoreFooter}
        </div>
      `;
    } else if (s.phase === 'LEADERBOARD') {
      body = `
        <div class="status-banner">
          <div class="card-badge">${SQ.esc(t('standings'))}</div>
          <h1 class="view-title" tabindex="-1">${SQ.esc(t('rank_hash', { rank: self.rank || '-' }))} ${rankDeltaBadgeHTML(self.rank_delta)}</h1>
          <p class="player-standing-pts" aria-live="polite" aria-atomic="true"><strong>${SQ.esc(t('pts', { n: self.score }))}</strong></p>
          <p class="muted">${SQ.esc(t('next_q_soon'))}</p>
          ${miniLeaderboardHTML(s.leaderboard)}
        </div>
      `;
    } else if (s.phase === 'PODIUM') {
      body = `
        <div class="status-banner good">
          <div class="card-badge accent">🏆 ${SQ.esc(t('game_complete'))}</div>
          <h1 class="view-title" tabindex="-1">${SQ.esc(t('final_rank', { rank: self.rank || '-' }))} ${rankDeltaBadgeHTML(self.rank_delta)}</h1>
          <p class="player-standing-pts" aria-live="polite" aria-atomic="true"><strong>${SQ.esc(t('pts', { n: self.score }))}</strong></p>
          ${miniLeaderboardHTML(s.leaderboard)}
          <div class="player-leave-wrap">
            <button type="button" class="btn btn-secondary" id="player-leave-btn">${SQ.esc(t('join_another'))}</button>
          </div>
        </div>
      `;
    }

    playerView.innerHTML = `<div class="player-shell"><div id="player-ws-banner-slot">${banner}</div>${body}</div>`;

    wirePlayerRetryBtn();

    const qImg = document.getElementById('player-question-img');
    const qImgFallback = document.getElementById('player-img-fallback');
    SQ.wireQuestionImage(qImg, qImgFallback);

    startPlayerTimer(s);

    playerView.querySelectorAll('.pad-btn').forEach((btn) => {
      btn.addEventListener('click', () => {
        const choiceIdx = Number(btn.getAttribute('data-choice'));
        submitChoice(s.question_index, choiceIdx);
      });
    });

    const openForm = document.getElementById('player-open-form');
    const openInput = document.getElementById('player-open-input');
    if (openForm && openInput) {
      openInput.addEventListener('input', () => {
        if (openInput.getAttribute('aria-invalid') === 'true' && openInput.value.trim()) {
          openInput.removeAttribute('aria-invalid');
        }
      });
      openInput.addEventListener('focus', () => {
        setTimeout(() => {
          try { openInput.scrollIntoView({ block: 'nearest', behavior: 'smooth' }); } catch (_) {}
        }, 180);
      });
      if (!openInput.disabled && !document.querySelector('dialog[open]')) {
        openFocusTimer = setTimeout(() => {
          if (!openInput.isConnected || openInput.disabled || document.querySelector('dialog[open]')) return;
          try { openInput.focus({ preventScroll: true }); } catch (_) { openInput.focus(); }
        }, 50);
      } else if (shouldFocusHeading && !document.querySelector('dialog[open]')) {
        const heading = playerView.querySelector('h1.player-question-prompt');
        if (heading) {
          try { heading.focus({ preventScroll: true }); } catch (_) { heading.focus(); }
        }
      }
      openForm.addEventListener('submit', (e) => {
        e.preventDefault();
        submitText(s.question_index, openInput.value, openInput);
      });
    } else if (shouldFocusHeading && !document.querySelector('dialog[open]')) {
      const heading = playerView.querySelector('h1.view-title, h1.player-question-prompt');
      if (heading) {
        try { heading.focus({ preventScroll: true }); } catch (_) { heading.focus(); }
      }
    }

    const leaveBtn = document.getElementById('player-leave-btn');
    if (leaveBtn) {
      leaveBtn.addEventListener('click', () => {
        SQ.clearSession(roomCode);
        roomCode = '';
        if (ws) ws.close();
        window.location.href = './';
      });
    }
  }

  function reconnectPlayerIfNeeded() {
    if (isKicked) return;
    if (roomCode && (!ws || (ws.readyState !== WebSocket.OPEN && ws.readyState !== WebSocket.CONNECTING))) {
      reconnectDelay = 500;
      connectWS();
    }
  }

  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'visible') {
      reconnectPlayerIfNeeded();
    }
  });

  window.addEventListener('pageshow', (e) => {
    if (e.persisted) {
      reconnectPlayerIfNeeded();
    }
  });

  window.addEventListener('online', reconnectPlayerIfNeeded);
  window.addEventListener('offline', () => {
    if (roomCode && playerState) {
      wsConnState = 'offline';
      syncPlayerConnUI();
    }
  });

  window.addEventListener('sq:langchange', () => {
    renderPreview();
    if (!playerView.classList.contains('hidden')) {
      const existingInput = document.getElementById('player-open-input');
      const savedDraft = existingInput ? existingInput.value : '';
      const hadFocus = existingInput && document.activeElement === existingInput;
      renderPlayer();
      if (savedDraft) {
        const nextInput = document.getElementById('player-open-input');
        if (nextInput) {
          nextInput.value = savedDraft;
          if (hadFocus) nextInput.focus();
        }
      }
    }
  });

  window.addEventListener('beforeunload', (e) => {
    if (roomCode && playerState && playerState.phase !== 'PODIUM' && !isKicked) {
      e.preventDefault();
      e.returnValue = '';
    }
  });

  const params = new URLSearchParams(window.location.search);
  const urlRoom = (params.get('room') || '').trim().toUpperCase();
  const saved = SQ.loadSession(urlRoom);

  async function initPlayerBoot() {
    if (urlRoom) {
      if (saved && saved.role === 'player' && saved.room === urlRoom && saved.token) {
        startPlayerMode(saved.room, saved.token, saved.name);
        return;
      }
      try {
        const resp = await fetch(SQ.apiUrl(`api/rooms/${encodeURIComponent(urlRoom)}/session`), { cache: 'no-store' });
        if (resp.ok) {
          const data = await resp.json();
          if (data && data.active && data.player_token) {
            SQ.toast(t('reclaimed_welcome', { name: data.name }));
            startPlayerMode(data.room_code, data.player_token, data.name);
            return;
          }
        }
      } catch (_) {}
      codeInput.value = urlRoom;
      SQ.setVisible(hostCard, false);
      previewRoom(urlRoom);
      setTimeout(() => nameInput.focus(), 50);
      return;
    }

    if (saved && saved.role === 'player' && saved.room && saved.token && window.location.hash !== '#host') {
      startPlayerMode(saved.room, saved.token, saved.name);
    }
  }

  initPlayerBoot();
})();
