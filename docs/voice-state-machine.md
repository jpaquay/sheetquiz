# Voice Bridge State Machine

The full-duplex Gemini Live (`gemini-4-live`) voice bridge in [`internal/voice/`](../internal/voice/) enforces a deterministic, mutex-guarded lifecycle state machine with monotonic epoch fencing, bounded backpressure-safe audio buffering, and `< 150ms` interrupt flush semantics.

## State Diagram

```mermaid
stateDiagram-v2
    [*] --> idle
    idle --> speaking : "Speak() connected"
    idle --> resuming : "Speak() with resumeHandle"
    idle --> interrupted : "Stop()"
    idle --> reconnecting : "Transient dial failure"
    idle --> error : "Non-retryable error"
    idle --> closed : "Close()"

    speaking --> idle : "TURN_COMPLETE / clean EOF"
    speaking --> interrupted : "Stop() / barge-in / upstream interrupted"
    speaking --> reconnecting : "goAway / stale write retry"
    speaking --> resuming : "Resume with handle"
    speaking --> error : "Upstream / write error"
    speaking --> closed : "Close()"

    interrupted --> idle : "audioCh drained"
    interrupted --> speaking : "New turn started"
    interrupted --> resuming : "Resume handle available"
    interrupted --> reconnecting : "Retry after interrupt"
    interrupted --> error : "Non-retryable error"
    interrupted --> closed : "Close()"

    reconnecting --> resuming : "Retry with resumeHandle"
    reconnecting --> speaking : "Reconnect succeeded"
    reconnecting --> interrupted : "Stop() during backoff"
    reconnecting --> idle : "Canceled / EOF"
    reconnecting --> error : "Retry budget exhausted"
    reconnecting --> closed : "Close()"

    resuming --> speaking : "Resume succeeded"
    resuming --> reconnecting : "Resume attempt failed"
    resuming --> interrupted : "Stop() during resume"
    resuming --> idle : "Canceled / EOF"
    resuming --> error : "Retry budget exhausted"
    resuming --> closed : "Close()"

    error --> idle : "Stop() / reset"
    error --> speaking : "Fresh Speak()"
    error --> resuming : "Retry with handle"
    error --> reconnecting : "Retry dial"
    error --> closed : "Close()"

    closed --> [*]
```

## Transition Table

| From | Allowed Next States | Notes |
| --- | --- | --- |
| `idle` | `speaking`, `interrupted`, `reconnecting`, `resuming`, `error`, `closed` | Initial state after bridge construction. |
| `speaking` | `idle`, `interrupted`, `reconnecting`, `resuming`, `error`, `closed` | Active upstream narration turn. |
| `interrupted` | `idle`, `speaking`, `reconnecting`, `resuming`, `error`, `closed` | Draining outbound `audioCh` and fencing superseded epoch. |
| `reconnecting` | `resuming`, `speaking`, `interrupted`, `idle`, `error`, `closed` | Bounded exponential backoff between transient dial attempts. |
| `resuming` | `speaking`, `reconnecting`, `interrupted`, `idle`, `error`, `closed` | Re-establishing upstream session using `sessionResumption.handle`. |
| `error` | `idle`, `speaking`, `reconnecting`, `resuming`, `closed` | Reached on non-retryable Gemini API error or exhausted retry budget; `Stop()` resets to `idle`. |
| `closed` | *(none)* | Terminal guard; all outbound transitions are rejected and increment `InvalidTransitions`. |

Self-transitions are idempotent no-ops. All state changes flow through `upstreamBridge.transitionLocked` under `b.mu` and are inspectable via `State()`, `Metrics()`, and `Transitions()`.

## Backpressure & Control-Frame Priority

- **Control channel (`ctrlCh`, cap 64):** Carries `STATUS`, `SPEAKING_START`, `TURN_COMPLETE`, `INTERRUPTED`, and `ERROR`. The WebSocket writer loop strictly drains `ctrlCh` ahead of `audioCh`, and `sendControlFrame` never drops control frames when `audioCh` is full.
- **Audio channel (`audioCh`, cap 256):** Carries binary PCM16 frames and `TRANSCRIPT` text frames. When `audioCh` is full, `sendAudioFrameForEpoch` performs a **non-blocking oldest-frame eviction** under `b.mu` and enqueues the newest frame, preventing unbounded memory growth and shutdown deadlocks while incrementing `EvictedAudioFrames` and `DroppedAudioFrames`.
- **Stale-epoch fencing:** Every upstream reader goroutine tags outbound audio/transcript frames with its connection `epoch`. Any frame whose `epoch != b.epoch` is dropped immediately and increments `StaleFramesDropped`.

## `< 150ms` Interrupt Flush Contract

`DefaultInterruptFlushSLA` is `150ms`. On `Stop()` or barge-in (`Speak()` superseding an active turn):

1. Under `b.mu`, `epoch` is incremented, `turnActive` is cleared, `activeDialCancel` is captured, and state transitions through `interrupted`.
2. `drainAudioQueueLocked()` drains all queued outbound frames from `audioCh` in a non-blocking loop while still holding `b.mu`, preventing concurrent writers from interleaving stale frames.
3. Drain count and duration are recorded in `DrainedAudioFrames` and `LastInterruptFlush`.
4. Outside `b.mu`, any in-flight dial context is canceled, the superseded upstream WebSocket is closed, and `INTERRUPTED` is delivered on `ctrlCh`.

## Reconnect & Backoff Policy

- Transient dial/setup failures retry up to `MaxReconnectAttempts` (default `3`) using capped exponential backoff (`ReconnectBaseBackoff` = `150ms`, `ReconnectMaxBackoff` = `2s`).
- When a `resumeHandle` is available for the same language/voice, attempts transition through `resuming` and include `sessionResumption.handle` in the setup payload.
- Non-retryable Gemini API error payloads (`geminiAPIError`) fast-fail immediately to `error` without consuming retries.
- `Config.Clock` and `Config.Sleep` are injectable so unit tests verify retry bounds and backoff schedules deterministically with zero real sleeps.
- Context cancellation or `Stop()` cancels the active dial/backoff sleep immediately and exits with zero goroutine leaks.

## Web Client Alignment (`web/voice.js`)

- Tracks `utteranceEpoch` and `activeAudioEpoch` to fence late binary PCM chunks, `SPEAKING_START`, `TRANSCRIPT`, `INTERRUPTED`, `TURN_COMPLETE`, and delayed `AudioBufferSourceNode.onended` callbacks belonging to superseded turns.
- `stop()` is idempotent, cancels queued Web Audio sources cleanly (including safe handling when `AudioContext.state === 'closed'`), resets `pcmCarryByte` and `nextPlayTime`, clears pending turn timers, and sends `STOP` only when `WebSocket.OPEN`.
- Unexpected WebSocket closes fall back to browser TTS when eligible, emit `sq:voicefinished` (`reason: 'error'`) when mid-speech so host timers never stall, and schedule bounded exponential reconnect attempts (capped at 3) with zero unhandled promise rejections.
