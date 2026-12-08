import type { NetworkLighthouse, NodeResponse } from './types/api';

// Must match internal/api/types.go:nodeStaleThreshold (180 seconds /
// 3 minutes). Kept in sync manually — the value almost never changes.
// If it does change, update both locations together.
export const NODE_STALE_THRESHOLD_SEC = 180;

// Must match internal/api/types.go:nodeDegradedPeersStaleSeconds (2 minutes).
// The server says "degraded" only on the device's own lighthouse report of
// at most this age (nodeStatus there); an older report is no ground for it.
export const NODE_DEGRADED_REPORT_STALE_SEC = 120;

/**
 * Derive the effective display status from the server-reported status
 * plus the freshness of the last heartbeat. Mirrors the server's
 * `effectiveStatus()` and `nodeStatus()` in `internal/api/types.go` so a
 * fresh page load and a tab that's been open for 10 minutes show the same
 * thing.
 *
 * Possible return values:
 *   - "online"   — heartbeat fresh; also a device that said it can't reach
 *                   its lighthouse, once that report is over two minutes old.
 *   - "degraded" — heartbeat fresh, and the device's own lighthouse report
 *                   (under two minutes old) says it can't reach its lighthouse
 *                   (nodeStatus in internal/api/types.go). Decays to "offline"
 *                   when the heartbeat itself goes stale.
 *   - "offline"  — heartbeat stale past NODE_STALE_THRESHOLD_SEC.
 *   - "enrolled" — has its certificate, not yet online; untouched.
 *
 * @param node       the node (`status`, `lastSeenAt` and `peersReportedAt` are needed)
 * @param nowSeconds current UNIX-epoch seconds — use the reactive `now`
 *                    state variable on the page so the return value
 *                    recomputes every tick
 */
export function displayStatus(
	node: Pick<NodeResponse, 'status' | 'lastSeenAt' | 'peersReportedAt'>,
	nowSeconds: number,
): string {
	if ((node.status !== 'online' && node.status !== 'degraded') || !node.lastSeenAt) {
		return node.status;
	}
	if (nowSeconds - node.lastSeenAt > NODE_STALE_THRESHOLD_SEC) {
		return 'offline';
	}
	if (
		node.status === 'degraded' &&
		node.peersReportedAt != null &&
		nowSeconds - node.peersReportedAt > NODE_DEGRADED_REPORT_STALE_SEC
	) {
		return 'online';
	}
	return node.status;
}

/** "4m ago" for a unix time, "Just now" within a minute, "Never" for none. */
export function timeAgo(ts: number | null | undefined, nowSeconds: number): string {
	if (!ts) return 'Never';
	const diff = nowSeconds - ts;
	if (diff < 60) return 'Just now';
	if (diff < 3600) return `${Math.floor(diff / 60)}m ago`;
	if (diff < 86400) return `${Math.floor(diff / 3600)}h ago`;
	return `${Math.floor(diff / 86400)}d ago`;
}

/** The word next to a device's dot, for a displayStatus. */
export function statusLabel(status: string): string {
	switch (status) {
		case 'online': return 'Online';
		case 'degraded': return "Can't reach lighthouse";
		case 'offline': return 'Offline';
		case 'enrolled': return 'Enrolled';
		case 'pending': return 'Pending';
		default: return status;
	}
}

/**
 * The text on hover over a device's dot: what its status means and since
 * when. Empty for the states that have their own text (a device that has
 * its certificate but never connected).
 */
export function statusHint(
	node: Pick<NodeResponse, 'status' | 'lastSeenAt' | 'lighthouseSince'>,
	nowSeconds: number,
): string {
	const status = displayStatus(node, nowSeconds);
	const ago = (ts: number | null | undefined) => timeAgo(ts, nowSeconds).toLowerCase();
	switch (status) {
		case 'online':
			return `Online, last checked in ${ago(node.lastSeenAt)}`;
		case 'offline':
			return node.lastSeenAt ? `Offline, last seen ${ago(node.lastSeenAt)}` : 'Offline, never seen';
		case 'degraded': {
			// lighthouseSince is server time: the server works it out from the
			// device's "for" (how long it has been without its lighthouse).
			const since = node.lighthouseSince;
			const when = since
				? ` since ${new Date(since * 1000).toLocaleString([], nowSeconds - since < 86400 ? { hour: '2-digit', minute: '2-digit' } : { dateStyle: 'medium', timeStyle: 'short' })} (${ago(since)})`
				: '';
			return `Online, but it can't reach the lighthouse${when}. Until it does, it can't make new connections to other devices.`;
		}
		default:
			return '';
	}
}

/**
 * The place of a status when sorting by status: online first. A device
 * that can't reach its lighthouse is still online and keeps its place, so
 * the list does not reorder when the lighthouse comes and goes.
 */
export function statusRank(status: string): number {
	switch (status) {
		case 'online':
		case 'degraded':
			return 0;
		case 'enrolled': return 2;
		case 'offline': return 4;
		default: return 3;
	}
}

/** The lighthouse line in a network's header; null when there is nothing to say. */
export function lighthouseLine(
	lh: NetworkLighthouse | undefined,
	port: number | null,
): { text: string; tone: 'good' | 'warn' | 'bad' | 'idle'; title: string } | null {
	const on = port ? ` on UDP port ${port}` : '';
	switch (lh?.state) {
		case 'running':
			return { text: 'Lighthouse running', tone: 'good', title: `Devices reach it${on}.` };
		case 'no-devices':
			return { text: 'Lighthouse running', tone: 'good', title: `Devices reach it${on}. No device is online right now.` };
		case 'no-link':
			return {
				text: "Devices can't reach the lighthouse",
				tone: 'warn',
				title: `The lighthouse runs, but every online device says it can't reach it. Check that ${port ? `UDP port ${port}` : 'its UDP port'} is open on the server.`,
			};
		case 'failed':
			return { text: 'Lighthouse failed to start', tone: 'bad', title: lh.error ? `The server could not start it: ${lh.error}` : 'The server could not start it.' };
		case 'starting':
			return { text: 'Lighthouse starting', tone: 'idle', title: '' };
		case 'idle':
			return { text: 'Lighthouse idle', tone: 'idle', title: 'Not running: it starts when a device of this network checks in.' };
		default:
			return null;
	}
}
