<script lang="ts">
	import { onMount } from 'svelte';
	import { goto } from '$app/navigation';
	import { page } from '$app/state';
	import { toast } from 'svelte-sonner';
	import { networks as networksApi, nodes as nodesApi, dns as dnsApi, portForwards as fwdApi, members as membersApi, invites as invitesApi, enrollmentTokens as tokensApi } from '$lib/api/client';
	import { ApiError } from '$lib/api/client';
	import type { NetworkDetailResponse, CreateNodeResponse, DNSRecordResponse, NodeResponse, PortForwardResponse, NetworkMemberResponse, InviteResponse, EnrollmentTokenResponse } from '$lib/types/api';
	import * as Dialog from '$lib/components/ui/dialog/index.js';
	import * as Tabs from '$lib/components/ui/tabs/index.js';
	import * as Alert from '$lib/components/ui/alert/index.js';
	import * as Table from '$lib/components/ui/table/index.js';
	import * as DropdownMenu from '$lib/components/ui/dropdown-menu/index.js';
	import { Button } from '$lib/components/ui/button/index.js';
	import { Input } from '$lib/components/ui/input/index.js';
	import { Label } from '$lib/components/ui/label/index.js';
	import { Badge } from '$lib/components/ui/badge/index.js';
	import { Skeleton } from '$lib/components/ui/skeleton/index.js';
	import { getTerminals } from '$lib/stores/terminals.svelte';
	import { getServerInfo } from '$lib/stores/server-info.svelte';
	import { Zap, Router, Columns3, ChevronDown, ArrowUp, ArrowDown } from 'lucide-svelte';
	import { displayStatus, lighthouseLine, statusHint, statusLabel, statusRank, timeAgo as agoAt } from '$lib/node-status';
	import { sortDevices, defaultDir, type DeviceSortKey, type SortDir } from '$lib/device-order';
	import NetworkTopology from '$lib/components/network-topology.svelte';
	import ActivityTable from '$lib/components/activity-table.svelte';
	import OsIcon from '$lib/components/os-icon.svelte';
	import FirewallTab from '$lib/components/firewall-tab.svelte';
	import NodeReach from '$lib/components/node-reach.svelte';
	import ExitNodePanel from '$lib/components/exit-node-panel.svelte';
	import { exitBadges } from '$lib/exit-node';
	import SubnetRoutesPanel from '$lib/components/subnet-routes-panel.svelte';
	import { subnetBadges } from '$lib/subnets';
	import AddDevice from '$lib/components/add-device.svelte';
	import { tokenExpiry } from '$lib/add-device';
	import { liveTokens, notConnectedYet, timeLeft, tokenKindLabel, tokenMaker } from '$lib/enrollment';

	const termStore = getTerminals();
	const serverInfo = getServerInfo();

	let network = $state<NetworkDetailResponse | null>(null);
	let dnsRecords = $state<DNSRecordResponse[]>([]);
	let networkMembers = $state<NetworkMemberResponse[]>([]);
	let networkInvites = $state<InviteResponse[]>([]);
	// Unused tokens and bundle links: no node exists for them yet.
	let unusedTokens = $state<EnrollmentTokenResponse[]>([]);
	// The last refresh of unusedTokens failed; the list shown is the one before.
	let tokensError = $state(false);
	let revokingToken = $state<string | null>(null);
	let loading = $state(true);
	let error = $state('');

	// Add Node dialog
	let showAddNode = $state(false);
	let addingNode = $state(false);
	let nodeResult = $state<CreateNodeResponse | null>(null);
	let nodeResultCreatedAt = $state(0);
	let addNodeError = $state('');

	// Add DNS dialog
	let showAddDNS = $state(false);
	let dnsName = $state('');
	let dnsIP = $state('');
	let addingDNS = $state(false);
	let addDNSError = $state('');

	// Delete network
	let showDeleteNetwork = $state(false);
	let deleteNetworkConfirm = $state('');
	let deletingNetwork = $state(false);
	let deleteNetworkError = $state('');

	// Port forwards
	let activeForwards = $state<PortForwardResponse[]>([]);
	let forwardNodeId = $state<string | null>(null); // which node's inline form is open
	let fwdRemotePort = $state('');
	let fwdLocalPort = $state('');
	let startingForward = $state(false);

	// Delete node
	let showDeleteNode = $state(false);
	let nodeToDelete = $state<NodeResponse | null>(null);
	let deletingNode = $state(false);
	let deleteNodeError = $state('');

	// Active tab — default to "join" for new networks, "nodes" once there are nodes
	let activeTab = $state<'nodes' | 'dns' | 'firewall' | 'join' | 'members' | 'topology' | 'activity'>('nodes');
	let initialTabSet = $state(false);

	// Rename node
	let renamingNodeId = $state<string | null>(null);
	let renameValue = $state('');

	// Create invite dialog
	let showCreateInvite = $state(false);
	let inviteExpiresIn = $state<string>('86400');
	let inviteMaxUses = $state<string>('');
	let creatingInvite = $state(false);
	let inviteRole = $state<'admin' | 'member'>('member');
	let inviteResult = $state<{ code: string } | null>(null);

	// Role-based access
	const isAdmin = $derived(network?.role === 'admin');


	// Time ticker for reactive timeAgo + reactive stale-status derivation
	let now = $state(Math.floor(Date.now() / 1000));
	const tokenLeft = $derived(tokenExpiry(nodeResultCreatedAt, now));
	const listedTokens = $derived(liveTokens(unusedTokens, now));

	// Wrap the pure displayStatus helper against the reactive `now`
	// ticker so call sites read `stateOf(node)` without repeating args.
	// Recomputes every second; mirrors the server's effectiveStatus.
	const stateOf = (n: NodeResponse) => displayStatus(n, now);

	// The lighthouse line in the header; its dot like a device's.
	const lighthouse = $derived(lighthouseLine(network?.lighthouse, network?.lighthousePort ?? null));
	const lighthouseDot = { good: 'bg-primary', warn: 'bg-orange-500', bad: 'bg-red-500', idle: 'bg-gray-400 dark:bg-gray-600' };

	// Per-peer drill-down: click a node row to expand a nested table
	// of that node's peers. Keyed by nodeId; reactive Set reassignment.
	let expandedNodes = $state<Set<string>>(new Set());

	// Nodes table column visibility — Linear/Vercel-style "Columns" menu
	// replaces the prior Tailwind hidden-?:table-cell breakpoint hiding.
	// Status / Name / Actions are pinned (always visible — row identity).
	// Everything else is user-toggleable, persisted in localStorage so
	// preferences carry across reloads. Versioned key (`v1`) so future
	// schema changes can migrate.
	type NodeColKey = 'capabilities' | 'ip' | 'physicalIp' | 'dns' | 'os' | 'client' | 'lastSeen' | 'version' | 'joined';
	const NODE_COL_LABELS: Record<NodeColKey, string> = {
		capabilities: 'Capabilities',
		ip: 'IP',
		physicalIp: 'Physical IP',
		dns: 'DNS',
		os: 'OS',
		client: 'Client',
		lastSeen: 'Last Seen',
		version: 'Version',
		joined: 'Joined'
	};
	const NODE_COL_WIDE_DEFAULTS: Record<NodeColKey, boolean> = {
		capabilities: true, ip: true, physicalIp: false, dns: true, os: true, client: true, lastSeen: true, version: true, joined: false
	};
	// Narrow viewport defaults: hit the columns most users won't miss.
	// IP/Client/Version are diagnostic; lastSeen + DNS + OS are scanned
	// every visit so they stay on by default.
	const NODE_COL_NARROW_DEFAULTS: Record<NodeColKey, boolean> = {
		capabilities: true, ip: false, physicalIp: false, dns: true, os: true, client: false, lastSeen: true, version: false, joined: false
	};
	function loadNodeCols(): Record<NodeColKey, boolean> {
		try {
			const raw = typeof localStorage !== 'undefined' ? localStorage.getItem('hopssh.nodes-cols-v1') : null;
			if (raw) {
				const parsed = JSON.parse(raw);
				return { ...NODE_COL_WIDE_DEFAULTS, ...parsed };
			}
		} catch { /* ignore */ }
		// First-time visit: pick a default based on viewport width so the
		// table fits without horizontal scroll on first paint.
		if (typeof window !== 'undefined' && !window.matchMedia('(min-width: 1280px)').matches) {
			return { ...NODE_COL_NARROW_DEFAULTS };
		}
		return { ...NODE_COL_WIDE_DEFAULTS };
	}
	let nodeCols = $state<Record<NodeColKey, boolean>>(loadNodeCols());
	$effect(() => {
		try {
			localStorage.setItem('hopssh.nodes-cols-v1', JSON.stringify(nodeCols));
		} catch { /* private mode / quota — silently ignore */ }
	});
	// The order of the devices table (src/lib/device-order.ts): online
	// first, then by name, until a column header picks another. A second
	// click on the same header turns the direction. Kept like the columns.
	const NODE_SORT_KEYS: DeviceSortKey[] = ['status', 'name', 'ip', 'physicalIp', 'os', 'lastSeen', 'version', 'joined'];
	function loadNodeSort(): { key: DeviceSortKey; dir: SortDir } {
		try {
			const saved = JSON.parse(localStorage.getItem('hopssh.nodes-sort-v1') ?? 'null');
			if (NODE_SORT_KEYS.includes(saved?.key) && (saved.dir === 'asc' || saved.dir === 'desc')) return saved;
		} catch { /* ignore */ }
		return { key: 'status', dir: 'asc' };
	}
	let nodeSort = $state(loadNodeSort());
	$effect(() => {
		try {
			localStorage.setItem('hopssh.nodes-sort-v1', JSON.stringify(nodeSort));
		} catch { /* private mode / quota — silently ignore */ }
	});
	function sortNodesBy(key: DeviceSortKey) {
		nodeSort = nodeSort.key === key
			? { key, dir: nodeSort.dir === 'asc' ? 'desc' : 'asc' }
			: { key, dir: defaultDir(key) };
	}
	// Dynamic colspan for the per-row drill-down + inline forward form:
	// pinned (Status + Name + Actions = 3) + visible toggleables.
	const nodeRowSpan = $derived(
		3 + (Object.values(nodeCols) as boolean[]).filter(Boolean).length
	);

	// "Hide offline" toggle — separate from the admin-only Clean-up button.
	// Users with read-only access (or admins who don't want to delete)
	// can declutter the view without mutating the network.
	function loadHideOffline(): boolean {
		try {
			return typeof localStorage !== 'undefined' && localStorage.getItem('hopssh.nodes-hide-offline-v1') === '1';
		} catch { return false; }
	}
	let hideOffline = $state(loadHideOffline());
	$effect(() => {
		try {
			localStorage.setItem('hopssh.nodes-hide-offline-v1', hideOffline ? '1' : '0');
		} catch { /* ignore */ }
	});

	// Activity feed: in-memory ring buffer of the last 50 WS events.
	// Not persisted — resets on page load; matches "live tail" UX.
	interface ActivityEvent {
		at: number;    // unix seconds
		type: string;  // "node.enrolled", "node.status", ...
		data: Record<string, unknown>;
	}
	const ACTIVITY_MAX = 50;
	let activity = $state<ActivityEvent[]>([]);
	function pushActivity(ev: ActivityEvent) {
		const next = [ev, ...activity];
		activity = next.length > ACTIVITY_MAX ? next.slice(0, ACTIVITY_MAX) : next;
	}

	// Resolve a nodeId → a readable name via the current network's
	// node list.
	function nodeName(nodeId: string | undefined): string {
		if (!nodeId) return '';
		const nodes = network?.nodes ?? [];
		const match = nodes.find(n => n.id === nodeId);
		return match?.dnsName || match?.hostname || nodeId.slice(0, 8);
	}

	// Human-readable label for each event type the server emits.
	function activityLabel(ev: ActivityEvent): string {
		const { type, data } = ev;
		const d = data as Record<string, string>;
		const who = nodeName(d.nodeId);
		switch (type) {
			case 'node.enrolled':     return `${who} enrolled`;
			case 'node.status':       return `${who} ${d.status ?? 'updated'}`;
			case 'node.renamed':      return `${who} renamed`;
			case 'node.capabilities': return `${who} capabilities changed`;
			case 'node.exit':         return `${who} exit node changed`;
			case 'node.deleted':      return `${who} deleted`;
			case 'dns.changed':       return 'DNS records changed';
			case 'member.changed':    return 'membership changed';
			default:                  return type;
		}
	}
	function toggleExpand(nodeId: string) {
		const next = new Set(expandedNodes);
		if (next.has(nodeId)) next.delete(nodeId); else next.add(nodeId);
		expandedNodes = next;
	}

	// Resolve a peer's mesh IP → hostname via the current network's
	// node list. Returns "" when unknown (e.g., peer was deleted but
	// is still in the reporting node's hostmap).
	function peerHostname(vpnAddr: string): string {
		const nodes = network?.nodes ?? [];
		const match = nodes.find(n => (n.nebulaIP ?? '').split('/')[0] === vpnAddr);
		return match?.dnsName || match?.hostname || '';
	}

	// A source node in "Who can reach this device".
	function reachNodeName(nodeId: string): string {
		const match = (network?.nodes ?? []).find((n) => n.id === nodeId);
		return match?.dnsName || match?.hostname || `device ${nodeId.slice(0, 8)}`;
	}

	const networkId = $derived(page.params.id!);

	// Every device of the network, Hide offline or not. Excludes the synthetic
	// lighthouse entry — it's a topology-only affordance, not a real enrolled
	// node. The counts that must not move with Hide offline (the offline
	// count, the empty state, the delete warning) are made from this.
	const allDevices = $derived((network?.nodes ?? []).filter(n => n.nodeType !== 'lighthouse'));

	// The devices shown. When the user toggles "Hide offline" we further
	// filter rows whose computed status (incl. stale-check) is offline, so
	// dead rows stop drowning the live ones.
	const visibleNodes = $derived(
		sortDevices(
			allDevices.filter(n => !hideOffline || stateOf(n) !== 'offline'),
			nodeSort.key,
			nodeSort.dir,
			(n) => ({
				name: n.dnsName || n.hostname || n.id,
				ip: n.nebulaIP,
				statusRank: statusRank(stateOf(n)),
				physicalIp: n.agentRealIP ?? undefined,
				os: n.os,
				version: n.agentVersion,
				lastSeen: n.lastSeenAt ?? undefined,
				joined: n.createdAt
			})
		)
	);

	// The topology draws the lighthouse as the hub the devices hang from.
	// visibleNodes leaves it out (it is not a device), so add it back here;
	// it was never drawn before.
	const topologyNodes = $derived([
		...(network?.nodes ?? []).filter((n) => n.nodeType === 'lighthouse'),
		...visibleNodes
	]);

	// A device's peers in its drill-down, by name. Not the lighthouse: it
	// is not one of the user's devices, and the network's header says
	// whether it is up.
	function devicePeers(node: NodeResponse) {
		const lighthouse = (network?.nodes ?? []).find((n) => n.nodeType === 'lighthouse');
		const lighthouseIP = (lighthouse?.nebulaIP ?? '').split('/')[0];
		return sortDevices(
			(node.peers ?? []).filter((p) => p.vpnAddr !== lighthouseIP),
			'name',
			'asc',
			(p) => ({ name: peerHostname(p.vpnAddr) || p.vpnAddr, ip: p.vpnAddr, statusRank: 0 })
		);
	}

	// The Add Node dialog shows a token a device may use any moment.
	const waitingForDevice = $derived(showAddNode && !!nodeResult);

	// Offline node count for the "Hide offline" switch, by the same rule the
	// switch filters with. Counted from every device, not the shown ones:
	// with Hide offline on, the offline ones are not shown, and the switch
	// would have no count to turn it off by.
	// Nothing deletes them by itself unless the server sets
	// HOPSSH_NODE_PRUNE_AGE_HOURS: a deleted machine must be enrolled
	// again. This button is for zombie rows (e.g. after dev-test
	// re-enrollments).
	const offlineCount = $derived(
		allDevices.filter(n => stateOf(n) === 'offline').length
	);
	// What Clean up removes: the devices the server has marked offline (the
	// prune deletes by that status). The page calls a device offline up to
	// 30 s before the server's sweeper does, so this is not offlineCount.
	const prunableCount = $derived(
		allDevices.filter(n => n.status === 'offline').length
	);
	let pruning = $state(false);
	let pruneError = $state('');
	async function pruneOfflineNodes() {
		if (!isAdmin || prunableCount === 0) return;
		if (!confirm(`Remove ${prunableCount} offline node(s)? This is permanent: a removed machine has to be enrolled again.`)) return;
		pruning = true;
		pruneError = '';
		try {
			// olderThanSeconds: 0 → wipe ALL offline rows immediately.
			const res = await fetch(`/api/networks/${networkId}/nodes/prune`, {
				method: 'POST',
				headers: { 'Content-Type': 'application/json' },
				body: JSON.stringify({ olderThanSeconds: 0 })
			});
			if (!res.ok) throw new Error(`HTTP ${res.status}`);
			await loadNetwork();
		} catch (e) {
			pruneError = e instanceof Error ? e.message : 'Prune failed';
		} finally {
			pruning = false;
		}
	}

	// Push node-offline status into the terminals store for every open
	// session that targets a node on THIS network. Reactive via both
	// `network.nodes` (refetched on heartbeat events) and `now` (the
	// 1-second ticker inside stateOf), so a node stale-ing out flips
	// the terminal banner within ≤1 s of the client-side threshold
	// crossing — same freshness as the node-row itself.
	$effect(() => {
		const nodes = network?.nodes ?? [];
		for (const session of termStore.sessions) {
			if (session.networkId !== networkId) continue;
			const node = nodes.find(n => n.id === session.nodeId);
			if (!node) continue;
			termStore.setNodeOffline(session.id, stateOf(node) === 'offline');
		}
	});

	onMount(() => {
		// Tick every second for timeAgo + token countdown.
		const tickInterval = setInterval(() => {
			now = Math.floor(Date.now() / 1000);
		}, 1_000);

		// Debounced reload: prevents flickering from rapid WebSocket events.
		let reloadTimer: ReturnType<typeof setTimeout> | null = null;
		function debouncedReload() {
			if (reloadTimer) return; // already scheduled
			reloadTimer = setTimeout(() => {
				reloadTimer = null;
				loadNetwork();
			}, 500);
		}

		// WebSocket for real-time events with polling fallback.
		let ws: WebSocket | null = null;
		let wsRetryTimer: ReturnType<typeof setTimeout> | null = null;

		function connectEvents() {
			if (!networkId) return;
			const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
			ws = new WebSocket(`${proto}//${window.location.host}/api/networks/${networkId}/events`);
			ws.onmessage = (msg) => {
				debouncedReload();
				// Push a copy into the activity ring buffer for the
				// Activity tab. Best-effort — ignore unparseable.
				try {
					const evt = JSON.parse(msg.data);
					if (evt && typeof evt.type === 'string') {
						pushActivity({
							at: Math.floor(Date.now() / 1000),
							type: evt.type,
							data: evt.data ?? {},
						});
					}
				} catch { /* ignore */ }
			};
			ws.onclose = () => {
				ws = null;
				wsRetryTimer = setTimeout(connectEvents, 30_000);
			};
			ws.onerror = () => {
				ws?.close();
			};
		}

		// Load network first, then connect WebSocket.
		loadNetwork().then(() => connectEvents());

		// Fallback poll: 30s normally. Faster (10s) while a token waits for a device.
		let lastPoll = 0;
		const pollInterval = setInterval(() => {
			const now = Date.now();
			const interval = waitingForDevice ? 10_000 : 30_000;
			if (now - lastPoll < interval) return;
			if (!ws || ws.readyState !== WebSocket.OPEN || waitingForDevice) {
				lastPoll = now;
				loadNetwork();
			}
		}, 5_000);

		return () => {
			clearInterval(tickInterval);
			clearInterval(pollInterval);
			if (reloadTimer) clearTimeout(reloadTimer);
			if (wsRetryTimer) clearTimeout(wsRetryTimer);
			if (ws) ws.close();
		};
	});

	async function loadNetwork() {
		// Only show loading skeleton on first load — subsequent refreshes update silently.
		if (!network) loading = true;
		error = '';
		try {
			network = await networksApi.get(networkId);
			// v0.10.89 (F7): every sub-fetch self-degrades to []. The
			// network-detail page is page-blocked ONLY by networksApi.get;
			// a single failed sub-call must not 404 the whole view. Pre-fix,
			// dnsApi.list lacked a .catch and threw the whole page into
			// "network not found" for member-role users (when dns.go
			// ListDNSRecords still gated on CanAccessNetwork — fixed in F6,
			// but F7 hardens the page so a future regression can't repeat).
			dnsRecords = await dnsApi.list(networkId).catch(() => []);
			activeForwards = await fwdApi.list(networkId).catch(() => []);
			networkMembers = await membersApi.list(networkId).catch(() => []);
			try {
				unusedTokens = await tokensApi.list(networkId);
				tokensError = false;
			} catch {
				tokensError = true;
			}
			if (network.role === 'admin') {
				networkInvites = await invitesApi.list(networkId).catch(() => []);
			}
			// Default to "join" tab for empty networks on first load
			if (!initialTabSet) {
				initialTabSet = true;
				// ?tab=join: someone who just accepted an invite still has to add a device.
				if (network.nodes.length === 0 || page.url.searchParams.get('tab') === 'join') {
					activeTab = 'join';
				}
			}
		} catch (e) {
			error = e instanceof Error ? e.message : 'Failed to load network';
		} finally {
			loading = false;
		}
	}

	async function addNode() {
		addingNode = true;
		addNodeError = '';
		nodeResult = null;
		try {
			const result = await nodesApi.create(networkId);
			// Cancelled while the token was being made: it stays listed under
			// Unused tokens, and the closed dialog does not hold it.
			if (!showAddNode) {
				loadNetwork();
				return;
			}
			nodeResult = result;
			nodeResultCreatedAt = Math.floor(Date.now() / 1000);
		} catch (e) {
			addNodeError = e instanceof ApiError ? e.message : 'Failed to create node';
		} finally {
			addingNode = false;
		}
	}

	async function revokeToken(id: string) {
		revokingToken = id;
		try {
			await tokensApi.revoke(networkId, id);
			unusedTokens = unusedTokens.filter(t => t.id !== id);
			toast.success('Token revoked');
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Failed to revoke the token');
		} finally {
			revokingToken = null;
		}
	}

	let lastCopied = $state('');

	function copyToClipboard(text: string, label = 'Copied to clipboard') {
		const doCopy = () => {
			lastCopied = text;
			toast.success(label);
			setTimeout(() => { if (lastCopied === text) lastCopied = ''; }, 2000);
		};
		if (navigator.clipboard?.writeText) {
			navigator.clipboard.writeText(text).then(doCopy).catch(() => fallbackCopy(text, label));
		} else {
			fallbackCopy(text, label);
		}
	}

	function fallbackCopy(text: string, label: string) {
		const textarea = document.createElement('textarea');
		textarea.value = text;
		textarea.style.position = 'fixed';
		textarea.style.opacity = '0';
		document.body.appendChild(textarea);
		textarea.select();
		try {
			document.execCommand('copy');
			lastCopied = text;
			toast.success(label);
			setTimeout(() => { if (lastCopied === text) lastCopied = ''; }, 2000);
		} catch {
			toast.error('Copy failed — please select and copy manually');
		}
		document.body.removeChild(textarea);
	}

	function copyBtnLabel(text: string): string {
		return lastCopied === text ? 'Copied!' : 'Copy';
	}

	function closeAddNode() {
		const hadResult = !!nodeResult;
		showAddNode = false;
		nodeResult = null;
		addNodeError = '';
		if (hadResult) loadNetwork();
	}

	async function addDNSRecord(e: Event) {
		e.preventDefault();
		addingDNS = true;
		addDNSError = '';
		try {
			await dnsApi.create(networkId, dnsName.trim(), dnsIP.trim());
			showAddDNS = false;
			dnsName = '';
			dnsIP = '';
			dnsRecords = await dnsApi.list(networkId);
		} catch (e) {
			addDNSError = e instanceof ApiError ? e.message : 'Failed to create DNS record';
		} finally {
			addingDNS = false;
		}
	}

	async function deleteNetwork() {
		if (!network || deleteNetworkConfirm !== network.name) return;
		deletingNetwork = true;
		deleteNetworkError = '';
		try {
			await networksApi.delete(networkId);
			goto('/');
		} catch (e) {
			deleteNetworkError = e instanceof ApiError ? e.message : 'Failed to delete network';
		} finally {
			deletingNetwork = false;
		}
	}

	function confirmDeleteNode(node: NodeResponse) {
		nodeToDelete = node;
		showDeleteNode = true;
		deleteNodeError = '';
	}

	async function deleteNode() {
		if (!nodeToDelete) return;
		deletingNode = true;
		deleteNodeError = '';
		try {
			await nodesApi.delete(networkId, nodeToDelete.id);
			showDeleteNode = false;
			nodeToDelete = null;
			await loadNetwork();
		} catch (e) {
			deleteNodeError = e instanceof ApiError ? e.message : 'Failed to delete node';
		} finally {
			deletingNode = false;
		}
	}

	async function checkHealth(node: NodeResponse) {
		try {
			const h = await nodesApi.health(networkId, node.id);
			toast.success(`${node.hostname || node.id.slice(0, 8)}: ${h.status} — uptime ${h.uptime}`);
			// Refresh to update last_seen
			await loadNetwork();
		} catch (e) {
			toast.error(`Health check failed: ${e instanceof ApiError ? e.message : 'unreachable'}`);
		}
	}

	async function startForward(nodeId: string, e: Event) {
		e.preventDefault();
		const remote = parseInt(fwdRemotePort);
		if (!remote || remote < 1 || remote > 65535) return;
		const local = fwdLocalPort ? parseInt(fwdLocalPort) : undefined;
		startingForward = true;
		try {
			const pf = await fwdApi.start(networkId, nodeId, remote, local);
			activeForwards = [...activeForwards, pf];
			forwardNodeId = null;
			fwdRemotePort = '';
			fwdLocalPort = '';
			const addr = `localhost:${pf.localPort}`;
			copyToClipboard(addr, `Forwarding ${addr} — copied to clipboard`);
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Failed to start forward');
		} finally {
			startingForward = false;
		}
	}

	async function stopForward(fwdId: string) {
		try {
			await fwdApi.stop(networkId, fwdId);
			activeForwards = activeForwards.filter(f => f.id !== fwdId);
			toast.success('Port forward stopped');
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Failed to stop forward');
		}
	}

	function copyAddr(port: number) {
		copyToClipboard(`localhost:${port}`);
	}

	function nodeHostname(nodeId: string): string {
		const node = network?.nodes.find(n => n.id === nodeId);
		return node?.hostname || nodeId.slice(0, 8);
	}

	async function deleteDNS(recordId: string) {
		try {
			await dnsApi.delete(networkId, recordId);
			dnsRecords = await dnsApi.list(networkId);
			toast.success('DNS record deleted');
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Failed to delete DNS record');
		}
	}

	async function createInvite(ev: Event) {
		ev.preventDefault();
		creatingInvite = true;
		try {
			const opts: { maxUses?: number; expiresIn?: number; role?: 'admin' | 'member' } = {};
			if (inviteExpiresIn && inviteExpiresIn !== '0') opts.expiresIn = parseInt(inviteExpiresIn);
			if (inviteMaxUses) opts.maxUses = parseInt(inviteMaxUses);
			if (inviteRole) opts.role = inviteRole;
			const result = await invitesApi.create(networkId, opts);
			inviteResult = { code: result.code };
			networkInvites = await invitesApi.list(networkId).catch(() => []);
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Failed to create invite');
		} finally {
			creatingInvite = false;
		}
	}

	function copyInviteLink(code: string) {
		copyToClipboard(`${window.location.origin}/invite/${code}`, 'Invite link copied');
	}

	async function revokeInvite(inviteId: string) {
		try {
			await invitesApi.delete(networkId, inviteId);
			networkInvites = networkInvites.filter(i => i.id !== inviteId);
			toast.success('Invite revoked');
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Failed to revoke invite');
		}
	}

	async function removeMember(memberId: string) {
		try {
			await membersApi.remove(networkId, memberId);
			networkMembers = networkMembers.filter(m => m.id !== memberId);
			toast.success('Member removed');
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Failed to remove member');
		}
	}

	async function renameNode(nodeId: string) {
		const name = renameValue.trim();
		if (!name) return;
		try {
			await nodesApi.rename(networkId, nodeId, name);
			renamingNodeId = null;
			renameValue = '';
			await loadNetwork();
			toast.success('Node renamed');
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Failed to rename node');
		}
	}

	function statusColor(status: string) {
		switch (status) {
			case 'online': return 'bg-primary animate-hop-pulse';
			// Degraded = online, but by its own report it can't reach the
			// lighthouse (statusHint says since when).
			case 'degraded': return 'bg-orange-500 animate-pulse';
			case 'enrolled': return 'bg-yellow-500';
			case 'offline': return 'bg-gray-400 dark:bg-gray-600';
			default: return 'bg-muted-foreground/30';
		}
	}

	function timeAgo(ts: number | null): string {
		return agoAt(ts, now);
	}

	function hasCap(node: NodeResponse, cap: string): boolean {
		return node.capabilities?.includes(cap) ?? false;
	}

	async function toggleCapability(node: NodeResponse, cap: string) {
		const caps = node.capabilities || [];
		const newCaps = caps.includes(cap) ? caps.filter(c => c !== cap) : [...caps, cap];
		try {
			await nodesApi.updateCapabilities(networkId, node.id, newCaps);
			await loadNetwork();
		} catch (e) {
			toast.error(e instanceof ApiError ? e.message : 'Failed to update capabilities');
		}
	}
