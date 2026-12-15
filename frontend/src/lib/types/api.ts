// Types mirroring Go API response DTOs (internal/api/types.go)

export interface AuthResponse {
	id: string;
	email: string;
	name: string;
	token: string;
}

export interface UserResponse {
	id: string;
	email: string;
	name: string;
}

export interface StatusResponse {
	hasUsers: boolean;
}

export interface NetworkResponse {
	id: string;
	name: string;
	slug: string;
	subnet: string;
	nodeCount: number;
	lighthousePort: number | null;
	dnsDomain: string;
	role: string;
	createdAt: number;
}

/** A network's lighthouse (NetworkLighthouse in internal/api/types.go). */
export interface NetworkLighthouse {
	state: 'failed' | 'starting' | 'idle' | 'no-devices' | 'no-link' | 'running';
	/** With "failed": why. */
	error?: string;
}

export interface NetworkDetailResponse extends NetworkResponse {
	nodes: NodeResponse[];
	/** The network's lighthouse; servers before v0.11.36 leave it out. */
	lighthouse?: NetworkLighthouse;
}

export interface NetworkMemberResponse {
	id: string;
	userId: string;
	email: string;
	name: string;
	role: string;
	createdAt: number;
}

export interface InviteResponse {
	id: string;
	code: string;
	role: string;
	maxUses: number | null;
	useCount: number;
	expiresAt: number | null;
	createdAt: number;
}

export interface InviteDetailResponse {
	code: string;
	networkId: string;
	networkName: string;
	role: string;
	expiresAt: number | null;
}

export type Connectivity = 'direct' | 'mixed' | 'relayed' | 'idle';

export interface PeerDetail {
	vpnAddr: string;
	direct: boolean;
	remoteAddr?: string;
	/** Agent-measured EWMA TCP-connect RTT in ms to the peer's mesh API listener. Populated only for direct peers. */
	rttMs?: number;
}

/**
 * A node's exit-node settings (NodeExit in internal/api/exit.go). Absent on a
 * node that neither offers nor uses one. The server leaves out false and ""
 * fields, so a missing one means false or "".
 */
export interface NodeExit {
	/** An admin offered the node as an exit node. */
	offer?: boolean;
	/** Offered, and it forwards now. */
	ready?: boolean;
	/** With offer and not ready: why it does not forward; "" when unknown. */
	reason?: 'userspace' | 'windows' | 'no-nat-tool' | 'incoming-blocked' | 'failed' | 'other' | '';
	/** The exit node this node uses. */
	via?: string;
	/** The state of that use. */
	state?: 'ready' | 'offline' | 'gone' | '';
}

/**
 * A node's subnet routes (NodeSubnets in internal/api/subnets.go): the networks
 * behind it that the other nodes reach through it. Absent on a node with none.
 */
export interface NodeSubnets {
	/** The routes an admin approved, canonical and sorted. */
	routes: string[];
	/** Approved routes the node's certificate does not carry yet. */
	pending?: string[];
	/** The node reports that it forwards for its routes. */
	serving?: boolean;
	/** Why it does not; "" when unknown. */
	reason?: 'userspace' | 'windows' | 'no-nat-tool' | 'incoming-blocked' | 'failed' | 'other' | '';
}

export interface NodeResponse {
	id: string;
	networkId: string;
	hostname: string;
	os: string;
	arch: string;
	nebulaIP: string;
	agentRealIP: string | null;
	nodeType: string;
	exposedPorts: string | null;
	dnsName: string | null;
	capabilities: string[];
	status: string;
	/** With status "degraded": since when it can't reach its lighthouse, unix seconds by the server's clock. */
	lighthouseSince?: number;
	lastSeenAt: number | null;
	createdAt: number;
	peersDirect?: number;
	peersRelayed?: number;
	peersReportedAt?: number;
	connectivity?: Connectivity;
	peers?: PeerDetail[];
	/** Self-reported hop-agent build, e.g. "v0.9.15". Undefined for pre-v0.9.15 agents. */
	agentVersion?: string;
	/** "desktop" (bundled in the macOS .app) or "cli" (standalone binary). Undefined for pre-v0.10.52 agents. */
	clientType?: 'desktop' | 'cli';
	/** Exit-node settings; absent when the node neither offers nor uses one. */
	exit?: NodeExit;
	/** Subnet routes; absent when the node has none. */
	subnets?: NodeSubnets;
}

/** Firewall (docs/wiki/decisions/firewall-rule-sets.md). Rules only allow. */
export type FirewallPreset = 'all' | 'tcp' | 'ping';

