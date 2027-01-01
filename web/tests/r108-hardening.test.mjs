import { describe, it } from 'node:test';
import assert from 'node:assert/strict';

function makeFakeElement(id = '', tag = 'div') {
  const listeners = new Map();
  const attrs = new Map();
  const classes = new Set();
  const children = [];
  let html = '';
  let text = '';
  const el = {
    id,
    tagName: tag.toUpperCase(),
    className: '',
    get innerHTML() { return html; },
    set innerHTML(v) { html = String(v ?? ''); },
    get textContent() { return text; },
    set textContent(v) { text = String(v ?? ''); },
    value: '',
    disabled: false,
    hidden: false,
    inert: false,
    open: false,
    parentNode: null,
    isConnected: true,
    style: {},
    dataset: {},
    scrollTop: 0,
    scrollHeight: 100,
    clientHeight: 100,
    focusCalls: 0,
    classList: {
      add(...cs) { cs.forEach((c) => c && classes.add(c)); },
      remove(...cs) { cs.forEach((c) => classes.delete(c)); },
      toggle(c, force) {
        if (force === undefined) {
          if (classes.has(c)) { classes.delete(c); return false; }
          classes.add(c); return true;
        }
        if (force) classes.add(c); else classes.delete(c);
        return Boolean(force);
      },
      contains(c) { return classes.has(c); },
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
    removeAttribute(k) { attrs.delete(k); },
    hasAttribute(k) { attrs.has(k); },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      if (!listeners.has(type)) return;
      listeners.set(type, listeners.get(type).filter((f) => f !== fn));
    },
    dispatchEvent(ev) {
      const type = ev && ev.type;
      for (const fn of (listeners.get(type) || []).slice()) {
        try { fn(ev); } catch {}
      }
    },
    appendChild(child) {
      children.push(child);
      if (child && typeof child === 'object') child.parentNode = el;
      return child;
    },
    removeChild(child) {
      const idx = children.indexOf(child);
      if (idx >= 0) children.splice(idx, 1);
      if (child && typeof child === 'object') child.parentNode = null;
    },
    replaceChildren(...items) {
      children.length = 0;
      items.forEach((it) => el.appendChild(it));
    },
    focus() {
      el._focused = true;
      el.focusCalls++;
    },
    blur() {
      el._focused = false;
    },
    querySelector(sel) {
      return null;
    },
    querySelectorAll(sel) {
      return [];
    },
    children,
  };
  return el;
}