</script>

<svelte:head>
	<title>{network?.name ?? 'Network'} - hopssh</title>
</svelte:head>

<div class="p-6">
	{#if loading}
		<Skeleton class="mb-6 h-8 w-48" />
		<div class="space-y-3">
			{#each Array(3) as _}
				<Skeleton class="h-16 w-full rounded-lg" />
			{/each}
		</div>
	{:else if error}
		<Alert.Root variant="destructive">
			<Alert.Description>{error}</Alert.Description>
		</Alert.Root>
	{:else if network}
		<!-- Header -->
		<div class="mb-6 flex items-center justify-between">
			<div>
				<h1 class="text-2xl font-semibold">{network.name}</h1>
				<div class="flex flex-wrap items-center gap-3 text-sm text-muted-foreground">
					<span class="font-mono">{network.subnet}</span>
					<span>DNS: <span class="font-mono">.{network.dnsDomain}</span></span>
					{#if lighthouse}
						<span class="inline-flex items-center gap-1.5" title={lighthouse.title}>
							<span class="h-2 w-2 rounded-full {lighthouseDot[lighthouse.tone]}"></span>
							{lighthouse.text}
						</span>
					{/if}
				</div>
			</div>
			{#if isAdmin}
				<Button
					variant="destructive"
					size="sm"
					onclick={() => { showDeleteNetwork = true; deleteNetworkConfirm = ''; deleteNetworkError = ''; }}
				>
					Delete Network
				</Button>
			{/if}
		</div>

		<!-- Tabs -->
		<Tabs.Root bind:value={activeTab} class="mb-4">
			<Tabs.List>
				<Tabs.Trigger value="join">Join</Tabs.Trigger>
				<Tabs.Trigger value="nodes">Nodes ({visibleNodes.length})</Tabs.Trigger>
				<Tabs.Trigger value="topology" class="hidden sm:inline-flex">Topology</Tabs.Trigger>
				<Tabs.Trigger value="dns">DNS</Tabs.Trigger>
				<Tabs.Trigger value="firewall">Firewall</Tabs.Trigger>
				<Tabs.Trigger value="members">Members ({networkMembers.length})</Tabs.Trigger>
				<Tabs.Trigger value="activity">Activity{activity.length > 0 ? ` (${activity.length})` : ''}</Tabs.Trigger>
			</Tabs.List>
		</Tabs.Root>

		<!-- Nodes Tab -->
		{#if activeTab === 'nodes'}
			<!-- Active Forwards -->
			{#if activeForwards.length > 0}
				<div class="mb-4 rounded-lg border bg-primary/5 p-3">
					<div class="mb-2 text-xs font-medium uppercase tracking-wider text-muted-foreground">
						Active Forwards
					</div>
					{#each activeForwards as fwd}
						{@const fwdNode = network?.nodes.find(n => n.id === fwd.nodeId)}
						{@const fwdOffline = !!fwdNode && stateOf(fwdNode) === 'offline'}
						<div class="flex items-center justify-between border-b border-primary/10 py-1.5 last:border-0 font-mono text-sm {fwdOffline ? 'opacity-60' : ''}">
							<span>
								<span class="text-muted-foreground">{nodeHostname(fwd.nodeId)}</span>
								<span class="text-muted-foreground">:</span>{fwd.remotePort}
								<span class="text-muted-foreground mx-1">→</span>
								localhost:{fwd.localPort}
								{#if fwdOffline}
									<span class="ml-2 inline-flex items-center gap-1 rounded-full border px-2 py-0.5 text-[10px] font-medium bg-destructive/10 text-destructive border-destructive/20">
										node offline
									</span>
								{/if}
							</span>
							<div class="flex gap-1">
								<button
									onclick={() => window.open(fwdApi.proxyUrl(networkId, fwd.nodeId, fwd.remotePort), '_blank')}
									class="rounded px-2 py-0.5 text-xs text-emerald-600 hover:bg-emerald-600/10"
								>
									Open
								</button>
								<button
									onclick={() => copyAddr(fwd.localPort)}
									class="rounded px-2 py-0.5 text-xs text-muted-foreground hover:text-foreground"
								>
									Copy
								</button>
								<button
									onclick={() => stopForward(fwd.id)}
									class="rounded px-2 py-0.5 text-xs text-destructive hover:bg-destructive/10"
								>
									Stop
								</button>
							</div>
						</div>
					{/each}
				</div>
			{/if}

			{#if isAdmin && prunableCount > 0}
				<!-- Admin-only "Clean up offline nodes" affordance, e.g. after
				     dev re-enrollments leave many ghost rows. -->
				<div class="mb-3 flex items-center justify-between rounded-lg border border-dashed p-3 text-xs">
					<div class="text-muted-foreground">
						{prunableCount} offline node{prunableCount === 1 ? '' : 's'} cluttering the topology.
						{#if pruneError}<span class="ml-2 text-destructive">{pruneError}</span>{/if}
					</div>
					<button
						onclick={pruneOfflineNodes}
						disabled={pruning}
						class="rounded-md border border-destructive/50 px-3 py-1 text-xs text-destructive hover:bg-destructive/10 disabled:opacity-50"
					>
						{pruning ? 'Removing…' : 'Clean up'}
					</button>
				</div>
			{/if}
			{#if allDevices.length === 0}
				<div class="rounded-lg border border-dashed p-8 text-center">
					<p class="mb-2 text-lg font-medium">No nodes yet</p>
					<p class="mb-4 text-sm text-muted-foreground">
						Install hopssh on a device and join it to this network.
					</p>
					<Button onclick={() => (activeTab = 'join')}>Add a device</Button>
				</div>
			{:else}
				<!-- Toolbar: hide-offline + columns-toggle. Status / Name /
				     Actions are pinned (row identity); everything else is
				     user-toggleable via the Columns dropdown. State is
				     persisted in localStorage (hopssh.nodes-cols-v1). The
				     table itself wraps in overflow-x-auto so any user
				     combination of visible columns degrades to scoped
				     horizontal scroll, never page-level scroll. -->
				<div class="mb-2 flex flex-wrap items-center justify-end gap-2">
					{#if offlineCount > 0}
						<label class="flex cursor-pointer items-center gap-2 text-xs text-muted-foreground">
							<input type="checkbox" bind:checked={hideOffline} class="h-3.5 w-3.5 rounded border-muted-foreground/40" />
							Hide offline ({offlineCount})
						</label>
					{/if}
					<DropdownMenu.Root>
						<DropdownMenu.Trigger class="inline-flex items-center gap-1.5 rounded-md border bg-background px-2.5 py-1 text-xs hover:bg-accent">
							<Columns3 class="h-3.5 w-3.5" />
							Columns
							<ChevronDown class="h-3 w-3 opacity-60" />
						</DropdownMenu.Trigger>
						<DropdownMenu.Content align="end" class="w-44">
							<DropdownMenu.Label class="text-xs">Toggle columns</DropdownMenu.Label>
							<DropdownMenu.Separator />
							{#each Object.keys(NODE_COL_LABELS) as k (k)}
								<DropdownMenu.CheckboxItem bind:checked={nodeCols[k as NodeColKey]}>
									{NODE_COL_LABELS[k as NodeColKey]}
								</DropdownMenu.CheckboxItem>
							{/each}
						</DropdownMenu.Content>
					</DropdownMenu.Root>
				</div>
				<!-- A header that sorts the table by its column. -->
				{#snippet sortHead(label: string, key: DeviceSortKey)}
					<Table.Head aria-sort={nodeSort.key === key ? (nodeSort.dir === 'asc' ? 'ascending' : 'descending') : 'none'}>
						<button
							type="button"
							onclick={() => sortNodesBy(key)}
							class="inline-flex cursor-pointer items-center gap-1 hover:text-foreground {nodeSort.key === key ? 'text-foreground' : ''}"
							title="Sort by {label}"
						>
							{label}
							{#if nodeSort.key === key}
								{#if nodeSort.dir === 'asc'}<ArrowUp class="h-3 w-3" />{:else}<ArrowDown class="h-3 w-3" />{/if}
							{/if}
						</button>
					</Table.Head>
				{/snippet}
				<div class="rounded-lg border overflow-x-auto">
					<Table.Root class="text-sm">
						<Table.Header>
							<Table.Row>
								{@render sortHead('Status', 'status')}
								{@render sortHead('Name', 'name')}
								{#if nodeCols.capabilities}<Table.Head>Capabilities</Table.Head>{/if}
								{#if nodeCols.ip}{@render sortHead('IP', 'ip')}{/if}
								{#if nodeCols.physicalIp}{@render sortHead('Physical IP', 'physicalIp')}{/if}
								{#if nodeCols.dns}<Table.Head>DNS</Table.Head>{/if}
								{#if nodeCols.os}{@render sortHead('OS', 'os')}{/if}
								{#if nodeCols.client}<Table.Head>Client</Table.Head>{/if}
								{#if nodeCols.lastSeen}{@render sortHead('Last Seen', 'lastSeen')}{/if}
								{#if nodeCols.version}{@render sortHead('Version', 'version')}{/if}
								{#if nodeCols.joined}{@render sortHead('Joined', 'joined')}{/if}
								<Table.Head class="text-right">Actions</Table.Head>
							</Table.Row>
						</Table.Header>
						<Table.Body>
							{#each visibleNodes as node (node.id)}
								{@const isExpanded = expandedNodes.has(node.id)}
								{@const peers = devicePeers(node)}
								{@const canExpand = node.nodeType !== 'lighthouse'}
								<tr class="border-b last:border-0 hover:bg-accent/50">
									<td class="px-4 py-3">
										<div class="flex items-center gap-2" title={notConnectedYet(node) ? 'It has its certificate but has never connected. hopssh does not remove it by itself.' : statusHint(node, now)}>
											{#if canExpand}
												<button
													onclick={() => toggleExpand(node.id)}
													class="text-muted-foreground hover:text-foreground transition-transform duration-150 {isExpanded ? 'rotate-90' : ''}"
													aria-label={isExpanded ? 'Hide details' : 'Show peers and who can reach it'}
													title={isExpanded ? 'Hide details' : 'Show peers and who can reach it'}
												>
													<svg class="h-3 w-3" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 18 15 12 9 6"/></svg>
												</button>
											{:else}
												<span class="inline-block h-3 w-3"></span>
											{/if}
											<div class="h-2.5 w-2.5 rounded-full transition-colors duration-500 {statusColor(stateOf(node))}"></div>
											<span class="whitespace-nowrap text-xs text-muted-foreground">{statusLabel(stateOf(node))}</span>
											{#if notConnectedYet(node)}
												<span class="whitespace-nowrap text-xs text-yellow-500">not connected yet</span>
											{/if}
										</div>
									</td>
									<td class="px-4 py-3 max-w-[220px]">
										{#if renamingNodeId === node.id}
											<form onsubmit={(e) => { e.preventDefault(); renameNode(node.id); }} class="flex items-center gap-1">
												<input
													type="text"
													bind:value={renameValue}
													class="w-32 rounded border bg-background px-2 py-0.5 font-mono text-sm focus:outline-none focus:ring-1 focus:ring-ring"
													autofocus
												/>
												<button type="submit" class="rounded px-1.5 py-0.5 text-xs text-primary hover:bg-primary/10">Save</button>
												<button type="button" onclick={() => { renamingNodeId = null; }} class="rounded px-1.5 py-0.5 text-xs text-muted-foreground hover:text-foreground">Cancel</button>
											</form>
										{:else}
											<span class="group flex items-center gap-1">
												{#if hasCap(node, 'terminal') && stateOf(node) === 'online'}
													<button
														onclick={() => termStore.open(networkId, node.id, node.dnsName || node.hostname || node.id.slice(0, 8))}
														class="cursor-pointer truncate whitespace-nowrap font-mono font-medium text-primary hover:underline"
														title={node.dnsName || node.hostname || node.id.slice(0, 8)}
													>
														{node.dnsName || node.hostname || node.id.slice(0, 8)}
													</button>
												{:else}
													<span
														class="truncate whitespace-nowrap font-mono font-medium"
														title={node.dnsName || node.hostname || node.id.slice(0, 8)}
													>
														{node.dnsName || node.hostname || node.id.slice(0, 8)}
													</span>
												{/if}
												{#if isAdmin}
													<button
														onclick={() => { renamingNodeId = node.id; renameValue = node.dnsName || node.hostname || ''; }}
														class="shrink-0 cursor-pointer rounded px-1 text-xs text-muted-foreground/40 hover:text-foreground transition-colors"
														title="Rename node"
														aria-label="Rename node"
													>
														&#9998;
													</button>
												{/if}
												{#each [...exitBadges(node, network?.nodes ?? []), ...subnetBadges(node, now)] as b (b.text)}
													<Badge variant="outline" class="shrink-0 text-[10px] {b.blocked ? 'border-yellow-500/50 text-yellow-600 dark:text-yellow-500' : ''}" title={b.title}>{b.text}</Badge>
												{/each}
											</span>
										{/if}
									</td>
									{#if nodeCols.capabilities}
									<td class="px-4 py-3">
										<div class="flex gap-1">
											{#each ['terminal', 'health', 'forward'] as cap}
												{#if isAdmin}
													<button
														onclick={() => toggleCapability(node, cap)}
														class="cursor-pointer rounded-full border px-2 py-0.5 text-xs transition-all {hasCap(node, cap) ? 'border-primary/30 bg-primary/15 text-primary hover:bg-primary/25' : 'border-transparent bg-muted text-muted-foreground/40 line-through hover:border-muted-foreground/20 hover:text-muted-foreground/60'}"
														title="{hasCap(node, cap) ? 'Click to disable' : 'Click to enable'} {cap}"
														aria-label="{hasCap(node, cap) ? 'Disable' : 'Enable'} {cap}"
													>
														{cap === 'terminal' ? 'TTY' : cap === 'health' ? 'Health' : 'Fwd'}
													</button>
												{:else if hasCap(node, cap)}
													<span class="rounded-full bg-primary/15 px-2 py-0.5 text-xs text-primary">{cap === 'terminal' ? 'TTY' : cap === 'health' ? 'Health' : 'Fwd'}</span>
												{/if}
											{/each}
										</div>
									</td>
									{/if}
									{#if nodeCols.ip}
									<td class="px-4 py-3 font-mono text-muted-foreground whitespace-nowrap">{node.nebulaIP}</td>
									{/if}
									{#if nodeCols.physicalIp}
									<td class="px-4 py-3 font-mono text-muted-foreground whitespace-nowrap" title="The address it last checked in from">{node.agentRealIP ?? '—'}</td>
									{/if}
									{#if nodeCols.dns}
									<td class="px-4 py-3 font-mono text-muted-foreground text-xs whitespace-nowrap">
										{#if node.dnsName || node.hostname}
											{node.dnsName || node.hostname}.{network.dnsDomain}
										{:else}
											<span class="text-muted-foreground/50">—</span>
										{/if}
									</td>
									{/if}
									{#if nodeCols.os}
									<td class="px-4 py-3 text-xs whitespace-nowrap">
										<!-- Phase II.4 (v0.11.4): OS rendered as brand-mark
										     icon with shadcn Tooltip on hover. Saves
										     ~33px column width vs the previous text labels
										     (macOS / Linux / Windows / em-dash) and matches
										     the device-list pattern of Tailscale, Slack,
										     1Password. The OsIcon component is shared with
										     any future surface that needs the same
										     rendering — see frontend/src/lib/components/
										     os-icon.svelte. -->
										<OsIcon os={node.os} />
									</td>
									{/if}
									{#if nodeCols.client}
									<td class="px-4 py-3 text-xs whitespace-nowrap">
										{#if node.nodeType === 'lighthouse'}
											<span class="text-muted-foreground/50">—</span>
										{:else if node.clientType === 'desktop'}
											<span class="inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium" title="Running the hopssh desktop app">Desktop</span>
										{:else if node.clientType === 'cli'}
											<span class="inline-flex items-center rounded-full border px-2 py-0.5 text-[10px] font-medium text-muted-foreground" title="Running the standalone hop-agent CLI">CLI</span>
										{:else}
											<span class="text-muted-foreground/50">—</span>
										{/if}
									</td>
									{/if}
									{#if nodeCols.lastSeen}
									<td class="px-4 py-3 text-muted-foreground whitespace-nowrap">{timeAgo(node.lastSeenAt)}</td>
									{/if}
									{#if nodeCols.version}
									<td class="px-4 py-3 font-mono text-xs whitespace-nowrap">
										{#if node.nodeType === 'lighthouse' || !node.agentVersion}
											<span class="text-muted-foreground/50">—</span>
										{:else if serverInfo.current && node.agentVersion !== serverInfo.current}
											<span class="text-amber-500" title="This device runs another version than the server ({serverInfo.current}). To update it: {node.clientType === 'desktop' ? 'open the hopssh app on the device, then Settings and Check for updates' : 'run on the device hop-agent update (with sudo on macOS and Linux, in an Administrator PowerShell on Windows)'}">
												{node.agentVersion}
											</span>
										{:else}
											<span class="text-muted-foreground">{node.agentVersion}</span>
										{/if}
									</td>
									{/if}
									{#if nodeCols.joined}
									<td class="px-4 py-3 text-muted-foreground whitespace-nowrap" title={new Date(node.createdAt * 1000).toLocaleString()}>
										{new Date(node.createdAt * 1000).toLocaleDateString()}
									</td>
									{/if}
									<td class="px-4 py-3 text-right">
										<div class="flex justify-end gap-1">
											{#if hasCap(node, 'health') && stateOf(node) === 'online'}
												<button
													onclick={() => checkHealth(node)}
													class="rounded px-2 py-1 text-xs text-muted-foreground hover:bg-accent hover:text-foreground"
												>
													Health
												</button>
											{/if}
											{#if hasCap(node, 'terminal') && stateOf(node) === 'online'}
												<button
													onclick={() => termStore.open(networkId, node.id, node.dnsName || node.hostname || node.id.slice(0, 8))}
													class="rounded px-2 py-1 text-xs font-medium text-primary hover:bg-primary/10"
												>
													Terminal
												</button>
											{/if}
											{#if hasCap(node, 'forward') && stateOf(node) === 'online'}
												<button
													onclick={() => { forwardNodeId = forwardNodeId === node.id ? null : node.id; fwdRemotePort = ''; fwdLocalPort = ''; }}
													class="rounded px-2 py-1 text-xs text-primary hover:bg-primary/10"
												>
													Forward
												</button>
											{/if}
											{#if isAdmin}
												<span class="mx-0.5 border-l border-muted"></span>
												<button
													onclick={() => confirmDeleteNode(node)}
													class="rounded px-2 py-1 text-xs text-destructive/60 hover:text-destructive hover:bg-destructive/10"
												>
													Delete
												</button>
											{/if}
										</div>
									</td>
								</tr>
								<!-- Per-peer drill-down and who can reach it: expanded on chevron click above. -->
								{#if isExpanded && canExpand}
									<tr class="bg-muted/30">
										<td colspan={nodeRowSpan} class="px-6 py-3">
											{#if peers.length > 0}
											<div class="mb-2 text-xs font-medium uppercase tracking-wider text-muted-foreground">
												Peers
											</div>
											<div class="mb-4 rounded border overflow-x-auto">
												<Table.Root class="text-xs">
													<Table.Header>
														<Table.Row class="bg-background/50">
															<Table.Head>Peer</Table.Head>
															<Table.Head>Mesh IP</Table.Head>
															<Table.Head>Type</Table.Head>
															<Table.Head class="hidden md:table-cell">Remote</Table.Head>
															<Table.Head class="text-right">RTT</Table.Head>
														</Table.Row>
													</Table.Header>
													<Table.Body>
														{#each peers as peer (peer.vpnAddr)}
															<tr class="border-b last:border-0">
																<td class="px-3 py-2 font-mono">{peerHostname(peer.vpnAddr) || '—'}</td>
																<td class="px-3 py-2 font-mono text-muted-foreground">{peer.vpnAddr}</td>
																<td class="px-3 py-2">
																	{#if peer.direct}
																		<span class="inline-flex items-center gap-1 rounded-full border px-2 py-0.5 font-medium bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 border-emerald-500/20">
																			<Zap class="h-3 w-3" />Direct
																		</span>
																	{:else}
																		<span class="inline-flex items-center gap-1 rounded-full border px-2 py-0.5 font-medium bg-blue-500/10 text-blue-600 dark:text-blue-400 border-blue-500/20">
																			<Router class="h-3 w-3" />Relayed
																		</span>
																	{/if}
																</td>
																<td class="hidden md:table-cell px-3 py-2 font-mono text-muted-foreground">{peer.remoteAddr || '—'}</td>
																<td
																	class="px-3 py-2 text-right font-mono text-muted-foreground"
																	title={peer.direct ? (peer.rttMs ? `Agent-measured TCP-connect RTT (EWMA-smoothed)` : 'No RTT sample yet') : 'RTT only measured for direct peers'}
																>
																	{#if peer.direct && peer.rttMs}
																		{peer.rttMs} ms
																	{:else}
																		<span class="text-muted-foreground/50">—</span>
																	{/if}
																</td>
															</tr>
														{/each}
													</Table.Body>
												</Table.Root>
											</div>
											{/if}
											<ExitNodePanel networkId={networkId} {node} nodes={network?.nodes ?? []} isAdmin={isAdmin} {now} onChanged={loadNetwork} />
											{#if node.nodeType !== 'lighthouse'}
												<SubnetRoutesPanel {networkId} {node} {isAdmin} {now} onChanged={loadNetwork} />
											{/if}
											<NodeReach {networkId} nodeId={node.id} nodeName={reachNodeName} />
										</td>
									</tr>
								{/if}
								<!-- Inline port forward form -->
								{#if forwardNodeId === node.id}
									<tr class="bg-muted/50">
										<td colspan={nodeRowSpan} class="px-4 py-3">
											<form onsubmit={(e) => startForward(node.id, e)} class="flex items-center gap-3">
												<span class="text-sm text-muted-foreground">Forward from {node.dnsName || node.hostname || node.id.slice(0, 8)}:</span>
												<div class="flex items-center gap-1">
													<span class="text-xs text-muted-foreground" title="Port on the remote node">Remote port</span>
													<input
														type="number"
														bind:value={fwdRemotePort}
														min="1"
														max="65535"
														required
														placeholder="5432"
														class="w-20 rounded border bg-background px-2 py-1 font-mono text-sm focus:outline-none focus:ring-1 focus:ring-ring"
													/>
												</div>
												<div class="flex items-center gap-1">
													<span class="text-xs text-muted-foreground" title="Local port on your machine (auto-assigned if empty)">Local port</span>
													<input
														type="number"
														bind:value={fwdLocalPort}
														min="0"
														max="65535"
														placeholder="auto"
														class="w-20 rounded border bg-background px-2 py-1 font-mono text-sm focus:outline-none focus:ring-1 focus:ring-ring"
													/>
												</div>
												<button
													type="submit"
													disabled={startingForward || !fwdRemotePort}
													class="rounded bg-primary px-3 py-1 text-xs font-medium text-primary-foreground hover:bg-primary/90 disabled:opacity-50"
													title="Open a TCP tunnel (for self-hosted / non-HTTP services)"
												>
													{startingForward ? 'Starting...' : 'Start TCP'}
												</button>
												<button
													type="button"
													disabled={!fwdRemotePort}
													onclick={() => { const port = parseInt(fwdRemotePort); if (port > 0 && port <= 65535) window.open(fwdApi.proxyUrl(networkId, node.id, port), '_blank'); }}
													class="rounded bg-emerald-600 px-3 py-1 text-xs font-medium text-white hover:bg-emerald-700 disabled:opacity-50"
													title="Open the service in a new browser tab (proxied through the control plane)"
												>
													Open in Browser
												</button>
												<button
													type="button"
													onclick={() => { forwardNodeId = null; }}
													class="text-xs text-muted-foreground hover:text-foreground"
												>
													Cancel
												</button>
											</form>
										</td>
									</tr>
								{/if}
							{/each}
						</Table.Body>
					</Table.Root>
				</div>
			{/if}

		<!-- Topology Tab: live connection-quality graph. Hidden under sm;
		     the tabular drill-down from the Nodes tab covers mobile. -->
		{:else if activeTab === 'topology'}
			{#if allDevices.length === 0}
				<div class="rounded-lg border border-dashed p-8 text-center">
					<p class="mb-2 text-lg font-medium">No nodes yet</p>
					<p class="text-sm text-muted-foreground">Add nodes first to see the topology.</p>
				</div>
			{:else}
				<NetworkTopology nodes={topologyNodes} {now} />
				<p class="mt-3 text-xs text-muted-foreground">
					Lines reflect what each node reports; asymmetric colors (one green, one blue) mean
					one side hole-punched but the other fell back to relay — normal during recovery,
					worth investigating if it persists.
				</p>
			{/if}

		<!-- DNS Tab -->
		{:else if activeTab === 'dns'}
			<div class="mb-4 flex items-center justify-between">
				<p class="text-sm text-muted-foreground">
					All resolvable names on <span class="font-mono">.{network.dnsDomain}</span>
				</p>
				{#if isAdmin}
					<button
						onclick={() => (showAddDNS = true)}
						class="rounded-md bg-primary px-3 py-1.5 text-xs font-medium text-primary-foreground hover:bg-primary/90"
					>
						Add Record
					</button>
				{/if}
			</div>

			{@const autoRecords = allDevices
				.filter(n => n.nebulaIP && (n.dnsName || n.hostname))
				.map(n => ({ name: n.dnsName || n.hostname, ip: n.nebulaIP.split('/')[0], source: 'auto' as const, id: n.id }))}
			{@const customRecordsMapped = dnsRecords.map(r => ({ name: r.name, ip: r.nebulaIP, source: 'custom' as const, id: r.id }))}
			{@const allRecords = [...autoRecords, ...customRecordsMapped]}

			{#if allRecords.length === 0}
				<div class="rounded-lg border border-dashed p-8 text-center">
					<p class="mb-1 text-sm text-muted-foreground">No DNS records yet.</p>
					<p class="text-xs text-muted-foreground">Node hostnames are added automatically when agents enroll. You can also add custom records.</p>
				</div>
			{:else}
				<div class="rounded-lg border overflow-x-auto">
					<Table.Root class="text-sm">
						<Table.Header>
							<Table.Row>
								<Table.Head>Hostname</Table.Head>
								<Table.Head>Resolves to</Table.Head>
								<Table.Head class="hidden md:table-cell">FQDN</Table.Head>
								<Table.Head class="hidden sm:table-cell">Source</Table.Head>
								<Table.Head></Table.Head>
							</Table.Row>
						</Table.Header>
						<Table.Body>
							{#each allRecords as record}
								<!-- Taken here, where network is known to be set; the
								     copy button's closure would see it as possibly null. -->
								{@const fqdn = `${record.name}.${network.dnsDomain}`}
								<tr class="border-b last:border-0 hover:bg-accent/50">
									<td class="px-4 py-3 font-mono font-medium">{record.name}</td>
									<td class="px-4 py-3 font-mono text-muted-foreground">{record.ip}</td>
									<td class="hidden md:table-cell px-4 py-3">
										<span class="font-mono text-xs text-muted-foreground">{fqdn}</span>
										<button onclick={() => copyToClipboard(fqdn)} class="ml-1 rounded px-1 py-0.5 text-xs text-muted-foreground/40 hover:text-foreground" title="Copy FQDN">&#128203;</button>
									</td>
									<td class="hidden sm:table-cell px-4 py-3">
										<Badge variant={record.source === 'auto' ? 'secondary' : 'default'}>
											{record.source}
										</Badge>
									</td>
									<td class="px-4 py-3 text-right">
										{#if record.source === 'custom' && isAdmin}
											<button
												onclick={() => deleteDNS(record.id)}
												class="rounded px-2 py-1 text-xs text-destructive hover:bg-destructive/10"
											>
												Delete
											</button>
										{/if}
									</td>
								</tr>
							{/each}
						</Table.Body>
					</Table.Root>
				</div>
			{/if}

		{:else if activeTab === 'firewall'}
			<FirewallTab {networkId} nodes={network.nodes.filter((n) => n.nodeType !== 'lighthouse')} />

		<!-- Join Tab -->
		{:else if activeTab === 'join'}
			<div class="max-w-xl space-y-8">
				<div>
					<h3 class="mb-1 text-lg font-medium">Join this network</h3>
					<p class="mb-4 text-sm text-muted-foreground">
						Connect your device to <span class="font-mono font-medium">{network.name}</span> and
						access services by name (e.g. <span class="font-mono">jellyfin.{network.dnsDomain}</span>).
					</p>

					<AddDevice networkName={network.name} />
					<p class="mt-3 text-xs text-muted-foreground">
						After joining, the device is reachable as <span class="font-mono">hostname.{network.dnsDomain}</span>.
					</p>
				</div>

				{#if isAdmin}
					<div class="border-t pt-6">
						<h3 class="mb-1 font-medium text-muted-foreground">Add with a token instead?</h3>
						<p class="mb-3 text-sm text-muted-foreground">
							Generate a one-time token to join a server from the command line, with no browser on it.
						</p>
						<button
							onclick={() => { showAddNode = true; addNode(); }}
							class="rounded-md border px-4 py-2 text-sm font-medium hover:bg-accent"
						>
							Add Node
						</button>
					</div>
				{/if}

				{#if listedTokens.length > 0 || tokensError}
					<div class="border-t pt-6">
						<h3 class="mb-1 font-medium text-muted-foreground">Unused tokens</h3>
						<p class="mb-3 text-sm text-muted-foreground">
							Each lets one device join until it expires. No device has used them yet, so they hold no address.
						</p>
						{#if tokensError}
							<p class="mb-3 text-sm text-amber-600 dark:text-amber-400">
								Couldn't refresh the unused tokens; this list may be out of date.
							</p>
						{/if}
						{#if listedTokens.length > 0}
						<div class="rounded-lg border overflow-x-auto">
							<Table.Root class="text-sm">
								<Table.Header>
									<Table.Row>
										<Table.Head>Kind</Table.Head>
										<Table.Head>Made by</Table.Head>
										<Table.Head>Expires in</Table.Head>
										<Table.Head></Table.Head>
									</Table.Row>
								</Table.Header>
								<Table.Body>
									{#each listedTokens as tok (tok.id)}
										<tr class="border-b last:border-0">
											<td class="px-4 py-2">{tokenKindLabel(tok.kind)}</td>
											<td class="px-4 py-2 text-muted-foreground">{tokenMaker(tok, networkMembers)}</td>
											<td class="px-4 py-2 font-mono text-muted-foreground whitespace-nowrap">{timeLeft(tok.expiresAt, now)}</td>
											<td class="px-4 py-2 text-right">
												<button
													onclick={() => revokeToken(tok.id)}
													disabled={revokingToken === tok.id}
													class="rounded-md border px-2.5 py-1 text-xs hover:bg-accent disabled:opacity-50"
												>
													{revokingToken === tok.id ? 'Revoking…' : 'Revoke'}
												</button>
											</td>
										</tr>
									{/each}
								</Table.Body>
							</Table.Root>
						</div>
						{/if}
					</div>
				{/if}
			</div>

		<!-- Members Tab -->
		{:else if activeTab === 'members'}
			<div class="space-y-6">
				{#if isAdmin}
					<div class="flex items-center justify-between">
						<p class="text-sm text-muted-foreground">
							{networkMembers.length} {networkMembers.length === 1 ? 'member' : 'members'}
						</p>
						<button
							onclick={() => { showCreateInvite = true; inviteResult = null; }}
							class="rounded-md bg-primary px-3 py-1.5 text-xs font-medium text-primary-foreground hover:bg-primary/90"
						>
							Create Invite
						</button>
					</div>
				{/if}

				{#if networkMembers.length > 0}
					<div class="rounded-lg border overflow-x-auto">
						<Table.Root class="text-sm">
							<Table.Header>
								<Table.Row>
									<Table.Head>Name</Table.Head>
									<Table.Head class="hidden sm:table-cell">Email</Table.Head>
									<Table.Head>Role</Table.Head>
									<Table.Head class="hidden md:table-cell">Joined</Table.Head>
									{#if isAdmin}<Table.Head></Table.Head>{/if}
								</Table.Row>
							</Table.Header>
							<Table.Body>
								{#each networkMembers as member}
									<tr class="border-b last:border-0 hover:bg-accent/50">
										<td class="px-4 py-3 font-medium">{member.name}</td>
										<td class="hidden sm:table-cell px-4 py-3 text-muted-foreground">{member.email}</td>
										<td class="px-4 py-3">
											<Badge variant={member.role === 'admin' ? 'default' : 'secondary'}>{member.role === 'admin' ? 'Admin' : 'Member'}</Badge>
										</td>
										<td class="hidden md:table-cell px-4 py-3 text-muted-foreground">{timeAgo(member.createdAt)}</td>
										{#if isAdmin}
											<td class="px-4 py-3 text-right">
												{#if member.role !== 'admin'}
													<button
														onclick={() => removeMember(member.id)}
														class="rounded px-2 py-1 text-xs text-destructive hover:bg-destructive/10"
													>
														Remove
													</button>
												{/if}
											</td>
										{/if}
									</tr>
								{/each}
							</Table.Body>
						</Table.Root>
					</div>
				{:else}
					<div class="rounded-lg border border-dashed p-8 text-center">
						<p class="text-sm text-muted-foreground">You're the only member. Create an invite link to share this network with your team.</p>
					</div>
				{/if}

				{#if isAdmin && networkInvites.length > 0}
					<div>
						<h3 class="mb-2 text-sm font-medium text-muted-foreground">Active Invites</h3>
						<div class="rounded-lg border">
							{#each networkInvites as invite}
								<div class="flex items-center justify-between border-b px-4 py-3 last:border-0">
									<div class="flex items-center gap-3">
										<span class="font-mono text-xs text-muted-foreground">{invite.code.slice(0, 12)}...</span>
										{#if invite.maxUses}
											<span class="text-xs text-muted-foreground">{invite.useCount}/{invite.maxUses} uses</span>
										{:else}
											<span class="text-xs text-muted-foreground">{invite.useCount} uses</span>
										{/if}
										{#if invite.expiresAt}
											{@const remaining = invite.expiresAt - Math.floor(Date.now() / 1000)}
											{#if remaining > 0}
												<span class="text-xs text-muted-foreground">expires {remaining > 86400 ? `in ${Math.floor(remaining / 86400)}d` : remaining > 3600 ? `in ${Math.floor(remaining / 3600)}h` : `in ${Math.floor(remaining / 60)}m`}</span>
											{:else}
												<span class="text-xs text-destructive">expired</span>
											{/if}
										{:else}
											<span class="text-xs text-muted-foreground">no expiry</span>
										{/if}
									</div>
									<div class="flex gap-1">
										<button onclick={() => copyInviteLink(invite.code)} class="rounded px-2 py-1 text-xs text-muted-foreground hover:text-foreground">Copy Link</button>
										<button onclick={() => revokeInvite(invite.id)} class="rounded px-2 py-1 text-xs text-destructive hover:bg-destructive/10">Revoke</button>
									</div>
								</div>
							{/each}
						</div>
					</div>
				{/if}
			</div>
		{:else if activeTab === 'activity'}
			<!-- Persisted activity log (last 24h by default) merged with
			     the live WebSocket ring buffer for events that fired
			     while the tab was open. -->
			<ActivityTable
				{networkId}
				{network}
				liveEvents={activity}
				{now}
			/>
		{/if}

		<!-- Create Invite Dialog -->
		<Dialog.Root bind:open={showCreateInvite}>
			<Dialog.Content class="sm:max-w-sm">
				{#if inviteResult}
					<Dialog.Header>
						<Dialog.Title>Invite Created</Dialog.Title>
						<Dialog.Description>Share this link with your team.</Dialog.Description>
					</Dialog.Header>
					<div class="relative rounded-md bg-muted p-3 pr-16">
						<pre class="overflow-x-auto font-mono text-xs">{window.location.origin}/invite/{inviteResult.code}</pre>
						<button onclick={() => copyInviteLink(inviteResult!.code)} class="absolute right-2 top-2 rounded bg-muted px-2 py-1 text-xs text-muted-foreground hover:bg-accent hover:text-foreground">{copyBtnLabel(`${window.location.origin}/invite/${inviteResult.code}`)}</button>
					</div>
					<Dialog.Footer>
						<Button variant="outline" onclick={() => { showCreateInvite = false; }}>Done</Button>
					</Dialog.Footer>
				{:else}
					<Dialog.Header>
						<Dialog.Title>Create Invite</Dialog.Title>
					</Dialog.Header>
					<form onsubmit={createInvite} class="space-y-4">
						<!-- Role first: it's the most consequential decision and we
						     don't want it buried under expiry/max-uses where a hurried
						     admin might miss it. The default 'member' is correct for
						     ~90% of invites; admin promotion should be a deliberate
						     choice. -->
						<div class="space-y-2">
							<Label for="invite-role">Role</Label>
							<select id="invite-role" bind:value={inviteRole} class="w-full rounded-md border bg-background px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-ring">
								<option value="member">Member — can join network, enroll their device, use terminal</option>
								<option value="admin">Admin — full access, can manage nodes, DNS, invites</option>
							</select>
							<p class="text-[11px] text-muted-foreground">
								Members can enroll their own devices into this network. Admins additionally manage other nodes and invites.
							</p>
						</div>
						<div class="space-y-2">
							<Label for="invite-expiry">Expires in</Label>
							<select id="invite-expiry" bind:value={inviteExpiresIn} class="w-full rounded-md border bg-background px-3 py-2 text-sm focus:outline-none focus:ring-2 focus:ring-ring">
								<option value="3600">1 hour</option>
								<option value="86400">24 hours</option>
								<option value="604800">7 days</option>
								<option value="2592000">30 days</option>
								<option value="0">Never</option>
							</select>
						</div>
						<div class="space-y-2">
							<Label for="invite-max-uses">Max uses</Label>
							<Input id="invite-max-uses" type="number" bind:value={inviteMaxUses} min="1" placeholder="Unlimited" />
						</div>
						<Dialog.Footer>
							<Button type="button" variant="outline" onclick={() => { showCreateInvite = false; }}>Cancel</Button>
							<Button type="submit" disabled={creatingInvite}>
								{creatingInvite ? 'Creating...' : 'Create Invite'}
							</Button>
						</Dialog.Footer>
					</form>
				{/if}
			</Dialog.Content>
		</Dialog.Root>

		<!-- Add Node Dialog -->
		<Dialog.Root bind:open={showAddNode} onOpenChange={(open) => { if (!open) closeAddNode(); }}>
			<Dialog.Content class="sm:max-w-lg">
				<Dialog.Header>
					<Dialog.Title>Add Node</Dialog.Title>
				</Dialog.Header>
				{#if addingNode}
					<div class="flex items-center gap-3 py-4">
						<div class="h-5 w-5 animate-spin rounded-full border-2 border-primary border-t-transparent"></div>
						<span class="text-sm text-muted-foreground">Generating enrollment token...</span>
					</div>
				{:else if addNodeError}
					<Alert.Root variant="destructive">
						<Alert.Description>{addNodeError}</Alert.Description>
					</Alert.Root>
				{:else if nodeResult}
					<div class="space-y-4">
						<AddDevice networkName={network.name} token={nodeResult.enrollmentToken} tokenEndpoint={nodeResult.endpoint} />
						<div class="text-xs text-muted-foreground">
							{#if nodeResultCreatedAt > 0}
								{#if tokenLeft.state === 'ok'}
									<p>Token expires in {Math.floor(tokenLeft.left / 60)}m {tokenLeft.left % 60}s. The device gets its address when it joins.</p>
								{:else if tokenLeft.state === 'soon'}
									<p class="text-destructive font-medium">Token expires in {tokenLeft.left}s!</p>
								{:else}
									<p class="text-destructive font-medium">Token expired — close and generate a new one.</p>
								{/if}
							{/if}
						</div>
					</div>
				{/if}
				<Dialog.Footer>
					<Button variant="outline" onclick={closeAddNode}>
						{nodeResult ? 'Done' : 'Cancel'}
					</Button>
				</Dialog.Footer>
			</Dialog.Content>
		</Dialog.Root>

		<!-- Add DNS Dialog -->
		<Dialog.Root bind:open={showAddDNS}>
			<Dialog.Content class="sm:max-w-sm">
				<Dialog.Header>
					<Dialog.Title>Add DNS Record</Dialog.Title>
				</Dialog.Header>
				<form onsubmit={addDNSRecord} class="space-y-4">
					{#if addDNSError}
						<Alert.Root variant="destructive">
							<Alert.Description>{addDNSError}</Alert.Description>
						</Alert.Root>
					{/if}
					<div class="space-y-2">
						<Label for="dns-name">Hostname</Label>
						<div class="flex items-center gap-1">
							<Input id="dns-name" type="text" bind:value={dnsName} required placeholder="jellyfin" class="font-mono" />
							<span class="text-sm text-muted-foreground">.{network.dnsDomain}</span>
						</div>
					</div>
					<div class="space-y-2">
						<Label for="dns-ip">VPN IP</Label>
						<Input id="dns-ip" type="text" bind:value={dnsIP} required placeholder="10.42.1.3" class="font-mono" />
					</div>
					<Dialog.Footer>
						<Button type="button" variant="outline" onclick={() => { showAddDNS = false; addDNSError = ''; }}>Cancel</Button>
						<Button type="submit" disabled={addingDNS || !dnsName.trim() || !dnsIP.trim()}>
							{addingDNS ? 'Creating...' : 'Create'}
						</Button>
					</Dialog.Footer>
				</form>
			</Dialog.Content>
		</Dialog.Root>
	{/if}

	<!-- Delete Network Dialog -->
	<Dialog.Root bind:open={showDeleteNetwork}>
		<Dialog.Content class="sm:max-w-sm">
			<Dialog.Header>
				<Dialog.Title>Delete "{network?.name}"?</Dialog.Title>
				<Dialog.Description>
					{#if network && allDevices.length > 0}
						This will permanently delete the network and disconnect {allDevices.length}
						{allDevices.length === 1 ? 'node' : 'nodes'}. Certificates and DNS records will stop working immediately.
					{:else}
						This will permanently delete the network. This cannot be undone.
					{/if}
				</Dialog.Description>
			</Dialog.Header>
			{#if deleteNetworkError}
				<Alert.Root variant="destructive">
					<Alert.Description>{deleteNetworkError}</Alert.Description>
				</Alert.Root>
			{/if}
			<div class="space-y-2">
				<Label for="confirm-name">
					Type "<span class="font-mono">{network?.name}</span>" to confirm
				</Label>
				<Input id="confirm-name" type="text" bind:value={deleteNetworkConfirm} class="font-mono" />
			</div>
			<Dialog.Footer>
				<Button variant="outline" onclick={() => { showDeleteNetwork = false; }} disabled={deletingNetwork}>Cancel</Button>
				<Button variant="destructive" onclick={deleteNetwork} disabled={deletingNetwork || deleteNetworkConfirm !== network?.name}>
					{deletingNetwork ? 'Deleting...' : 'Delete Network'}
				</Button>
			</Dialog.Footer>
		</Dialog.Content>
	</Dialog.Root>

	<!-- Delete Node Dialog -->
	<Dialog.Root bind:open={showDeleteNode} onOpenChange={(open) => { if (!open) { showDeleteNode = false; nodeToDelete = null; } }}>
		<Dialog.Content class="sm:max-w-sm">
			<Dialog.Header>
				<Dialog.Title>Delete node "{nodeToDelete?.hostname || nodeToDelete?.id?.slice(0, 8)}"?</Dialog.Title>
				<Dialog.Description>
					This will remove the node from the network and revoke its certificate.
					{#if nodeToDelete && stateOf(nodeToDelete) === 'online'}
						This node is currently online.
					{/if}
				</Dialog.Description>
			</Dialog.Header>
			{#if deleteNodeError}
				<Alert.Root variant="destructive">
					<Alert.Description>{deleteNodeError}</Alert.Description>
				</Alert.Root>
			{/if}
			<Dialog.Footer>
				<Button variant="outline" onclick={() => { showDeleteNode = false; nodeToDelete = null; }} disabled={deletingNode}>Cancel</Button>
				<Button variant="destructive" onclick={deleteNode} disabled={deletingNode}>
					{deletingNode ? 'Deleting...' : 'Delete Node'}
				</Button>
			</Dialog.Footer>
		</Dialog.Content>
	</Dialog.Root>
</div>
