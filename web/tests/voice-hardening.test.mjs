import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import vm from 'node:vm';

const webDir = path.resolve(import.meta.dirname, '..');
const readWeb = (name) => fs.readFileSync(path.join(webDir, name), 'utf8');

function makeStorage(initial = {}) {
  const map = new Map(Object.entries(initial));
  return {
    getItem: (k) => (map.has(k) ? map.get(k) : null),
    setItem: (k, v) => map.set(k, String(v)),
    removeItem: (k) => map.delete(k),
    _map: map,
  };
}

function createVoiceEnv({
  statusResponse = {
    gemini_live_enabled: true,
    model: 'gemini-4-live',
    default_voice: 'Puck',
    available_voices: ['Puck', 'Aoede'],
    sample_rate: 24000,
  },
  storage = makeStorage(),
  wsUrlImpl = (room, tok) => `wss://quiz.example/ws?room=${encodeURIComponent(room)}${tok ? `&token=${encodeURIComponent(tok)}` : ''}`,
  reconnectJitterImpl = (base, cap) => ({ waitMs: Math.min(cap, base), nextDelay: Math.min(cap, base * 2) }),
  initialCtxState = 'running',
  throwCreateGainCount = 0,
  closeCtxBehavior = 'ok', // 'ok' | 'throw' | 'reject'
  dispatchThrows = false,
  withSpeechSynthesis = false,
  wsImpl = null,
} = {}) {
  const winListeners = new Map();
  const events = [];
  const contexts = [];
  const createdSources = [];
  const createdBuffers = [];
  const sockets = [];
  const timers = new Map();
  const intervals = new Map();
  const clearedTimeouts = [];
  const clearedIntervals = [];
  let nextTimerId = 1;
  let nextIntervalId = 1;
  let nowMs = 1000;
  let gainThrowsRemaining = throwCreateGainCount;
  let startThrowNext = false;
  let ctxStateOverride = initialCtxState;

  class FakeAudioContext {
    constructor(opts = {}) {
      this.sampleRate = opts.sampleRate || 24000;
      this.state = ctxStateOverride;
      this.currentTime = 1.0;
      this.destination = { kind: 'dest' };
      this.resumeCalls = 0;
      this.closeCalls = 0;
      this.closed = false;
      contexts.push(this);
    }
    resume() {
      this.resumeCalls++;
      return Promise.reject(new Error('autoplay blocked'));
    }
    close() {
      this.closeCalls++;
      this.closed = true;
      this.state = 'closed';
      if (closeCtxBehavior === 'throw') throw new Error('close sync fail');
      if (closeCtxBehavior === 'reject') return Promise.reject(new Error('close reject fail'));
      return Promise.resolve();
    }
    createGain() {
      if (gainThrowsRemaining > 0) {
        gainThrowsRemaining--;
        throw new Error('createGain failed');
      }
      const gain = {
        gain: {
          value: 1,
          setValueAtTime: (v) => { gain.gain.value = v; },
          linearRampToValueAtTime: (v) => { gain.gain.value = v; },
          cancelScheduledValues: () => {},
        },
        disconnected: false,
        connect: () => {},
        disconnect: () => { gain.disconnected = true; },
      };
      return gain;
    }
    createBuffer(channels, length, sampleRate) {
      const data = new Float32Array(length);
      const buf = {
        numberOfChannels: channels,
        length,
        sampleRate,
        duration: length / sampleRate,
        data,
        getChannelData: () => data,
      };
      createdBuffers.push(buf);
      return buf;
    }
    createBufferSource() {
      const src = {
        buffer: null,
        onended: null,
        connected: false,
        disconnected: false,
        started: false,
        stopped: false,
        startAt: 0,
        connect: () => { src.connected = true; },
        disconnect: () => { src.disconnected = true; },
        start: (t) => {
          if (startThrowNext) {
            startThrowNext = false;
            throw new Error('start failed');
          }
          src.started = true;
          src.startAt = t;
        },
        stop: () => { src.stopped = true; },
      };
      createdSources.push(src);
      return src;
    }
  }

  class FakeWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static CLOSING = 2;
    static CLOSED = 3;
    constructor(url) {
      this.url = url;
      this.readyState = FakeWebSocket.CONNECTING;
      this.binaryType = '';
      this.sent = [];
      this.closed = false;
      this.sendThrows = false;
      this._listeners = new Map();
      this.removedListeners = [];
      sockets.push(this);
    }
    addEventListener(type, fn) {
      const list = this._listeners.get(type) || [];
      list.push(fn);
      this._listeners.set(type, list);
    }
    removeEventListener(type, fn) {
      this.removedListeners.push([type, fn]);
      const list = this._listeners.get(type);
      if (!list) return;
      this._listeners.set(type, list.filter((f) => f !== fn));
    }
    send(data) {
      if (this.sendThrows) throw new Error('send failed');
      this.sent.push(data);
    }
    close() {
      this.closed = true;
      this.readyState = FakeWebSocket.CLOSED;
    }
    emit(type, ev = {}) {
      if (type === 'open') this.readyState = FakeWebSocket.OPEN;
      if (type === 'close') this.readyState = FakeWebSocket.CLOSED;
      for (const fn of [...(this._listeners.get(type) || [])]) fn(ev);
    }
    emitMessage(data) {
      this.emit('message', { data });
    }
    emitJSON(obj) {
      this.emitMessage(JSON.stringify(obj));
    }
  }

  const utterances = [];
  const speechSynth = withSpeechSynthesis ? {
    cancelCalls: 0,
    cancelThrows: false,
    speakThrows: false,
    voices: [{ lang: 123 }, { lang: 'en-US', name: 'English' }, { lang: 'fr_FR', name: 'French' }],
    cancel() {
      this.cancelCalls++;
      if (this.cancelThrows) throw new Error('cancel boom');
    },
    getVoices() { return this.voices; },
    speak(utt) {
      if (this.speakThrows) throw new Error('speak boom');
      utterances.push(utt);
    },
  } : null;

  class FakeUtterance {
    constructor(text) {
      this.text = text;
      this.lang = '';
      this.rate = 1;
      this.voice = null;
      this.onend = null;
      this.onerror = null;
    }
  }

  class FakeCustomEvent {
    constructor(type, init) {
      this.type = type;
      this.detail = init?.detail;
    }
  }

  const sandbox = {
    window: {
      AudioContext: FakeAudioContext,
      speechSynthesis: speechSynth,
      SpeechSynthesisUtterance: withSpeechSynthesis ? FakeUtterance : undefined,
      SheetQuiz: {
        apiUrl: (p) => `https://quiz.example/${p}`,
        wsUrl: wsUrlImpl,
        reconnectDelayWithJitter: reconnectJitterImpl,
      },
      addEventListener: (type, fn) => {
        const list = winListeners.get(type) || [];
        list.push(fn);
        winListeners.set(type, list);
      },
      removeEventListener: (type, fn) => {
        const list = winListeners.get(type) || [];
        winListeners.set(type, list.filter((f) => f !== fn));
      },
      dispatchEvent: (ev) => {
        events.push(ev);
        if (dispatchThrows) throw new Error('listener exploded');
      },
    },
    WebSocket: wsImpl || FakeWebSocket,
    SpeechSynthesisUtterance: withSpeechSynthesis ? FakeUtterance : undefined,
    CustomEvent: FakeCustomEvent,
    URL,
    localStorage: storage,
    fetch: async () => ({
      ok: true,
      json: async () => statusResponse,
    }),
    Date: { now: () => nowMs },
    setTimeout: (fn, delay) => {
      const id = nextTimerId++;
      timers.set(id, { id, fn, delay });
      return id;
    },
    clearTimeout: (id) => {
      clearedTimeouts.push(id);
      timers.delete(id);
    },
    setInterval: (fn, delay) => {
      const id = nextIntervalId++;
      intervals.set(id, { id, fn, delay });
      return id;
    },
    clearInterval: (id) => {
      clearedIntervals.push(id);
      intervals.delete(id);
    },
  };
  sandbox.window.window = sandbox.window;
  sandbox.window.CustomEvent = FakeCustomEvent;
  sandbox.window.WebSocket = sandbox.WebSocket;
  sandbox.window.SpeechSynthesisUtterance = sandbox.SpeechSynthesisUtterance;

  vm.createContext(sandbox);
  vm.runInContext(readWeb('voice.js'), sandbox);

  const flushMicrotasks = async (n = 20) => {
    for (let i = 0; i < n; i++) await Promise.resolve();
  };
  const runTimeoutByDelay = (delay) => {
    for (const [id, t] of [...timers.entries()]) {
      if (t.delay === delay) {
        timers.delete(id);
        t.fn();
        return true;
      }
    }
    return false;
  };
  const runAllTimeouts = () => {
    const batch = [...timers.values()];
    timers.clear();
    for (const t of batch) t.fn();
  };
  const runAllIntervals = () => {
    for (const it of [...intervals.values()]) it.fn();
  };

  return {
    voice: sandbox.window.SheetQuizVoice,
    winListeners,
    events,
    contexts,
    createdSources,
    createdBuffers,
    sockets,
    timers,
    intervals,
    clearedTimeouts,
    clearedIntervals,
    utterances,
    speechSynth,
    flushMicrotasks,
    runTimeoutByDelay,
    runAllTimeouts,
    runAllIntervals,
    advanceNow: (ms) => { nowMs += ms; },
    setStartThrowNext: (v) => { startThrowNext = v; },
    setCtxStateOverride: (s) => { ctxStateOverride = s; },
  };
}

