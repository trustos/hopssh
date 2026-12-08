// Where the topology graph starts each node: the lighthouse in the middle,
// the devices on a ring around it by name, clockwise from the top. fcose
// then runs from there without randomizing, so the same network is drawn
// the same way on every visit (it was drawn anew each time).
import { sortDevices } from './device-order';

export interface TopologyNode {
	id: string;
	hostname: string;
	dnsName?: string | null;
	nebulaIP?: string | null;
	nodeType?: string;
}

export function startPositions(ns: readonly TopologyNode[]): Map<string, { x: number; y: number }> {
	const devices = sortDevices(
		ns.filter((n) => n.nodeType !== 'lighthouse'),
		'name',
		'asc',
		(n) => ({ name: n.dnsName || n.hostname || n.id, ip: n.nebulaIP ?? '', statusRank: 0 })
	);
	const radius = Math.max(120, (devices.length * 60) / (2 * Math.PI));
	const at = new Map<string, { x: number; y: number }>();
	for (const n of ns) if (n.nodeType === 'lighthouse') at.set(n.id, { x: 0, y: 0 });
	devices.forEach((n, i) => {
		const a = (2 * Math.PI * i) / devices.length - Math.PI / 2;
		at.set(n.id, { x: Math.round(radius * Math.cos(a)), y: Math.round(radius * Math.sin(a)) });
	});
	return at;
}
