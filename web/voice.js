(() => {
  const SQ = window.SheetQuiz;

  const STORAGE_ENABLED = 'sheetquiz_voice_enabled';
  const STORAGE_AUTO = 'sheetquiz_voice_auto';
  const STORAGE_READ_OPTIONS = 'sheetquiz_voice_read_options';
  const STORAGE_VOICE = 'sheetquiz_voice_name';
  const WS_CONNECT_TIMEOUT_MS = 6000;
  const WS_PING_INTERVAL_MS = 25000;
  const WS_RECONNECT_BASE_MS = 500;
  const WS_RECONNECT_MAX_MS = 4000;
  const WS_RECONNECT_MAX_ATTEMPTS = 3;

  let status = {
    gemini_live_enabled: false,
    model: 'gemini-4-live',
    default_voice: 'Puck',
    available_voices: ['Puck', 'Aoede', 'Sulafat', 'Kore', 'Fenrir', 'Charon', 'Zephyr', 'Leda'],
    sample_rate: 24000,
  };

  let enabled = true;
  let autoRead = true;
  let readOptions = true;
  let voiceName = 'Puck';
  try {
    const se = localStorage.getItem(STORAGE_ENABLED);
    if (se === 'off') enabled = false;
    const sa = localStorage.getItem(STORAGE_AUTO);
    if (sa === 'off') autoRead = false;
    const sro = localStorage.getItem(STORAGE_READ_OPTIONS);
    if (sro === 'off') readOptions = false;
    const sv = localStorage.getItem(STORAGE_VOICE);
    if (sv) voiceName = sv;
  } catch (_) {}

  let roomCode = '';
  let hostToken = '';
  let ws = null;
  let wsUseTokenFallback = false;
  let connectPromise = null;
  let pingTimer = 0;
  let reconnectTimer = 0;
  let reconnectAttempts = 0;
  let manualDisconnect = false;

  let audioCtx = null;
  let masterGain = null;
  let nextPlayTime = 0;
  let pcmCarryByte = null;
  let flushTimer = 0;
  let pendingFlushSources = [];
  let pendingFlushGain = null;
  const activeSources = new Set();

  let liveState = 'idle'; // 'idle' | 'connecting' | 'reconnecting' | 'resuming' | 'speaking' | 'error'
  let transcript = '';
  let lastError = '';
  let turnDone = true;
  let acceptingAudio = false;
  let activeAudioEpoch = 0;
  let receivedAudioForTurn = false;
  let activeTurnFallback = null;
  let activeTurnMeta = null;
  let finishedEmittedEpoch = 0;
  let utteranceEpoch = 0;
  let initPromise = null;
  let emitThrottleTimer = 0;
  let lastEmitTs = 0;
  let turnStartTimer = 0;

  function emitVoiceFinished(reason, epoch = utteranceEpoch) {
    if (!epoch || epoch === finishedEmittedEpoch) return;
    if (!activeTurnMeta || activeTurnMeta.epoch !== epoch) return;
    finishedEmittedEpoch = epoch;
    const meta = activeTurnMeta;
    activeTurnMeta = null;
    window.dispatchEvent(new CustomEvent('sq:voicefinished', {
      detail: {
        epoch,
        questionIndex: meta.qIndex,
        isReveal: meta.isReveal,
        reason: reason || 'completed',
      },
    }));
  }

  function clearTurnStartTimer() {
    if (turnStartTimer) {
      clearTimeout(turnStartTimer);
      turnStartTimer = 0;
    }
  }

  function isWsOpen(socket) {
    return Boolean(socket && typeof WebSocket !== 'undefined' && socket.readyState === WebSocket.OPEN);
  }

  function clearReconnectTimer() {
    if (reconnectTimer) {
      clearTimeout(reconnectTimer);
      reconnectTimer = 0;
    }
  }

  function nextReconnectDelayMs(attempt) {
    const base = Math.min(WS_RECONNECT_MAX_MS, WS_RECONNECT_BASE_MS * Math.pow(2, attempt));
    if (SQ && typeof SQ.reconnectDelayWithJitter === 'function') {
      return SQ.reconnectDelayWithJitter(base, WS_RECONNECT_MAX_MS).waitMs;
    }
    return base;
  }

  function scheduleReconnect() {
    if (manualDisconnect || !enabled || !status.gemini_live_enabled || !roomCode || !hostToken) {
      return;
    }
    if (typeof WebSocket !== 'function' || reconnectTimer) {
      return;
    }
    if (reconnectAttempts >= WS_RECONNECT_MAX_ATTEMPTS) {
      liveState = 'error';
      lastError = 'Voice connection lost';
      emitState();
      return;
    }
    const waitMs = nextReconnectDelayMs(reconnectAttempts);
    reconnectAttempts++;
    liveState = 'reconnecting';
    lastError = 'Voice reconnecting';
    emitState();
    reconnectTimer = setTimeout(() => {
      reconnectTimer = 0;
      if (manualDisconnect || !enabled || !roomCode || !hostToken) return;
      ensureWS().catch(() => {
        if (!manualDisconnect && enabled && status.gemini_live_enabled && roomCode && hostToken) {
          scheduleReconnect();
        }
      });
    }, waitMs);
  }

  function armTurnStartTimer() {
    clearTurnStartTimer();
    const armedEpoch = utteranceEpoch;
    turnStartTimer = setTimeout(() => {
      turnStartTimer = 0;
      if ((liveState === 'connecting' || liveState === 'reconnecting' || liveState === 'resuming') && activeSources.size === 0) {
        liveState = 'idle';
        emitState();
        emitVoiceFinished('error', armedEpoch);
      }
    }, 12000);
  }

  function emitStateThrottled() {
    const now = Date.now();
    if (now - lastEmitTs >= 120) {
      lastEmitTs = now;
      emitState();
      return;
    }
    if (!emitThrottleTimer) {
      emitThrottleTimer = setTimeout(() => {
        emitThrottleTimer = 0;
        lastEmitTs = Date.now();
        emitState();
      }, 120);
    }
  }

  function emitState() {
    lastEmitTs = Date.now();
    window.dispatchEvent(new CustomEvent('sq:voicestate', {
      detail: {
        enabled,
        autoRead,
        readOptions,
        voiceName,
        geminiLive: Boolean(status.gemini_live_enabled),
        model: status.model,
        availableVoices: status.available_voices || [],
        state: liveState,
        transcript,
        error: lastError,
      },
    }));
  }

  function createMasterGain(ctx) {
    const gain = ctx.createGain();
    const now = ctx.currentTime;
    gain.gain.setValueAtTime(0.0001, now);
    gain.gain.linearRampToValueAtTime(1.0, now + 0.004);
    gain.connect(ctx.destination);
    return gain;
  }

  function ensureAudioCtx() {
    const AudioCtx = window.AudioContext || window.webkitAudioContext;
    if (typeof AudioCtx !== 'function') return null;
    if (audioCtx && audioCtx.state === 'closed') {
      audioCtx = null;
      masterGain = null;
    }
    if (!audioCtx) {
      try {
        audioCtx = new AudioCtx({ sampleRate: status.sample_rate || 24000 });
      } catch (_) {
        try {
          audioCtx = new AudioCtx();
        } catch (_) {
          audioCtx = null;
          masterGain = null;
          return null;
        }
      }
      try {
        masterGain = createMasterGain(audioCtx);
      } catch (_) {
        masterGain = null;
        return null;
      }
    }
    if (audioCtx.state === 'suspended' || audioCtx.state === 'interrupted') {
      try {
        const res = audioCtx.resume && audioCtx.resume();
        if (res && typeof res.catch === 'function') res.catch(() => {});
      } catch (_) {}
      // Unlock iOS Safari Web Audio on gesture with an inaudible 1-sample buffer.
      try {
        const silent = audioCtx.createBuffer(1, 1, audioCtx.sampleRate || 24000);
        const src = audioCtx.createBufferSource();
        src.buffer = silent;
        src.connect(audioCtx.destination);
        src.start(0);
      } catch (_) {}
    }
    return audioCtx;
  }

  function handleUserGestureUnlock() {
    if (!roomCode || !hostToken) return;
    if (audioCtx && audioCtx.state === 'running') return;
    if (enabled) {
      ensureAudioCtx();
    }
  }

  function clearPendingFlush() {
    if (flushTimer) {
      clearTimeout(flushTimer);
      flushTimer = 0;
    }
    const oldSources = pendingFlushSources;
    pendingFlushSources = [];
    const oldGain = pendingFlushGain;
    pendingFlushGain = null;
    for (const src of oldSources) {
      try { src.onended = null; } catch (_) {}
      try { src.stop(); } catch (_) {}
      try { src.disconnect(); } catch (_) {}
    }
    if (oldGain) {
      try { oldGain.disconnect(); } catch (_) {}
    }
  }

  function flushAudioQueue(immediate = false) {
    clearPendingFlush();
    pcmCarryByte = null;
    const oldSources = Array.from(activeSources);
    activeSources.clear();

    if (audioCtx && audioCtx.state === 'closed') {
      audioCtx = null;
      masterGain = null;
      nextPlayTime = 0;
      for (const src of oldSources) {
        try { src.onended = null; } catch (_) {}
        try { src.stop(); } catch (_) {}
        try { src.disconnect(); } catch (_) {}
      }
      return;
    }

    if (!immediate && audioCtx && masterGain && oldSources.length > 0) {
      const oldGain = masterGain;
      const now = audioCtx.currentTime;
      try {
        oldGain.gain.cancelScheduledValues(now);
        oldGain.gain.setValueAtTime(Math.max(0.0001, oldGain.gain.value), now);
        oldGain.gain.linearRampToValueAtTime(0.0001, now + 0.015);
      } catch (_) {}
      try {
        masterGain = createMasterGain(audioCtx);
      } catch (_) {
        masterGain = null;
      }
      nextPlayTime = now + 0.02;
      pendingFlushSources = oldSources;
      pendingFlushGain = oldGain;
      flushTimer = setTimeout(clearPendingFlush, 25);
      return;
    }

    for (const src of oldSources) {
      try { src.onended = null; } catch (_) {}
      try { src.stop(); } catch (_) {}
      try { src.disconnect(); } catch (_) {}
    }
    if (audioCtx && audioCtx.state !== 'closed') {
      if (!masterGain) {
        try { masterGain = createMasterGain(audioCtx); } catch (_) { masterGain = null; }
      }
      nextPlayTime = audioCtx.currentTime;
    } else {
      nextPlayTime = 0;
    }
  }

  function schedulePCM(arrayBuffer) {
    const ctx = ensureAudioCtx();
    if (!ctx) return;
    if (ctx.state !== 'running' && (activeSources.size >= 12 || nextPlayTime - ctx.currentTime > 15)) {
      return;
    }
    if (!masterGain) masterGain = createMasterGain(ctx);

    let bytes = new Uint8Array(arrayBuffer);
    if (pcmCarryByte !== null) {
      const merged = new Uint8Array(bytes.length + 1);
      merged[0] = pcmCarryByte;
      merged.set(bytes, 1);
      bytes = merged;
      pcmCarryByte = null;
    }
    if (bytes.length % 2 === 1) {
      pcmCarryByte = bytes[bytes.length - 1];
      bytes = bytes.subarray(0, bytes.length - 1);
    }
    if (bytes.length <= 0) return;

    try {
      const sampleCount = bytes.length / 2;
      const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
      const rate = status.sample_rate || 24000;
      const audioBuf = ctx.createBuffer(1, sampleCount, rate);
      const channel = audioBuf.getChannelData(0);
      for (let i = 0; i < sampleCount; i++) {
        channel[i] = view.getInt16(i * 2, true) / 32768.0;
      }

      const src = ctx.createBufferSource();
      src.buffer = audioBuf;
      src.connect(masterGain);

      const now = ctx.currentTime;
      const leadIn = nextPlayTime <= now ? 0.04 : 0;
      const startAt = Math.max(nextPlayTime, now + leadIn);
      const prevNextPlayTime = nextPlayTime;
      nextPlayTime = startAt + audioBuf.duration;
      activeSources.add(src);
      const srcEpoch = utteranceEpoch;
      src.onended = () => {
        activeSources.delete(src);
        if (srcEpoch !== utteranceEpoch) return;
        if (activeSources.size === 0 && turnDone && liveState === 'speaking') {
          liveState = 'idle';
          emitState();
          emitVoiceFinished('completed', srcEpoch);
        }
      };
      try {
        src.start(startAt);
      } catch (err) {
        activeSources.delete(src);
        nextPlayTime = prevNextPlayTime;
        throw err;
      }
    } catch (_) {
      return;
    }
  }

  function clearPingTimer() {
    if (pingTimer) {
      clearInterval(pingTimer);
      pingTimer = 0;
    }
  }

  function startPingTimer(socket) {
    clearPingTimer();
    pingTimer = setInterval(() => {
      if (ws === socket && isWsOpen(socket)) {
        try {
          socket.send(JSON.stringify({ type: 'PING' }));
        } catch (_) {}
      } else {
        clearPingTimer();
      }
    }, WS_PING_INTERVAL_MS);
  }

  function voiceWsUrl() {
    const u = new URL(SQ.wsUrl(roomCode, wsUseTokenFallback ? hostToken : '', 'host'));
    u.pathname = u.pathname.replace(/\/ws$/, '/ws/voice');
    return u.toString();
  }

  function triggerFallbackIfEligible(reason) {
    const fb = activeTurnFallback;
    if (!fb || fb.epoch !== utteranceEpoch || !enabled || receivedAudioForTurn) {
      return false;
    }
    activeTurnFallback = null;
    acceptingAudio = false;
    activeAudioEpoch = 0;
    turnDone = true;
    flushAudioQueue();
    lastError = reason || 'Gemini Live fallback';
    const text = buildLocalScript(fb.question, fb.qIndex, fb.total, fb.lang, fb.isReveal, fb.readOptions);
    speakBrowserTTS(text, fb.lang, fb.epoch);
    return true;
  }

  function ensureWS() {
    if (!status.gemini_live_enabled || !roomCode || !hostToken || typeof WebSocket !== 'function') {
      return Promise.reject(new Error('Gemini Live unavailable'));
    }
    if (ws && isWsOpen(ws)) {
      return Promise.resolve(ws);
    }
    if (connectPromise) return connectPromise;

    manualDisconnect = false;
    clearReconnectTimer();
    liveState = reconnectAttempts > 0 ? 'reconnecting' : 'connecting';
    lastError = '';
    emitState();

    connectPromise = new Promise((resolve, reject) => {
      let settled = false;
      let didOpen = false;
      let socket;
      try {
        socket = new WebSocket(voiceWsUrl());
      } catch (err) {
        connectPromise = null;
        liveState = 'error';
        lastError = (err && err.message) || 'Voice connection failed';
        emitState();
        reject(err);
        return;
      }
      socket.binaryType = 'arraybuffer';
      ws = socket;

      const timeoutId = setTimeout(() => {
        if (settled) return;
        settled = true;
        connectPromise = null;
        if (ws === socket) ws = null;
        try { socket.close(); } catch (_) {}
        reject(new Error('Voice WebSocket timeout'));
      }, WS_CONNECT_TIMEOUT_MS);

      const onOpen = () => {
        if (settled) return;
        settled = true;
        didOpen = true;
        reconnectAttempts = 0;
        clearTimeout(timeoutId);
        clearReconnectTimer();
        connectPromise = null;
        startPingTimer(socket);
        if (liveState === 'connecting' || liveState === 'reconnecting' || liveState === 'resuming') {
          liveState = 'idle';
          emitState();
        }
        resolve(socket);
      };

      const onError = () => {
        if (!settled) {
          settled = true;
          clearTimeout(timeoutId);
          connectPromise = null;
          if (ws === socket) ws = null;
          liveState = 'error';
          lastError = 'Voice connection failed';
          emitState();
          reject(new Error('Voice WebSocket failed'));
        }
      };

      socket.addEventListener('open', onOpen, { once: true });
      socket.addEventListener('error', onError, { once: true });

      socket.addEventListener('message', (ev) => {
        if (ws !== socket) return;
        if (ev.data instanceof ArrayBuffer) {
          if (!enabled || !acceptingAudio || !activeAudioEpoch || activeAudioEpoch !== utteranceEpoch) return;
          receivedAudioForTurn = true;
          clearTurnStartTimer();
          liveState = 'speaking';
          schedulePCM(ev.data);
          emitStateThrottled();
          return;
        }
        let msg;
        try {
          msg = JSON.parse(ev.data);
        } catch (_) {
          return;
        }
        if (!msg || typeof msg !== 'object') return;
        switch (msg.type) {
          case 'PONG':
            break;
          case 'STATUS':
            if (msg.state === 'connecting' || msg.state === 'reconnecting' || msg.state === 'resuming') {
              if (acceptingAudio || activeTurnFallback) {
                liveState = msg.state;
                armTurnStartTimer();
                emitState();
              }
            } else if (msg.state === 'idle' && activeSources.size === 0 && !activeTurnFallback && liveState !== 'error') {
              clearTurnStartTimer();
              liveState = 'idle';
              emitState();
            }
            break;
          case 'SPEAKING_START':
            if (msg.request_id != null && msg.request_id !== utteranceEpoch) {
              return;
            }
            clearTurnStartTimer();
            flushAudioQueue();
            acceptingAudio = true;
            activeAudioEpoch = utteranceEpoch;
            receivedAudioForTurn = false;
            turnDone = false;
            liveState = 'speaking';
            transcript = '';
            lastError = '';
            emitState();
            break;
          case 'TRANSCRIPT':
            if (!acceptingAudio || !activeAudioEpoch || activeAudioEpoch !== utteranceEpoch) return;
            if (msg.request_id != null && msg.request_id !== utteranceEpoch) return;
            if (typeof msg.text === 'string' && msg.text) {
              transcript = transcript ? `${transcript} ${msg.text}`.replace(/\s+/g, ' ').trim() : msg.text.trim();
              emitState();
            }
            break;
          case 'INTERRUPTED':
            if (!acceptingAudio || !activeAudioEpoch || activeAudioEpoch !== utteranceEpoch) return;
            if (msg.request_id != null && msg.request_id !== utteranceEpoch) return;
            clearTurnStartTimer();
            acceptingAudio = false;
            activeAudioEpoch = 0;
            activeTurnFallback = null;
            turnDone = true;
            flushAudioQueue();
            liveState = 'idle';
            emitState();
            break;
          case 'TURN_COMPLETE':
            if (!acceptingAudio || !activeAudioEpoch || activeAudioEpoch !== utteranceEpoch) return;
            if (msg.request_id != null && msg.request_id !== utteranceEpoch) return;
            clearTurnStartTimer();
            acceptingAudio = false;
            activeAudioEpoch = 0;
            activeTurnFallback = null;
            turnDone = true;
            if (activeSources.size === 0) {
              liveState = 'idle';
              emitState();
              emitVoiceFinished('completed', utteranceEpoch);
            }
            break;
          case 'ERROR': {
            clearTurnStartTimer();
            const errText = typeof msg.error === 'string' && msg.error ? msg.error : 'Voice error';
            if (triggerFallbackIfEligible(errText)) {
              return;
            }
            acceptingAudio = false;
            activeAudioEpoch = 0;
            activeTurnFallback = null;
            turnDone = true;
            flushAudioQueue();
            liveState = 'error';
            lastError = errText;
            emitState();
            emitVoiceFinished('error', utteranceEpoch);
            break;
          }
        }
      });

      socket.addEventListener('close', () => {
        clearTimeout(timeoutId);
        clearTurnStartTimer();
        if (ws === socket) {
          ws = null;
          connectPromise = null;
          clearPingTimer();
          if (!settled) {
            settled = true;
            if (!didOpen && !wsUseTokenFallback && hostToken) {
              wsUseTokenFallback = true;
            }
            reject(new Error('Voice WebSocket closed'));
            return;
          }
          if (triggerFallbackIfEligible('Voice connection closed')) {
            return;
          }
          const wasActive = acceptingAudio || liveState === 'speaking';
          const closingEpoch = utteranceEpoch;
          acceptingAudio = false;
          activeAudioEpoch = 0;
          activeTurnFallback = null;
          turnDone = true;
          if (wasActive) {
            flushAudioQueue(true);
            emitVoiceFinished('error', closingEpoch);
          }
          if (!manualDisconnect && enabled && status.gemini_live_enabled && roomCode && hostToken) {
            scheduleReconnect();
          } else if (liveState === 'connecting' || liveState === 'reconnecting' || liveState === 'resuming' || wasActive) {
            liveState = 'idle';
            emitState();
          }
        }
      });
    });

    return connectPromise;
  }

  function buildLocalScript(question, qIndex, total, lang, isReveal, includeOptions = readOptions) {
    const isFR = lang === 'fr';
    const letters = ['A', 'B', 'C', 'D'];
    if (isReveal) {
      if (question.type === 'text' || question.type === 'number' || question.correct_index == null) {
        const ans = question.correct_answer || '';
        return isFR ? `La bonne réponse est : ${ans}.` : `The correct answer is: ${ans}.`;
      }
      const idx = question.correct_index;
      const opt = (question.options || [])[idx] || '';
      const letter = letters[idx] || String(idx + 1);
      return isFR
        ? `Bonne réponse : option ${letter}, ${opt}.`
        : `Correct answer: option ${letter}, ${opt}.`;
    }

    const header = question.practice
      ? (isFR ? `Question d'essai, hors points. ${question.prompt}` : `Practice warm-up question, unscored. ${question.prompt}`)
      : (isFR ? `Question ${qIndex + 1} sur ${total}. ${question.prompt}` : `Question ${qIndex + 1} of ${total}. ${question.prompt}`);

    if (question.type === 'text' || question.type === 'number') {
      const hint = isFR ? 'Question ouverte, écrivez votre réponse.' : 'Open question, type your answer.';
      return `${header}. ${hint}`;
    }

    if (!includeOptions) {
      return header;
    }

    const opts = (question.options || []).map((opt, idx) => {
      const letter = letters[idx] || String(idx + 1);
      return isFR ? `Option ${letter} : ${opt}.` : `Option ${letter}: ${opt}.`;
    });
    return opts.length ? `${header}. ${opts.join(' ')}` : header;
  }

  function speakBrowserTTS(text, lang, epoch) {
    const synth = window.speechSynthesis;
    if (!synth || typeof synth.speak !== 'function' || typeof SpeechSynthesisUtterance !== 'function') {
      liveState = 'idle';
      lastError = lastError || 'Speech synthesis unavailable';
      emitState();
      emitVoiceFinished('error', epoch);
      return;
    }
    try {
      if (typeof synth.cancel === 'function') synth.cancel();
      const utt = new SpeechSynthesisUtterance(text);
      utt.lang = lang === 'fr' ? 'fr-FR' : 'en-US';
      utt.rate = 1.03;
      const rawVoices = typeof synth.getVoices === 'function' ? synth.getVoices() : [];
      const voices = Array.isArray(rawVoices) ? rawVoices : [];
      const preferred = lang === 'fr' ? ['fr-fr', 'fr-be', 'fr-ca', 'fr'] : ['en-us', 'en-gb', 'en'];
      let match = null;
      for (const code of preferred) {
        match = voices.find((v) => v && (v.lang || '').toLowerCase().replace('_', '-').startsWith(code));
        if (match) break;
      }
      if (match) utt.voice = match;

      transcript = text;
      liveState = 'speaking';
      lastError = '';
      emitState();

      utt.onend = () => {
        if (epoch !== utteranceEpoch) return;
        liveState = 'idle';
        emitState();
        emitVoiceFinished('completed', epoch);
      };
      utt.onerror = () => {
        if (epoch !== utteranceEpoch) return;
        liveState = 'idle';
        emitState();
        emitVoiceFinished('error', epoch);
      };
      window.speechSynthesis.speak(utt);
    } catch (_) {
      liveState = 'idle';
      emitState();
      emitVoiceFinished('error', epoch);
    }
  }

  async function init() {
    if (initPromise) return initPromise;
    initPromise = (async () => {
      try {
        const resp = await fetch(SQ.apiUrl('api/voice/status'));
        if (resp.ok) {
          const data = await resp.json();
          if (data && typeof data === 'object') {
            status = { ...status, ...data };
          }
          const list = status.available_voices || [];
          if (!list.includes(voiceName)) {
            voiceName = status.default_voice || 'Puck';
          }
        }
      } catch (_) {}
      emitState();
      return status;
    })();
    return initPromise;
  }

  function setRoom(code, token) {
    if (roomCode !== code || hostToken !== token) {
      disconnect();
      manualDisconnect = false;
      reconnectAttempts = 0;
      wsUseTokenFallback = false;
      roomCode = code || '';
      hostToken = token || '';
    }
  }

  function isEnabled() {
    return enabled;
  }

  function setEnabled(val) {
    enabled = Boolean(val);
    try { localStorage.setItem(STORAGE_ENABLED, enabled ? 'on' : 'off'); } catch (_) {}
    if (!enabled) {
      stop();
    } else {
      ensureAudioCtx();
      emitState();
    }
  }

  function isAutoRead() {
    return autoRead;
  }

  function setAutoRead(val) {
    autoRead = Boolean(val);
    try { localStorage.setItem(STORAGE_AUTO, autoRead ? 'on' : 'off'); } catch (_) {}
    emitState();
  }

  function isReadOptions() {
    return readOptions;
  }

  function setReadOptions(val) {
    readOptions = Boolean(val);
    try { localStorage.setItem(STORAGE_READ_OPTIONS, readOptions ? 'on' : 'off'); } catch (_) {}
    emitState();
  }

  function getVoice() {
    return voiceName;
  }

  function setVoice(name) {
    if (!name) return;
    voiceName = name;
    try { localStorage.setItem(STORAGE_VOICE, voiceName); } catch (_) {}
    emitState();
  }

  function getState() {
    return {
      enabled,
      autoRead,
      readOptions,
      voiceName,
      geminiLive: Boolean(status.gemini_live_enabled),
      model: status.model,
      availableVoices: status.available_voices || [],
      state: liveState,
      transcript,
      error: lastError,
    };
  }

  async function speakCommand(cmdType, question, qIndex, total, lang, isReveal, includeOptions = readOptions) {
    if (!enabled || !question) return;
    await init();
    if (!enabled) return;

    const epoch = ++utteranceEpoch;
    acceptingAudio = false;
    activeAudioEpoch = 0;
    receivedAudioForTurn = false;
    turnDone = false;
    activeTurnMeta = { epoch, qIndex, isReveal: Boolean(isReveal) };
    activeTurnFallback = { epoch, question, qIndex, total, lang, isReveal, readOptions: Boolean(includeOptions) };
    ensureAudioCtx();
    flushAudioQueue();
    if (window.speechSynthesis && typeof window.speechSynthesis.cancel === 'function') {
      try { window.speechSynthesis.cancel(); } catch (_) {}
    }
    transcript = '';
    lastError = '';

    if (status.gemini_live_enabled && roomCode && hostToken) {
      try {
        const socket = await ensureWS();
        if (epoch !== utteranceEpoch || !enabled) return;
        liveState = 'connecting';
        emitState();
        socket.send(JSON.stringify({
          type: cmdType,
          question_index: qIndex,
          lang: lang === 'fr' ? 'fr' : 'en',
          voice: voiceName,
          request_id: epoch,
          read_options: Boolean(includeOptions),
        }));
        return;
      } catch (err) {
        if (epoch !== utteranceEpoch || !enabled) return;
        lastError = (err && err.message) || 'Gemini Live fallback';
      }
    }

    if (epoch !== utteranceEpoch || !enabled) return;
    activeTurnFallback = null;
    const text = buildLocalScript(question, qIndex, total, lang, isReveal, includeOptions);
    speakBrowserTTS(text, lang, epoch);
  }

  function speakQuestion(question, qIndex, total, lang, includeOptions = readOptions) {
    return speakCommand('SPEAK_QUESTION', question, qIndex, total, lang, false, includeOptions);
  }

  function speakReveal(question, qIndex, total, lang) {
    return speakCommand('SPEAK_REVEAL', question, qIndex, total, lang, true, true);
  }

  function stop() {
    utteranceEpoch++;
    clearTurnStartTimer();
    acceptingAudio = false;
    activeAudioEpoch = 0;
    receivedAudioForTurn = false;
    activeTurnFallback = null;
    activeTurnMeta = null;
    turnDone = true;
    flushAudioQueue();
    if (window.speechSynthesis && typeof window.speechSynthesis.cancel === 'function') {
      try { window.speechSynthesis.cancel(); } catch (_) {}
    }
    if (isWsOpen(ws)) {
      try { ws.send(JSON.stringify({ type: 'STOP' })); } catch (_) {}
    }
    liveState = 'idle';
    emitState();
  }

  function disconnect() {
    manualDisconnect = true;
    clearReconnectTimer();
    reconnectAttempts = 0;
    if (emitThrottleTimer) {
      clearTimeout(emitThrottleTimer);
      emitThrottleTimer = 0;
    }
    stop();
    clearPingTimer();
    if (ws) {
      const old = ws;
      ws = null;
      connectPromise = null;
      try { old.close(); } catch (_) {}
    }
    clearPendingFlush();
  }

  window.addEventListener('pointerdown', handleUserGestureUnlock, { passive: true });
  window.addEventListener('touchend', handleUserGestureUnlock, { passive: true });
  window.addEventListener('click', handleUserGestureUnlock, { passive: true });
  window.addEventListener('keydown', handleUserGestureUnlock, { passive: true });

  window.SheetQuizVoice = {
    init,
    setRoom,
    isEnabled,
    setEnabled,
    isAutoRead,
    setAutoRead,
    isReadOptions,
    setReadOptions,
    getVoice,
    setVoice,
    getState,
    speakQuestion,
    speakReveal,
    stop,
    disconnect,
  };
})();
