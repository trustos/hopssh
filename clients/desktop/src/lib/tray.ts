// Keeps the tray (icon, tooltip, menu lines) in step with the window.
// Tested by frontend/tests/desktop-status.test.mjs with a fake clock.

import type { LocalStatus } from './local-api';
import { AGENT_DOWN_MS, trayView } from './device-status';

export type TrayView = ReturnType<typeof trayView>;

/** Where a view goes: the three Tauri calls in the app, an array in tests. */
export interface TraySink {
  show(v: TrayView): unknown;
}

export interface Timers {
  set(fn: () => void, ms: number): unknown;
  clear(id: unknown): void;
}

// Wrapped: a browser's setTimeout called as a method of another object
// throws "Illegal invocation".
const realTimers: Timers = {
  set: (fn, ms) => setTimeout(fn, ms),
  clear: (id) => clearTimeout(id as ReturnType<typeof setTimeout>),
};

/**
 * Called with every report (agentDownSinceMs null) and every failed try to
 * reach the agent (agentDownSinceMs: since when it does not answer). The
 * tries come on a backoff, 0.5 s doubling to 10 s, so the one after the
 * moment the window turns to "hopssh isn't running" (AGENT_DOWN_MS) can be
 * 5 to 8 s late: a timer looks again at that moment. Any later call cancels
 * it, so a report that comes first keeps the tray as it is. Never more than
 * 10 s away: with the clock set back, the moment could be weeks off, and a
 * delay past 2^31 ms fires at once, again and again.
 */
export function makeTraySync(sink: TraySink, now: () => number = Date.now, timers: Timers = realTimers) {
  let pending: unknown = undefined;
  const sync = (s: Pick<LocalStatus, 'enrollments'> | null, agentDownSinceMs: number | null): unknown => {
    if (pending !== undefined) {
      timers.clear(pending);
      pending = undefined;
    }
    const t = now();
    if (agentDownSinceMs !== null && t - agentDownSinceMs < AGENT_DOWN_MS) {
      pending = timers.set(() => {
        pending = undefined;
        sync(s, agentDownSinceMs);
      }, Math.min(agentDownSinceMs + AGENT_DOWN_MS - t, AGENT_DOWN_MS));
    }
    return sink.show(trayView(s, agentDownSinceMs, t));
  };
  return sync;
}
