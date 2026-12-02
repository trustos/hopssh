// What the network page shows about unused enrollment tokens and about nodes
// that have their certificate but never connected. A token takes no address
// and makes no node: the node is written when a device uses it. No DOM
// access: tested by tests/enrollment.test.mjs.

import type { EnrollmentTokenResponse, NetworkMemberResponse, NodeResponse } from './types/api';

// A node got its certificate (a device used a token, or a bundle was
// downloaded) but has never reported. hopssh never removes it by itself.
export function notConnectedYet(node: Pick<NodeResponse, 'status' | 'lastSeenAt'>): boolean {
	return node.status === 'enrolled' && !node.lastSeenAt;
}

export function timeLeft(expiresAt: number, nowSeconds: number): string {
	const left = expiresAt - nowSeconds;
	if (left <= 0) return 'expired';
	const m = Math.floor(left / 60);
	return m > 0 ? `${m}m ${left % 60}s` : `${left}s`;
}

// The tokens still usable at nowSeconds. Nothing reloads the list when a
// token expires, so the page filters it on its 1 s clock; the server lists
// only expires_at > now, the same boundary.
export function liveTokens<T extends Pick<EnrollmentTokenResponse, 'expiresAt'>>(tokens: T[], nowSeconds: number): T[] {
	return tokens.filter((t) => t.expiresAt > nowSeconds);
}

export function tokenKindLabel(kind: EnrollmentTokenResponse['kind']): string {
	return kind === 'bundle' ? 'Bundle link' : 'Token';
}

// The owner is not in the member list; a maker who is not there either is
// the owner, or a member removed since (whose tokens are refused at use).
export function tokenMaker(
	token: Pick<EnrollmentTokenResponse, 'createdBy' | 'mine'>,
	members: NetworkMemberResponse[]
): string {
	if (token.mine) return 'you';
	const m = members.find((m) => m.userId === token.createdBy);
	if (m) return m.name || m.email;
	return 'the owner or a former member';
}
