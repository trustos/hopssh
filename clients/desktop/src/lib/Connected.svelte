<script lang="ts">
  import { agent } from './stores.svelte';
  import { ApiError, local, type DeviceEntry, type EnrollmentStatus } from './local-api';
  import { openExternal } from './tauri-bridge';
  import {
    EXIT_NEEDS_SYSTEM,
    deviceView,
    devicesOf,
    exitOptions,
    exitReasonText,
    exitStateLine,
    internetBlocked,
    isRunning,
    networkLine,
    sortedDevices,
    type Tone,
  } from './device-status';
  import { defaultDir, type DeviceSortKey, type SortDir } from './device-order';
  import SystemModeCTA from './SystemModeCTA.svelte';
  import { invoke } from '@tauri-apps/api/core';

  let selectedName = $state<string | null>(null);
  let devices = $state<DeviceEntry[]>([]);
  let peersError = $state<string | null>(null);
  let toggling = $state(false);
  let toggleError = $state<string | null>(null);
  // Phase II.3 (v0.11.3): per-peer Terminal-button state. Opens the
  // dashboard's xterm.js terminal page in a new Tauri webview window
  // — same UX as the web dashboard. The Phase II osascript SSH path
  // was a stopgap; this is the consistent-with-dashboard replacement.
  let openingTerminal = $state<string | null>(null);
  let terminalError = $state<string | null>(null);

  async function openTerminalForPeer(peer: DeviceEntry, enrollment: EnrollmentStatus) {
    if (!peer.nodeId) {
      terminalError = 'Terminal not available — peer has not finished enrolling yet';
      return;
    }
    if (!enrollment.networkId) {
      terminalError = 'Terminal not available — waiting for first heartbeat';
      return;
    }
    if (openingTerminal) return;
    openingTerminal = peer.vpnAddr;
    terminalError = null;
    try {
      await invoke('open_terminal_webview', {
        endpoint: enrollment.endpoint,
        networkId: enrollment.networkId,
        nodeId: peer.nodeId,
        hostname: peer.name || peer.vpnAddr,
      });
    } catch (e: unknown) {
      terminalError = e instanceof Error ? e.message : String(e);
    } finally {
      // Brief lock to debounce double-clicks (the webview window
      // creation isn't instantaneous; the second click would just
      // try to re-show the same window, which is fine, but the
      // disabled state gives clearer visual feedback).
      window.setTimeout(() => {
        if (openingTerminal === peer.vpnAddr) openingTerminal = null;
      }, 800);
    }
  }

  let enrollments = $derived(agent.status?.enrollments ?? []);

  // The clock the "4 min ago" words and hover texts are computed from.
  let now = $state(Math.floor(Date.now() / 1000));
  $effect(() => {
    const t = window.setInterval(() => (now = Math.floor(Date.now() / 1000)), 15_000);
    return () => window.clearInterval(t);
  });

  // The order of the device list (device-order.ts, the same as the
  // dashboard's): online first, then name, until another is picked.
  const SORT_KEYS: { key: DeviceSortKey; label: string }[] = [
    { key: 'status', label: 'Status' },
    { key: 'name', label: 'Name' },
    { key: 'ip', label: 'IP address' },
    { key: 'physicalIp', label: 'Physical IP' },
    { key: 'os', label: 'OS' },
    { key: 'version', label: 'Version' },
    { key: 'lastSeen', label: 'Last seen' },
    { key: 'joined', label: 'Joined' },
  ];
  function loadSort(): { key: DeviceSortKey; dir: SortDir } {
    try {
      const saved = JSON.parse(localStorage.getItem('hopssh.devices-sort-v1') ?? 'null');
      if (SORT_KEYS.some((k) => k.key === saved?.key) && (saved.dir === 'asc' || saved.dir === 'desc')) return saved;
    } catch {
      /* ignore */
    }
    return { key: 'status', dir: 'asc' };
  }
  let sort = $state(loadSort());
  $effect(() => {
    try {
      localStorage.setItem('hopssh.devices-sort-v1', JSON.stringify(sort));
    } catch {
      /* ignore */
    }
  });
  let shown = $derived(sortedDevices(devices, sort.key, sort.dir));

  const DOT: Record<Tone, string> = {
    good: 'bg-emerald-400',
    warn: 'bg-amber-400',
    wait: 'bg-emerald-400/40 animate-pulse',
    off: 'bg-zinc-600',
  };

  async function toggleConnect(e: EnrollmentStatus) {
    toggling = true;
    toggleError = null;
    try {
      if (isRunning(e)) {
        await local.disconnect(e.name);
      } else {
        await local.connect(e.name);
      }
      await agent.refresh();
    } catch (err: unknown) {
      toggleError = err instanceof Error ? err.message : String(err);
    } finally {
      toggling = false;
    }
  }

  // The exit node picker, per network. Only the kernel-TUN ("system") mode can
  // forward, so in app mode the picker is disabled and says why. exitBusy: the
  // network whose choice is being sent; exitMsg: the last answer, shown under
  // that network's picker.
  let exitAllowed = $derived(agent.status?.runMode === 'system');
  let exitBusy = $state<string | null>(null);
  let exitMsg = $state<{ name: string; ok: boolean; text: string } | null>(null);

  async function chooseExit(e: EnrollmentStatus, via: string, sel?: HTMLSelectElement) {
    exitBusy = e.name;
    exitMsg = null;
    try {
      const r = await local.setExitNode(e.name, via);
      exitMsg = r.applied
        ? { name: e.name, ok: true, text: via ? 'Exit node set' : 'Exit node turned off' }
        : { name: e.name, ok: false, text: `Not in effect yet${r.error ? `: ${r.error}` : ''}` };
    } catch (err: unknown) {
      exitMsg = {
        name: e.name,
        ok: false,
        text:
          err instanceof ApiError && err.status === 409
            ? 'This device is an exit node itself, so it cannot use one'
            : err instanceof Error
              ? err.message
              : String(err),
      };
    } finally {
      exitBusy = null;
      await agent.refresh();
      // Show what the agent now holds: a refused choice goes back in the picker.
      if (sel) sel.value = agent.status?.enrollments.find((x) => x.name === e.name)?.exitNode?.via ?? '';
    }
  }

  $effect(() => {
    if (!selectedName && enrollments.length > 0) {
      selectedName = enrollments[0].name;
    }
  });

  // Device list: fetch immediately on selection change AND poll every
  // 5s while the component is mounted. The agent's heartbeat /
  // peer-state aggregation runs on a similar cadence, so this is the
  // smallest interval that surfaces real updates without churning
  // the UI. Polling, not SSE: the agent doesn't currently push peer-
  // detail updates over the event stream.
  $effect(() => {
    if (!selectedName) return;
    const name = selectedName;

    let cancelled = false;

    const fetchOnce = async () => {
      try {
        const r = await local.peers(name);
        if (cancelled) return;
        now = Math.floor(Date.now() / 1000);
        devices = devicesOf(r);
        peersError = null;
      } catch (e: unknown) {
        if (cancelled) return;
        peersError = e instanceof Error ? e.message : String(e);
        devices = [];
      }
    };

    void fetchOnce();
    const handle = window.setInterval(() => void fetchOnce(), 5000);

    return () => {
      cancelled = true;
      window.clearInterval(handle);
    };
  });

  function selected(): EnrollmentStatus | null {
    return enrollments.find((e) => e.name === selectedName) ?? null;
  }
