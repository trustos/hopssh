// Tests of the order of device lists (src/lib/device-order.ts): the
// dashboard's devices table, and the desktop app's list, which has a copy
// of the file. Run: npm test (from frontend/).
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const source = readFileSync(join(root, 'src/lib/device-order.ts'), 'utf8');
const js = ts.transpileModule(source, {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
const out = join(root, 'node_modules/.cache/device-order-test/order.mjs');
mkdirSync(dirname(out), { recursive: true });
writeFileSync(out, js);
const { sortDevices, defaultDir } = await import(pathToFileURL(out).href);

// statusRank: 0 online, 1 offline.
const d = (name, ip, statusRank, more = {}) => ({ name, ip, statusRank, ...more });
const names = (list) => list.map((x) => x.name);
const sort = (list, key = 'status', dir = defaultDir(key)) => names(sortDevices(list, key, dir, (x) => x));

// Every order of the list gives the same result.
function permutations(a) {
	if (a.length <= 1) return [a];
	return a.flatMap((x, i) => permutations([...a.slice(0, i), ...a.slice(i + 1)]).map((p) => [x, ...p]));
}

const tests = {
	'by default online first, then by name'() {
		const list = [
			d('tv', '10.42.1.4/24', 1),
			d('nas', '10.42.1.3/24', 0),
			d('Laptop', '10.42.1.5/24', 0),
			d('attic', '10.42.1.6/24', 1)
		];
		assert.equal(defaultDir('status'), 'asc');
		assert.deepEqual(sort(list), ['Laptop', 'nas', 'attic', 'tv']);
	},
	'the order the list came in does not matter'() {
		const list = [d('pc10', '10.42.1.10', 0), d('pc2', '10.42.1.2', 0), d('pc', '10.42.1.9', 1), d('pc', '10.42.1.7', 1)];
		for (const p of permutations(list)) {
			assert.deepEqual(
				sortDevices(p, 'status', 'asc', (x) => x).map((x) => x.ip),
				['10.42.1.2', '10.42.1.10', '10.42.1.7', '10.42.1.9']
			);
		}
	},
	'names: case does not matter, numbers count as numbers, the mesh address breaks a tie'() {
		const list = [d('pc10', '10.42.1.3', 0), d('PC2', '10.42.1.4', 0), d('pc2', '10.42.1.2', 0)];
		assert.deepEqual(
			sortDevices(list, 'name', 'asc', (x) => x).map((x) => `${x.name} ${x.ip}`),
			['pc2 10.42.1.2', 'PC2 10.42.1.4', 'pc10 10.42.1.3']
		);
		assert.deepEqual(sort(list, 'name', 'desc'), ['pc10', 'pc2', 'PC2']);
	},
	'mesh addresses as numbers'() {
		const list = [d('a', '10.42.1.10/24', 0), d('b', '10.42.1.9', 0), d('c', '10.42.1.200/24', 1), d('e', '10.42.1.2', 1)];
		assert.deepEqual(sort(list, 'ip'), ['e', 'b', 'a', 'c']);
		assert.deepEqual(sort(list, 'ip', 'desc'), ['c', 'a', 'b', 'e']);
	},
	'physical addresses as numbers; a device without one comes last either way'() {
		const list = [d('a', '10.42.1.2', 0, { physicalIp: '192.168.1.20' }), d('b', '10.42.1.3', 0, { physicalIp: '46.10.240.91' }), d('c', '10.42.1.4', 0), d('e', '10.42.1.5', 1, { physicalIp: '192.168.1.3' })];
		assert.deepEqual(sort(list, 'physicalIp'), ['b', 'e', 'a', 'c']);
		assert.deepEqual(sort(list, 'physicalIp', 'desc'), ['a', 'e', 'b', 'c']);
	},
	'versions as numbers; a device without one comes last either way'() {
		const list = [d('old', '10.42.1.2', 0, { version: 'v0.11.9' }), d('new', '10.42.1.3', 0, { version: 'v0.11.10' }), d('none', '10.42.1.4', 0)];
		assert.deepEqual(sort(list, 'version', 'asc'), ['old', 'new', 'none']);
		assert.deepEqual(sort(list, 'version', 'desc'), ['new', 'old', 'none']);
	},
	'last seen: the most recent first; never seen last'() {
		const list = [d('a', '10.42.1.2', 1, { lastSeen: 100 }), d('b', '10.42.1.3', 1), d('c', '10.42.1.4', 0, { lastSeen: 300 })];
		assert.equal(defaultDir('lastSeen'), 'desc');
		assert.deepEqual(sort(list, 'lastSeen'), ['c', 'a', 'b']);
		assert.deepEqual(sort(list, 'lastSeen', 'asc'), ['a', 'c', 'b']);
	},
	'joined: the first to join first; ties by name'() {
		const list = [d('b', '10.42.1.3', 1, { joined: 50 }), d('a', '10.42.1.9', 0, { joined: 50 }), d('c', '10.42.1.2', 0, { joined: 10 })];
		assert.equal(defaultDir('joined'), 'asc');
		assert.deepEqual(sort(list, 'joined'), ['c', 'a', 'b']);
	},
	'OS and architecture, then name'() {
		const list = [d('m', '10.42.1.2', 0, { os: 'linux', arch: 'arm64' }), d('a', '10.42.1.3', 0, { os: 'darwin', arch: 'arm64' }), d('z', '10.42.1.4', 0, { os: 'linux', arch: 'amd64' })];
		assert.deepEqual(sort(list, 'os'), ['a', 'm', 'z']);
		assert.deepEqual(sort(list, 'arch'), ['z', 'a', 'm']);
	},
	'the list given is left as it was'() {
		const list = [d('b', '10.42.1.3', 0), d('a', '10.42.1.2', 0)];
		sortDevices(list, 'name', 'asc', (x) => x);
		assert.deepEqual(names(list), ['b', 'a']);
	},
	'the desktop app has the same file'() {
		const copy = readFileSync(join(root, '../clients/desktop/src/lib/device-order.ts'), 'utf8');
		assert.equal(copy, source, 'clients/desktop/src/lib/device-order.ts differs from frontend/src/lib/device-order.ts: copy it over');
	}
};

let failed = 0;
for (const [name, fn] of Object.entries(tests)) {
	try {
		fn();
		console.log(`ok   ${name}`);
	} catch (e) {
		failed++;
		console.log(`FAIL ${name}\n     ${e.message.split('\n').join('\n     ')}`);
	}
}
process.exit(failed ? 1 : 0);
