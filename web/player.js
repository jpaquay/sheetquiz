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
  const roomPreview = document.getElementById('player-room-preview');
  const hostCard = document.getElementById('landing-host-card');

  let playerState = null;
  let lastPhase = '';
  let lastQuestionIdx = -1;
  let previewInfo = null;
  let wsConnState = 'connected';

  let ws = null;
  let roomCode = '';
  let playerToken = '';
  let playerName = '';
  let reconnectTimer = 0;
  let reconnectDelay = 500;
  let timerRaf = 0;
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
      count: previewInfo.question_count,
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
    playerError.textContent = '';
    const code = codeInput.value.trim().toUpperCase();
    const name = nameInput.value.trim();
    if (!code || !name) {
      playerError.textContent = t('err_need_code_name');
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
        playerError.textContent = data.error || t('err_join_room');
        return;
      }
      audio.playJoin();
      window.SheetQuizAnalytics?.track('quiz_player_joined', {
        via: new URLSearchParams(window.location.search).has('room') ? 'qr_link' : 'code',
        lang: i18n.getLang(),
      });
      startPlayerMode(data.room_code, data.player_token, data.name);
    } catch (_) {
      playerError.textContent = t('err_network_join');
    } finally {
      setJoinLoading(false);
    }
  });

  function startPlayerMode(code, token, name) {
    roomCode = code;
    playerToken = token || '';
    playerName = name || '';
    SQ.saveSession({ role: 'player', room: roomCode, token: playerToken, name: playerName });
    landingView.classList.add('hidden');
    hostView.classList.add('hidden');
    playerView.classList.remove('hidden');
    connectWS();
  }

  function connectWS() {
    clearTimeout(reconnectTimer);
    if (ws) {
      try { ws.close(); } catch (_) {}
    }
    wsConnState = 'connecting';
    const socket = new WebSocket(SQ.wsUrl(roomCode, playerToken));
    ws = socket;

    socket.addEventListener('open', () => {
      reconnectDelay = 500;
      wsConnState = 'connected';
      if (playerState) renderPlayer();
    });

    socket.addEventListener('message', (ev) => {
      let msg;
      try {
        msg = JSON.parse(ev.data);
      } catch (_) {
        return;
      }
      if (msg.type === 'STATE_SYNC') {
        wsConnState = 'connected';
        clockOffsetMs = (msg.server_now_unix_ms || Date.now()) - Date.now();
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
        const phaseChanged = msg.phase !== lastPhase || msg.question_index !== lastQuestionIdx;
        if (phaseChanged) {
          lastPhase = msg.phase;
          lastQuestionIdx = msg.question_index;
          if (msg.phase === 'QUESTION_REVEAL' && msg.self) {
            audio.playReveal(msg.self.last_delta > 0);
          }
        }
        renderPlayer();
      } else if (msg.type === 'ANSWER_ACK') {
        if (msg.accepted === false) {
          localLockedRound = -1;
          localLockedChoice = -1;
          localLockedText = '';
          const msgText = t('answer_rejected');
          if (typeof SQ.toast === 'function') SQ.toast(msgText, true);
          try { if (navigator.vibrate) navigator.vibrate([40, 30, 40]); } catch (_) {}
          renderPlayer();
          return;
        }
        localLockedRound = msg.question_index;
        localLockedChoice = msg.choice;
        localLockedText = msg.text || '';
        try { if (navigator.vibrate) navigator.vibrate(20); } catch (_) {}
        renderPlayer();
      }
    });

    socket.addEventListener('close', (ev) => {
      if (ws !== socket || !roomCode) return;
      if (ev && (ev.code === 4001 || ev.code === 4004 || ev.code === 1008)) {
        wsConnState = 'offline';
        roomCode = '';
        if (playerState) renderPlayer();
        return;
      }
      wsConnState = navigator.onLine === false ? 'offline' : 'reconnecting';
      if (playerState) renderPlayer();
      reconnectTimer = setTimeout(connectWS, reconnectDelay);
      reconnectDelay = Math.min(4000, reconnectDelay * 2);
    });
  }

  function submitChoice(qIdx, choiceIdx) {
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    audio.playTap();
    localLockedRound = qIdx;
    localLockedChoice = choiceIdx;
    ws.send(JSON.stringify({
      type: 'PLAYER_ANSWER',
      question_index: qIdx,
      choice: choiceIdx,
    }));
    renderPlayer();
  }

  function submitText(qIdx, textVal) {
    const clean = textVal.trim();
    if (!clean || !ws || ws.readyState !== WebSocket.OPEN) return;
    audio.playTap();
    localLockedRound = qIdx;
    localLockedChoice = -1;
    localLockedText = clean;
    ws.send(JSON.stringify({
      type: 'PLAYER_ANSWER',
      question_index: qIdx,
      text: clean,
    }));
    renderPlayer();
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
      <div class="player-mini-lb">
        <div class="nav-scores-label">${SQ.esc(t('player_top_standings'))}</div>
        <div class="lb-list player-mini-lb-list">${rows}</div>
      </div>
    `;
  }

  function wsBannerHTML() {
    if (wsConnState !== 'reconnecting' && wsConnState !== 'offline') return '';
    const msgKey = wsConnState === 'offline' ? 'ws_offline' : 'ws_reconnecting';
    return `
      <div class="ws-reconnect-banner" role="status" aria-live="polite">
        <span>${SQ.esc(t(msgKey))}</span>
        <button type="button" class="btn btn-secondary btn-compact" id="player-ws-retry-btn">${SQ.esc(t('ws_retry_btn'))}</button>
      </div>
    `;
  }

  function renderPlayer() {
    cancelAnimationFrame(timerRaf);
    const banner = wsBannerHTML();
    if (!playerState) {
      playerView.innerHTML = `<div class="player-shell">${banner}<div class="status-banner"><h2>${SQ.esc(t('connecting'))}</h2></div></div>`;
      const retryBtn = document.getElementById('player-ws-retry-btn');
      if (retryBtn) {
        retryBtn.addEventListener('click', () => {
          reconnectDelay = 500;
          connectWS();
        });
      }
      return;
    }

    const s = playerState;
    const self = s.self || { name: playerName, score: 0, streak: 0, rank: 0, last_delta: 0 };
    topbarMeta.innerHTML = `<span class="pill">${SQ.esc(self.name)} &middot; ${SQ.esc(t('pts', { n: self.score }))}</span>`;

    let body = '';
    if (s.phase === 'LOBBY') {
      body = `
        <div class="status-banner">
          <div class="card-badge accent">${SQ.esc(t('youre_in'))}</div>
          <h2>🎯 ${SQ.esc(self.name)}</h2>
          <p class="muted">${t('room_line', { code: SQ.esc(s.room_code), title: SQ.esc(s.quiz_title) })}</p>
          <p class="muted">${SQ.esc(t('wait_host_start'))}</p>
        </div>
      `;
    } else if (s.phase === 'QUESTION_ACTIVE') {
      const q = s.question;
      const isOpen = q.type === 'text' || q.type === 'number';
      const locked = localLockedRound === s.question_index || self.has_answered;
      const safeImg = SQ.safeImageUrl(q.image_url);
      const imgHTML = safeImg
        ? `<div class="question-media"><img class="player-question-img" id="player-question-img" src="${SQ.esc(safeImg)}" alt="" loading="lazy" decoding="async"><p class="muted small img-fallback hidden" id="player-img-fallback">${SQ.esc(t('image_load_error'))}</p></div>`
        : '';
      const timerHeader = `
        <div class="host-header">
          <span class="pill">Q${s.question_index + 1} / ${s.total_questions}</span>
          <span class="pill player-timer-pill" id="player-timer-sec">⏱ ${SQ.esc(t('player_seconds_left', { s: q.time_sec }))}</span>
          <span class="pill">${SQ.esc(t('pts', { n: self.score }))}</span>
        </div>
        <div class="timer-track"><div class="timer-fill" id="player-timer-fill"></div></div>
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
              <h2>${SQ.esc(t('waiting_others'))}</h2>
              ${choiceBadge}
              <div class="player-context-box">
                <p class="player-context-prompt">${SQ.esc(q.prompt)}</p>
              </div>
            </div>
          </div>
        `;
      } else if (isOpen) {
        const hintKey = q.type === 'number' ? 'open_hint_number' : 'open_hint_text';
        const inputMode = q.type === 'number' ? 'decimal' : 'text';
        const tol = q.type === 'number' && q.tolerance > 0
          ? `<p class="muted small">${SQ.esc(t('open_tolerance', { tol: q.tolerance }))}</p>`
          : '';
        body = `
          <div class="card">
            ${timerHeader}
            <div class="player-question-prompt">${SQ.esc(q.prompt)}</div>
            ${imgHTML}
            <p class="muted player-open-hint">${SQ.esc(t(hintKey))}</p>
            ${tol}
            <form id="player-open-form" class="stack">
              <label class="field">
                <input id="player-open-input" type="text" inputmode="${inputMode}" maxlength="120" placeholder="${SQ.esc(t('open_placeholder'))}" autocomplete="off" required>
              </label>
              <button type="submit" class="btn btn-accent">${SQ.esc(t('send_answer_btn'))}</button>
            </form>
          </div>
        `;
      } else {
        const buttons = (q.options || []).map((opt, idx) => `
          <button type="button" class="pad-btn opt-${idx}" data-choice="${idx}">
            <span class="pad-badge">${SQ.shapeSVG(idx)}<span>${SQ.optionLetter(idx)}</span></span>
            <span class="pad-text">${SQ.esc(opt)}</span>
          </button>
        `).join('');
        body = `
          <div class="card">
            ${timerHeader}
            <div class="player-question-prompt">${SQ.esc(q.prompt)}</div>
            ${imgHTML}
            <p class="muted small player-open-hint">${SQ.esc(t('player_pick_answer'))}</p>
            <div class="player-pad">${buttons}</div>
          </div>
        `;
      }
    } else if (s.phase === 'QUESTION_REVEAL') {
      const q = s.question;
      const won = self.last_delta > 0;
      const cls = won ? 'good' : 'bad';
      const title = won ? t('correct_bang', { delta: self.last_delta }) : (self.has_answered ? t('incorrect') : t('times_up'));
      const streakText = self.streak > 1 ? `<p class="pill streak-pill">🔥 ${SQ.esc(t('streak_row', { n: self.streak }))}</p>` : '';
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
      const promptRecap = q && q.prompt
        ? `<div class="player-context-box"><p class="player-context-prompt">${SQ.esc(q.prompt)}</p>${ansLine}${yourAnsLine}</div>`
        : ansLine;

      body = `
        <div class="status-banner ${cls}">
          <h2>${SQ.esc(title)}</h2>
          ${promptRecap}
          ${streakText}
          <p class="player-reveal-score">${SQ.esc(t('total_score'))} <strong>${SQ.esc(t('pts', { n: self.score }))}</strong>${self.rank ? ` &middot; ${SQ.esc(t('rank_hash', { rank: self.rank }))}` : ''}</p>
        </div>
      `;
    } else if (s.phase === 'LEADERBOARD') {
      body = `
        <div class="status-banner">
          <div class="card-badge">${SQ.esc(t('standings'))}</div>
          <h2>${SQ.esc(t('rank_hash', { rank: self.rank || '-' }))}</h2>
          <p class="player-standing-pts"><strong>${SQ.esc(t('pts', { n: self.score }))}</strong></p>
          <p class="muted">${SQ.esc(t('next_q_soon'))}</p>
          ${miniLeaderboardHTML(s.leaderboard)}
        </div>
      `;
    } else if (s.phase === 'PODIUM') {
      body = `
        <div class="status-banner good">
          <div class="card-badge accent">🏆 ${SQ.esc(t('game_complete'))}</div>
          <h2>${SQ.esc(t('final_rank', { rank: self.rank || '-' }))}</h2>
          <p class="player-standing-pts"><strong>${SQ.esc(t('pts', { n: self.score }))}</strong></p>
          ${miniLeaderboardHTML(s.leaderboard)}
          <div class="player-leave-wrap">
            <button type="button" class="btn btn-secondary" id="player-leave-btn">${SQ.esc(t('join_another'))}</button>
          </div>
        </div>
      `;
    }

    playerView.innerHTML = `<div class="player-shell">${banner}${body}</div>`;

    const wsRetryBtn = document.getElementById('player-ws-retry-btn');
    if (wsRetryBtn) {
      wsRetryBtn.addEventListener('click', () => {
        reconnectDelay = 500;
        connectWS();
      });
    }

    const qImg = document.getElementById('player-question-img');
    const qImgFallback = document.getElementById('player-img-fallback');
    if (qImg) {
      qImg.addEventListener('error', () => {
        qImg.classList.add('hidden');
        if (qImgFallback) qImgFallback.classList.remove('hidden');
      });
    }

    if (s.phase === 'QUESTION_ACTIVE' && s.ends_at_unix_ms && s.question) {
      const totalMs = Math.max(1000, s.question.time_sec * 1000);
      const fill = document.getElementById('player-timer-fill');
      const secEl = document.getElementById('player-timer-sec');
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
        if (rem > 0) {
          timerRaf = requestAnimationFrame(tick);
        }
      };
      timerRaf = requestAnimationFrame(tick);
    }

    playerView.querySelectorAll('.pad-btn').forEach((btn) => {
      btn.addEventListener('click', () => {
        const choiceIdx = Number(btn.getAttribute('data-choice'));
        submitChoice(s.question_index, choiceIdx);
      });
    });

    const openForm = document.getElementById('player-open-form');
    const openInput = document.getElementById('player-open-input');
    if (openForm && openInput) {
      setTimeout(() => openInput.focus(), 50);
      openForm.addEventListener('submit', (e) => {
        e.preventDefault();
        submitText(s.question_index, openInput.value);
      });
    }

    const leaveBtn = document.getElementById('player-leave-btn');
    if (leaveBtn) {
      leaveBtn.addEventListener('click', () => {
        SQ.clearSession();
        roomCode = '';
        if (ws) ws.close();
        window.location.href = './';
      });
    }
  }

  function reconnectPlayerIfNeeded() {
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
      renderPlayer();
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

  const params = new URLSearchParams(window.location.search);
  const urlRoom = (params.get('room') || '').trim().toUpperCase();
  const saved = SQ.loadSession();

  if (urlRoom) {
    if (saved && saved.role === 'player' && saved.room === urlRoom && saved.token) {
      startPlayerMode(saved.room, saved.token, saved.name);
    } else {
      codeInput.value = urlRoom;
      if (hostCard) hostCard.classList.add('hidden');
      previewRoom(urlRoom);
      setTimeout(() => nameInput.focus(), 50);
    }
  } else if (saved && saved.role === 'player' && saved.room && saved.token && window.location.hash !== '#host') {
    startPlayerMode(saved.room, saved.token, saved.name);
  }
})();
