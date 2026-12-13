import type {
	AuthResponse,
	UserResponse,
	StatusResponse,
	NetworkResponse,
	NetworkDetailResponse,
	CreateNodeResponse,
	HealthResponse,
	NodeExit,
	PortForwardResponse
} from '$lib/types/api';

export class ApiError extends Error {
	constructor(
		public status: number,
		message: string
	) {
		super(message);
		this.name = 'ApiError';
	}
}

async function request<T>(
	method: string,
	path: string,
	body?: unknown,
	extraHeaders?: Record<string, string>
): Promise<T> {
	const headers: Record<string, string> = { ...extraHeaders };

	if (body) {
		headers['Content-Type'] = 'application/json';
	}

	const res = await fetch(path, {
		method,
		credentials: 'include', // send HttpOnly session cookie
		headers,
		body: body ? JSON.stringify(body) : undefined
	});

	if (!res.ok) {
		let msg = res.statusText;
		try {
			const text = await res.text();
			try {
				const json = JSON.parse(text);
				msg = json.error || text || msg;
			} catch {
				msg = text.trim() || msg;
			}
		} catch {
			// couldn't read body at all
		}
		throw new ApiError(res.status, msg);
	}

	if (res.status === 204) return undefined as T;
	return res.json();
}

// --- Auth ---
export const auth = {
	status: () => request<StatusResponse>('GET', '/api/auth/status'),
	oauthStatus: () => request<{ github: boolean }>('GET', '/api/auth/oauth/status'),
	register: (email: string, name: string, password: string) =>
		request<AuthResponse>('POST', '/api/auth/register', { email, name, password }),
	login: (email: string, password: string) =>
		request<AuthResponse>('POST', '/api/auth/login', { email, password }),
	logout: () => request<void>('POST', '/api/auth/logout'),
	me: () => request<UserResponse>('GET', '/api/auth/me')
};

// Sanitize path segments to prevent path traversal.
const e = encodeURIComponent;

// --- Networks ---
export const networks = {
	list: () => request<NetworkResponse[]>('GET', '/api/networks'),
	get: (id: string) => request<NetworkDetailResponse>('GET', `/api/networks/${e(id)}`),
	create: (name: string, dnsDomain?: string) =>
		request<{ id: string; name: string; slug: string; subnet: string; dnsDomain: string }>(
			'POST',
			'/api/networks',
			{ name, dnsDomain: dnsDomain || 'hop' }
		),
	delete: (id: string) => request<void>('DELETE', `/api/networks/${e(id)}`)
};

// --- Nodes ---
export const nodes = {
	list: (networkId: string) =>
		request<import('$lib/types/api').NodeResponse[]>(
			'GET',
			`/api/networks/${e(networkId)}/nodes`
		),
	create: (networkId: string) =>
		request<CreateNodeResponse>('POST', `/api/networks/${e(networkId)}/nodes`, {}),
	rename: (networkId: string, nodeId: string, name: string) =>
		request<{ name: string; dnsName: string }>('PATCH', `/api/networks/${e(networkId)}/nodes/${e(nodeId)}`, { name }),
	updateCapabilities: (networkId: string, nodeId: string, capabilities: string[]) =>
		request<{ capabilities: string[] }>('PUT', `/api/networks/${e(networkId)}/nodes/${e(nodeId)}/capabilities`, { capabilities }),
	// Roadmap #5 — Subnet routing. Replaces the full route list for one node.
	// Empty array clears routes (node stops being a gateway). Owner-only.
	updateRoutes: (networkId: string, nodeId: string, routes: string[]) =>
		request<{ routes: string[] }>('PUT', `/api/networks/${e(networkId)}/nodes/${e(nodeId)}/routes`, { routes }),
	delete: (networkId: string, nodeId: string) =>
		request<void>('DELETE', `/api/networks/${e(networkId)}/nodes/${e(nodeId)}`),
	health: (networkId: string, nodeId: string) =>
		request<HealthResponse>('GET', `/api/networks/${e(networkId)}/nodes/${e(nodeId)}/health`),
	// Exit node (docs/wiki/decisions/exit-nodes.md). Admin only. The answer is the
	// node's NodeExit, which may be empty; the list of nodes carries the rest.
	setExitOffer: (networkId: string, nodeId: string, offer: boolean) =>
		request<NodeExit>('PUT', `/api/networks/${e(networkId)}/nodes/${e(nodeId)}/exit-node`, { offer }),
	setExitUse: (networkId: string, nodeId: string, via: string) =>
		request<NodeExit>('PUT', `/api/networks/${e(networkId)}/nodes/${e(nodeId)}/exit-node-use`, { via })
};

