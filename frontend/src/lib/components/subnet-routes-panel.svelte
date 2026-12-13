<script lang="ts">
	// The subnet routes of one device, in its row of the network page: the
	// networks behind it that the other devices reach through it. Admins change
	// them; other members read them. The words come from $lib/subnets.ts
	// (tests/subnets.test.mjs). The design is in docs/wiki/decisions/subnet-routes.md.
	import { nodes as nodesApi, ApiError } from '$lib/api/client';
	import type { NodeResponse } from '$lib/types/api';
	import { parseRoutes, subnetsLine } from '$lib/subnets';
	import type { ExitLine } from '$lib/exit-node';
	import { Button } from '$lib/components/ui/button/index.js';
	import { Input } from '$lib/components/ui/input/index.js';
	import { toast } from 'svelte-sonner';

	let {
		networkId,
		node,
		isAdmin,
		now,
		onChanged
	}: {
		networkId: string;
		node: NodeResponse;
		isAdmin: boolean;
		now: number;
		onChanged: () => Promise<void>;
	} = $props();

	const routes = $derived(node.subnets?.routes ?? []);
	const line = $derived(subnetsLine(node, now));
	let text = $state('');
	let busy = $state(false);
	// The box shows the server's routes until the admin types; after a save,
	// what the server canonicalised.
	let typed = $state(false);
	$effect(() => {
		if (!typed) text = routes.join(', ');
	});
	const changed = $derived(parseRoutes(text).join(',') !== routes.join(','));

	function toneClass(l: ExitLine): string {
		return l.tone === 'good' ? 'text-emerald-600 dark:text-emerald-400' : 'text-yellow-600 dark:text-yellow-500';
	}

	async function save() {
		busy = true;
		try {
			const out = await nodesApi.updateRoutes(networkId, node.id, parseRoutes(text));
			typed = false;
			text = (out.routes ?? []).join(', ');
			await onChanged();
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Could not change the subnet routes');
		} finally {
			busy = false;
		}
	}
</script>

<div class="mb-2 text-xs font-medium uppercase tracking-wider text-muted-foreground">Subnet routes</div>
{#if isAdmin}
	<form
		class="mb-4 flex flex-col gap-2 text-sm"
		onsubmit={(e) => {
			e.preventDefault();
			save();
		}}
	>
		<div class="flex flex-wrap items-center gap-2">
			<Input
				class="h-8 max-w-md text-sm"
				aria-label="Subnet routes"
				placeholder="192.168.1.0/24, 10.20.0.0/16"
				bind:value={text}
				oninput={() => (typed = true)}
				disabled={busy}
			/>
			<Button type="submit" size="sm" disabled={busy || !changed}>Save</Button>
		</div>
		{#if line}
			<p class="text-xs {toneClass(line)}">{line.text}</p>
		{/if}
		<p class="text-xs text-muted-foreground">
			Networks behind this device, such as its LAN, that the other devices reach through it. IPv4 only; it needs Linux or macOS with the system network interface.
		</p>
	</form>
{:else if routes.length}
	<div class="mb-4 flex flex-col gap-1 text-sm">
		<p>The other devices reach {routes.join(', ')} through this device.</p>
		{#if line}
			<p class="text-xs {toneClass(line)}">{line.text}</p>
		{/if}
	</div>
{:else}
	<p class="mb-4 text-xs text-muted-foreground">No subnet routes.</p>
{/if}
