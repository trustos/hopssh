// Tauri auto-update glue.
//
// Two paths coexist:
//   1. Tauri plugin-updater (signed-update path) — requires a real pubkey
//      in tauri.conf.json. Fires once on app start; swallows errors.
//   2. Manual check via the /version endpoint of the control plane the
//      desktop is enrolled with — works without signing infrastructure.
//      User-driven from Settings.
//
// Until the signing keypair lands, path 2 is the load-bearing one. The
// install step runs the installer of that same control plane (macOS) or
// opens its /download page, so a self-hosted desktop never reaches for
// hopssh.com. hopssh.com is the fallback when no enrollment exists.
//
// In dev/non-Tauri mode both paths no-op.

import { agent } from './stores.svelte';

const isTauri = typeof window !== 'undefined' && '__TAURI_INTERNALS__' in window;
const HOSTED_CONTROL_PLANE = 'https://hopssh.com';

/** The control plane this desktop is enrolled with: the first enrollment's
 *  endpoint, else hopssh.com. Update checks and installs use it. */
export function updateEndpoint(
  status: { enrollments: { endpoint: string }[] } | null | undefined
): string {
  const first = status?.enrollments.find((e) => e.endpoint.trim() !== '');
  return first ? first.endpoint : HOSTED_CONTROL_PLANE;
}

/** Whether the plugin's automatic check may run. The plugin reads hopssh's own
 *  release feed, so only a desktop enrolled to hopssh.com (or to none) asks it.
 *  A self-hosted desktop checks its own control plane from Settings instead.
 *  Until the enrollment is known (no status yet), the feed is not asked either. */
export function pluginCheckAllowed(
  status: { enrollments: { endpoint: string }[] } | null | undefined
): boolean {
  if (!status) return false;
  return updateEndpoint(status).replace(/\/+$/, '') === HOSTED_CONTROL_PLANE;
}

let pending: { version: string; install: () => Promise<void> } | null = null;

// Reactive state for the manual-check UI in Settings.
export const updateState = $state<{
  checking: boolean;
  current: string | null;     // .app's version, fetched once
  latest: string | null;      // release an update installs (/version "desktop", this platform)
  error: string | null;
  lastCheckedAt: number | null;
}>({
  checking: false,
  current: null,
  latest: null,
  error: null,
  lastCheckedAt: null,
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

export async function checkForUpdate(): Promise<void> {
  if (!isTauri) return;
  if (!pluginCheckAllowed(agent.status)) return;
  try {
    const mod = await import('@tauri-apps/plugin-updater');
    const update = await mod.check();
    if (!update) return;
    pending = {
      version: update.version,
      install: async () => {
        await update.downloadAndInstall();
        // Tauri restarts the app on success; if it returns, surface
        // a banner to prompt manual relaunch.
        const { relaunch } = await import('@tauri-apps/plugin-process').catch(() => ({ relaunch: null }));
        if (relaunch) await relaunch();
      }
    };
    agent.banners = [
      ...agent.banners,
      {
        id: -1, // negative IDs reserved for the updater banner so it stays unique
        kind: 'info',
        title: `Update available: v${update.version}`,
        detail: 'Click to download and restart. Install at your convenience.',
        dismissAt: 0
      }
    ];
  } catch (e) {
    console.warn('updater check failed:', e);
  }
}

export async function installPendingUpdate(): Promise<void> {
  if (!pending) return;
  await pending.install();
}

export function pendingUpdateVersion(): string | null {
  return pending?.version ?? null;
}
