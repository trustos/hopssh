import type { NodeResponse } from './types/api';
import { displayStatus } from './node-status';
import { exitReasonText, type ExitBadge, type ExitLine } from './exit-node';

// Subnet routes on the network page (docs/wiki/decisions/subnet-routes.md): the
// networks behind a device that the other devices reach through it, in plain
// words. Tested in tests/subnets.test.mjs.

/** What a gateway says about forwarding; null when it has no routes. */
export function subnetsLine(n: NodeResponse, now: number): ExitLine | null {
	const s = n.subnets;
	if (!s?.routes?.length) return null;
	if (displayStatus(n, now) === 'offline') {
		return { text: 'Offline: the other devices reach these networks again once it is back online', tone: 'warn' };
	}
	if (s.pending?.length) {
		return { text: `Waiting for the device to take ${s.pending.join(', ')}`, tone: 'warn' };
	}
	if (s.serving) return { text: 'Forwarding now', tone: 'good' };
	if (s.reason) return { text: `Not forwarding: ${exitReasonText(s.reason)}`, tone: 'warn' };
	return { text: 'Not forwarding yet', tone: 'warn' };
}

/**
 * The routes typed into the box: split at commas, spaces and new lines, without
 * repeats. The server checks each one and answers with what is wrong.
 */
export function parseRoutes(text: string): string[] {
	return [...new Set(text.split(/[\s,]+/).filter((r) => r !== ''))];
}

/** The badge of a gateway in the list: "Routes", with its networks in the title. */
export function subnetBadges(n: NodeResponse, now: number): ExitBadge[] {
	const routes = n.subnets?.routes ?? [];
	if (routes.length === 0) return [];
	const line = subnetsLine(n, now);
	return [
		{
			text: 'Routes',
			title: `The other devices reach ${routes.join(', ')} through it. ${line?.text ?? ''}`.trim(),
			blocked: line?.tone === 'warn'
		}
	];
}
