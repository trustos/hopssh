// When the running desktop app re-checks for a signed update, and whether its
// banner shows. Pure functions with no imports, so they are tested without a
// WebView (tests/update-schedule.test.mjs).

/** How often the app looks at the clock while it keeps running.
 *
 * The six hours are measured in wall-clock time (Date.now()), not with a
 * six-hour timer: a monotonic timer counts only awake time on a Mac that sleeps
 * (docs/wiki/decisions/phase-s-renewal-ticker.md), and a hidden window may slow
 * its timers (stores.svelte.ts). A laptop that sleeps nightly would then almost
 * never reach six hours of timer time. A short tick that reads Date.now() does. */
export const UPDATE_CHECK_TICK_MS = 15 * 60 * 1000;

/** Re-check at least this often: six hours of wall clock since the last one. */
export const UPDATE_CHECK_INTERVAL_MS = 6 * 60 * 60 * 1000;

/** Compare semver-like tags. Returns true if `latest` > `current`. */
export function isNewer(current: string | null, latest: string | null): boolean {
  if (!current || !latest) return false;
  const norm = (s: string) => s.replace(/^v/, '').split(/[.-]/).map((p) => Number(p) || 0);
  const a = norm(current);
  const b = norm(latest);
  for (let i = 0; i < Math.max(a.length, b.length); i++) {
    const av = a[i] ?? 0;
    const bv = b[i] ?? 0;
    if (bv > av) return true;
    if (bv < av) return false;
  }
  return false;
}

/** Whether a check is due: none has been made yet, or six hours of wall clock
 *  have passed since the last one. `lastCheckAt` is an epoch-ms stamp from
 *  Date.now(). A stamp later than now means the clock went back (set by hand,
 *  or corrected after a dead battery): the check is due now, not after the
 *  difference. */
export function checkDue(lastCheckAt: number | null, now: number): boolean {
  if (lastCheckAt === null || now < lastCheckAt) return true;
  return now - lastCheckAt >= UPDATE_CHECK_INTERVAL_MS;
}

/** The stamp a check leaves for checkDue. A check that failed (the network was
 *  down, the control plane was not answering) is due again one tick on, so a
 *  look made while offline is retried within about fifteen minutes, not six
 *  hours later. A check that answered is due six hours on. */
export function checkStamp(failed: boolean, now: number): number {
  return failed ? now - UPDATE_CHECK_INTERVAL_MS + UPDATE_CHECK_TICK_MS : now;
}

/** Whether the updater banner shows for `version`: not for a version the user
 *  dismissed it for, and again once a newer one is offered. */
export function shouldShowUpdateBanner(
  version: string | null,
  dismissed: string | null
): boolean {
  if (!version) return false;
  if (dismissed === null) return true;
  return isNewer(dismissed, version);
}
