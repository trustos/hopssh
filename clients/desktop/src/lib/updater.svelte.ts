// Update glue.
//
// Two paths:
//   1. Signed in-app update. Rust (desktop_update_check, desktop_update_install)
//      asks the control plane this desktop is enrolled with for a release, and
//      installs it once its signature checks out against the key compiled in
//      from updater.pub. It is served only when that key is compiled in and the
//      control plane is https. The launch check, the periodic re-check while the
//      app keeps running, and Settings use it, through checkSignedUpdate, so
//      that the banner and Settings follow one answer.
//   2. Manual check via the /version endpoint (check_remote_version), user-driven
//      from Settings. It only says what is newer.
//
// An app with the key, on an https control plane, takes only signed updates: when
// none is offered, Settings points to the download page. Only without the key or
// on plain http does Install run the control plane's installer (install_update).
// A self-hosted desktop never reaches for hopssh.com; hopssh.com is the fallback
// when no enrollment exists.
//
// In dev/non-Tauri mode all of this no-ops.

import { agent } from './stores.svelte';
import {
  checkDue,
  checkStamp,
  shouldShowUpdateBanner,
  UPDATE_CHECK_TICK_MS
} from './update-schedule';

// Settings compares versions with isNewer; it lives with the other pure
// decisions in update-schedule.ts and is re-exported here.
export { isNewer } from './update-schedule';

const isTauri = typeof window !== 'undefined' && '__TAURI_INTERNALS__' in window;
const HOSTED_CONTROL_PLANE = 'https://hopssh.com';

/** What desktop_update_check returns (src-tauri, DesktopUpdateCheck). */
export type DesktopUpdateCheck = { inApp: boolean; version: string | null; error: string | null };

/** The control plane this desktop is enrolled with: the first enrollment's
 *  endpoint, else hopssh.com. Update checks and installs use it. */
export function updateEndpoint(
  status: { enrollments: { endpoint: string }[] } | null | undefined
): string {
  const first = status?.enrollments.find((e) => e.endpoint.trim() !== '');
  return first ? first.endpoint : HOSTED_CONTROL_PLANE;
}

let pending: { version: string } | null = null;

// The re-check while the app keeps running. lastCheckAt is an epoch-ms stamp of
// the last check, set by checkStamp (Date.now(), so it also counts the hours a
// Mac spent asleep); inFlight is the check running now, and there is at most
// one; dismissedVersion is the version whose banner the user dismissed, so a
// later check does not bring it back.
let lastCheckAt: number | null = null;
let inFlight: Promise<string | null> | null = null;
let dismissedVersion: string | null = null;
let tickTimer: number | null = null;

// Reactive state for the manual-check UI in Settings.
export const updateState = $state<{
  checking: boolean;
  current: string | null;     // .app's version, fetched once
  latest: string | null;      // release an update installs (/version "desktop", this platform)
  error: string | null;
  lastCheckedAt: number | null;
  inApp: boolean | null;      // Install takes the signed in-app update (an update is offered); null until asked
  signed: boolean | null;     // the app takes only signed updates from this control plane; null until asked
  signedError: string | null; // why the last check for a signed update failed
}>({
  checking: false,
  current: null,
  latest: null,
  error: null,
  lastCheckedAt: null,
  inApp: null,
  signed: null,
  signedError: null,
});

/** Read the .app's bundled version from Tauri. Returns null in dev. */
export async function appVersion(): Promise<string | null> {
  if (!isTauri) return null;
  try {
    const { getVersion } = await import('@tauri-apps/api/app');
    return await getVersion();
  } catch {
    return null;
  }
}

/** User-triggered check from Settings. Updates `updateState` reactively.
 *
 * Routes through a Rust Tauri command (`check_remote_version`) rather
 * than `fetch()` from the WebView because hopssh.com's `/version`
 * endpoint doesn't include `Access-Control-Allow-Origin: tauri://localhost`
 * in its response — the WebView blocks the response body even on a
 * 200 OK, surfacing as "Load failed" with no diagnostic. The Rust
 * client has no CSP / CORS gate. Browser-side dev (no Tauri runtime)
 * keeps the original `fetch` path so testing works on plain Vite.
 */
export async function manualCheck(): Promise<void> {
  updateState.checking = true;
  updateState.error = null;
  try {
    if (updateState.current === null) {
      updateState.current = await appVersion();
    }
    let latest: string;
    const endpoint = updateEndpoint(agent.status);
    if (isTauri) {
      const { invoke } = await import('@tauri-apps/api/core');
      latest = await invoke<string>('check_remote_version', { endpoint });
    } else {
      const r = await fetch(`${endpoint}/version`, { cache: 'no-store' });
      if (!r.ok) throw new Error(`HTTP ${r.status}`);
      const json = (await r.json()) as { version?: string };
      latest = json.version ?? '';
    }
    updateState.latest = latest || null;
    // A manual check is a check too: checkSignedUpdate stamps lastCheckAt.
    if (isTauri) await checkSignedUpdate();
    updateState.lastCheckedAt = Date.now();
  } catch (e: unknown) {
    updateState.error = e instanceof Error ? e.message : String(e);
  } finally {
    updateState.checking = false;
  }
}

/** Open the /download page of the control plane this desktop is enrolled
 *  with (hopssh.com when none) in the user's default browser. */