describe('SheetQuiz voice.js hardening', () => {
  it('normalizes preferences, sanitizes /api/voice/status metadata, bounds sample_rate and voices', async () => {
    const throwingStorage = {
      getItem: () => { throw new Error('SecurityError'); },
      setItem: () => { throw new Error('QuotaExceededError'); },
    };
    const manyVoices = [];
    for (let i = 0; i < 80; i++) manyVoices.push(`Voice${i}\x00\u202e`);
    manyVoices.unshift(42, '   ', 'Puck', 'Puck');

    const env = createVoiceEnv({
      storage: throwingStorage,
      statusResponse: {
        gemini_live_enabled: 1,
        model: 'gemini\x00-live\n  v2',
        default_voice: 'Aoede\x1b[31m',
        available_voices: manyVoices,
        sample_rate: 9999999,
      },
    });
    const st = await env.voice.init();
    assert.equal(st.gemini_live_enabled, true);
    assert.equal(st.sample_rate, 24000, 'out-of-range sample_rate must fall back to 24000');
    assert.equal(st.model, 'gemini-live v2');
    assert.equal(st.available_voices.length, 64, 'available_voices must be capped at 64');
    assert.equal(st.available_voices[0], 'Puck');
    assert.equal(st.available_voices[1], 'Voice0');

    // Defensive copies prevent external mutation of internal status.
    const snap = env.voice.getState();
    snap.availableVoices.push('EVIL');
    assert.equal(env.voice.getState().availableVoices.includes('EVIL'), false);

    // setVoice sanitizes control chars, ignores blank/non-string, and caps length.
    const beforeVoice = env.voice.getVoice();
    env.voice.setVoice('\x00\x07   ');
    env.voice.setVoice(12345);
    assert.equal(env.voice.getVoice(), beforeVoice);
    env.voice.setVoice(`  ${'Z'.repeat(90)}\u202e  `);
    assert.equal(env.voice.getVoice().length, 64);

    // setRoom handles non-strings safely.
    assert.doesNotThrow(() => env.voice.setRoom(123, { bad: true }));

    // Normalized OFF preferences & non-object (array) /api/voice/status ignored cleanly.
    const envOff = createVoiceEnv({
      storage: makeStorage({
        sheetquiz_voice_enabled: '  OFF ',
        sheetquiz_voice_auto: 'Off',
        sheetquiz_voice_read_options: ' off\n',
        sheetquiz_voice_name: '  Kore\x00 ',
      }),
      statusResponse: ['not-an-object'],
    });
    await envOff.voice.init();
    assert.equal(envOff.voice.isEnabled(), false);
    assert.equal(envOff.voice.isAutoRead(), false);
    assert.equal(envOff.voice.isReadOptions(), false);
    assert.equal(envOff.voice.getVoice(), 'Kore');
    assert.equal(envOff.voice.getState().geminiLive, false);
  });

  it('handles AudioContext setup failure, silent unlock cleanup, PCM bounds/offset/carry, and idempotent disconnect/dispose', async () => {
    const env = createVoiceEnv({
      throwCreateGainCount: 1,
      initialCtxState: 'suspended',
      closeCtxBehavior: 'reject',
    });
    env.voice.setRoom('ABCD', 'tok-1');

    // First ensureAudioCtx fails in createMasterGain -> closes leaked AudioContext cleanly.
    env.voice.setEnabled(true);
    assert.equal(env.contexts.length, 1);
    assert.equal(env.contexts[0].closed, true, 'failed AudioContext setup must close allocated context');

    // Next attempt succeeds on a fresh AudioContext and unlocks with a self-disconnecting silent node.
    env.setCtxStateOverride('running');
    const speakP = env.voice.speakQuestion({ type: 'mcq', prompt: 'Q?', options: ['A', 'B'] }, 0, 1, 'en');
    await env.flushMicrotasks();
    assert.equal(env.contexts.length, 2);
    assert.equal(env.sockets.length, 1);
    const sock = env.sockets[0];
    sock.emit('open');
    await speakP;

    const req = JSON.parse(sock.sent[0]);
    sock.emitJSON({ type: 'SPEAKING_START', request_id: req.request_id });

    // 1. Odd-byte carry across frames + 0-byte frame preserving carry + Uint8Array with byteOffset.
    const backing = new Uint8Array([0x99, 0x00, 0x40, 0x00, 0x80]); // offset 1 -> [0x00, 0x40, 0x00]
    sock.emitMessage(new Uint8Array([0x00])); // 1 carry byte
    sock.emitMessage(new ArrayBuffer(0)); // empty frame must not reset carry
    sock.emitMessage(backing.subarray(1, 4)); // 3 bytes -> merged 4 bytes = 2 int16 samples
    assert.equal(env.createdSources.length, 1);
    assert.equal(env.createdBuffers[env.createdBuffers.length - 1].length, 2);
    const firstPcmSrc = env.createdSources[0];
    assert.equal(typeof firstPcmSrc.onended, 'function');
    firstPcmSrc.onended();
    assert.equal(firstPcmSrc.disconnected, true, 'completed PCM source must disconnect');

    // 2. Oversized PCM chunk (>1MB) is dropped and resets carry byte cleanly.
    const beforeOversize = env.createdSources.length;
    sock.emitMessage(new Uint8Array([0x01])); // odd byte stored
    sock.emitMessage(new ArrayBuffer(1024 * 1024 + 2)); // oversize drop resets carry
    sock.emitMessage(new Uint8Array([0x02])); // should be stored fresh, not paired with 0x01
    assert.equal(env.createdSources.length, beforeOversize);

    // 3. src.start() failure rolls back cleanly and disconnects source.
    env.setStartThrowNext(true);
    sock.emitMessage(new ArrayBuffer(4));
    const failedSrc = env.createdSources[env.createdSources.length - 1];
    assert.equal(failedSrc.disconnected, true, 'failed source must be disconnected');
    assert.equal(failedSrc.onended, null);

    // 4. Running context caps active sources at 64.
    const beforeCap = env.createdSources.length;
    for (let i = 0; i < 80; i++) {
      sock.emitMessage(new ArrayBuffer(4));
    }
    const added = env.createdSources.length - beforeCap;
    assert.equal(added, 64, 'running AudioContext must cap active PCM sources at 64');

    // 5. disconnect() sends STOP, flushes immediately (no 25ms fade timer), closes AudioContext, detaches WS listeners.
    env.voice.disconnect();
    assert.ok(sock.sent.some((raw) => JSON.parse(raw).type === 'STOP'));
    assert.equal(env.contexts[1].closed, true);
    assert.equal(env.timers.size, 0, 'disconnect must leave zero pending timers');
    assert.equal(env.intervals.size, 0, 'disconnect must clear ping interval');
    assert.ok(sock.removedListeners.length >= 4, 'disconnect must detach WS listeners');

    // 6. Repeated disconnect() and dispose() are idempotent and remove all gesture listeners.
    assert.doesNotThrow(() => {
      env.voice.disconnect();
      env.voice.dispose();
      env.voice.dispose();
    });
    for (const evt of ['pointerdown', 'touchend', 'click', 'keydown']) {
      assert.equal((env.winListeners.get(evt) || []).length, 0, `dispose must remove ${evt} listener`);
    }
    assert.equal(env.contexts[1].closeCalls, 1, 'already-closed AudioContext must not be closed twice');
  });

  it('clears connectTimeout on disconnect, clamps jitter, clears ping on send error, and fences stale events', async () => {
    const env = createVoiceEnv({
      reconnectJitterImpl: () => ({ waitMs: NaN, nextDelay: Infinity }),
    });
    env.voice.setRoom('ROOM1', 'tok-1');

    // Start connect 1 (never opens).
    const p1 = env.voice.speakQuestion({ type: 'mcq', prompt: 'Q1?', options: ['A'] }, 0, 2, 'en');
    await env.flushMicrotasks();
    assert.equal(env.sockets.length, 1);
    assert.ok([...env.timers.values()].some((t) => t.delay === 6000), 'expected 6000ms connect timeout');

    // Switch room -> disconnects socket 1 and must clear its connect timeout.
    const ws1 = env.sockets[0];
    env.voice.setRoom('ROOM2', 'tok-2');
    assert.ok(env.clearedTimeouts.length >= 1);
    assert.equal(env.timers.size, 0, 'switching room must clear connect timeout');
    ws1.emit('close'); // late close on stale socket must be safely ignored
    await env.flushMicrotasks();

    // Start connect 2 and open.
    const p2 = env.voice.speakQuestion({ type: 'mcq', prompt: 'Q2?', options: ['A'] }, 0, 2, 'en');
    await env.flushMicrotasks();
    const ws2 = env.sockets[1];
    ws2.emit('open');
    await p2;
    const req2 = JSON.parse(ws2.sent[0]).request_id;

    // Ping send throwing clears ping interval immediately.
    ws2.sendThrows = true;
    env.runAllIntervals();
    assert.equal(env.intervals.size, 0, 'ping send error must clear ping interval');
    ws2.sendThrows = false;

    // Stale ERROR with old request_id must be ignored during active turn.
    ws2.emitJSON({ type: 'SPEAKING_START', request_id: req2 });
    ws2.emitJSON({ type: 'ERROR', request_id: req2 - 1, error: 'stale boom' });
    assert.equal(env.voice.getState().state, 'speaking');

    // INTERRUPTED clears activeTurnMeta so no late sq:voicefinished fires.
    env.events.length = 0;
    ws2.emitJSON({ type: 'INTERRUPTED', request_id: req2 });
    assert.equal(env.voice.getState().state, 'idle');
    ws2.emitJSON({ type: 'TURN_COMPLETE', request_id: req2 });
    assert.equal(env.events.some((e) => e.type === 'sq:voicefinished'), false);

    // Unsolicited SPEAKING_START with no active turn is ignored.
    ws2.emitJSON({ type: 'SPEAKING_START' });
    assert.equal(env.voice.getState().state, 'idle');

    // Unexpected close schedules reconnect with clamped delay (NaN jitter -> base 500ms).
    ws2.emit('close');
    assert.equal(env.voice.getState().state, 'reconnecting');
    const reconnectTimer = [...env.timers.values()].find((t) => t.delay === 500);
    assert.ok(reconnectTimer, 'NaN jitter must fall back to base 500ms delay');

    // Disabling voice cancels pending reconnect timer.
    env.voice.setEnabled(false);
    assert.equal(env.timers.size, 0, 'setEnabled(false) must cancel reconnectTimer');
    assert.equal(env.voice.getState().state, 'idle');

    // Throwing dispatchEvent does not break stop/disconnect state transitions.
    const envThrowEv = createVoiceEnv({ dispatchThrows: true });
    assert.doesNotThrow(() => {
      envThrowEv.voice.setAutoRead(false);
      envThrowEv.voice.stop();
      envThrowEv.voice.disconnect();
    });
    assert.equal(envThrowEv.voice.isAutoRead(), false);
  });

  it('recovers from malformed frames, bounds transcript/error/local script, and rejects unsafe WS protocol', async () => {
    const env = createVoiceEnv({
      withSpeechSynthesis: true,
      dispatchThrows: false,
    });
    env.voice.setRoom('TEST', 'tok-1');

    const p = env.voice.speakQuestion({ type: 'mcq', prompt: 'Q?', options: ['A', 'B'] }, 0, 1, 'en');
    await env.flushMicrotasks();
    const sock = env.sockets[0];
    sock.emit('open');
    await p;
    const reqId = JSON.parse(sock.sent[0]).request_id;
    sock.emitJSON({ type: 'SPEAKING_START', request_id: reqId });

    // Malformed / unexpected frames must not throw or alter state.
    assert.doesNotThrow(() => {
      sock.emit('message', null);
      sock.emitMessage(undefined);
      sock.emitMessage(12345);
      sock.emitMessage({ weird: true });
      sock.emitMessage('{bad json');
      sock.emitMessage('null');
      sock.emitMessage('["array"]');
      sock.emitMessage(JSON.stringify({ type: 99 }));
      sock.emitMessage('x'.repeat(65 * 1024));
    });
    assert.equal(env.voice.getState().state, 'speaking');
    assert.equal(env.voice.getState().transcript, '');

    // Transcript strips control/BiDi chars and caps at 2000 chars without redundant emits.
    sock.emitJSON({ type: 'TRANSCRIPT', request_id: reqId, text: 'Hello\x00\u202e   world\n!' });
    assert.equal(env.voice.getState().transcript, 'Hello world !');
    sock.emitJSON({ type: 'TRANSCRIPT', request_id: reqId, text: 'A'.repeat(3000) });
    assert.equal(env.voice.getState().transcript.length, 2000);
    const eventsAtCap = env.events.filter((e) => e.type === 'sq:voicestate').length;
    sock.emitJSON({ type: 'TRANSCRIPT', request_id: reqId, text: 'more spam' });
    assert.equal(env.events.filter((e) => e.type === 'sq:voicestate').length, eventsAtCap, 'transcript at cap must not emit churn');

    // ERROR after audio arrived transitions to error with sanitized capped message.
    sock.emitMessage(new ArrayBuffer(4));
    sock.emitJSON({ type: 'ERROR', request_id: reqId, error: `Bad\x07\u202e ${'E'.repeat(500)}` });
    assert.equal(env.voice.getState().state, 'error');
    assert.equal(env.voice.getState().error.length, 300);
    assert.equal(env.voice.getState().error.includes('\x07'), false);
    assert.equal(env.voice.getState().error.includes('\u202e'), false);

    // Unsafe WS URL protocol falls back cleanly to browser TTS; cancel() throw does not abort speak().
    const envUnsafe = createVoiceEnv({
      wsUrlImpl: () => 'javascript:alert(1)',
      withSpeechSynthesis: true,
    });
    envUnsafe.speechSynth.cancelThrows = true;
    envUnsafe.voice.setRoom('BAD', 'tok-bad');
    await envUnsafe.voice.speakQuestion(null, 0, 1, 'en'); // no-op on null question
    assert.equal(envUnsafe.utterances.length, 0);

    const manyOpts = Array.from({ length: 30 }, (_, i) => `Opt${i}`);
    await envUnsafe.voice.speakQuestion({ type: 'mcq', prompt: 'Hello\x00?', options: manyOpts }, -5, -1, 'en', true);
    assert.equal(envUnsafe.sockets.length, 0, 'non-ws/wss protocol must not instantiate WebSocket');
    assert.equal(envUnsafe.utterances.length, 1);
    assert.ok(envUnsafe.utterances[0].text.startsWith('Question 1 of 0. Hello?'));
    assert.equal(envUnsafe.utterances[0].text.includes('Opt20'), false, 'script options must be capped at 20');
    assert.ok(envUnsafe.utterances[0].text.length <= 2000);
    assert.equal(envUnsafe.utterances[0].voice.name, 'English', 'non-string voice.lang skipped safely');

    // Out-of-bounds correct_index in reveal does not throw or read prototype properties.
    await envUnsafe.voice.speakReveal({ type: 'mcq', prompt: 'Q?', options: ['One'], correct_index: 99 }, 0, 1, 'fr');
    assert.equal(envUnsafe.utterances.length, 2);
    assert.equal(envUnsafe.utterances[1].voice.name, 'French');
    assert.ok(envUnsafe.utterances[1].text.length <= 2000);
    envUnsafe.utterances[1].onend();
    assert.equal(envUnsafe.voice.getState().state, 'idle');
  });

  it('clears prior turnStartTimer on new utterance so stale timeout cannot abort newer turn', async () => {
    const env = createVoiceEnv();
    env.voice.setRoom('TIME', 'tok-t');

    const p1 = env.voice.speakQuestion({ type: 'mcq', prompt: 'Q1?', options: ['A'] }, 0, 2, 'en');
    await env.flushMicrotasks();
    const sock = env.sockets[0];
    sock.emit('open');
    await p1;
    const id1 = JSON.parse(sock.sent[0]).request_id;
    sock.emitJSON({ type: 'STATUS', state: 'resuming' });
    assert.ok([...env.timers.values()].some((t) => t.delay === 12000));

    // Start turn 2 -> old 12s timer must be cleared.
    await env.voice.speakQuestion({ type: 'mcq', prompt: 'Q2?', options: ['B'] }, 1, 2, 'en');
    assert.equal([...env.timers.values()].some((t) => t.delay === 12000), false, 'speakCommand must clear prior turnStartTimer');

    const id2 = JSON.parse(sock.sent[1]).request_id;
    assert.ok(id2 > id1);

    // Emit throttled PCM then direct stop() -> pending throttle timer must be cleared.
    sock.emitJSON({ type: 'SPEAKING_START', request_id: id2 });
    sock.emitMessage(new ArrayBuffer(4));
    env.advanceNow(10);
    sock.emitMessage(new ArrayBuffer(4)); // schedules 120ms throttle timer
    assert.ok([...env.timers.values()].some((t) => t.delay === 120));
    env.voice.stop();
    assert.equal([...env.timers.values()].some((t) => t.delay === 120), false, 'emitState must clear pending throttle timer');
  });
});