// --- Port Forwards ---
export const portForwards = {
	list: (networkId: string) =>
		request<PortForwardResponse[]>('GET', `/api/networks/${e(networkId)}/port-forwards`),
	start: (networkId: string, nodeId: string, remotePort: number, localPort?: number) =>
		request<PortForwardResponse>(
			'POST',
			`/api/networks/${e(networkId)}/nodes/${e(nodeId)}/port-forwards`,
			{ remotePort, localPort: localPort ?? 0 }
		),
	stop: (networkId: string, fwdId: string) =>
		request<void>('DELETE', `/api/networks/${e(networkId)}/port-forwards/${e(fwdId)}`),
	proxyUrl: (networkId: string, nodeId: string, port: number) =>
		`/proxy/${e(networkId)}/${e(nodeId)}/${port}`
};

// --- DNS Records ---
export const dns = {
	list: (networkId: string) =>
		request<import('$lib/types/api').DNSRecordResponse[]>(
			'GET',
			`/api/networks/${e(networkId)}/dns`
		),
	create: (networkId: string, name: string, nebulaIP: string) =>
		request<{ id: string; name: string; nebulaIP: string }>(
			'POST',
			`/api/networks/${e(networkId)}/dns`,
			{ name, nebulaIP }
		),
	delete: (networkId: string, recordId: string) =>
		request<void>('DELETE', `/api/networks/${e(networkId)}/dns/${e(recordId)}`)
};

// --- Audit ---
export interface AuditListOpts {
	since?: number;    // unix seconds cutoff; default server-side = now-24h
	action?: string;   // exact-match filter; empty = all actions
	limit?: number;    // default 100, max 1000
}
function auditQuery(opts?: AuditListOpts): string {
	if (!opts) return '';
	const p = new URLSearchParams();
	if (opts.since != null) p.set('since', String(opts.since));
	if (opts.action) p.set('action', opts.action);
	if (opts.limit != null) p.set('limit', String(opts.limit));
	const qs = p.toString();
	return qs ? `?${qs}` : '';
}
export const audit = {
	list: (opts?: AuditListOpts) =>
		request<import('$lib/types/api').AuditEntryResponse[]>(
			'GET',
			`/api/audit${auditQuery(opts)}`,
		),
	listForNetwork: (networkId: string, opts?: AuditListOpts) =>
		request<import('$lib/types/api').AuditEntryResponse[]>(
			'GET',
			`/api/networks/${e(networkId)}/audit${auditQuery(opts)}`,
		),
};

// --- Network events (persistent activity log) ---
export interface NetworkEventHistoryOpts {
	since?: number;
	type?: string;
	limit?: number;
}
function netEventQuery(opts?: NetworkEventHistoryOpts): string {
	if (!opts) return '';
	const p = new URLSearchParams();
	if (opts.since != null) p.set('since', String(opts.since));
	if (opts.type) p.set('type', opts.type);
	if (opts.limit != null) p.set('limit', String(opts.limit));
	const qs = p.toString();
	return qs ? `?${qs}` : '';
}
export const networkEvents = {
	history: (networkId: string, opts?: NetworkEventHistoryOpts) =>
		request<import('$lib/types/api').NetworkEventResponse[]>(
			'GET',
			`/api/networks/${e(networkId)}/events/history${netEventQuery(opts)}`,
		),
};

// --- Enrollment tokens (unused tokens and bundle links) ---
export const enrollmentTokens = {
	list: (networkId: string) =>
		request<import('$lib/types/api').EnrollmentTokenResponse[]>(
			'GET',
			`/api/networks/${e(networkId)}/enrollment-tokens`
		),
	revoke: (networkId: string, tokenId: string) =>
		request<void>('DELETE', `/api/networks/${e(networkId)}/enrollment-tokens/${e(tokenId)}`)
};

