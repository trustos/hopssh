// Update glue.
//
// Two paths:
//   1. Signed in-app update. Rust (desktop_update_check, desktop_update_install)
//      asks the control plane this desktop is enrolled with for a release, and
//      installs it once its signature checks out against the key compiled in
//      from updater.pub. It is served only when that key is compiled in and the
//      control plane is https. The launch check and Settings use it, through
//      checkSignedUpdate, so that the banner and Settings follow one answer.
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

/** The launch check (App.svelte, ten seconds after start). It asks the control
 *  plane this desktop is enrolled with, through Rust. Nobody is asked until the
 *  enrollment is known, because the control plane is not known before then. */
export async function checkForUpdate(): Promise<void> {
  if (!isTauri) return;
  if (!agent.status) return;
  const version = await checkSignedUpdate();
  if (!version) return;
  agent.banners = [
    ...agent.banners.filter((b) => b.id !== -1),
    {
      id: -1, // negative IDs reserved for the updater banner so it stays unique
      kind: 'info',
      title: `Update available: v${version}`,
      detail: 'Click to download and restart. Install at your convenience.',
      dismissAt: 0
    }
  ];
}

/** Asks the control plane this desktop is enrolled with for a signed update
 *  (desktop_update_check) and records the answer: whether this app takes only
 *  signed updates from it, what is offered, and the banner's update. Rust keeps
 *  only the last answer's update for desktop_update_install, so the banner goes
 *  when an answer offers none. Returns the version offered, or null. */
export async function checkSignedUpdate(): Promise<string | null> {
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
  const version = check?.version ?? null;
  updateState.inApp = version !== null;
  pending = version ? { version } : null;
  if (!pending) agent.banners = agent.banners.filter((b) => b.id !== -1);
  return version;
}

/** The banner's Install: installs the update the launch check found. The app
 *  restarts itself when the install is done. */
export async function installPendingUpdate(): Promise<void> {
  if (!pending) return;
  const { invoke } = await import('@tauri-apps/api/core');
  await invoke('desktop_update_install');
}

export function pendingUpdateVersion(): string | null {
  return pending?.version ?? null;
}
