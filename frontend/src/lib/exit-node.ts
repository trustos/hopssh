import type { NodeResponse } from './types/api';
import { displayStatus } from './node-status';

// Exit nodes on the network page (docs/wiki/decisions/exit-nodes.md, "Dashboard
// and desktop"): what a node offers and uses, in plain words. Tested in
// tests/exit-node.test.mjs.

export interface ExitLine {
	text: string;
	tone: 'good' | 'warn';
}

export interface ExitOption {
	value: string;
	label: string;
	disabled: boolean;
}

export interface ExitBadge {
	text: string;
	title: string;
	/** The device's internet is blocked by the exit node it uses. */
	blocked: boolean;
}

/** A device's name as the list shows it. */
export function nodeLabel(n: Pick<NodeResponse, 'id' | 'dnsName' | 'hostname'>): string {
	return n.dnsName || n.hostname || n.id.slice(0, 8);
}

/** Why an offered node does not forward, in plain words. */
export function exitReasonText(reason: string): string {
	switch (reason) {
		case 'userspace':
			return 'needs the system network interface (it runs in app mode)';
		case 'windows':
			return 'not supported on Windows yet';
		case 'no-nat-tool':
			return 'needs iptables';
		case 'incoming-blocked':
			return 'the device blocks incoming connections';
		default:
			// failed, other
			return 'could not start forwarding';
	}
}

/** What an offered node says about forwarding; null when it is not offered. */
export function exitOfferLine(n: NodeResponse, now: number): ExitLine | null {
	const x = n.exit;
	if (!x?.offer) return null;
	if (x.ready) return { text: 'Forwarding now', tone: 'good' };
	// A stale report can still give a reason: an offline node says so first.
	if (displayStatus(n, now) === 'offline') {
		return { text: 'Offline: it forwards again once it is back online', tone: 'warn' };
	}
	if (x.reason) return { text: `Not forwarding: ${exitReasonText(x.reason)}`, tone: 'warn' };
	return { text: 'Not forwarding yet', tone: 'warn' };
}

/** The state of this node's use of its exit node; null when it uses none. */
export function exitUseLine(n: NodeResponse, nodes: NodeResponse[]): ExitLine | null {
	const via = n.exit?.via;
	if (!via) return null;
	const exit = nodes.find((m) => m.id === via);
	switch (n.exit?.state) {
		case 'ready':
			return { text: `Internet traffic goes through ${exit ? nodeLabel(exit) : 'the exit node'}`, tone: 'good' };
		case 'offline':
			return {
				text: `${exit ? nodeLabel(exit) : 'The exit node'} is offline: internet is blocked until it is back`,
				tone: 'warn',
			};
		case 'gone':
			return {
				text: `${exit ? `${nodeLabel(exit)} is no longer an exit node` : 'The exit node was removed'}: internet is blocked until you choose None or another exit node`,
				tone: 'warn',
			};
		default:
			return null;
	}
}

/**
 * The choices of the Exit node select after None: the network's offered nodes,
 * but not the node itself or the lighthouse. One that does not forward now is
 * disabled, so a choice cannot cut the node's internet by mistake. The choice
 * in use stays in the list even when it is no longer offered.
 */
export function exitOptions(n: NodeResponse, nodes: NodeResponse[], now: number): ExitOption[] {
	const opts: ExitOption[] = nodes
		.filter((m) => m.id !== n.id && m.nodeType !== 'lighthouse' && m.exit?.offer)
		.map((m) => {
			const ready = m.exit?.ready === true;
			const why = ready ? '' : displayStatus(m, now) === 'offline' ? ' (offline)' : ' (not forwarding)';
			return { value: m.id, label: nodeLabel(m) + why, disabled: !ready };
		});
	const via = n.exit?.via;
	if (via && !opts.some((o) => o.value === via)) {
		const old = nodes.find((m) => m.id === via);
		opts.push({
			value: via,
			label: `${old ? nodeLabel(old) : 'Removed device'} (no longer an exit node)`,
			disabled: true,
		});
	}
	return opts;
}

/** The badges of a device in the list: "Exit" when offered, "via <name>" when it uses one. */
export function exitBadges(n: NodeResponse, nodes: NodeResponse[]): ExitBadge[] {
	const out: ExitBadge[] = [];
	if (n.exit?.offer) {
		out.push({
			text: 'Exit',
			title: 'Offered as an exit node: the devices that choose it send their internet traffic through it',
			blocked: false,
		});
	}
	const via = n.exit?.via;
	if (via) {
		const exit = nodes.find((m) => m.id === via);
		out.push({
			text: `via ${exit ? nodeLabel(exit) : 'a removed device'}`,
			title: exitUseLine(n, nodes)?.text ?? '',
			blocked: n.exit?.state === 'offline' || n.exit?.state === 'gone',
		});
	}
	return out;
}
