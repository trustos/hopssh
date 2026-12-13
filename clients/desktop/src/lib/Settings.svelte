<script lang="ts">
  import { invoke } from '@tauri-apps/api/core';
  import { onMount } from 'svelte';
  import { agent } from './stores.svelte';
  import { local } from './local-api';
  import { networkLine } from './device-status';
  import {
    appVersion,
    checkSignedUpdate,
    hasPendingUpdate,
    isNewer,
    manualCheck,
    openInstallPage,
    updateEndpoint,
    updateState,
  } from './updater.svelte';

  // App.svelte passes autoCheckUpdate=true when the user opened
  // Settings via the tray's "Check for updates…" item, so we fire
  // manualCheck() on mount AND consume the flag (so subsequent
  // navigation to Settings doesn't re-fire).
  let {
    autoCheckUpdate = false,
    onAutoCheckConsumed = () => {},
    openAbout = false,
    onAboutConsumed = () => {},
  }: {
    autoCheckUpdate?: boolean;
    onAutoCheckConsumed?: () => void;
    openAbout?: boolean;
    onAboutConsumed?: () => void;
  } = $props();

  // The About panel is collapsed by default. The tray's "About hopssh"
  // sets openAbout, which expands it and scrolls it into view.
  let aboutOpen = $state(false);
  let aboutEl = $state<HTMLDetailsElement | null>(null);
  $effect(() => {
    if (!openAbout) return;
    aboutOpen = true;
    onAboutConsumed();
    // Next frame: the <details> has opened by then, so the scroll lands on it.
    requestAnimationFrame(() => aboutEl?.scrollIntoView({ block: 'start' }));
  });

  // ---- Per-network clipboard-sync toggle state (Phase L). The
  //      flag persists in enrollments.json on the agent side; the
  //      goroutine starts/stops on next agent restart in v1, so the
  //      toggle copy mentions a relaunch. ----
  let clipboardBusy = $state<string | null>(null);
  let clipboardError = $state<string | null>(null);
  let clipboardDone = $state<string | null>(null);

  async function toggleClipboardSync(name: string, current: boolean) {
    clipboardBusy = name;
    clipboardError = null;
    clipboardDone = null;
    try {
      await local.setClipboardSync(name, !current);
      clipboardDone = !current
        ? `Clipboard sync enabled for ${name}. Quit and relaunch hopssh to start the watcher.`
        : `Clipboard sync disabled for ${name}.`;
      await agent.refresh();
    } catch (e: unknown) {
      clipboardError = e instanceof Error ? e.message : String(e);
    } finally {
      clipboardBusy = null;
    }
  }

  // ---- Per-network "Block incoming" switch. Saved by the agent and
  //      applied at once to a running network; one that isn't running
  //      has it at its next start. ----
  let blockBusy = $state<string | null>(null);
  let blockError = $state<string | null>(null);
  let blockDone = $state<string | null>(null);

  async function toggleBlockIncoming(name: string, current: boolean) {
    blockBusy = name;
    blockError = null;
    blockDone = null;
    try {
      const r = await local.setBlockIncoming(name, !current);
      const what = !current
        ? `Other devices of ${name} can no longer connect to this one.`
        : `Other devices of ${name} can connect to this one again, as the network's rules allow.`;
      if (r.applied) blockDone = what;
      else blockError = `Saved, not in effect yet: ${r.error ?? 'it applies at the next start'}.`;
      await agent.refresh();
    } catch (e: unknown) {
      blockError = e instanceof Error ? e.message : String(e);
    } finally {
      blockBusy = null;
    }
  }

  // ---- Per-network "Leave" state (unchanged behavior) ----
  let leavingName = $state<string | null>(null);
  let leaveError = $state<string | null>(null);
  let leaveDone = $state<string | null>(null);
  let confirmingName = $state<string | null>(null);

  // ---- Danger zone state ----
  // Two-stage confirm pattern: first click flips to 'confirm', second
  // click commits. Mirrors the per-network Leave UX.
  let dangerConfirm = $state<'signout' | 'reset' | 'uninstall' | null>(null);
  let dangerBusy = $state<'signout' | 'reset' | 'uninstall' | null>(null);
  let dangerError = $state<string | null>(null);
  let uninstallDone = $state<string | null>(null);
  // Phase EE F5: auto-dismiss countdown after uninstall succeeds.
  // Replaces the prior UX where the rest of Settings (Preferences,
  // About, Clipboard) kept rendering above an "Uninstall complete"
  // banner — those toggles would silently no-op against a now-removed
  // agent. Better: replace the whole panel with a blocking view +
  // auto-quit so the user doesn't have to click anything.
  let uninstallCountdown = $state<number>(0);
  // Phase GG (v0.10.99): diagnostics state. diagnosticCopied flips
  // briefly to "Copied!" after the clipboard write succeeds; reset
  // after 2s so the button re-affords another copy.
  let diagnosticCopied = $state(false);
  let diagnosticError = $state<string | null>(null);

  // ---- Background-mode toggle state ----
  // Drives the "Keep connected in the background" preference. Reads runMode from
  // /local/status to infer the live state; calls convert/revert Tauri
  // commands on toggle.
  let bgConfirm = $state<'enable' | 'disable' | null>(null);
  let bgBusy = $state(false);
  let bgError = $state<string | null>(null);
  let bgDone = $state<string | null>(null);

  // ---- In-app update install state ----
  // Install takes the signed update when the control plane offers one
  // (desktop_update_install: the app checks it and restarts itself). An app
  // that takes only signed updates from this control plane (its key compiled
  // in, https) goes no further: it says why and offers the download page.
  // Otherwise Install runs the installer of that control plane: on a Mac,
  // install-mac.sh in Terminal (it asks for the admin password once, refreshes
  // the agent, replaces the .app and relaunches); elsewhere the download page.
  let updateInstalling = $state(false);
  let updateInstallError = $state<string | null>(null);
  // The host the update comes from: the enrolled control plane, or hopssh.com.
  let installHost = $derived(updateEndpoint(agent.status).replace(/^https?:\/\//, ''));

  async function installUpdateNow() {
    if (!isTauri) return;
    updateInstalling = true;
    updateInstallError = null;
    try {
      const { invoke } = await import('@tauri-apps/api/core');
      if (await checkSignedUpdate()) {
        await invoke('desktop_update_install');
        return;
      }
      // The check just failed, but an update the last clean answer offered is
      // still waiting and the banner still offers it: install it here too, so
      // the two buttons do not disagree.
      if (hasPendingUpdate()) {
        await invoke('desktop_update_install');
        return;
      }
      if (updateState.signed) {
        // Not the installer script: whoever can drop or spoil the release's
        // .sig would get a file installed that nothing signs.
        updateInstallError = updateState.signedError
          ? `Could not check for a signed update: ${updateState.signedError}`
          : 'No signed update is offered for this version yet.';
        return;
      }
      await invoke('install_update', { endpoint: updateEndpoint(agent.status) });
      // Terminal is now open running the install script. The
      // script will SIGKILL hopssh-desktop and relaunch the new
      // .app at the end. Nothing for us to do here — the next
      // time the user sees hopssh, it'll be the new version.
    } catch (e: unknown) {
      updateInstallError = e instanceof Error ? e.message : String(e);
    } finally {
      updateInstalling = false;
    }
  }

  // ---- Dock: "Keep hopssh in the Dock" (macOS) ----
  // Off by default: hopssh lives in the menu bar, and its Dock icon and
  // Cmd-Tab entry show while the window is open. On: the Dock icon stays
  // when the window is closed. Persisted in desktop-prefs.json.
  // null until the stored value loads, so the toggle does not show the
  // default for a moment before the real choice arrives.
  let keepInDock = $state<boolean | null>(null);
  let keepInDockBusy = $state(false);

  // Windows and Linux: what closing the main window does on this desktop:
  // 'tray', 'quit', or 'unknown' (the tray could not be checked, so the window
  // stays open). null until the answer arrives, so the note never states the
  // wrong one.
  let closeBehaviour = $state<string | null>(null);

  // ---- Phase Y (v0.10.90): "Open hopssh on login" toggle ----
  // When ON, the .app autostarts on macOS login (LaunchAgent file
  // registered via tauri-plugin-autostart). When the .app autostarts
  // it launches with --start-minimized, so the user sees only the
  // menu bar icon — no popped-up window. Click the icon to open the
  // window. Persists in desktop-prefs.json alongside keep_in_dock;
  // the actual on-disk state (LaunchAgent file presence) is the
  // source of truth for the toggle's display state.
  let startAtLogin = $state(false);
  let startAtLoginBusy = $state(false);

  const isTauri = typeof window !== 'undefined' && '__TAURI_INTERNALS__' in window;

  async function loadKeepInDock() {
    if (!isTauri) return;
    try {
      const { invoke } = await import('@tauri-apps/api/core');
      keepInDock = await invoke<boolean>('get_keep_in_dock');
    } catch {
      keepInDock = false;
    }
  }

  async function toggleKeepInDock() {
    if (!isTauri || keepInDock === null) return;
    keepInDockBusy = true;
    try {
      const { invoke } = await import('@tauri-apps/api/core');
      const next = !keepInDock;
      await invoke('set_keep_in_dock', { enabled: next });
      keepInDock = next;
    } finally {
      keepInDockBusy = false;
    }
  }

  async function loadClosesToTray() {
    if (!isTauri) return;
    try {
      const { invoke } = await import('@tauri-apps/api/core');
      closeBehaviour = await invoke<string>('close_behaviour');
    } catch {
      closeBehaviour = null;
    }
  }

  async function loadStartAtLogin() {
    if (!isTauri) return;
    try {
      const { invoke } = await import('@tauri-apps/api/core');
      // get_start_at_login returns the actual LaunchAgent state on
      // disk (via the autostart plugin's is_enabled), not just the
      // pref. Source of truth — if the user removed hopssh from
      // System Settings → Login Items independently, the toggle
      // shows reality the next time the panel mounts.
      startAtLogin = await invoke<boolean>('get_start_at_login');
    } catch {
      startAtLogin = false;
    }
  }

  async function toggleStartAtLogin() {
    if (!isTauri) return;
    startAtLoginBusy = true;
    try {
      const { invoke } = await import('@tauri-apps/api/core');
      const next = !startAtLogin;
      await invoke('set_start_at_login', { enabled: next });
      startAtLogin = next;
    } finally {
      startAtLoginBusy = false;
    }
  }

  // True when the agent reports it's the launchd-spawned system daemon.
  // When false, the agent is a child of the .app (bundled mode).
  let inSystemMode = $derived(agent.status?.runMode === 'system');

  // Platform gating. agent.status?.os is set by /local/status to
  // Go's runtime.GOOS — `darwin`, `linux`, `windows`. Several
  // controls below (Run-in-the-background, CLI symlink, system-mode
  // Reset/Uninstall via privileged osascript) only have macOS
  // implementations today; we hide them on non-mac so the user
  // doesn't see "macOS-only" Err strings when clicking. Cross-
  // platform alternatives (Update via browser to /download, Agent
  // logs via the OS file manager opened on the config dir) work
  // everywhere.
  let isMacOS = $derived(agent.status?.os === 'darwin');
  // Per-OS names for the tray and the login setting. macOS: the menu bar and
  // "Open at Login"; Windows: the notification area and "Open hopssh on
  // sign-in"; Linux: the tray and "Open hopssh on login".
  let osId = $derived(agent.status?.os ?? '');
  let trayPlace = $derived(
    osId === 'darwin' ? 'menu bar' : osId === 'windows' ? 'notification area' : 'tray'
  );
  let quitLabel = $derived(osId === 'windows' ? 'Exit hopssh' : 'Quit hopssh');
  let loginTitle = $derived(
    osId === 'darwin'
      ? 'Open at Login'
      : osId === 'windows'
        ? 'Open hopssh on sign-in'
        : 'Open hopssh on login'
  );

  // The current version we display is whatever the running agent is
  // reporting via /local/status — that's what's actually IN USE on
  // this device, and it's correctly baked from the git tag by both CI
  // and the dev-deploy script. Falls back to the .app's bundled
  // version (Tauri's getVersion → tauri.conf.json::version) only if
  // the agent hasn't reported yet, which itself is stale ("0.1.0"
  // until we wire automatic version-bump into release-desktop.yml).
  let displayCurrent = $derived(agent.status?.version ?? updateState.current);
  let updateAvailable = $derived(isNewer(displayCurrent, updateState.latest));
  onMount(async () => {
    if (updateState.current === null) {
      updateState.current = await appVersion();
    }
    void loadKeepInDock();
    void loadClosesToTray();
    void loadStartAtLogin();
    if (autoCheckUpdate) {
      // User came in via the tray's "Check for updates…" — fire the
      // check immediately so they see the result without an extra
      // click. Mark consumed so future Settings opens don't re-fire.
      onAutoCheckConsumed();
      void manualCheck();
    }
  });

  async function doLeave(name: string) {
    leavingName = name;
    leaveError = null;
    try {
      const r = await local.leave(name);
      leaveDone = `Left ${r.removed}.`;
      await agent.refresh();
    } catch (e: unknown) {
      leaveError = e instanceof Error ? e.message : String(e);
    } finally {
      leavingName = null;
      confirmingName = null;
    }
  }

  async function leaveAllNetworks(): Promise<{ leftCount: number; errors: string[] }> {
    const status = agent.status;
    if (!status) return { leftCount: 0, errors: [] };
    const errors: string[] = [];
    let leftCount = 0;
    for (const e of status.enrollments) {
      try {
        await local.leave(e.name);
        leftCount++;
      } catch (err) {
        errors.push(`${e.name}: ${err instanceof Error ? err.message : String(err)}`);
      }
    }
    await agent.refresh();
    return { leftCount, errors };
  }

  async function doDangerSignout() {
    dangerBusy = 'signout';
    dangerError = null;
    try {
      const { leftCount, errors } = await leaveAllNetworks();
      if (errors.length > 0) {
        dangerError = `Signed out of ${leftCount} network(s); errors: ${errors.join('; ')}`;
      } else {
        leaveDone = `Signed out of ${leftCount} network(s).`;
      }
    } finally {
      dangerBusy = null;
      dangerConfirm = null;
    }
  }

  async function doDangerReset() {
    dangerBusy = 'reset';
    dangerError = null;
    try {
      const { errors } = await leaveAllNetworks();
      if (errors.length > 0) {
        dangerError = `Some networks failed to leave: ${errors.join('; ')}. Continuing with reset.`;
      }
      const out = await invoke<string>('reset_hopssh');
      leaveDone = out;
      await agent.refresh();
    } catch (e: unknown) {
      dangerError = e instanceof Error ? e.message : String(e);
    } finally {
      dangerBusy = null;
      dangerConfirm = null;
    }
  }

  async function doDangerUninstall() {
    dangerBusy = 'uninstall';
    dangerError = null;
    try {
      await leaveAllNetworks();
      const out = await invoke<string>('uninstall_hopssh_full');
      uninstallDone = out;
      // Phase EE F5: auto-quit after a short countdown so the user
      // doesn't have to click "Quit hopssh" — the rest of Settings is
      // now meaningless (no agent to configure) and lingering would
      // be confusing.
      uninstallCountdown = 5;
      const tick = window.setInterval(() => {
        uninstallCountdown -= 1;
        if (uninstallCountdown <= 0) {
          window.clearInterval(tick);
          void doQuitApp();
        }
      }, 1000);
    } catch (e: unknown) {
      dangerError = e instanceof Error ? e.message : String(e);
    } finally {
      dangerBusy = null;
      dangerConfirm = null;
    }
  }

  // Phase GG: diagnostics handlers.
  async function doViewLogs() {
    diagnosticError = null;
    try {
      await invoke('open_agent_logs');
    } catch (e: unknown) {
      diagnosticError = e instanceof Error ? e.message : String(e);
    }
  }

  async function doCopyDiagnostic() {
    diagnosticError = null;
    try {
      const text = await invoke<string>('copy_diagnostic_info');
      await navigator.clipboard.writeText(text);
      diagnosticCopied = true;
      window.setTimeout(() => {
        diagnosticCopied = false;
      }, 2000);
    } catch (e: unknown) {
      diagnosticError = e instanceof Error ? e.message : String(e);
    }
  }

  async function doQuitApp() {
    try {
      await invoke('quit_app');
    } catch (e: unknown) {
      dangerError = `Failed to quit: ${e instanceof Error ? e.message : String(e)}`;
    }
  }

  // ---- Background-mode handlers ----
  // Toggle ON: convert_to_system_service. The .app's bundled child
  // shuts down first, then admin prompt installs the LaunchDaemon and
  // migrates enrollments. ~5s mesh gap.
  async function doEnableBackground() {
    bgBusy = true;
    bgError = null;
    bgDone = null;
    try {
      const msg = await invoke<string>('convert_to_system_service');
      bgDone = msg;
      // Refresh status so runMode flips to 'system' in the UI.
      await agent.refresh();
    } catch (e: unknown) {
      bgError = e instanceof Error ? e.message : String(e);
    } finally {
      bgBusy = false;
      bgConfirm = null;
    }
  }

  // Toggle OFF: revert_to_bundled. The system LaunchDaemon stops +
  // unloads, enrollments move back into the user's configDir, and
  // the .app's bundled child re-spawns on the next refresh.
  async function doDisableBackground() {
    bgBusy = true;
    bgError = null;
    bgDone = null;
    try {
      const msg = await invoke<string>('revert_to_bundled');
      bgDone = msg;
      await agent.refresh();
    } catch (e: unknown) {
      bgError = e instanceof Error ? e.message : String(e);
    } finally {
      bgBusy = false;
      bgConfirm = null;
    }
  }
</script>

<div class="mx-auto max-w-md p-6">
  {#if uninstallDone}
    <!-- Phase EE F5: post-uninstall blocking view. Replaces the entire
         Settings panel so the user can't fiddle with toggles that no
         longer have an agent behind them. Auto-quits after 5s. -->
    <section class="mt-6 rounded-lg border border-emerald-800 bg-emerald-950/40 p-6 text-center">
      <h2 class="text-base font-semibold text-emerald-100">Uninstall complete</h2>
      <p class="mt-3 text-xs leading-relaxed text-emerald-100/90">
        To finish removing hopssh from this device, drag
        <span class="font-semibold">hopssh.app</span> from
        <span class="font-mono">/Applications</span> to the Trash.
      </p>
      <p class="mt-3 text-[11px] text-emerald-100/70">
        Closing automatically in {uninstallCountdown}s…
      </p>
      <button
        class="mt-4 rounded-md bg-emerald-500 px-4 py-1.5 text-xs font-medium text-zinc-950 hover:bg-emerald-400"
        onclick={doQuitApp}
        type="button"
      >
        Quit now
      </button>
    </section>
  {:else}
  <h2 class="text-base font-semibold">Settings</h2>

  <!-- ============================================================
       Preferences — the user-intent toggles. Replaces the previous
       "System integrations" section with developer-jargon "Kernel-TUN
       system service" + "CLI symlink" buttons. Tailscale/ZeroTier
       convention: one toggle, "Keep connected in the background", phrased in
       user terms.
       ============================================================ -->
  {#if isTauri}
    <section class="mt-6 rounded-lg border border-zinc-800 bg-zinc-900/40">
      <div class="border-b border-zinc-800 px-4 py-2.5">
        <h3 class="text-xs font-semibold uppercase tracking-wide text-zinc-300">
          Preferences
        </h3>
      </div>

      {#if isMacOS}
      <!-- "Keep connected in the background" is macOS-only today — it relies on
           the privileged convert_to_system_service / revert_to_bundled
           commands that wrap macOS-specific osascript +
           LaunchDaemon plists. Linux + Windows equivalents (systemd
           user units / SCM service for the .app's hop-agent child)
           are tracked but not yet implemented; until they ship,
           hopssh on Linux + Windows runs in bundled mode only and
           the toggle is hidden so users don't see "macOS-only"
           errors when clicking. -->
      <div class="px-4 py-3">
        <div class="flex items-start justify-between gap-3">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">Keep connected in the background</div>
            <p class="mt-0.5 text-[11px] leading-relaxed text-zinc-400">
              Keeps your network connected even when hopssh is closed or
              after restart. Recommended. Asks for your admin password
              once to install.
            </p>
            <div class="mt-1 text-[11px] {inSystemMode ? 'text-emerald-400' : 'text-zinc-500'}">
              {inSystemMode ? '● On' : '○ Off — connects only while hopssh is open'}
            </div>
          </div>
          <div class="flex shrink-0 gap-2">
            {#if bgConfirm !== null}
              <button
                class="rounded-md bg-emerald-500 px-2.5 py-1.5 text-xs font-medium text-zinc-950 hover:bg-emerald-400 disabled:opacity-50"
                onclick={bgConfirm === 'enable' ? doEnableBackground : doDisableBackground}
                disabled={bgBusy}
                type="button"
              >
                {bgBusy ? 'Working…' : 'Confirm'}
              </button>
              <button
                class="rounded-md border border-zinc-700 px-2.5 py-1.5 text-xs hover:bg-zinc-800"
                onclick={() => (bgConfirm = null)}
                type="button"
                disabled={bgBusy}
              >
                Cancel
              </button>
            {:else if inSystemMode}
              <button
                class="rounded-md border border-zinc-700 px-3 py-1.5 text-xs text-zinc-300 hover:border-amber-500 hover:text-amber-400 disabled:opacity-50"
                onclick={() => (bgConfirm = 'disable')}
                disabled={bgBusy}
                type="button"
              >
                Turn off
              </button>
            {:else}
              <button
                class="rounded-md bg-emerald-500 px-3 py-1.5 text-xs font-medium text-zinc-950 hover:bg-emerald-400 disabled:opacity-60"
                onclick={() => (bgConfirm = 'enable')}
                disabled={bgBusy}
                type="button"
              >
                Turn on
              </button>
            {/if}
          </div>
        </div>
      </div>

      {#if bgError}
        <div class="border-t border-zinc-800 px-4 py-2 text-xs text-amber-400">
          {bgError}
        </div>
      {/if}
      {#if bgDone}
        <div class="border-t border-zinc-800 px-4 py-2 text-xs text-emerald-400">
          {bgDone}
        </div>
      {/if}
      {/if}

      <!-- Phase Y (v0.10.90): "Open hopssh on login" toggle.
           Sits between Run-in-the-background and Hide-from-Dock per
           the Phase Y plan: three lifecycle toggles in one
           Preferences section, each independent, plain-English copy,
           with reality reflected via get_start_at_login (LaunchAgent
           file presence). Mirrors the "Keep connected in the background" layout. -->
      <div class="border-t border-zinc-800 px-4 py-3">
        <div class="flex items-start justify-between gap-3">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">{loginTitle}</div>
            <p class="mt-0.5 text-[11px] leading-relaxed text-zinc-400">
              {#if isMacOS}
                Opens hopssh's menu bar icon when you sign in. Your network
                stays connected via "Keep connected in the background" above; this only
                controls the menu bar icon.
              {:else}
                Opens hopssh in the {trayPlace} when you sign in.
              {/if}
            </p>
            <div class="mt-1 text-[11px] {startAtLogin ? 'text-emerald-400' : 'text-zinc-500'}">
              {startAtLogin ? '● On' : `○ Off — open the app to see it in the ${trayPlace}`}
            </div>
          </div>
          <div class="flex shrink-0 gap-2">
            <button
              class={startAtLogin
                ? 'rounded-md border border-zinc-700 px-3 py-1.5 text-xs text-zinc-300 hover:border-amber-500 hover:text-amber-400 disabled:opacity-50'
                : 'rounded-md bg-emerald-500 px-3 py-1.5 text-xs font-medium text-zinc-950 hover:bg-emerald-400 disabled:opacity-60'}
              onclick={toggleStartAtLogin}
              disabled={startAtLoginBusy}
              type="button"
            >
              {startAtLoginBusy ? '…' : startAtLogin ? 'Turn off' : 'Turn on'}
            </button>
          </div>
        </div>
      </div>

      {#if isMacOS}
      <!-- "Keep hopssh in the Dock", off by default. The Dock icon and
           Cmd-Tab entry follow the window unless this is on (see
           dock_regular in lib.rs). Shows a neutral state until the stored
           value loads (keepInDock is null until then). macOS-only: Linux
           and Windows have no Dock. -->
      <div class="border-t border-zinc-800 px-4 py-3">
        <div class="flex items-start justify-between gap-3">
          <div class="min-w-0 flex-1">
            <div class="text-sm font-medium">Keep hopssh in the Dock</div>
            <p class="mt-0.5 text-[11px] leading-relaxed text-zinc-400">
              Off: hopssh lives in the menu bar. Click its icon for the menu,
              and choose Show hopssh to open the window. Its Dock icon and
              Cmd-Tab entry show while the window is open. On: the Dock icon
              stays when the window is closed.
            </p>
            <div class="mt-1 text-[11px] {keepInDock ? 'text-emerald-400' : 'text-zinc-500'}">
              {keepInDock === null
                ? '…'
                : keepInDock
                  ? '● On — always in the Dock'
                  : '○ Off — Dock icon only while the window is open'}
            </div>
          </div>
          <div class="flex shrink-0 gap-2">
            {#if keepInDock !== null}
              <button
                class={keepInDock
                  ? 'rounded-md border border-zinc-700 px-3 py-1.5 text-xs text-zinc-300 hover:border-amber-500 hover:text-amber-400 disabled:opacity-50'
                  : 'rounded-md bg-emerald-500 px-3 py-1.5 text-xs font-medium text-zinc-950 hover:bg-emerald-400 disabled:opacity-60'}
                onclick={toggleKeepInDock}
                disabled={keepInDockBusy}
                type="button"
              >
                {keepInDockBusy ? '…' : keepInDock ? 'Turn off' : 'Turn on'}
              </button>
            {/if}
          </div>
        </div>
      </div>
      {/if}

      {#if !isMacOS && closeBehaviour !== null}
      <!-- Windows and Linux: what the window's close button does. The copy
           follows close_behaviour, so a Linux desktop with no tray host is
           told that closing quits, and one whose tray cannot be checked is
           told that closing keeps the window open. Neither is promised a tray. -->
      <div class="border-t border-zinc-800 px-4 py-3">
        <div class="text-sm font-medium">Closing the window</div>
        <p class="mt-0.5 text-[11px] leading-relaxed text-zinc-400">
          {closeBehaviour === 'tray'
            ? `Keeps hopssh and your connection in the ${trayPlace}. Choose ${quitLabel} in its menu to quit.`
            : closeBehaviour === 'quit'
              ? 'This desktop shows no tray icon, so closing the window quits hopssh and its connection.'
              : 'hopssh could not check this desktop for a tray icon, so closing the window keeps hopssh open.'}
        </p>
      </div>
      {/if}
    </section>
  {/if}

  <!-- ============================================================
       Networks — per-enrollment Leave (unchanged).
       ============================================================ -->
  <section class="mt-6 rounded-lg border border-zinc-800 bg-zinc-900/40">
    <div class="border-b border-zinc-800 px-4 py-2.5">
      <h3 class="text-xs font-semibold uppercase tracking-wide text-zinc-300">
        Networks
      </h3>
    </div>
    {#if !agent.status || agent.status.enrollments.length === 0}
      <div class="px-4 py-4 text-xs text-zinc-500">
        Not connected to any network yet.
      </div>
    {:else}
      <ul class="divide-y divide-zinc-800">
        {#each agent.status.enrollments as e}
          {@const line = networkLine(e, Math.floor(Date.now() / 1000))}
          <li class="px-4 py-3">
            <div class="flex items-start justify-between">
              <div class="min-w-0 flex-1">
                <div class="flex items-center gap-2 text-sm font-medium">
                  <span
                    class={`inline-block h-2 w-2 shrink-0 rounded-full ${line.tone === 'good' ? 'bg-emerald-400' : line.tone === 'warn' ? 'bg-amber-400' : line.tone === 'wait' ? 'bg-emerald-400/40' : 'bg-zinc-600'}`}
                    title={line.text}
                  ></span>
                  <span class="truncate">{e.name}</span>
                </div>
                <div class="mt-0.5 truncate text-[11px] text-zinc-500">{e.endpoint}</div>
                <div class="mt-2 flex items-center gap-2 text-[11px]">
                  <button
                    class={e.clipboardSync
                      ? 'inline-flex items-center gap-1 rounded-md border border-emerald-700/60 bg-emerald-950/40 px-1.5 py-0.5 text-emerald-300 hover:border-emerald-500'
                      : 'inline-flex items-center gap-1 rounded-md border border-zinc-700 px-1.5 py-0.5 text-zinc-400 hover:border-zinc-500 hover:text-zinc-200'}
                    onclick={() => toggleClipboardSync(e.name, !!e.clipboardSync)}
                    disabled={clipboardBusy === e.name}
                    type="button"
                    title="Sync clipboard with peers in this network. Off by default — text only, 256 KB cap, 120s TTL, never persisted to disk. Toggle takes effect on next agent restart."
                  >
                    {#if clipboardBusy === e.name}
                      <span>…</span>
                    {:else}
                      <span class="text-[10px]">{e.clipboardSync ? '✓' : ''}</span>
                      <span>Clipboard sync</span>
                    {/if}
                  </button>
                  <button
                    class={e.blockIncoming
                      ? 'inline-flex items-center gap-1 rounded-md border border-amber-700/60 bg-amber-950/40 px-1.5 py-0.5 text-amber-300 hover:border-amber-500'
                      : 'inline-flex items-center gap-1 rounded-md border border-zinc-700 px-1.5 py-0.5 text-zinc-400 hover:border-zinc-500 hover:text-zinc-200'}
                    onclick={() => toggleBlockIncoming(e.name, !!e.blockIncoming)}
                    disabled={blockBusy === e.name}
                    type="button"
                    title="Other devices of this network can't open connections to this one, whatever the network's rules allow. hopssh's own connection and ping still get in, and connections this device opens work as usual. Takes effect at once."
                  >
                    {#if blockBusy === e.name}
                      <span>…</span>
                    {:else}
                      <span class="text-[10px]">{e.blockIncoming ? '✓' : ''}</span>
                      <span>Block incoming</span>
                    {/if}
                  </button>
                </div>
              </div>
              {#if confirmingName === e.name}
                <div class="flex gap-2">
                  <button
                    class="rounded-md bg-red-600 px-2 py-1 text-[11px] font-medium hover:bg-red-500 disabled:opacity-50"
                    onclick={() => doLeave(e.name)}
                    disabled={leavingName === e.name}
                    type="button"
                  >
                    {leavingName === e.name ? 'Leaving…' : 'Confirm leave'}
                  </button>
                  <button
                    class="rounded-md border border-zinc-700 px-2 py-1 text-[11px] hover:bg-zinc-800"
                    onclick={() => (confirmingName = null)}
                    type="button"
                  >
                    Cancel
                  </button>
                </div>
              {:else}
                <button
                  class="rounded-md border border-zinc-700 px-2 py-1 text-[11px] text-zinc-300 hover:border-red-500 hover:text-red-400"
                  onclick={() => (confirmingName = e.name)}
                  type="button"
                >
                  Leave
                </button>
              {/if}
            </div>
          </li>
        {/each}
      </ul>
    {/if}
    {#if leaveError}
      <div class="border-t border-zinc-800 px-4 py-2 text-xs text-amber-400">
        {leaveError}
      </div>
    {/if}
    {#if leaveDone}
      <div class="border-t border-zinc-800 px-4 py-2 text-xs text-emerald-400">
        {leaveDone}
      </div>
    {/if}
    {#if clipboardError}
      <div class="border-t border-zinc-800 px-4 py-2 text-xs text-amber-400">
        {clipboardError}
      </div>
    {/if}
    {#if clipboardDone}
      <div class="border-t border-zinc-800 px-4 py-2 text-xs text-emerald-400">
        {clipboardDone}
      </div>
    {/if}
    {#if blockError}
      <div class="border-t border-zinc-800 px-4 py-2 text-xs text-amber-400">
        {blockError}
      </div>
    {/if}
    {#if blockDone}
      <div class="border-t border-zinc-800 px-4 py-2 text-xs text-emerald-400">
        {blockDone}
      </div>
    {/if}
  </section>

  <!-- ============================================================
       Danger zone — Sign out / Reset / Uninstall.
       (Phase EE F5: the post-uninstall blocking view at the top of
       this file replaces the Settings panel entirely once Uninstall
       succeeds, so this section never has to render the completion
       banner inline.)
       ============================================================ -->
  {#if isTauri}
      <section class="mt-6 rounded-lg border border-red-900/60 bg-red-950/20">
        <div class="border-b border-red-900/60 px-4 py-2.5">
          <h3 class="text-xs font-semibold uppercase tracking-wide text-red-300">
            Danger zone
          </h3>
        </div>

        <div class="border-b border-red-900/60 px-4 py-3">
          <div class="flex items-start justify-between gap-3">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-medium">Sign out of all networks</div>
              <p class="mt-0.5 text-[11px] leading-relaxed text-zinc-400">
                Removes this device from all hopssh networks. Your other
                devices and the networks themselves aren't affected.
                You can sign back in anytime. {agent.status?.enrollments.length ?? 0} active.
              </p>
            </div>
            <div class="flex shrink-0 gap-2">
              {#if dangerConfirm === 'signout'}
                <button
                  class="rounded-md bg-red-600 px-2.5 py-1.5 text-xs font-medium hover:bg-red-500 disabled:opacity-50"
                  onclick={doDangerSignout}
                  disabled={dangerBusy !== null}
                  type="button"
                >
                  {dangerBusy === 'signout' ? 'Signing out…' : 'Confirm'}
                </button>
                <button
                  class="rounded-md border border-zinc-700 px-2.5 py-1.5 text-xs hover:bg-zinc-800"
                  onclick={() => (dangerConfirm = null)}
                  type="button"
                >
                  Cancel
                </button>
              {:else}
                <button
                  class="rounded-md border border-red-900/80 px-3 py-1.5 text-xs text-red-300 hover:border-red-500 hover:bg-red-950/40 disabled:opacity-50"
                  onclick={() => (dangerConfirm = 'signout')}
                  disabled={dangerBusy !== null || (agent.status?.enrollments.length ?? 0) === 0}
                  type="button"
                >
                  Sign out
                </button>
              {/if}
            </div>
          </div>
        </div>

        {#if isMacOS}
        <div class="border-b border-red-900/60 px-4 py-3">
          <div class="flex items-start justify-between gap-3">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-medium">Reset to a clean state</div>
              <p class="mt-0.5 text-[11px] leading-relaxed text-zinc-400">
                Removes all networks and certificates. Keeps the app
                installed — sign in fresh after this. Logs are kept for
                troubleshooting if you need them. Asks for your admin
                password once.
              </p>
            </div>
            <div class="flex shrink-0 gap-2">
              {#if dangerConfirm === 'reset'}
                <button
                  class="rounded-md bg-red-600 px-2.5 py-1.5 text-xs font-medium hover:bg-red-500 disabled:opacity-50"
                  onclick={doDangerReset}
                  disabled={dangerBusy !== null}
                  type="button"
                >
                  {dangerBusy === 'reset' ? 'Resetting…' : 'Confirm reset'}
                </button>
                <button
                  class="rounded-md border border-zinc-700 px-2.5 py-1.5 text-xs hover:bg-zinc-800"
                  onclick={() => (dangerConfirm = null)}
                  type="button"
                >
                  Cancel
                </button>
              {:else}
                <button
                  class="rounded-md border border-red-900/80 px-3 py-1.5 text-xs text-red-300 hover:border-red-500 hover:bg-red-950/40 disabled:opacity-50"
                  onclick={() => (dangerConfirm = 'reset')}
                  disabled={dangerBusy !== null}
                  type="button"
                >
                  Reset
                </button>
              {/if}
            </div>
          </div>
        </div>

        <div class="px-4 py-3">
          <div class="flex items-start justify-between gap-3">
            <div class="min-w-0 flex-1">
              <div class="text-sm font-medium">Remove hopssh from this device</div>
              <p class="mt-0.5 text-[11px] leading-relaxed text-zinc-400">
                Removes everything from this device: networks, certificates,
                the background service, and the command-line tool. After
                this finishes, drag
                <span class="font-mono">hopssh.app</span> from
                <span class="font-mono">/Applications</span> to the Trash
                to complete uninstall. Asks for your admin password once.
              </p>
            </div>
            <div class="flex shrink-0 gap-2">
              {#if dangerConfirm === 'uninstall'}
                <button
                  class="rounded-md bg-red-600 px-2.5 py-1.5 text-xs font-medium hover:bg-red-500 disabled:opacity-50"
                  onclick={doDangerUninstall}
                  disabled={dangerBusy !== null}
                  type="button"
                >
                  {dangerBusy === 'uninstall' ? 'Uninstalling…' : 'Confirm uninstall'}
                </button>
                <button
                  class="rounded-md border border-zinc-700 px-2.5 py-1.5 text-xs hover:bg-zinc-800"
                  onclick={() => (dangerConfirm = null)}
                  type="button"
                >
                  Cancel
                </button>
              {:else}
                <button
                  class="rounded-md border border-red-900/80 px-3 py-1.5 text-xs text-red-300 hover:border-red-500 hover:bg-red-950/40 disabled:opacity-50"
                  onclick={() => (dangerConfirm = 'uninstall')}
                  disabled={dangerBusy !== null}
                  type="button"
                >
                  Uninstall
                </button>
              {/if}
            </div>
          </div>
        </div>
        {:else}
        <!-- Linux + Windows fallback: the privileged Reset / Uninstall
             flows are macOS-only today — they wrap osascript +
             admin-prompt for system-mode cleanup. On Linux + Windows
             the bundled mode runs as the user with no system-level
             integration, so a "reset" is just `Sign out of all
             networks` (above) + manually deleting ~/.config/hopssh,
             and "uninstall" is the user's package manager
             (`apt remove hopssh` / Add-or-remove-programs). Surface
             that as a guidance line instead of broken buttons. -->
        <div class="px-4 py-3 text-[11px] text-zinc-400 leading-relaxed">
          <p class="font-medium text-zinc-300">Reset or uninstall hopssh</p>
          <p class="mt-1">
            Sign out above to clear all networks. To wipe certificates,
            delete the config directory shown in About below. To remove
            the app entirely, use your package manager
            ({agent.status?.os === 'linux' ? 'apt remove hopssh / dnf remove hopssh' : 'Settings → Apps → hopssh → Uninstall'}).
          </p>
        </div>
        {/if}

        {#if dangerError}
          <div class="border-t border-red-900/60 px-4 py-2 text-xs text-amber-400">
            {dangerError}
          </div>
        {/if}
      </section>
  {/if}

  <!-- ============================================================
       Updates — manual check + open install page when newer.
       Until the signed-update infra is wired up (real pubkey in
       tauri.conf.json), the install path is the same curl-pipe
       installer hopssh.com publishes — transparent and reversible.
       ============================================================ -->
  <section class="mt-6 rounded-lg border border-zinc-800 bg-zinc-900/40">
    <header class="border-b border-zinc-800 px-4 py-2.5">
      <h3 class="text-xs font-semibold uppercase tracking-wide text-zinc-300">
        Updates
      </h3>
    </header>
    <div class="space-y-3 px-4 py-3">
      <div class="flex items-center justify-between gap-3">
        <div class="min-w-0">
          <p class="text-sm text-zinc-200">
            Current version
            <span class="ml-1 font-mono text-xs text-zinc-400">
              {displayCurrent ?? 'unknown'}
            </span>
          </p>
          {#if updateState.lastCheckedAt}
            <p class="mt-0.5 text-[11px] text-zinc-500">
              {#if updateState.latest}
                Latest available: <span class="font-mono">{updateState.latest}</span>
              {:else}
                Checked just now.
              {/if}
            </p>
          {:else}
            <p class="mt-0.5 text-[11px] text-zinc-500">
              Click below to check for a newer version.
            </p>
          {/if}
        </div>
        <button
          type="button"
          disabled={updateState.checking}
          class="shrink-0 rounded-md border border-zinc-700 px-3 py-1.5 text-xs text-zinc-200 hover:bg-zinc-800 disabled:opacity-60"
          onclick={manualCheck}
        >
          {updateState.checking ? 'Checking…' : 'Check for updates'}
        </button>
      </div>

      {#if updateState.error}
        <div class="rounded-md border border-amber-900/40 bg-amber-950/30 px-3 py-2 text-[11px] text-amber-300">
          {updateState.error}
        </div>
      {/if}

      {#if updateAvailable}
        <div class="rounded-md border border-emerald-900/40 bg-emerald-950/30 p-3">
          <p class="text-sm font-medium text-emerald-100">
            Update available: <span class="font-mono">{updateState.latest}</span>
          </p>
          <p class="mt-1 text-[12px] leading-relaxed text-zinc-300">
            {#if updateState.inApp}
              hopssh downloads the new version, checks it, and restarts.
              Your networks and settings are kept.
              {#if isMacOS}
                You may be asked for your admin password once.
              {/if}
            {:else if updateState.signed}
              <span class="font-mono text-emerald-300">{installHost}</span>
              offers no signed update for this version yet, so hopssh does not
              install it from here. The download page has the installer.
            {:else if isMacOS}
              Opens Terminal to download and install the new version.
              You'll be asked for your admin password once. hopssh
              relaunches automatically when the install finishes.
            {:else}
              Opens
              <span class="font-mono text-emerald-300">{installHost}/download</span>
              in your browser. Re-download the installer for your
              platform and run it — your existing networks + settings
              are preserved.
            {/if}
          </p>
          {#if updateInstallError}
            <div class="mt-2 rounded-md border border-amber-900/40 bg-amber-950/30 px-3 py-2 text-[11px] text-amber-300">
              {updateInstallError}
            </div>
          {/if}
          <div class="mt-2 flex gap-2">
            {#if updateState.signed && !updateState.inApp}
              <button
                type="button"
                class="rounded-md bg-emerald-500 px-3 py-1.5 text-xs font-medium text-zinc-950 hover:bg-emerald-400"
                onclick={() => void openInstallPage()}
              >
                Open download page
              </button>
            {:else}
              <button
                type="button"
                disabled={updateInstalling}
                class="rounded-md bg-emerald-500 px-3 py-1.5 text-xs font-medium text-zinc-950 hover:bg-emerald-400 disabled:opacity-60"
                onclick={installUpdateNow}
              >
                {#if updateInstalling}
                  {updateState.inApp ? 'Installing…' : isMacOS ? 'Opening Terminal…' : 'Opening browser…'}
                {:else}
                  {updateState.inApp || isMacOS ? 'Install update now' : 'Open download page'}
                {/if}
              </button>
              {#if updateInstallError && updateState.signed}
                <button
                  type="button"
                  class="rounded-md border border-zinc-700 px-3 py-1.5 text-xs text-zinc-300 hover:bg-zinc-800"
                  onclick={() => void openInstallPage()}
                >
                  Open download page
                </button>
              {/if}
            {/if}
          </div>
        </div>
      {:else if updateState.lastCheckedAt && !updateState.error}
        <p class="text-[11px] text-zinc-500">
          You're on the latest version.
        </p>
      {/if}
    </div>
  </section>

  <!-- ============================================================
       About — diagnostic metadata, collapsed by default. Replaces the
       previous "Agent" panel that surfaced "Service: stopped" as a
       confusing first-class field.
       ============================================================ -->
  <details bind:this={aboutEl} bind:open={aboutOpen} class="mt-6 rounded-lg border border-zinc-800 bg-zinc-900/40">
    <summary class="cursor-pointer px-4 py-2.5 text-xs font-semibold uppercase tracking-wide text-zinc-400 hover:text-zinc-200">
      About
    </summary>
    <dl class="border-t border-zinc-800 divide-y divide-zinc-800 text-xs">
      <div class="flex justify-between px-4 py-2">
        <dt class="text-zinc-400">Version</dt>
        <dd class="font-mono">{agent.status?.version ?? '—'}</dd>
      </div>
      <div class="flex justify-between px-4 py-2">
        <dt class="text-zinc-400">Commit</dt>
        <dd class="font-mono text-[10px] text-zinc-500">{agent.status?.commit ?? '—'}</dd>
      </div>
      <div class="flex justify-between px-4 py-2">
        <dt class="text-zinc-400">OS / Arch</dt>
        <dd class="font-mono">{agent.status?.os}/{agent.status?.arch}</dd>
      </div>
      <div class="flex justify-between px-4 py-2">
        <dt class="text-zinc-400">Keep connected in the background</dt>
        <dd>{inSystemMode ? 'On' : 'Off'}</dd>
      </div>
      <div class="flex flex-col px-4 py-2">
        <dt class="text-zinc-400">Config</dt>
        <dd class="mt-1 break-all font-mono text-[10px] text-zinc-500">
          {agent.status?.configDir}
        </dd>
      </div>
      <!-- Phase GG (v0.10.99): diagnostics tools. View agent logs:
           macOS opens Console.app pointing at /var/log/hop-agent.log;
           Linux + Windows open the agent's config dir in the file
           manager (where forensic dumps land — stuck-state-*.txt,
           watcher-stuck-*.txt, etc.). Copy diagnostic info
           concatenates version + run mode + enrollment state into a
           paste-friendly block for support tickets. -->
      {#if isTauri}
        <div class="flex flex-col gap-2 px-4 py-3">
          <button
            type="button"
            class="rounded-md bg-zinc-800 px-3 py-1.5 text-xs hover:bg-zinc-700"
            onclick={doViewLogs}
            title={isMacOS
              ? "Open the agent's log file in Console.app"
              : "Open the agent's config directory in the file manager"}
          >
            {isMacOS ? 'View agent logs' : 'Open config directory'}
          </button>
          <button
            type="button"
            class="rounded-md bg-zinc-800 px-3 py-1.5 text-xs hover:bg-zinc-700"
            onclick={doCopyDiagnostic}
            title="Copy a short version + state summary you can paste into a support ticket"
          >
            {diagnosticCopied ? 'Copied!' : 'Copy diagnostic info'}
          </button>
          {#if diagnosticError}
            <div class="text-[11px] text-amber-400">{diagnosticError}</div>
          {/if}
        </div>
      {/if}
    </dl>
  </details>
  {/if}
</div>
