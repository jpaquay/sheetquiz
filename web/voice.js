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
  const WS_TURN_START_TIMEOUT_MS = 12000;
  const DEFAULT_SAMPLE_RATE = 24000;
  const MIN_SAMPLE_RATE = 8000;
  const MAX_SAMPLE_RATE = 96000;
  const MAX_PCM_CHUNK_BYTES = 1024 * 1024;
  const MAX_WS_TEXT_BYTES = 64 * 1024;
  const MAX_ACTIVE_SOURCES_RUNNING = 64;
  const MAX_QUEUED_AUDIO_SEC = 60;
  const MAX_TRANSCRIPT_CHARS = 2000;
  const MAX_ERROR_CHARS = 300;
  const MAX_VOICE_NAME_CHARS = 64;
  const MAX_MODEL_NAME_CHARS = 80;
  const MAX_AVAILABLE_VOICES = 64;
  const MAX_SCRIPT_OPTIONS = 20;
  const CONTROL_CHARS_RE = /[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f\u202a-\u202e\u2066-\u2069]/g;
  const DEFAULT_VOICES = ['Puck', 'Aoede', 'Sulafat', 'Kore', 'Fenrir', 'Charon', 'Zephyr', 'Leda'];

  function sanitizeText(raw, maxLen = MAX_TRANSCRIPT_CHARS) {
    if (typeof raw !== 'string') return '';
    const cleaned = raw.replace(CONTROL_CHARS_RE, '').replace(/\s+/g, ' ').trim();
    if (cleaned.length <= maxLen) return cleaned;
    return cleaned.slice(0, maxLen).trim();
  }

  function sanitizeVoiceName(raw) {
    return sanitizeText(raw, MAX_VOICE_NAME_CHARS);
  }

  function normalizeSampleRate(raw) {
    const n = Number(raw);
    if (!Number.isFinite(n) || n < MIN_SAMPLE_RATE || n > MAX_SAMPLE_RATE) {
      return DEFAULT_SAMPLE_RATE;
    }
    return Math.round(n);
  }

  function applyStatusData(data) {
    if (!data || typeof data !== 'object' || Array.isArray(data)) return;
    if ('gemini_live_enabled' in data) {
      status.gemini_live_enabled = Boolean(data.gemini_live_enabled);
    }
    const model = sanitizeText(data.model, MAX_MODEL_NAME_CHARS);
    if (model) status.model = model;
    const defaultVoice = sanitizeVoiceName(data.default_voice);
    if (defaultVoice) status.default_voice = defaultVoice;
    if (Array.isArray(data.available_voices)) {
      const seen = new Set();
      const cleaned = [];
      for (const item of data.available_voices) {
        if (cleaned.length >= MAX_AVAILABLE_VOICES) break;
        const name = sanitizeVoiceName(item);
        if (name && !seen.has(name)) {
          seen.add(name);
          cleaned.push(name);
        }
      }
      if (cleaned.length > 0) status.available_voices = cleaned;
    }
    if ('sample_rate' in data) {
      status.sample_rate = normalizeSampleRate(data.sample_rate);
    }
  }

  let status = {
    gemini_live_enabled: false,
    model: 'gemini-4-live',
    default_voice: 'Puck',
    available_voices: DEFAULT_VOICES.slice(),
    sample_rate: DEFAULT_SAMPLE_RATE,
  };

  let enabled = true;
  let autoRead = true;
  let readOptions = true;
  let voiceName = 'Puck';
  try {
    const se = localStorage.getItem(STORAGE_ENABLED);
    if (typeof se === 'string' && se.trim().toLowerCase() === 'off') enabled = false;
    const sa = localStorage.getItem(STORAGE_AUTO);
    if (typeof sa === 'string' && sa.trim().toLowerCase() === 'off') autoRead = false;
    const sro = localStorage.getItem(STORAGE_READ_OPTIONS);
    if (typeof sro === 'string' && sro.trim().toLowerCase() === 'off') readOptions = false;
    const sv = sanitizeVoiceName(localStorage.getItem(STORAGE_VOICE));
    if (sv) voiceName = sv;
  } catch (_) {}

  let roomCode = '';
  let hostToken = '';
  let ws = null;
  let wsUseTokenFallback = false;
  let connectPromise = null;
  let connectTimeoutId = 0;
  let detachWsListeners = null;
  let pingTimer = 0;
  let reconnectTimer = 0;
  let reconnectAttempts = 0;
  let manualDisconnect = false;

  let audioCtx = null;
  let masterGain = null;
  let silentUnlockCtx = null;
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

  function dispatchSafeEvent(type, detail) {
    if (typeof CustomEvent !== 'function' || typeof window.dispatchEvent !== 'function') return;
    try {
      window.dispatchEvent(new CustomEvent(type, { detail }));
    } catch (_) {}
  }

  function emitVoiceFinished(reason, epoch = utteranceEpoch) {
    if (!epoch || epoch === finishedEmittedEpoch) return;
    if (!activeTurnMeta || activeTurnMeta.epoch !== epoch) return;
    finishedEmittedEpoch = epoch;
    const meta = activeTurnMeta;
    activeTurnMeta = null;
    dispatchSafeEvent('sq:voicefinished', {
      epoch,
      questionIndex: meta.qIndex,
      isReveal: meta.isReveal,
      reason: reason === 'error' ? 'error' : 'completed',
    });
  }

  function clearConnectTimeout() {
    if (connectTimeoutId) {
      clearTimeout(connectTimeoutId);
      connectTimeoutId = 0;
    }
  }

  function cleanupWsListeners() {
    const fn = detachWsListeners;
    detachWsListeners = null;
    if (fn) {
      try { fn(); } catch (_) {}
    }
  }

  function clearEmitThrottleTimer() {
    if (emitThrottleTimer) {
      clearTimeout(emitThrottleTimer);
      emitThrottleTimer = 0;
    }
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
    const safeAttempt = Number.isFinite(attempt) && attempt >= 0 ? Math.floor(attempt) : 0;
    const base = Math.min(WS_RECONNECT_MAX_MS, WS_RECONNECT_BASE_MS * Math.pow(2, safeAttempt));
    if (SQ && typeof SQ.reconnectDelayWithJitter === 'function') {
      try {
        const res = SQ.reconnectDelayWithJitter(base, WS_RECONNECT_MAX_MS);
        const w = res && Number(res.waitMs);
        if (Number.isFinite(w) && w >= 0) {
          return Math.min(WS_RECONNECT_MAX_MS, w);
        }
      } catch (_) {}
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
      if (manualDisconnect || !enabled || !status.gemini_live_enabled || !roomCode || !hostToken) return;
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
      if (armedEpoch !== utteranceEpoch) return;
      if ((liveState === 'connecting' || liveState === 'reconnecting' || liveState === 'resuming') && activeSources.size === 0) {
        acceptingAudio = false;
        activeAudioEpoch = 0;
        activeTurnFallback = null;
        turnDone = true;
        liveState = 'idle';
        emitState();
        emitVoiceFinished('error', armedEpoch);
      }
    }, WS_TURN_START_TIMEOUT_MS);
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
    clearEmitThrottleTimer();
    lastEmitTs = Date.now();
    dispatchSafeEvent('sq:voicestate', {
      enabled,
      autoRead,
      readOptions,
      voiceName,
      geminiLive: Boolean(status.gemini_live_enabled),
      model: status.model,
      availableVoices: (status.available_voices || []).slice(),
      state: liveState,
      transcript,
      error: lastError,
    });
  }

  function safeCurrentTime(ctx) {
    return ctx && Number.isFinite(ctx.currentTime) ? ctx.currentTime : 0;
  }

  function createMasterGain(ctx) {
    const gain = ctx.createGain();
    const now = safeCurrentTime(ctx);
    gain.gain.setValueAtTime(0.0001, now);
    gain.gain.linearRampToValueAtTime(1.0, now + 0.004);
    gain.connect(ctx.destination);
    return gain;
  }

  function closeAudioContext() {
    const oldGain = masterGain;
    masterGain = null;
    if (oldGain) {
      try { oldGain.disconnect(); } catch (_) {}
    }
    const oldCtx = audioCtx;
    audioCtx = null;
    silentUnlockCtx = null;
    nextPlayTime = 0;
    pcmCarryByte = null;
    if (oldCtx && oldCtx.state !== 'closed' && typeof oldCtx.close === 'function') {
      try {
        const res = oldCtx.close();
        if (res && typeof res.catch === 'function') res.catch(() => {});
      } catch (_) {}
    }
  }

  function ensureAudioCtx() {
    const AudioCtx = window.AudioContext || window.webkitAudioContext;
    if (typeof AudioCtx !== 'function') return null;
    if (audioCtx && audioCtx.state === 'closed') {
      closeAudioContext();
    }
    if (!audioCtx) {
      const rate = normalizeSampleRate(status.sample_rate);
      try {
        audioCtx = new AudioCtx({ sampleRate: rate });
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
        closeAudioContext();
        return null;
      }
    }
    if (audioCtx.state === 'running') {
      silentUnlockCtx = null;
    } else if (audioCtx.state === 'suspended' || audioCtx.state === 'interrupted') {
      try {
        const res = audioCtx.resume && audioCtx.resume();
        if (res && typeof res.catch === 'function') res.catch(() => {});
      } catch (_) {}
      // Unlock iOS Safari Web Audio on gesture with an inaudible 1-sample buffer (at most once per suspended context).
      if (silentUnlockCtx !== audioCtx) {
        silentUnlockCtx = audioCtx;
        let unlockSrc = null;
        try {
          const silent = audioCtx.createBuffer(1, 1, normalizeSampleRate(audioCtx.sampleRate || status.sample_rate));
          unlockSrc = audioCtx.createBufferSource();
          const activeUnlockSrc = unlockSrc;
          activeUnlockSrc.buffer = silent;
          activeUnlockSrc.connect(audioCtx.destination);
          activeUnlockSrc.onended = () => {
            activeUnlockSrc.onended = null;
            try { activeUnlockSrc.disconnect(); } catch (_) {}
          };
          activeUnlockSrc.start(0);
        } catch (_) {
          if (unlockSrc) {
            try { unlockSrc.onended = null; } catch (_) {}
            try { unlockSrc.disconnect(); } catch (_) {}
          }
        }
      }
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

  function teardownSource(src) {
    if (!src) return;
    try { src.onended = null; } catch (_) {}
    try { src.stop(); } catch (_) {}
    try { src.disconnect(); } catch (_) {}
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
      teardownSource(src);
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
      closeAudioContext();
      for (const src of oldSources) {
        teardownSource(src);
      }
      return;
    }

    if (!immediate && audioCtx && audioCtx.state === 'running' && masterGain && oldSources.length > 0) {
      const oldGain = masterGain;
      const now = safeCurrentTime(audioCtx);
      const curGain = Number.isFinite(oldGain.gain.value) ? oldGain.gain.value : 1.0;
      try {
        oldGain.gain.cancelScheduledValues(now);
        oldGain.gain.setValueAtTime(Math.max(0.0001, curGain), now);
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
      teardownSource(src);
    }
    if (audioCtx && audioCtx.state !== 'closed') {
      if (!masterGain) {
        try { masterGain = createMasterGain(audioCtx); } catch (_) { masterGain = null; }
      }
      nextPlayTime = safeCurrentTime(audioCtx);
    } else {
      nextPlayTime = 0;
    }
  }

  const PCM_DROP_RESET = Symbol('pcm_drop_reset');
  const PCM_SKIP = Symbol('pcm_skip');

  function extractPcmBytes(data) {
    if (!data) return null;
    if (data instanceof ArrayBuffer || Object.prototype.toString.call(data) === '[object ArrayBuffer]') {
      if (data.byteLength <= 0) return PCM_SKIP;
      if (data.byteLength > MAX_PCM_CHUNK_BYTES) return PCM_DROP_RESET;
      return new Uint8Array(data);
    }
    if (ArrayBuffer.isView(data) && data.buffer) {
      if (data.byteLength <= 0) return PCM_SKIP;
      if (data.byteLength > MAX_PCM_CHUNK_BYTES) return PCM_DROP_RESET;
      return new Uint8Array(data.buffer, data.byteOffset, data.byteLength);
    }
    return null;
  }

  function schedulePCM(pcmInput) {
    const ctx = ensureAudioCtx();
    if (!ctx) return;
    const now = safeCurrentTime(ctx);
    if (ctx.state !== 'running' && (activeSources.size >= 12 || nextPlayTime - now > 15)) {
      return;
    }
    if (activeSources.size >= MAX_ACTIVE_SOURCES_RUNNING || nextPlayTime - now > MAX_QUEUED_AUDIO_SEC) {
      return;
    }
    if (!masterGain) {
      try { masterGain = createMasterGain(ctx); } catch (_) { masterGain = null; return; }
    }

    let bytes = pcmInput instanceof Uint8Array ? pcmInput : extractPcmBytes(pcmInput);
    if (!bytes || bytes === PCM_SKIP) return;
    if (bytes === PCM_DROP_RESET) {
      pcmCarryByte = null;
      return;
    }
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

    let src = null;
    let prevNextPlayTime = nextPlayTime;
    try {
      const sampleCount = bytes.length / 2;
      const view = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
      const rate = normalizeSampleRate(status.sample_rate);
      const audioBuf = ctx.createBuffer(1, sampleCount, rate);
      const channel = audioBuf.getChannelData(0);
      for (let i = 0; i < sampleCount; i++) {
        channel[i] = view.getInt16(i * 2, true) / 32768.0;
      }

      src = ctx.createBufferSource();
      src.buffer = audioBuf;
      src.connect(masterGain);

      const startNow = safeCurrentTime(ctx);
      const leadIn = nextPlayTime <= startNow ? 0.04 : 0;
      const startAt = Math.max(nextPlayTime, startNow + leadIn);
      prevNextPlayTime = nextPlayTime;
      const duration = Number.isFinite(audioBuf.duration) && audioBuf.duration >= 0 ? audioBuf.duration : (sampleCount / rate);
      nextPlayTime = startAt + duration;
      activeSources.add(src);
      const srcEpoch = utteranceEpoch;
      const activeSrc = src;
      src.onended = () => {
        activeSrc.onended = null;
        try { activeSrc.disconnect(); } catch (_) {}
        activeSources.delete(activeSrc);
        if (srcEpoch !== utteranceEpoch) return;
        if (activeSources.size === 0 && turnDone && liveState === 'speaking') {
          liveState = 'idle';
          emitState();
          emitVoiceFinished('completed', srcEpoch);
        }
      };
      src.start(startAt);
    } catch (_) {
      if (src) {
        activeSources.delete(src);
        try { src.onended = null; } catch (_) {}
        try { src.disconnect(); } catch (_) {}
      }
      nextPlayTime = prevNextPlayTime;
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
        } catch (_) {
          clearPingTimer();
        }
      } else {
        clearPingTimer();
      }
    }, WS_PING_INTERVAL_MS);
  }

  function voiceWsUrl() {
    const raw = SQ && typeof SQ.wsUrl === 'function'
      ? SQ.wsUrl(roomCode, wsUseTokenFallback ? hostToken : '', 'host')
      : '';
    const u = new URL(raw);
    if (u.protocol !== 'ws:' && u.protocol !== 'wss:') {
      throw new Error('Invalid voice WebSocket protocol');
    }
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
    lastError = sanitizeText(reason, MAX_ERROR_CHARS) || 'Gemini Live fallback';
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
    clearConnectTimeout();
    cleanupWsListeners();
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
        lastError = sanitizeText(err && err.message, MAX_ERROR_CHARS) || 'Voice connection failed';
        emitState();
        reject(err);
        return;
      }
      socket.binaryType = 'arraybuffer';
      ws = socket;

      const timeoutId = setTimeout(() => {
        if (connectTimeoutId === timeoutId) connectTimeoutId = 0;
        if (settled) return;
        settled = true;
        if (ws === socket) {
          cleanupWsListeners();
          ws = null;
          connectPromise = null;
          liveState = 'error';
          lastError = 'Voice connection timeout';
          emitState();
        }
        try { socket.close(); } catch (_) {}
        reject(new Error('Voice WebSocket timeout'));
      }, WS_CONNECT_TIMEOUT_MS);
      connectTimeoutId = timeoutId;

      const onOpen = () => {
        if (ws !== socket || settled) return;
        settled = true;
        didOpen = true;
        reconnectAttempts = 0;
        clearConnectTimeout();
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
        if (ws !== socket || settled) return;
        settled = true;
        clearConnectTimeout();
        clearTurnStartTimer();
        clearPingTimer();
        cleanupWsListeners();
        ws = null;
        connectPromise = null;
        liveState = 'error';
        lastError = 'Voice connection failed';
        emitState();
        reject(new Error('Voice WebSocket failed'));
      };

      const onMessage = (ev) => {
        if (ws !== socket || !ev) return;
        const pcmBytes = extractPcmBytes(ev.data);
        if (pcmBytes !== null) {
          if (pcmBytes === PCM_SKIP) return;
          if (pcmBytes === PCM_DROP_RESET) {
            pcmCarryByte = null;
            return;
          }
          if (!enabled || !acceptingAudio || !activeAudioEpoch || activeAudioEpoch !== utteranceEpoch) return;
          receivedAudioForTurn = true;
          clearTurnStartTimer();
          liveState = 'speaking';
          schedulePCM(pcmBytes);
          emitStateThrottled();
          return;
        }
        if (typeof ev.data !== 'string' || ev.data.length > MAX_WS_TEXT_BYTES) {
          return;
        }
        let msg;
        try {
          msg = JSON.parse(ev.data);
        } catch (_) {
          return;
        }
        if (!msg || typeof msg !== 'object') return;
        if (Array.isArray(msg) || typeof msg.type !== 'string') return;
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
            if (!enabled || !activeTurnMeta || activeTurnMeta.epoch !== utteranceEpoch) {
              return;
            }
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
          case 'TRANSCRIPT': {
            if (!acceptingAudio || !activeAudioEpoch || activeAudioEpoch !== utteranceEpoch) return;
            if (msg.request_id != null && msg.request_id !== utteranceEpoch) return;
            if (typeof msg.text !== 'string') return;
            const incoming = sanitizeText(msg.text, MAX_TRANSCRIPT_CHARS);
            if (!incoming || transcript.length >= MAX_TRANSCRIPT_CHARS) return;
            const combined = transcript ? `${transcript} ${incoming}` : incoming;
            const nextTranscript = combined.length > MAX_TRANSCRIPT_CHARS
              ? combined.slice(0, MAX_TRANSCRIPT_CHARS).trim()
              : combined;
            if (nextTranscript !== transcript) {
              transcript = nextTranscript;
              emitState();
            }
            break;
          }
          case 'INTERRUPTED':
            if (!acceptingAudio || !activeAudioEpoch || activeAudioEpoch !== utteranceEpoch) return;
            if (msg.request_id != null && msg.request_id !== utteranceEpoch) return;
            clearTurnStartTimer();
            acceptingAudio = false;
            activeAudioEpoch = 0;
            activeTurnFallback = null;
            activeTurnMeta = null;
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
            if (msg.request_id != null && msg.request_id !== utteranceEpoch) return;
            clearTurnStartTimer();
            const errText = sanitizeText(msg.error, MAX_ERROR_CHARS) || 'Voice error';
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
      };

      const onClose = () => {
        if (connectTimeoutId === timeoutId) clearConnectTimeout();
        if (ws !== socket) return;
        clearTurnStartTimer();
        cleanupWsListeners();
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
      };

      socket.addEventListener('open', onOpen, { once: true });
      socket.addEventListener('error', onError, { once: true });
      socket.addEventListener('message', onMessage);
      socket.addEventListener('close', onClose);
      detachWsListeners = () => {
        if (typeof socket.removeEventListener !== 'function') return;
        socket.removeEventListener('open', onOpen);
        socket.removeEventListener('error', onError);
        socket.removeEventListener('message', onMessage);
        socket.removeEventListener('close', onClose);
      };
    });

    return connectPromise;
  }

  function buildLocalScript(question, qIndex, total, lang, isReveal, includeOptions = readOptions) {
    if (!question || typeof question !== 'object') return '';
    const isFR = lang === 'fr';
    const letters = ['A', 'B', 'C', 'D'];
    const options = Array.isArray(question.options) ? question.options.slice(0, MAX_SCRIPT_OPTIONS) : [];
    const safeIndex = Number.isInteger(qIndex) && qIndex >= 0 ? qIndex : 0;
    const safeTotal = Number.isInteger(total) && total >= 0 ? total : 0;

    let result = '';
    if (isReveal) {
      const rawAns = typeof question.correct_answer === 'number' && Number.isFinite(question.correct_answer)
        ? String(question.correct_answer)
        : question.correct_answer;
      if (question.type === 'text' || question.type === 'number' || question.correct_index == null) {
        const ans = sanitizeText(rawAns, MAX_TRANSCRIPT_CHARS);
        result = isFR ? `La bonne réponse est : ${ans}.` : `The correct answer is: ${ans}.`;
      } else {
        const idx = Number.isInteger(question.correct_index) && question.correct_index >= 0 && question.correct_index < options.length
          ? question.correct_index
          : -1;
        if (idx >= 0) {
          const opt = sanitizeText(options[idx], MAX_TRANSCRIPT_CHARS);
          const letter = letters[idx] || String(idx + 1);
          result = isFR
            ? `Bonne réponse : option ${letter}, ${opt}.`
            : `Correct answer: option ${letter}, ${opt}.`;
        } else {
          const ans = sanitizeText(rawAns, MAX_TRANSCRIPT_CHARS);
          result = ans
            ? (isFR ? `La bonne réponse est : ${ans}.` : `The correct answer is: ${ans}.`)
            : (isFR ? 'Bonne réponse indisponible.' : 'Correct answer unavailable.');
        }
      }
    } else {
      const prompt = sanitizeText(question.prompt, MAX_TRANSCRIPT_CHARS);
      const header = question.practice
        ? (isFR ? `Question d'essai, hors points. ${prompt}` : `Practice warm-up question, unscored. ${prompt}`)
        : (isFR ? `Question ${safeIndex + 1} sur ${safeTotal}. ${prompt}` : `Question ${safeIndex + 1} of ${safeTotal}. ${prompt}`);

      if (question.type === 'text' || question.type === 'number') {
        const hint = isFR ? 'Question ouverte, écrivez votre réponse.' : 'Open question, type your answer.';
        result = `${header}. ${hint}`;
      } else if (!includeOptions) {
        result = header;
      } else {
        const opts = options.map((opt, idx) => {
          const letter = letters[idx] || String(idx + 1);
          const cleanOpt = sanitizeText(opt, MAX_TRANSCRIPT_CHARS);
          return isFR ? `Option ${letter} : ${cleanOpt}.` : `Option ${letter}: ${cleanOpt}.`;
        });
        result = opts.length ? `${header}. ${opts.join(' ')}` : header;
      }
    }

    return result.length > MAX_TRANSCRIPT_CHARS ? result.slice(0, MAX_TRANSCRIPT_CHARS).trim() : result;
  }

  function getSpeechSynthesis() {
    try {
      return window.speechSynthesis || null;
    } catch (_) {
      return null;
    }
  }

  function speakBrowserTTS(text, lang, epoch) {
    const cleanText = sanitizeText(text, MAX_TRANSCRIPT_CHARS);
    const synth = getSpeechSynthesis();
    if (!cleanText || !synth || typeof synth.speak !== 'function' || typeof SpeechSynthesisUtterance !== 'function') {
      turnDone = true;
      liveState = 'idle';
      lastError = lastError || 'Speech synthesis unavailable';
      emitState();
      emitVoiceFinished('error', epoch);
      return;
    }
    try {
      if (typeof synth.cancel === 'function') {
        try { synth.cancel(); } catch (_) {}
      }
      const utt = new SpeechSynthesisUtterance(cleanText);
      utt.lang = lang === 'fr' ? 'fr-FR' : 'en-US';
      utt.rate = 1.03;
      const rawVoices = typeof synth.getVoices === 'function' ? synth.getVoices() : [];
      const voices = Array.isArray(rawVoices) ? rawVoices : [];
      const preferred = lang === 'fr' ? ['fr-fr', 'fr-be', 'fr-ca', 'fr'] : ['en-us', 'en-gb', 'en'];
      let match = null;
      for (const code of preferred) {
        match = voices.find((v) => v && typeof v.lang === 'string' && v.lang.toLowerCase().replace('_', '-').startsWith(code));
        if (match) break;
      }
      if (match) utt.voice = match;

      transcript = cleanText;
      liveState = 'speaking';
      lastError = '';
      emitState();
      if (epoch !== utteranceEpoch || !enabled) return;

      utt.onend = () => {
        utt.onend = null;
        utt.onerror = null;
        if (epoch !== utteranceEpoch) return;
        turnDone = true;
        liveState = 'idle';
        emitState();
        emitVoiceFinished('completed', epoch);
      };
      utt.onerror = () => {
        utt.onend = null;
        utt.onerror = null;
        if (epoch !== utteranceEpoch) return;
        turnDone = true;
        liveState = 'idle';
        emitState();
        emitVoiceFinished('error', epoch);
      };
      synth.speak(utt);
    } catch (_) {
      turnDone = true;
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
        if (resp && resp.ok) {
          const data = await resp.json();
          applyStatusData(data);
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
    const nextCode = typeof code === 'string' ? code.trim() : '';
    const nextToken = typeof token === 'string' ? token : '';
    if (roomCode !== nextCode || hostToken !== nextToken) {
      disconnect();
      manualDisconnect = false;
      reconnectAttempts = 0;
      wsUseTokenFallback = false;
      roomCode = nextCode;
      hostToken = nextToken;
    }
  }

  function isEnabled() {
    return enabled;
  }

  function setEnabled(val) {
    enabled = Boolean(val);
    try { localStorage.setItem(STORAGE_ENABLED, enabled ? 'on' : 'off'); } catch (_) {}
    if (!enabled) {
      clearReconnectTimer();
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
    const clean = sanitizeVoiceName(name);
    if (!clean) return;
    voiceName = clean;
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
      availableVoices: (status.available_voices || []).slice(),
      state: liveState,
      transcript,
      error: lastError,
    };
  }

  async function speakCommand(cmdType, question, qIndex, total, lang, isReveal, includeOptions = readOptions) {
    if (!enabled || !question || typeof question !== 'object') return;
    await init();
    if (!enabled) return;

    const safeIndex = Number.isInteger(qIndex) && qIndex >= 0 ? qIndex : 0;
    const safeTotal = Number.isInteger(total) && total >= 0 ? total : 0;
    const safeLang = lang === 'fr' ? 'fr' : 'en';
    const epoch = ++utteranceEpoch;
    clearTurnStartTimer();
    acceptingAudio = false;
    activeAudioEpoch = 0;
    receivedAudioForTurn = false;
    turnDone = false;
    activeTurnMeta = { epoch, qIndex: safeIndex, isReveal: Boolean(isReveal) };
    activeTurnFallback = {
      epoch,
      question,
      qIndex: safeIndex,
      total: safeTotal,
      lang: safeLang,
      isReveal: Boolean(isReveal),
      readOptions: Boolean(includeOptions),
    };
    ensureAudioCtx();
    flushAudioQueue();
    const synth = getSpeechSynthesis();
    if (synth && typeof synth.cancel === 'function') {
      try { synth.cancel(); } catch (_) {}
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
          question_index: safeIndex,
          lang: safeLang,
          voice: voiceName,
          request_id: epoch,
          read_options: Boolean(includeOptions),
        }));
        return;
      } catch (err) {
        if (epoch !== utteranceEpoch || !enabled) return;
        lastError = sanitizeText(err && err.message, MAX_ERROR_CHARS) || 'Gemini Live fallback';
      }
    }

    if (epoch !== utteranceEpoch || !enabled) return;
    activeTurnFallback = null;
    const text = buildLocalScript(question, safeIndex, safeTotal, safeLang, Boolean(isReveal), includeOptions);
    speakBrowserTTS(text, safeLang, epoch);
  }

  function speakQuestion(question, qIndex, total, lang, includeOptions = readOptions) {
    return speakCommand('SPEAK_QUESTION', question, qIndex, total, lang, false, includeOptions);
  }

  function speakReveal(question, qIndex, total, lang) {
    return speakCommand('SPEAK_REVEAL', question, qIndex, total, lang, true, true);
  }

  function stopInternal(immediateFlush) {
    utteranceEpoch++;
    clearTurnStartTimer();
    acceptingAudio = false;
    activeAudioEpoch = 0;
    receivedAudioForTurn = false;
    activeTurnFallback = null;
    activeTurnMeta = null;
    turnDone = true;
    flushAudioQueue(immediateFlush);
    const synth = getSpeechSynthesis();
    if (synth && typeof synth.cancel === 'function') {
      try { synth.cancel(); } catch (_) {}
    }
    if (isWsOpen(ws)) {
      try { ws.send(JSON.stringify({ type: 'STOP' })); } catch (_) {}
    }
    liveState = 'idle';
    emitState();
  }

  function stop() {
    stopInternal(false);
  }

  function disconnect() {
    manualDisconnect = true;
    clearConnectTimeout();
    clearReconnectTimer();
    reconnectAttempts = 0;
    clearEmitThrottleTimer();
    clearPingTimer();
    stopInternal(true);
    if (ws) {
      const old = ws;
      ws = null;
      connectPromise = null;
      cleanupWsListeners();
      try { old.close(); } catch (_) {}
    } else {
      connectPromise = null;
      cleanupWsListeners();
    }
    clearPendingFlush();
    closeAudioContext();
  }

  function dispose() {
    if (typeof window.removeEventListener === 'function') {
      try { window.removeEventListener('pointerdown', handleUserGestureUnlock); } catch (_) {}
      try { window.removeEventListener('touchend', handleUserGestureUnlock); } catch (_) {}
      try { window.removeEventListener('click', handleUserGestureUnlock); } catch (_) {}
      try { window.removeEventListener('keydown', handleUserGestureUnlock); } catch (_) {}
    }
    disconnect();
  }

  if (typeof window.addEventListener === 'function') {
    window.addEventListener('pointerdown', handleUserGestureUnlock, { passive: true });
    window.addEventListener('touchend', handleUserGestureUnlock, { passive: true });
    window.addEventListener('click', handleUserGestureUnlock, { passive: true });
    window.addEventListener('keydown', handleUserGestureUnlock, { passive: true });
  }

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
    dispose,
  };
})();