export async function openInstallPage(): Promise<void> {
  const url = `${updateEndpoint(agent.status)}/download`;
  if (!isTauri) {
    window.open(url, '_blank');
    return;
  }
  const { openUrl } = await import('@tauri-apps/plugin-opener');
  await openUrl(url);
}

/** The launch check (App.svelte, ten seconds after start) and the re-checks
 *  while the app keeps running (startPeriodicUpdateCheck). Nobody is asked until
 *  the enrollment is known, because the control plane is not known before then.
 *  A check is made only when one is due: six hours of wall clock since the last.
 *  Nothing installs: the banner and the click stay. */
export async function checkForUpdate(): Promise<void> {
  if (!isTauri) return;
  if (!agent.status) return;
  if (!checkDue(lastCheckAt, Date.now())) return;
  await checkSignedUpdate();
}

/** A look at the clock, from the tick and from the window's focus or
 *  visibility. Each look checks only when one is due, so a Mac that sleeps
 *  still gets its check six hours of wall clock after the last. */
function lookAgain(): void {
  void checkForUpdate();
}

function onVisibilityChange(): void {
  if (document.visibilityState === 'visible') lookAgain();
}

/** Starts the re-checks: a tick every fifteen minutes, and a look when the
 *  window regains focus or becomes visible. Nothing installs. */
export function startPeriodicUpdateCheck(): void {
  if (!isTauri || tickTimer !== null) return;
  tickTimer = window.setInterval(lookAgain, UPDATE_CHECK_TICK_MS);
  window.addEventListener('focus', lookAgain);
  document.addEventListener('visibilitychange', onVisibilityChange);
}

export function stopPeriodicUpdateCheck(): void {
  if (tickTimer !== null) window.clearInterval(tickTimer);
  tickTimer = null;
  window.removeEventListener('focus', lookAgain);
  document.removeEventListener('visibilitychange', onVisibilityChange);
}

/** The user dismissed the updater's banner. The version it offered does not
 *  bring it back on a later check; a newer one shows it again. */
export function dismissUpdateBanner(): void {
  // Only the offer itself is silenced. A banner that became an error (the
  // install failed) is not an offer the user turned down: dismissing it keeps
  // the version offered, so the next check brings it back.
  const offer = agent.banners.find((b) => b.id === -1);
  if (offer && offer.kind === 'info') dismissedVersion = pending?.version ?? null;
  agent.banners = agent.banners.filter((b) => b.id !== -1);
}

/** Asks the control plane this desktop is enrolled with for a signed update
 *  (desktop_update_check) and records the answer: whether this app takes only
 *  signed updates from it, what is offered, and the banner's update. Rust keeps
 *  the update of the last clean answer for desktop_update_install. A clean answer
 *  that offers none takes the banner down; a failed one leaves the offer as it
 *  was. Returns the version a clean answer offers, or null.
 *
 *  Every check comes through here, so each one stamps lastCheckAt (the manual
 *  ones too), and one runs at a time: a call made during a check gets its answer. */
export function checkSignedUpdate(): Promise<string | null> {
  if (!inFlight) {
    inFlight = askSignedUpdate().finally(() => {
      inFlight = null;
    });
  }
  return inFlight;
}

async function askSignedUpdate(): Promise<string | null> {
  let check: DesktopUpdateCheck | null = null;
  try {
    const { invoke } = await import('@tauri-apps/api/core');
    check = await invoke<DesktopUpdateCheck>('desktop_update_check', {
      endpoint: updateEndpoint(agent.status)
    });
  } catch (e) {
    // The endpoint was refused: install_update refuses it too.
    console.warn('updater check failed:', e);
  }
  updateState.signed = check?.inApp ?? false;
  updateState.signedError = check?.error ?? null;
  // A failed check says nothing about the release: the offer, its banner and
  // Rust's copy of it stay until a clean answer replaces them, and the next
  // look retries soon.
  if (check === null || check.error !== null) {
    lastCheckAt = checkStamp(true, Date.now());
    return null;
  }
  lastCheckAt = checkStamp(false, Date.now());
  const version = check.version;
  updateState.inApp = version !== null;
  pending = version ? { version } : null;
  // The banner follows a clean answer: it goes when none is offered, and shows
  // for an offer the user has not dismissed.
  agent.banners = agent.banners.filter((b) => b.id !== -1);
  if (version && shouldShowUpdateBanner(version, dismissedVersion)) {
    agent.banners = [
      ...agent.banners,
      {
        id: -1, // negative IDs reserved for the updater banner so it stays unique
        kind: 'info',
        title: `Update available: v${version}`,
        detail: 'Click to download and restart. Install at your convenience.',
        dismissAt: 0
      }
    ];
  }
  return version;
}

/** The banner's Install: installs the update the last clean answer offered. The
 *  app restarts itself when the install is done. It does not wait for a check
 *  in flight: a stalled check must not hold the button in "Installing…". */
export async function installPendingUpdate(): Promise<void> {
  if (!pending) return;
  const { invoke } = await import('@tauri-apps/api/core');
  await invoke('desktop_update_install');
}

/** Whether an update the last clean answer offered is waiting, even when the
 *  check that just ran failed. Settings' Install must agree with the banner's:
 *  a failed check leaves the offer standing, so it installs it too. */
export function hasPendingUpdate(): boolean {
  return pending !== null;
}

export function pendingUpdateVersion(): string | null {
  return pending?.version ?? null;
}