</script>

<div class="flex h-full flex-col">
  <!-- Network selector (only shown when more than one) -->
  {#if enrollments.length > 1}
    <div class="border-b border-zinc-800 px-3 py-2">
      <div class="flex items-center gap-1 overflow-x-auto">
        {#each enrollments as e}
          <button
            class={selectedName === e.name
              ? 'shrink-0 rounded-md bg-zinc-800 px-2.5 py-1 text-xs text-zinc-100'
              : 'shrink-0 rounded-md px-2.5 py-1 text-xs text-zinc-400 hover:bg-zinc-900 hover:text-zinc-200'}
            onclick={() => (selectedName = e.name)}
            title={networkLine(e, now).text}
          >
            <span class={`mr-1.5 inline-block h-1.5 w-1.5 rounded-full align-middle ${DOT[networkLine(e, now).tone]}`}></span>{e.name}
          </button>
        {/each}
      </div>
    </div>
  {/if}

  {#if selected()}
    {@const e = selected()!}
    {@const line = networkLine(e, now)}
    <div class="space-y-4 p-4">
      <!-- The network: its name, one line saying whether it is connected
           (the reason on hover), and this device. No tiles, no counts:
           the device list says who is connected. -->
      <div class="rounded-lg border border-zinc-800 bg-zinc-900/40 p-4">
        <div class="flex items-baseline gap-2">
          <h2 class="text-lg font-semibold">{e.name}</h2>
          <span class="text-xs text-zinc-500">{e.endpoint}</span>
        </div>
        <p class="mt-1 flex items-center gap-1.5 text-xs text-zinc-300" title={line.title}>
          <span class={`inline-block h-2 w-2 shrink-0 rounded-full ${DOT[line.tone]}`}></span>
          {line.text}
        </p>
        <!-- Phase EE F2: device-identity affordance. For a self-hosted
             product the relevant identity is "which device, against which
             control plane". -->
        <p class="mt-1 text-[11px] text-zinc-500">
          This device:
          {#if agent.status?.hostname}<span class="font-mono text-zinc-400">{agent.status.hostname}</span> ·{/if}
          <span class="font-mono text-zinc-400">{e.meshIp ?? '—'}</span>
        </p>

        {#if e.lastError && !e.switchedOff}
          <div class="mt-3 rounded-md border border-amber-900/40 bg-amber-950/30 px-3 py-2 text-xs text-amber-300">
            {e.lastError}
          </div>
        {/if}

        <div class="mt-4 flex items-center gap-2">
          <button
            type="button"
            disabled={toggling}
            title={toggling
              ? 'Switching network state — please wait'
              : isRunning(e)
              ? 'Disconnect from this network'
              : 'Connect to this network'}
            class={isRunning(e)
              ? 'rounded-md border border-zinc-700 px-3 py-1.5 text-xs text-zinc-300 hover:border-amber-500 hover:text-amber-400 disabled:opacity-50'
              : 'rounded-md bg-emerald-500 px-3 py-1.5 text-xs font-medium text-zinc-950 hover:bg-emerald-400 disabled:opacity-60'}
            onclick={() => toggleConnect(e)}
          >
            {toggling ? '…' : isRunning(e) ? 'Disconnect' : 'Connect'}
          </button>
          <button
            type="button"
            class="rounded-md bg-zinc-800 px-3 py-1.5 text-xs hover:bg-zinc-700"
            onclick={() => openExternal(e.endpoint)}
          >
            Open dashboard
          </button>
          {#if e.dnsDomain}
            <span class="text-[11px] text-zinc-500">
              mesh DNS: <code class="rounded bg-zinc-800 px-1 py-0.5 font-mono">{e.dnsDomain}</code>
            </span>
          {/if}
        </div>
        {#if toggleError}
          <div class="mt-2 rounded-md border border-amber-900/40 bg-amber-950/30 px-3 py-2 text-xs text-amber-300">
            {toggleError}
          </div>
        {/if}

        <!-- Exit node: where this device's internet traffic goes, one exit at a
             time across the device's networks. Older agents send no exitNode;
             then nothing shows. -->
        {#if e.exitNode}
          {@const exit = e.exitNode}
          {@const exitLine = exitStateLine(exit)}
          <div class="mt-4 border-t border-zinc-800 pt-3">
            <div class="flex flex-wrap items-center gap-2 text-xs">
              <span class="text-zinc-400">Exit node</span>
              <select
                aria-label="Exit node"
                title="Send this device's internet traffic through a device of this network. One exit node at a time, across all your networks."
                class="rounded border border-zinc-700 bg-zinc-900 px-1.5 py-1 text-xs text-zinc-200 disabled:opacity-50"
                value={exit.via}
                disabled={!exitAllowed || exit.offered || exitBusy === e.name}
                onchange={(ev) => {
                  const sel = ev.currentTarget as HTMLSelectElement;
                  void chooseExit(e, sel.value, sel);
                }}
              >
                <option value="">None</option>
                {#each exitOptions(exit) as o (o.value)}
                  <option value={o.value} disabled={o.disabled}>{o.label}</option>
                {/each}
              </select>
              {#if internetBlocked(e)}
                <button
                  type="button"
                  class="rounded-md bg-zinc-800 px-2 py-1 text-[11px] hover:bg-zinc-700 disabled:opacity-50"
                  disabled={exitBusy === e.name}
                  onclick={() => chooseExit(e, '')}
                >
                  Turn off
                </button>
              {/if}
            </div>
            {#if !exitAllowed}
              <p class="mt-1.5 text-[11px] text-zinc-500">Not available here: {EXIT_NEEDS_SYSTEM}</p>
            {/if}
            {#if exitLine}
              <p class={`mt-1.5 text-xs ${exitLine.tone === 'warn' ? 'text-amber-300' : 'text-zinc-300'}`}>
                {exitLine.text}
              </p>
            {/if}
            {#if !exit.via && !exit.offered && !exit.choices?.length}
              <p class="mt-1.5 text-[11px] text-zinc-500">No exit node is offered in this network yet</p>
            {/if}
            {#if exitMsg && exitMsg.name === e.name}
              <p class={`mt-1.5 text-[11px] ${exitMsg.ok ? 'text-zinc-400' : 'text-amber-400'}`}>{exitMsg.text}</p>
            {/if}
            {#if exit.offered}
              <p class="mt-2 text-xs text-zinc-300">This device is an exit node for your network</p>
              {#if !exit.serving}
                <p class="mt-0.5 text-[11px] text-amber-400">{exit.reason ? `Not forwarding: ${exitReasonText(exit.reason)}` : 'Not forwarding yet'}</p>
              {/if}
            {/if}
          </div>
        {/if}
      </div>

      <!-- System-mode upsell. Only renders when in bundled mode + at
           least one connected network + not dismissed within 7 days.
           Self-hides once user enables system mode or dismisses. -->
      <SystemModeCTA />

      <!-- Phase HH (v0.11.0): DNS records section. Flattens peer
           hostnames + user-defined DNS records into a single sortable
           list. Read-only — the dashboard's network-detail page is
           where create/delete lives (server's DNS endpoints use
           session auth, not the agent's bearer token). -->
      {#if e.dnsDomain}
        {@const dnsRows = devices.flatMap((p) => {
          const rows: { name: string; peer: string; vpnAddr: string; isCustom: boolean }[] = [];
          if (p.dnsHostname) {
            rows.push({ name: p.dnsHostname, peer: p.name || p.vpnAddr, vpnAddr: p.vpnAddr, isCustom: false });
          }
          for (const custom of p.customDnsNames ?? []) {
            rows.push({ name: custom, peer: p.name || p.vpnAddr, vpnAddr: p.vpnAddr, isCustom: true });
          }
          return rows;
        }).sort((a, b) => a.name.localeCompare(b.name))}
        <div class="rounded-lg border border-zinc-800 bg-zinc-900/40">
          <div class="flex items-center justify-between border-b border-zinc-800 px-4 py-2.5">
            <h3 class="text-xs font-semibold uppercase tracking-wide text-zinc-300">
              DNS records
            </h3>
            <button
              type="button"
              class="text-[10px] text-zinc-400 hover:text-zinc-200"
              onclick={() => openExternal(e.endpoint)}
              title="Add or remove DNS records in the web dashboard"
            >
              Manage in dashboard ↗
            </button>
          </div>
          {#if dnsRows.length === 0}
            <div class="px-4 py-6 text-center text-xs text-zinc-500">
              No DNS records yet for <code class="rounded bg-zinc-800 px-1 py-0.5 font-mono">{e.dnsDomain}</code>.
            </div>
          {:else}
            <ul class="divide-y divide-zinc-800">
              {#each dnsRows as r}
                <li class="flex items-center justify-between px-4 py-2 text-xs">
                  <div class="flex min-w-0 items-center gap-2">
                    <span class="truncate font-mono text-zinc-200">{r.name}</span>
                    {#if r.isCustom}
                      <span class="shrink-0 rounded-md bg-emerald-500/10 px-1.5 py-0.5 text-[9px] uppercase tracking-wide text-emerald-400">
                        custom
                      </span>
                    {/if}
                  </div>
                  <div class="flex shrink-0 items-center gap-3 text-zinc-500">
                    <span class="font-mono">{r.vpnAddr}</span>
                    <span class="text-[10px]">{r.peer}</span>
                  </div>
                </li>
              {/each}
            </ul>
          {/if}
        </div>
      {/if}

      <!-- The devices of the network, every one, in one order (online
           first, then name, until another is picked). Three dots:
           connected, online but not reachable, offline; the reason on
           hover. -->
      <div class="rounded-lg border border-zinc-800 bg-zinc-900/40">
        <div class="flex items-center justify-between border-b border-zinc-800 px-4 py-2.5">
          <h3 class="text-xs font-semibold uppercase tracking-wide text-zinc-300">
            Devices
          </h3>
          <label class="flex items-center gap-1.5 text-[10px] text-zinc-500">
            Sort by
            <select
              class="rounded border border-zinc-700 bg-zinc-900 px-1 py-0.5 text-[10px] text-zinc-300"
              value={sort.key}
              onchange={(ev) => {
                const key = (ev.currentTarget as HTMLSelectElement).value as DeviceSortKey;
                sort = { key, dir: defaultDir(key) };
              }}
            >
              {#each SORT_KEYS as k}
                <option value={k.key}>{k.label}</option>
              {/each}
            </select>
            <button
              type="button"
              class="rounded px-1 text-zinc-400 hover:text-zinc-200"
              title={sort.dir === 'asc' ? 'Ascending: click to reverse' : 'Descending: click to reverse'}
              aria-label="Reverse the order"
              onclick={() => (sort = { key: sort.key, dir: sort.dir === 'asc' ? 'desc' : 'asc' })}
            >
              {sort.dir === 'asc' ? '↑' : '↓'}
            </button>
          </label>
        </div>
        {#if terminalError}
          <div class="px-4 py-2 text-[11px] text-amber-400">Terminal: {terminalError}</div>
        {/if}
        {#if !isRunning(e)}
          <div class="px-4 py-6 text-center text-xs text-zinc-500">
            Not connected. Click Connect to connect this device.
          </div>
        {:else if peersError}
          <div class="px-4 py-3 text-xs text-amber-400">{peersError}</div>
        {:else if shown.length === 0}
          <div class="px-4 py-6 text-center text-xs text-zinc-500">
            No other devices in this network yet.
          </div>
        {:else}
          <ul class="divide-y divide-zinc-800">
            {#each shown as p (p.vpnAddr)}
              {@const view = deviceView(p, now)}
              {@const inSystemMode = agent.status?.runMode === 'system'}
              {@const dnsNames = inSystemMode
                ? [...(p.dnsHostname ? [p.dnsHostname] : []), ...(p.customDnsNames ?? [])]
                : []}
              <li class="px-4 py-2.5 text-xs">
                <div class="flex items-center justify-between">
                  <div class="flex min-w-0 items-center gap-2" title={view.title}>
                    <span class={`inline-block h-2 w-2 shrink-0 rounded-full ${DOT[view.tone]}`}></span>
                    <span class={`truncate font-medium ${p.state === 'offline' ? 'text-zinc-400' : 'text-zinc-200'}`}>
                      {p.name || p.vpnAddr}
                    </span>
                    {#if view.note}
                      <span class="shrink-0 text-[10px] text-zinc-500">{view.note}</span>
                    {/if}
                    <!-- Phase II.4 (v0.11.4): OS as brand-mark SVG
                         with native HTML `title` tooltip. Mirrors the
                         dashboard's OsIcon component at
                         frontend/src/lib/components/os-icon.svelte
                         (which uses shadcn Tooltip — desktop client
                         has no shadcn dep, so we use the native
                         tooltip primitive). Same SVGs, same data
                         surface. -->
                    {#if p.os}
                      {#if p.os === 'darwin'}
                        <span class="shrink-0" title="macOS" aria-label="macOS">
                          <svg class="h-3 w-3 text-zinc-500" viewBox="0 0 24 24" fill="currentColor" xmlns="http://www.w3.org/2000/svg">
                            <path d="M17.05 12.04c-.03-3.18 2.6-4.7 2.72-4.78-1.49-2.17-3.8-2.47-4.62-2.5-1.97-.2-3.84 1.16-4.84 1.16-1.01 0-2.55-1.13-4.19-1.1-2.16.03-4.15 1.25-5.26 3.18-2.24 3.88-.57 9.62 1.62 12.78 1.07 1.55 2.34 3.28 4.01 3.22 1.61-.07 2.22-1.04 4.17-1.04 1.94 0 2.49 1.04 4.2 1 1.74-.03 2.83-1.57 3.89-3.13 1.23-1.79 1.74-3.54 1.77-3.63-.04-.02-3.39-1.3-3.42-5.16zM14.13 3.3c.88-1.07 1.48-2.55 1.32-4.03-1.27.05-2.81.85-3.72 1.92-.81.95-1.53 2.46-1.34 3.91 1.42.11 2.85-.72 3.74-1.8z"/>
                          </svg>
                        </span>
                      {:else if p.os === 'linux'}
                        <span class="shrink-0" title="Linux" aria-label="Linux">
                          <svg class="h-3 w-3 text-zinc-500" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" xmlns="http://www.w3.org/2000/svg">
                            <path d="M12 4c2.5 0 4 2.5 4 6 0 2.5-1 4.5-1 6 0 2 1.8 3 1.8 5H7.2c0-2 1.8-3 1.8-5 0-1.5-1-3.5-1-6 0-3.5 1.5-6 4-6z"/>
                            <circle cx="10.5" cy="9" r="0.6" fill="currentColor"/>
                            <circle cx="13.5" cy="9" r="0.6" fill="currentColor"/>
                          </svg>
                        </span>
                      {:else if p.os === 'windows'}
                        <span class="shrink-0" title="Windows" aria-label="Windows">
                          <svg class="h-3 w-3 text-zinc-500" viewBox="0 0 24 24" fill="currentColor" xmlns="http://www.w3.org/2000/svg">
                            <path d="M3 5.5L10.5 4.5V11H3V5.5zM10.5 12V19L3 18V12H10.5zM11.5 4.4L21 3v9h-9.5V4.4zM21 13v8L11.5 19.7V13H21z"/>
                          </svg>
                        </span>
                      {:else if p.os}
                        <span class="shrink-0 text-[10px] text-zinc-500" title={p.os}>{p.os}</span>
                      {/if}
                    {/if}
                  </div>
                  <div class="flex shrink-0 items-center gap-3 text-zinc-500">
                    <!-- Phase II.3 (v0.11.3): Terminal button replaces
                         the Phase II osascript SSH button. Opens the
                         dashboard's terminal page in a new Tauri
                         webview window — same xterm.js the dashboard
                         already serves, through the control plane, so
                         not for an offline device. Disabled until the
                         device's nodeId + enrollment's networkId are
                         populated (lazy from heartbeat — typically
                         <30s post-enrollment). -->
                    {#if p.state !== 'offline'}
                      <button
                        type="button"
                        class="rounded-md border border-zinc-700 px-1.5 py-0.5 text-[10px] text-zinc-400 hover:border-emerald-500 hover:text-emerald-400 disabled:opacity-50"
                        onclick={() => openTerminalForPeer(p, e)}
                        disabled={!p.nodeId || !e.networkId || openingTerminal !== null}
                        title={!p.nodeId
                          ? 'Terminal not available — peer has not finished enrolling yet'
                          : !e.networkId
                          ? 'Terminal not available — waiting for first heartbeat'
                          : `Open terminal for ${p.name || p.vpnAddr} (opens in new window)`}
                      >
                        {openingTerminal === p.vpnAddr ? '…' : 'Terminal'}
                      </button>
                    {/if}
                  </div>
                </div>
                <div class="mt-0.5 flex flex-wrap items-center gap-x-3 gap-y-0.5 pl-4 text-[10px] text-zinc-500">
                  {#if p.name}
                    <span class="font-mono">{p.vpnAddr}</span>
                  {/if}
                  {#each dnsNames as dns}
                    <span class="font-mono">{dns}</span>
                  {/each}
                </div>
              </li>
            {/each}
          </ul>
        {/if}
      </div>
    </div>
  {:else}
    <div class="flex h-full items-center justify-center text-sm text-zinc-500">
      No networks yet. Click "Add network" above to connect this device.
    </div>
  {/if}
</div>
