<script lang="ts">
	// The exit-node settings of one device, in its row of the network page:
	// whether it is offered as an exit node, and which exit node it uses. Admins
	// change both; other members read them. The words come from $lib/exit-node.ts
	// (tests/exit-node.test.mjs). The design is in docs/wiki/decisions/exit-nodes.md.
	import { nodes as nodesApi, ApiError } from '$lib/api/client';
	import type { NodeResponse } from '$lib/types/api';
	import { exitOfferLine, exitOptions, exitUseLine, type ExitLine } from '$lib/exit-node';
	import { Switch } from '$lib/components/ui/switch/index.js';
	import { toast } from 'svelte-sonner';

	let {
		networkId,
		node,
		nodes,
		isAdmin,
		now,
		onChanged
	}: {
		networkId: string;
		node: NodeResponse;
		nodes: NodeResponse[];
		isAdmin: boolean;
		now: number;
		onChanged: () => Promise<void>;
	} = $props();

	const selectClass = 'rounded-md border bg-background px-2 py-1 text-sm focus:outline-none focus:ring-2 focus:ring-ring disabled:opacity-60';

	// What is being written now. The controls are off meanwhile.
	let busy = $state<'offer' | 'use' | null>(null);
	// Bumped after a failed write, so the controls are drawn again from the server's state.
	let formKey = $state(0);

	const offered = $derived(node.exit?.offer === true);
	const via = $derived(node.exit?.via ?? '');
	const offerLine = $derived(exitOfferLine(node, now));
	const useLine = $derived(exitUseLine(node, nodes));
	const options = $derived(exitOptions(node, nodes, now));
	// A node that uses an exit node cannot be one; an offered node cannot use one.
	const offerLocked = $derived(busy !== null || (!offered && via !== ''));
	const useLocked = $derived(busy !== null || offered);

	function toneClass(line: ExitLine): string {
		return line.tone === 'good' ? 'text-emerald-600 dark:text-emerald-400' : 'text-yellow-600 dark:text-yellow-500';
	}

	async function write(kind: 'offer' | 'use', action: () => Promise<unknown>, failed: string) {
		busy = kind;
		try {
			await action();
			await onChanged();
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : failed);
			formKey++;
		} finally {
			busy = null;
		}
	}

	function setOffer(offer: boolean) {
		return write('offer', () => nodesApi.setExitOffer(networkId, node.id, offer), 'Could not change the exit node offer');
	}

	function setUse(value: string) {
		return write('use', () => nodesApi.setExitUse(networkId, node.id, value), 'Could not change the exit node');
	}
</script>

<div class="mb-2 text-xs font-medium uppercase tracking-wider text-muted-foreground">Exit node</div>
{#if isAdmin}
	{#key formKey}
		<div class="mb-4 flex flex-col gap-3 text-sm">
			<div class="flex flex-wrap items-center gap-3">
				<Switch checked={offered} disabled={offerLocked} onCheckedChange={setOffer} aria-label="Use as exit node" />
				<span>Use as exit node</span>
				{#if offerLine}
					<span class="text-xs {toneClass(offerLine)}">{offerLine.text}</span>
				{/if}
			</div>
			{#if !offered && via !== ''}
				<p class="text-xs text-muted-foreground">This node uses an exit node, so it cannot be one. Turn that off first.</p>
			{/if}
			<div class="flex flex-wrap items-center gap-2">
				<span>Exit node</span>
				<select
					aria-label="Exit node"
					class={selectClass}
					value={via}
					disabled={useLocked}
					onchange={(e) => setUse(e.currentTarget.value)}
				>
					<option value="">None</option>
					{#each options as o (o.value)}
						<option value={o.value} disabled={o.disabled}>{o.label}</option>
					{/each}
				</select>
			</div>
			{#if useLine}
				<p class="text-xs {toneClass(useLine)}">{useLine.text}</p>
			{/if}
			{#if offered}
				<p class="text-xs text-muted-foreground">This node is an exit node, so it does not use one.</p>
			{:else if options.length === 0 && via === ''}
				<p class="text-xs text-muted-foreground">No node of this network is an exit node yet.</p>
			{/if}
		</div>
	{/key}
{:else}
	<div class="mb-4 flex flex-col gap-1 text-sm">
		{#if offered}
			<p>This node is an exit node. {offerLine?.text ?? ''}</p>
		{/if}
		{#if useLine}
			<p class="text-xs {toneClass(useLine)}">{useLine.text}</p>
		{:else}
			<p class="text-xs text-muted-foreground">Internet traffic does not use an exit node.</p>
		{/if}
	</div>
{/if}
