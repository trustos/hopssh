<script lang="ts">
	// The steps to put a device on a network: pick the system, pick the kind
	// of install (the desktop app or the command-line agent), follow the
	// steps. Shown in the Join tab and, with a token, in the Add Node dialog
	// of the network page. All wording and commands come from
	// $lib/add-device.ts.
	import { toast } from 'svelte-sonner';
	import { Badge } from '$lib/components/ui/badge/index.js';
	import {
		platforms,
		detectPlatform,
		detectArch,
		kindsFor,
		recommendedKind,
		kindLabel,
		kindHint,
		steps as stepsFor,
		type Platform,
		type Kind,
		type Arch
	} from '$lib/add-device';

	type Props = {
		networkName: string;
		// A one-time enrollment token (Add Node dialog) and the endpoint the
		// server issued it for. With a token only the command line is offered.
		token?: string;
		tokenEndpoint?: string;
	};
	let { networkName, token, tokenEndpoint }: Props = $props();

	const ua = typeof navigator === 'undefined' ? '' : navigator.userAgent;
	const detected = detectPlatform(ua);

	let platform = $state<Platform>(detected);
	let arch = $state<Arch>(detectArch(ua));
	// What the person chose; until they choose, the recommendation for the
	// system that is selected.
	let chosenKind = $state<Kind | null>(null);

	const kinds = $derived(kindsFor(!!token));
	const recommended = $derived(recommendedKind(platform, !!token));
	const kind = $derived(chosenKind && kinds.includes(chosenKind) ? chosenKind : recommended);
	const steps = $derived(
		stepsFor({ platform, kind, arch, origin: window.location.origin, networkName, token, tokenEndpoint })
	);

	let copied = $state('');
	async function copy(text: string) {
		try {
			await navigator.clipboard.writeText(text);
			copied = text;
			toast.success('Copied to clipboard');
			setTimeout(() => {
				if (copied === text) copied = '';
			}, 2000);
		} catch {
			toast.error('Copy failed — please select and copy manually');
		}
	}

	const chip = 'rounded-md border px-3 py-1.5 text-sm transition-colors';
	const on = 'border-primary bg-primary/10 font-medium text-foreground';
	const off = 'text-muted-foreground hover:bg-accent hover:text-foreground';
</script>

<div class="space-y-4">
	<div>
		<p class="mb-2 text-xs font-medium text-muted-foreground">The device you are adding runs</p>
		<div class="flex flex-wrap items-center gap-2" role="group" aria-label="System of the device">
			{#each platforms as p (p.id)}
				<button
					type="button"
					aria-pressed={platform === p.id}
					class="{chip} {platform === p.id ? on : off}"
					onclick={() => (platform = p.id)}
				>
					{p.label}
					{#if p.id === detected}<span class="ml-1 text-xs text-muted-foreground">(this computer)</span>{/if}
				</button>
			{/each}
		</div>
	</div>

	{#if kinds.length > 1}
		<div class="grid gap-2 sm:grid-cols-2" role="group" aria-label="Kind of install">
			{#each kinds as k (k)}
				<button
					type="button"
					aria-pressed={kind === k}
					class="rounded-lg border p-3 text-left transition-colors {kind === k ? 'border-primary bg-primary/5' : 'hover:bg-accent'}"
					onclick={() => (chosenKind = k)}
				>
					<span class="flex flex-wrap items-center gap-2 text-sm font-medium">
						{kindLabel[k]}
						{#if k === recommended}<Badge variant="secondary">Recommended</Badge>{/if}
					</span>
					<span class="mt-1 block text-xs text-muted-foreground">{kindHint(k, platform)}</span>
				</button>
			{/each}
		</div>
	{:else}
		<p class="text-xs text-muted-foreground">
			A token joins through the command-line agent. For the desktop app, use the Join tab instead.
		</p>
	{/if}

	{#if platform === 'windows' && kind === 'cli'}
		<div class="flex items-center gap-2 text-xs text-muted-foreground">
			<span>Processor:</span>
			{#each [['amd64', 'x64 (Intel, AMD)'], ['arm64', 'ARM64']] as [a, label] (a)}
				<button
					type="button"
					aria-pressed={arch === a}
					class="rounded border px-2 py-0.5 {arch === a ? on : off}"
					onclick={() => (arch = a as Arch)}
				>
					{label}
				</button>
			{/each}
		</div>
	{/if}

	<ol class="space-y-3">
		{#each steps as step, n (step.title)}
			<li class="rounded-lg border p-4">
				<p class="text-sm font-medium">{n + 1}. {step.title}</p>
				{#if step.command}
					<p class="mt-1 text-xs text-muted-foreground">{step.shell}:</p>
					<div class="relative mt-2 rounded-md bg-muted p-3 pr-16">
						<pre class="overflow-x-auto whitespace-pre-wrap break-all font-mono text-xs leading-relaxed">{step.command}</pre>
						<button
							type="button"
							onclick={() => copy(step.command!)}
							class="absolute right-2 top-2 rounded bg-muted px-2 py-1 text-xs text-muted-foreground hover:bg-accent hover:text-foreground"
						>
							{copied === step.command ? 'Copied!' : 'Copy'}
						</button>
					</div>
				{/if}
				{#if step.note}
					<p class="mt-2 text-xs text-muted-foreground">{step.note}</p>
				{/if}
				{#if step.link}
					<a
						href={step.link.href}
						target="_blank"
						rel="noopener"
						class="mt-2 inline-block text-xs font-medium text-primary hover:underline"
					>
						{step.link.label} →
					</a>
				{/if}
			</li>
		{/each}
	</ol>
</div>