export interface FirewallRule {
	proto: 'tcp' | 'udp' | 'icmp' | 'any';
	/** "any", "N" or "N-M"; "any" for icmp. */
	port: string;
	/** Empty: any device of the network. */
	sourceNodeId?: string;
	/** Empty: every device. */
	targetNodeId?: string;
	description?: string;
}

export interface FirewallSetResponse {
	id: string;
	name: string;
	version: number;
	rules: FirewallRule[];
	updatedAt: number;
	/** Only in the owner's own list. */
	networkIds?: string[];
}

export interface NetworkFirewallResponse {
	version: number;
	preset: FirewallPreset;
	rules: FirewallRule[];
	updatedAt?: number;
	sets: FirewallSetResponse[];
	/** Owner and admin members. */
	canEdit: boolean;
	/** Only the network's owner, with their own sets. */
	canAttach: boolean;
	/** The rules are sent to the network's devices: from its first save or
	 *  attach on. Until then each keeps the block it was enrolled with. */
	managed: boolean;
	devices: FirewallDevice[];
}

/** What a device should run and what it last said it runs. */
export interface FirewallDevice {
	nodeId: string;
	/** Fingerprint of the rules it should run; absent while not managed. */
	expected?: string;
	/** Fingerprint of the rules it runs; absent for those it was enrolled with. */
	fingerprint?: string;
	/** Why it refused the rules it was sent. */
	error?: string;
	/** Why its last reload of its config failed (a firewall or blocklist change,
	 *  or "Block incoming"). Shown whatever the fingerprint says. */
	reloadError?: string;
	/** Its own switch "Block incoming" is on: it lets in only what hopssh
	 *  always keeps, whatever the rules say. */
	blocked?: boolean;
	/** Unix seconds: when it first said this. Absent: it never reported. */
	reportedAt?: number;
}

/** One thing that may reach a device: a protocol and port from a source.
 *  origin: "always" (what hopssh keeps on every device), "preset", "network"
 *  (a rule of the network) or "set" (a rule of the attached set setName).
 *  from: "control" (the control plane: web terminal, health), "network"
 *  (every device of the network), "node" (sourceNodeId) or "any". */
export interface ReachLine {
	origin: 'always' | 'preset' | 'network' | 'set';
	setId?: string;
	setName?: string;
	proto: string;
	port: string;
	from: 'control' | 'network' | 'node' | 'any';
	sourceNodeId?: string;
	description?: string;
}

/** Who can reach one device (GET /api/networks/{id}/nodes/{nodeId}/firewall). */
export interface NodeFirewallResponse {
	/** As in NetworkFirewallResponse. While false the device runs the block it
	 *  was enrolled with, and lines are those of the preset today. */
	managed: boolean;
	preset: FirewallPreset;
	lines: ReachLine[];
	device: FirewallDevice;
}

/** Add Node: a token, no node and no address. The node is written, with
 *  this id, when a device uses the token. */
export interface CreateNodeResponse {
	nodeId: string;
	enrollmentToken: string;
	endpoint: string;
	/** Unix seconds. */
	expiresAt: number;
}

/** An unused token or bundle link. Members see their own, the owner and
 *  admins all of them; each listed one can be revoked by who sees it. */
export interface EnrollmentTokenResponse {
	id: string;
	kind: 'token' | 'bundle';
	createdBy: string;
	createdAt: number;
	expiresAt: number;
	mine: boolean;
}

export interface HealthResponse {
	status: string;
	hostname: string;
	os: string;
	arch: string;
	uptime: string;
}

export interface PortForwardResponse {
	id: string;
	networkId: string;
	nodeId: string;
	remotePort: number;
	localPort: number;
	localAddr: string;
	createdAt: number;
}

export interface DNSRecordResponse {
	id: string;
	networkId: string;
	name: string;
	nebulaIP: string;
	createdAt: number;
}

export interface DeviceCodeResponse {
	deviceCode: string;
	userCode: string;
	verificationURI: string;
	expiresIn: number;
	interval: number;
}

export interface NetworkEventResponse {
	id: number;
	networkId: string;
	type: string;
	targetId?: string;
	targetHostname?: string;
	status?: string;
	details?: string; // JSON-encoded; parse on demand
	createdAt: number;
}

export interface AuditEntryResponse {
	id: string;
	userId: string;
	userEmail: string | null;
	userName: string | null;
	nodeId: string | null;
	nodeHostname: string | null;
	networkId: string | null;
	action: string;
	details: string | null;
	createdAt: number;
}

export interface ErrorResponse {
	error: string;
}
