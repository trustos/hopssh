// The order of a list of devices, the same everywhere: the dashboard's
// devices table and the desktop app's device list. The desktop app has a
// copy of this file (clients/desktop/src/lib/device-order.ts) that
// frontend/tests/device-order.test.mjs keeps identical.
//
// The default is online first, then by name. Whatever the key, ties go by
// name and then by mesh address, so the same devices always come out in
// the same order, whatever order the server or the agent listed them in.

export type DeviceSortKey = 'status' | 'name' | 'ip' | 'physicalIp' | 'os' | 'arch' | 'version' | 'lastSeen' | 'joined';
export type SortDir = 'asc' | 'desc';

/** What sortDevices reads of a device. */
export interface DeviceSortFields {
	name: string;
	/** Mesh address, with or without its "/24". */
	ip: string;
	/** Lower comes first when sorting by status: 0 for online. */
	statusRank: number;
	/** The address it last came from on the internet or its LAN. */
	physicalIp?: string;
	os?: string;
	arch?: string;
	version?: string;
	/** Unix seconds. */
	lastSeen?: number;
	/** Unix seconds: when it joined the network. */
	joined?: number;
}

/** The direction a key sorts in when first picked. */
export function defaultDir(key: DeviceSortKey): SortDir {
	return key === 'lastSeen' ? 'desc' : 'asc';
}

// Case does not matter, and digits compare as numbers: pc2 before pc10,
// v0.11.9 before v0.11.10, 10.42.1.9 before 10.42.1.10.
const text = new Intl.Collator('en', { numeric: true, sensitivity: 'base' });

/** The key's value, or undefined when the device has none. */
function value(f: DeviceSortFields, key: DeviceSortKey): string | number | undefined {
	switch (key) {
		case 'status':
			return f.statusRank;
		case 'name':
			return f.name;
		case 'ip':
			return f.ip;
		default:
			return f[key] || undefined;
	}
}

/** A sorted copy of items. */
export function sortDevices<T>(
	items: readonly T[],
	key: DeviceSortKey,
	dir: SortDir,
	fields: (item: T) => DeviceSortFields
): T[] {
	const rows = items.map((item) => ({ item, f: fields(item) }));
	const sign = dir === 'asc' ? 1 : -1;
	rows.sort((a, b) => {
		const va = value(a.f, key);
		const vb = value(b.f, key);
		// A device without a value comes last, whichever the direction.
		if (va === undefined || vb === undefined) {
			if (va !== vb) return va === undefined ? 1 : -1;
		} else if (va !== vb) {
			const c = typeof va === 'number' && typeof vb === 'number' ? va - vb : text.compare(String(va), String(vb));
			if (c !== 0) return sign * c;
		}
		return text.compare(a.f.name, b.f.name) || text.compare(a.f.ip, b.f.ip);
	});
	return rows.map((r) => r.item);
}