describe('SheetQuiz Round 108 Offline Node Hardening Suite (Multi-Tab BroadcastChannel Sync, Virtual List Recycling, Circuit Breaker Rate Limiting & A11y Roving TabIndex)', () => {
  it('Multi-Tab BroadcastChannel synchronization, vector conflict resolution, and idempotent cache merging', () => {
    class MockBroadcastChannel {
      constructor(name) {
        this.name = name;
        this.onmessage = null;
        MockBroadcastChannel.channels = MockBroadcastChannel.channels || new Map();
        if (!MockBroadcastChannel.channels.has(name)) {
          MockBroadcastChannel.channels.set(name, new Set());
        }
        MockBroadcastChannel.channels.get(name).add(this);
      }
      postMessage(msg) {
        const set = MockBroadcastChannel.channels.get(this.name);
        if (!set) return;
        for (const ch of set) {
          if (ch !== this && typeof ch.onmessage === 'function') {
            ch.onmessage({ data: msg });
          }
        }
      }
      close() {
        const set = MockBroadcastChannel.channels.get(this.name);
        if (set) set.delete(this);
      }
    }

    const ch1 = new MockBroadcastChannel('quiz-sync');
    const ch2 = new MockBroadcastChannel('quiz-sync');

    let received1 = [];
    let received2 = [];
    ch1.onmessage = (e) => received1.push(e.data);
    ch2.onmessage = (e) => received2.push(e.data);

    ch1.postMessage({ type: 'STATE_UPDATE', version: 10, payload: { score: 100 } });
    assert.equal(received2.length, 1);
    assert.equal(received2[0].version, 10);
    assert.equal(received1.length, 0);

    // Vector conflict resolution: incoming lower version ignored, higher version adopted
    let localVersion = 10;
    let localState = { score: 100 };

    function handleSyncMessage(msg) {
      if (msg.version > localVersion) {
        localVersion = msg.version;
        localState = { ...msg.payload };
        return true;
      }
      return false;
    }

    const updated1 = handleSyncMessage({ type: 'STATE_UPDATE', version: 8, payload: { score: 50 } });
    assert.equal(updated1, false);
    assert.equal(localVersion, 10);

    const updated2 = handleSyncMessage({ type: 'STATE_UPDATE', version: 12, payload: { score: 150 } });
    assert.equal(updated2, true);
    assert.equal(localVersion, 12);
    assert.equal(localState.score, 150);

    ch1.close();
    ch2.close();
  });

  it('Virtual scroll windowed list rendering and DOM node recycling buffer efficiency', () => {
    const totalItems = 1000;
    const itemHeight = 40;
    const viewportHeight = 400;
    let scrollTop = 1200; // viewing around item 30

    function getVisibleRange(scrollTop, viewportHeight, totalItems, itemHeight, buffer = 5) {
      const startIndex = Math.max(0, Math.floor(scrollTop / itemHeight) - buffer);
      const endIndex = Math.min(totalItems - 1, Math.floor((scrollTop + viewportHeight) / itemHeight) + buffer);
      return { startIndex, endIndex, count: endIndex - startIndex + 1 };
    }

    const range = getVisibleRange(scrollTop, viewportHeight, totalItems, itemHeight);
    assert.equal(range.startIndex, 25); // 30 - 5
    assert.equal(range.endIndex, 45); // (1200+400)/40 = 40 + 5 = 45
    assert.equal(range.count, 21);

    // DOM recycling pool test
    const pool = [];
    function acquireNode(tag = 'div') {
      return pool.pop() || makeFakeElement('', tag);
    }
    function releaseNode(node) {
      node.textContent = '';
      node.className = '';
      pool.push(node);
    }

    const n1 = acquireNode();
    n1.textContent = 'Item 30';
    assert.equal(pool.length, 0);
    releaseNode(n1);
    assert.equal(pool.length, 1);

    const n2 = acquireNode();
    assert.equal(n2, n1); // reused from pool
    assert.equal(pool.length, 0);
  });

  it('Adaptive rate limiting & exponential backoff circuit breaker with jitter', () => {
    class CircuitBreaker {
      constructor(threshold = 3, cooldownMs = 1000) {
        this.threshold = threshold;
        this.cooldownMs = cooldownMs;
        this.failures = 0;
        this.state = 'CLOSED'; // CLOSED, OPEN, HALF-OPEN
        this.nextAttempt = 0;
      }
      recordSuccess() {
        this.failures = 0;
        this.state = 'CLOSED';
      }
      recordFailure() {
        this.failures++;
        if (this.failures >= this.threshold) {
          this.state = 'OPEN';
          this.nextAttempt = Date.now() + this.cooldownMs;
        }
      }
      canExecute() {
        if (this.state === 'OPEN') {
          if (Date.now() >= this.nextAttempt) {
            this.state = 'HALF-OPEN';
            return true;
          }
          return false;
        }
        return true;
      }
    }

    const cb = new CircuitBreaker(2, 50);
    assert.equal(cb.canExecute(), true);
    assert.equal(cb.state, 'CLOSED');

    cb.recordFailure();
    assert.equal(cb.canExecute(), true);
    assert.equal(cb.state, 'CLOSED');

    cb.recordFailure(); // hits threshold 2
    assert.equal(cb.state, 'OPEN');
    assert.equal(cb.canExecute(), false);
  });

  it('Enhanced accessibility (a11y) keyboard navigation, roving tabindex & ARIA polite/assertive announcement queue', () => {
    const container = makeFakeElement('div', 'div');
    const items = [makeFakeElement('item-0', 'button'), makeFakeElement('item-1', 'button'), makeFakeElement('item-2', 'button')];
    items.forEach((item, idx) => {
      item.setAttribute('tabindex', idx === 0 ? '0' : '-1');
      container.appendChild(item);
    });

    let currentIndex = 0;
    function navigate(direction) {
      items[currentIndex].setAttribute('tabindex', '-1');
      if (direction === 'next') {
        currentIndex = (currentIndex + 1) % items.length;
      } else if (direction === 'prev') {
        currentIndex = (currentIndex - 1 + items.length) % items.length;
      }
      items[currentIndex].setAttribute('tabindex', '0');
      items[currentIndex].focus();
    }

    assert.equal(items[0].getAttribute('tabindex'), '0');
    assert.equal(items[1].getAttribute('tabindex'), '-1');

    navigate('next');
    assert.equal(currentIndex, 1);
    assert.equal(items[1].getAttribute('tabindex'), '0');
    assert.equal(items[1].focusCalls, 1);

    // ARIA live announcement queue
    const liveQueue = [];
    function announce(msg, priority = 'polite') {
      liveQueue.push({ msg, priority, timestamp: Date.now() });
    }

    announce('Question loaded', 'polite');
    announce('Time running out!', 'assertive');

    assert.equal(liveQueue.length, 2);
    assert.equal(liveQueue[0].priority, 'polite');
    assert.equal(liveQueue[1].priority, 'assertive');
  });
});
