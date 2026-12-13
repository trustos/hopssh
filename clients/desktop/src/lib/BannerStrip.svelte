<script lang="ts">
  import { agent } from './stores.svelte';
  import {
    dismissUpdateBanner,
    installPendingUpdate,
    pendingUpdateVersion
  } from './updater.svelte';
  import { exitStateLine, internetBlocked } from './device-status';

  // Networks whose internet is blocked by their exit node. A state, not an
  // event, so the row has no dismiss: it stays until the exit is turned off
  // or another one is picked.
  let blockedNets = $derived((agent.status?.enrollments ?? []).filter(internetBlocked));

  let installing = $state(false);

  // Dismissing the updater's banner (id -1) remembers the version it offered,
  // so a later check while the app keeps running does not bring it back.
  function dismiss(id: number) {
    if (id === -1) dismissUpdateBanner();
    else agent.dismissBanner(id);
  }
  async function applyUpdate(id: number) {
    installing = true;
    try {
      await installPendingUpdate();
      agent.dismissBanner(id); // the app restarts once it is installed
    } catch (e: unknown) {
      // Keep the banner, with its Install, and say why.
      agent.banners = agent.banners.map((b) =>
        b.id === id
          ? {
              ...b,
              kind: 'error',
              title: 'The update did not install',
              detail: e instanceof Error ? e.message : String(e)
            }
          : b
      );
    } finally {
      installing = false;
    }
  }

  // Translate protocol-y banner titles emitted by the agent into
  // plain-English equivalents. Default-passthrough — anything not
  // in the map renders as-is, so the agent can still surface
  // brand-new alert types without a frontend change. New entries
  // should be added here whenever a stuck-data-plane / handshake-
  // timeout / similar-jargon banner ships agent-side.
  const titleHumanMap: Record<string, string> = {
    'data-plane stuck — recovering': 'Connection paused — reconnecting',
    'data-plane stuck': 'Connection paused',
    'handshake timeout': "Couldn't reach a peer — retrying",
    'cert renewal failed': "Couldn't refresh security keys — will retry",
    'agent unreachable': 'hopssh helper not responding',
  };
  function humanizeTitle(raw: string): string {
    return titleHumanMap[raw] ?? raw;
  }
</script>

{#if agent.banners.length > 0 || blockedNets.length > 0}
  <div class="flex shrink-0 flex-col gap-1 border-b border-zinc-800 bg-zinc-950 p-2">
    {#each blockedNets as e (e.name)}
      {@const line = exitStateLine(e.exitNode)}
      <div class="flex items-start gap-2 rounded-md border border-amber-900/60 bg-amber-950/40 px-3 py-2 text-xs text-amber-200">
        <span class="mt-0.5 inline-block h-2 w-2 shrink-0 rounded-full bg-amber-400"></span>
        <div class="min-w-0 flex-1 font-medium">{e.name}: {line?.text}</div>
      </div>
    {/each}
    {#each agent.banners as b (b.id)}
      <div
        class={
          b.kind === 'error'
            ? 'flex items-start gap-2 rounded-md border border-red-900/60 bg-red-950/40 px-3 py-2 text-xs text-red-200'
            : b.kind === 'warning'
              ? 'flex items-start gap-2 rounded-md border border-amber-900/60 bg-amber-950/40 px-3 py-2 text-xs text-amber-200'
              : 'flex items-start gap-2 rounded-md border border-emerald-900/60 bg-emerald-950/40 px-3 py-2 text-xs text-emerald-200'
        }
      >
        <span class="mt-0.5 inline-block h-2 w-2 shrink-0 rounded-full"
          class:bg-red-400={b.kind === 'error'}
          class:bg-amber-400={b.kind === 'warning'}
          class:bg-emerald-400={b.kind === 'info'}
        ></span>
        <div class="min-w-0 flex-1">
          <div class="font-medium">{humanizeTitle(b.title)}</div>
          {#if b.detail}
            <div class="mt-0.5 text-[11px] text-zinc-400">{b.detail}</div>
          {/if}
        </div>
        {#if b.id === -1 && pendingUpdateVersion()}
          <button
            type="button"
            class="shrink-0 rounded-md bg-emerald-500 px-2.5 py-1 text-[11px] font-medium text-zinc-950 hover:bg-emerald-400 disabled:opacity-60"
            onclick={() => applyUpdate(b.id)}
            disabled={installing}
          >
            {installing ? 'Installing…' : 'Install + restart'}
          </button>
        {/if}
        <button
          type="button"
          aria-label="Dismiss"
          class="shrink-0 rounded-md px-1 text-zinc-500 hover:text-zinc-200"
          onclick={() => dismiss(b.id)}
        >
          ×
        </button>
      </div>
    {/each}
  </div>
{/if}
