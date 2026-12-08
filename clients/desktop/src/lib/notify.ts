// The app's OS notifications: feeds each status report to notificationsFor
// (device-status.ts) and posts what it calls for. The OS calls are passed in,
// so frontend/tests/desktop-status.test.mjs runs this with fakes.

import { newNotifyWatch, notificationsFor } from './device-status';
import type { LocalStatus } from './local-api';

export interface NotifySink {
  /** Whether the OS lets the app post notifications. */
  granted(): Promise<boolean>;
  /** Asks the OS; "granted" when it may. */
  request(): Promise<string>;
  send(note: { title: string; body: string }): void;
}

/**
 * Returns the function stores.svelte.ts calls with every status report.
 * Permission is asked once, at the first note (nothing is asked while there is
 * nothing to say); a refusal holds for the session. A failing OS loses the
 * note, never the window: the window and the tray still say it.
 */
export function makeNotifier(sink: NotifySink, now: () => number = Date.now) {
  let watch = newNotifyWatch();
  let allowed: boolean | null = null;
  return async (status: Pick<LocalStatus, 'enrollments'> | null): Promise<void> => {
    const r = notificationsFor(watch, status, now());
    watch = r.watch;
    if (r.notes.length === 0) return;
    try {
      if (allowed === null) allowed = (await sink.granted()) || (await sink.request()) === 'granted';
      if (!allowed) return;
      for (const n of r.notes) sink.send(n);
    } catch {
      // The OS refused or failed; the window and the tray still say it.
    }
  };
}
