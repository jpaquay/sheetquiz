(() => {
  const MIN_FREQ = 20;
  const MAX_FREQ = 20000;
  const MAX_OFFSET = 10;
  const MIN_DURATION = 0.01;
  const MAX_DURATION = 5;
  const MIN_PEAK = 0.0001;
  const MAX_PEAK = 1;
  const MAX_ACTIVE_NODES = 24;
  const ALLOWED_TYPES = { sine: 1, square: 1, sawtooth: 1, triangle: 1 };

  let ctx = null;
  let resumePending = false;
  let enabled = true;
  const activeNodes = new Set();

  try {
    const saved = localStorage.getItem('sheetquiz_sound');
    if (typeof saved === 'string' && saved.trim().toLowerCase() === 'off') enabled = false;
  } catch (_) {}

  function disconnectNode(entry) {
    if (!entry) return;
    activeNodes.delete(entry);
    try { if (entry.osc) entry.osc.onended = null; } catch (_) {}
    try { if (entry.osc && typeof entry.osc.disconnect === 'function') entry.osc.disconnect(); } catch (_) {}
    try { if (entry.gain && typeof entry.gain.disconnect === 'function') entry.gain.disconnect(); } catch (_) {}
  }

  function stopEntry(entry) {
    if (!entry) return;
    try { if (entry.osc) entry.osc.onended = null; } catch (_) {}
    try { if (entry.osc && typeof entry.osc.stop === 'function') entry.osc.stop(); } catch (_) {}
    disconnectNode(entry);
  }

  function stopAll() {
    for (const entry of [...activeNodes]) {
      stopEntry(entry);
    }
    activeNodes.clear();
  }

  function ensureCtx() {
    if (!enabled) return null;
    const AudioCtx = window.AudioContext || window.webkitAudioContext;
    if (typeof AudioCtx !== 'function') return null;
    if (ctx && ctx.state === 'closed') {
      stopAll();
      ctx = null;
      resumePending = false;
    }
    if (!ctx) {
      try {
        ctx = new AudioCtx();
        resumePending = false;
      } catch (_) {
        ctx = null;
        resumePending = false;
        return null;
      }
    }
    if ((ctx.state === 'suspended' || ctx.state === 'interrupted') && !resumePending) {
      try {
        const res = typeof ctx.resume === 'function' ? ctx.resume() : null;
        if (res && typeof res.then === 'function') {
          const targetCtx = ctx;
          resumePending = true;
          res.then(
            () => { if (ctx === targetCtx) resumePending = false; },
            () => { if (ctx === targetCtx) resumePending = false; }
          );
        }
      } catch (_) {
        resumePending = false;
      }
    }
    return ctx;
  }

  function tone(freq, startOffset, duration, type = 'triangle', peak = 0.14) {
    if (
      !Number.isFinite(freq) || freq <= 0 ||
      !Number.isFinite(startOffset) || startOffset < 0 ||
      !Number.isFinite(duration) || duration <= 0 ||
      !Number.isFinite(peak) || peak <= 0
    ) {
      return;
    }
    const c = ensureCtx();
    if (!c || c.state === 'closed') return;

    const safeFreq = Math.min(MAX_FREQ, Math.max(MIN_FREQ, freq));
    const safeOffset = Math.min(MAX_OFFSET, Math.max(0, startOffset));
    const safeDuration = Math.min(MAX_DURATION, Math.max(MIN_DURATION, duration));
    const safePeak = Math.min(MAX_PEAK, Math.max(MIN_PEAK, peak));
    const safeType = Object.prototype.hasOwnProperty.call(ALLOWED_TYPES, type) ? type : 'triangle';

    while (activeNodes.size >= MAX_ACTIVE_NODES) {
      const oldest = activeNodes.values().next().value;
      if (!oldest) break;
      stopEntry(oldest);
    }

    let entry = null;
    let started = false;
    try {
      const baseTime = Number.isFinite(c.currentTime) && c.currentTime >= 0 ? c.currentTime : 0;
      const now = baseTime + safeOffset;
      const attack = Math.min(0.015, safeDuration * 0.5);
      const osc = c.createOscillator();
      entry = { osc, gain: null };
      const gain = c.createGain();
      entry.gain = gain;
      osc.type = safeType;
      osc.frequency.setValueAtTime(safeFreq, now);

      gain.gain.setValueAtTime(MIN_PEAK, now);
      gain.gain.exponentialRampToValueAtTime(safePeak, now + attack);
      gain.gain.exponentialRampToValueAtTime(MIN_PEAK, now + safeDuration);

      osc.connect(gain);
      gain.connect(c.destination);
      activeNodes.add(entry);
      osc.onended = () => disconnectNode(entry);
      osc.start(now);
      started = true;
      osc.stop(now + safeDuration + 0.02);
    } catch (_) {
      if (started) {
        stopEntry(entry);
      } else {
        disconnectNode(entry);
      }
    }
  }

  function bell(freq, startOffset, duration = 0.28, peak = 0.12) {
    tone(freq, startOffset, duration, 'sine', peak);
    tone(freq * 2, startOffset, duration * 0.65, 'triangle', peak * 0.35);
  }

  function isEnabled() {
    return enabled;
  }

  function setEnabled(val) {
    enabled = Boolean(val);
    try {
      localStorage.setItem('sheetquiz_sound', enabled ? 'on' : 'off');
    } catch (_) {}
    if (enabled) {
      ensureCtx();
      playTap();
    } else {
      stopAll();
    }
  }

  // Sparkle chime when a new player joins the lobby.
  function playJoin() {
    bell(784, 0.0, 0.22, 0.09);   // G5
    bell(987.8, 0.07, 0.24, 0.09); // B5
    bell(1174.7, 0.14, 0.3, 0.10); // D6
  }

  // Upbeat rising arpeggio when a question starts.
  function playQuestionStart() {
    const C5 = 523.25;
    const E5 = 659.25;
    const G5 = 783.99;
    const C6 = 1046.50;
    bell(C5, 0.00, 0.16, 0.10);
    bell(E5, 0.11, 0.16, 0.11);
    bell(G5, 0.22, 0.18, 0.12);
    bell(C6, 0.34, 0.34, 0.13);
  }

  // Brief two-note chime when Gemini/browser voice host will immediately narrate.
  function playQuestionCueShort() {
    bell(659.25, 0.00, 0.14, 0.09);
    bell(987.77, 0.08, 0.22, 0.10);
  }

  // Subtle countdown pulse for the final seconds.
  function playTick(urgent) {
    bell(urgent ? 1318.5 : 1046.5, 0, 0.09, urgent ? 0.09 : 0.05);
  }

  // Tactile tap chime on player answer button.
  function playTap() {
    bell(880, 0.0, 0.12, 0.09);
    bell(1318.5, 0.05, 0.18, 0.08);
  }

  // Reveal fanfare: bright triad for correct, gentle low chime for wrong/timeout.
  function playReveal(correct) {
    if (correct) {
      bell(523.25, 0.00, 0.22, 0.12); // C5
      bell(659.25, 0.08, 0.22, 0.12); // E5
      bell(783.99, 0.16, 0.24, 0.13); // G5
      bell(1046.5, 0.24, 0.45, 0.14); // C6
    } else {
      tone(349.23, 0.00, 0.22, 'triangle', 0.10); // F4
      tone(293.66, 0.16, 0.35, 'triangle', 0.10); // D4
    }
  }

  // Celebratory game-show fanfare on the final podium.
  function playPodium() {
    const C5 = 523.25;
    const E5 = 659.25;
    const G5 = 783.99;
    const C6 = 1046.50;
    bell(C5, 0.00, 0.18, 0.11);
    bell(E5, 0.14, 0.18, 0.11);
    bell(G5, 0.28, 0.18, 0.12);
    bell(C6, 0.42, 0.28, 0.13);
    bell(G5, 0.66, 0.16, 0.11);
    bell(C6, 0.82, 0.50, 0.15);
  }

  function dispose() {
    stopAll();
    if (typeof window.removeEventListener === 'function') {
      window.removeEventListener('pointerdown', ensureCtx);
      window.removeEventListener('keydown', ensureCtx);
    }
    if (ctx) {
      const closing = ctx;
      ctx = null;
      resumePending = false;
      if (closing.state !== 'closed' && typeof closing.close === 'function') {
        try {
          const res = closing.close();
          if (res && typeof res.catch === 'function') {
            res.catch(() => {});
          } else if (res && typeof res.then === 'function') {
            res.then(undefined, () => {});
          }
        } catch (_) {}
      }
    }
  }

  // Unlock AudioContext on first user gesture so projector cues play smoothly.
  if (typeof window.addEventListener === 'function') {
    window.addEventListener('pointerdown', ensureCtx, { once: true, passive: true });
    window.addEventListener('keydown', ensureCtx, { once: true, passive: true });
  }

  window.SheetQuizAudio = {
    isEnabled,
    setEnabled,
    stopAll,
    dispose,
    playJoin,
    playQuestionStart,
    playQuestionCueShort,
    playTick,
    playTap,
    playReveal,
    playPodium,
  };
})();