// --- Members ---
export const members = {
	list: (networkId: string) =>
		request<import('$lib/types/api').NetworkMemberResponse[]>(
			'GET',
			`/api/networks/${e(networkId)}/members`
		),
	remove: (networkId: string, memberId: string) =>
		request<void>('DELETE', `/api/networks/${e(networkId)}/members/${e(memberId)}`)
};

// --- Invites ---
export const invites = {
	// role: 'member' (default) or 'admin'. Pre-v0.10.85 the role was passed
	// untyped via `opts as any` from the dashboard form; tightened here so
	// future drift is caught by tsc. Server enforces the default ('member')
	// when the field is omitted (internal/api/invites.go::CreateInvite).
	create: (
		networkId: string,
		opts: { maxUses?: number; expiresIn?: number; role?: 'admin' | 'member' }
	) =>
		request<import('$lib/types/api').InviteResponse>(
			'POST',
			`/api/networks/${e(networkId)}/invites`,
			opts
		),
	list: (networkId: string) =>
		request<import('$lib/types/api').InviteResponse[]>(
			'GET',
			`/api/networks/${e(networkId)}/invites`
		),
	delete: (networkId: string, inviteId: string) =>
		request<void>('DELETE', `/api/networks/${e(networkId)}/invites/${e(inviteId)}`),
	get: (code: string) =>
		request<import('$lib/types/api').InviteDetailResponse>(
			'GET',
			`/api/invites/${e(code)}`
		),
	accept: (code: string) =>
		request<{ networkId: string; role: string }>(
			'POST',
			`/api/invites/${e(code)}/accept`,
			{}
		)
};

// --- Firewall rules (docs/wiki/decisions/firewall-rule-sets.md) ---
// A change sends the version it was made against; the server answers 412
// when someone changed it first.
const ifMatch = (version: number) => ({ 'If-Match': `"${version}"` });
type FirewallRule = import('$lib/types/api').FirewallRule;
type NetworkFirewallResponse = import('$lib/types/api').NetworkFirewallResponse;
type FirewallSetResponse = import('$lib/types/api').FirewallSetResponse;
type NodeFirewallResponse = import('$lib/types/api').NodeFirewallResponse;
export const firewall = {
	get: (networkId: string) =>
		request<NetworkFirewallResponse>('GET', `/api/networks/${e(networkId)}/firewall`),
	node: (networkId: string, nodeId: string) =>
		request<NodeFirewallResponse>(
			'GET',
			`/api/networks/${e(networkId)}/nodes/${e(nodeId)}/firewall`
		),
	update: (networkId: string, version: number, preset: string, rules: FirewallRule[]) =>
		request<NetworkFirewallResponse>(
			'PUT',
			`/api/networks/${e(networkId)}/firewall`,
			{ preset, rules },
			ifMatch(version)
		),
	attach: (networkId: string, setId: string) =>
		request<void>('PUT', `/api/networks/${e(networkId)}/firewall/sets/${e(setId)}`),
	detach: (networkId: string, setId: string) =>
		request<void>('DELETE', `/api/networks/${e(networkId)}/firewall/sets/${e(setId)}`),
	listSets: () => request<FirewallSetResponse[]>('GET', '/api/firewall/sets'),
	createSet: (name: string, rules: FirewallRule[]) =>
		request<FirewallSetResponse>('POST', '/api/firewall/sets', { name, rules }),
	updateSet: (setId: string, version: number, name: string, rules: FirewallRule[]) =>
		request<FirewallSetResponse>(
			'PUT',
			`/api/firewall/sets/${e(setId)}`,
			{ name, rules },
			ifMatch(version)
		),
	deleteSet: (setId: string) => request<void>('DELETE', `/api/firewall/sets/${e(setId)}`)
};

// --- Device Flow ---
export const device = {
	verify: (code: string) =>
		request<{ userCode: string; status: string; expiresIn: number }>(
			'GET',
			`/api/device/verify/${e(code)}`
		),
	authorize: (userCode: string, networkId: string) =>
		request<{ status: string }>('POST', '/api/device/authorize', { userCode, networkId })
};
