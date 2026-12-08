// Tests of where the topology graph starts its nodes
// (src/lib/topology-layout.ts), and that the network page hands it the
// lighthouse. Run: npm test (from frontend/).
//
// The graph was drawn anew on every visit (fcose randomized the start), and
// the lighthouse, meant as the hub, was never drawn: the page gave the graph
// the device list, which leaves the lighthouse out.
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';
import { parse } from 'svelte/compiler';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const cache = join(root, 'node_modules/.cache/topology-layout-test');
mkdirSync(cache, { recursive: true });
for (const name of ['device-order', 'topology-layout']) {
	const js = ts.transpileModule(readFileSync(join(root, `src/lib/${name}.ts`), 'utf8'), {
		compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
	}).outputText;
	writeFileSync(join(cache, `${name}.mjs`), js.replaceAll("'./device-order'", "'./device-order.mjs'"));
}
const { startPositions } = await import(pathToFileURL(join(cache, 'topology-layout.mjs')).href);

const node = (id, hostname, more = {}) => ({ id, hostname, nebulaIP: '', ...more });
const lighthouse = node('lh', 'lighthouse', { nodeType: 'lighthouse', nebulaIP: '10.42.1.1/24' });
const devices = [
	node('a', 'tv', { nebulaIP: '10.42.1.4/24' }),
	node('b', 'nas', { nebulaIP: '10.42.1.3/24' }),
	node('c', 'Laptop', { nebulaIP: '10.42.1.5/24' }),
	node('d', 'pc10', { nebulaIP: '10.42.1.10/24' }),
	node('e', 'pc2', { nebulaIP: '10.42.1.2/24' })
];

function permutations(a) {
	if (a.length <= 1) return [a];
	return a.flatMap((x, i) => permutations([...a.slice(0, i), ...a.slice(i + 1)]).map((p) => [x, ...p]));
}
const plain = (m) => JSON.stringify([...m.entries()].sort(([x], [y]) => (x < y ? -1 : 1)));

// The device names in the order they go round the ring, clockwise from the
// top (screen y grows downwards).
function ringOrder(at, ns) {
	return ns
		.filter((n) => n.nodeType !== 'lighthouse')
		.map((n) => ({ name: n.hostname, ...at.get(n.id) }))
		.map((p) => ({ name: p.name, angle: (Math.atan2(p.y, p.x) + Math.PI / 2 + 2 * Math.PI) % (2 * Math.PI) }))
		.sort((p, q) => p.angle - q.angle)
		.map((p) => p.name);
}

const tests = {
	'the lighthouse is in the middle'() {
		const at = startPositions([...devices, lighthouse]);
		assert.deepEqual(at.get('lh'), { x: 0, y: 0 });
	},
	'the devices go round it by name, from the top'() {
		const at = startPositions([lighthouse, ...devices]);
		assert.deepEqual(ringOrder(at, devices), ['Laptop', 'nas', 'pc2', 'pc10', 'tv']);
		const top = at.get('c');
		assert.equal(top.x, 0);
		assert.ok(top.y < 0, `the first device is at the top, got ${JSON.stringify(top)}`);
	},
	'every device has a place, none on another'() {
		const at = startPositions([lighthouse, ...devices]);
		assert.equal(at.size, 6);
		const spots = new Set([...at.values()].map((p) => `${p.x},${p.y}`));
		assert.equal(spots.size, 6);
	},
	'the order the list comes in changes nothing'() {
		const want = plain(startPositions([lighthouse, ...devices]));
		for (const p of permutations([lighthouse, ...devices])) {
			assert.equal(plain(startPositions(p)), want);
		}
	},
	'a network without a lighthouse still gets a ring'() {
		const at = startPositions(devices);
		assert.equal(at.size, 5);
		assert.equal(at.has('lh'), false);
	},
	'the graph starts from these places and does not randomize'() {
		const src = readFileSync(join(root, 'src/lib/components/network-topology.svelte'), 'utf8');
		assert.match(src, /import \{ startPositions \} from '\$lib\/topology-layout'/);
		assert.match(src, /position: at\.get\(n\.id\)/);
		assert.match(src, /randomize: false/);
		assert.doesNotMatch(src, /randomize: true/);
	},
	'the network page gives the graph the lighthouse'() {
		const page = readFileSync(join(root, 'src/routes/(app)/networks/[id]/+page.svelte'), 'utf8');
		const ast = parse(page, { modern: true });
		let expr;
		(function walk(n, seen = new Set()) {
			if (!n || typeof n !== 'object' || seen.has(n) || expr) return;
			seen.add(n);
			if (n.type === 'Component' && n.name === 'NetworkTopology') {
				const attr = n.attributes.find((a) => a.name === 'nodes');
				expr = page.slice(attr.value.expression.start, attr.value.expression.end);
				return;
			}
			for (const v of Object.values(n)) walk(v, seen);
		})(ast.fragment);
		assert.ok(expr, 'no <NetworkTopology nodes={…}> on the page');
		const decl = new RegExp(`const ${expr} = \\$derived\\(([\\s\\S]*?)\\);\\n`).exec(page);
		assert.ok(decl, `no $derived for ${expr}`);
		assert.match(decl[1], /nodeType === 'lighthouse'/, `${expr} has no lighthouse in it`);
	}
};

let failed = 0;
for (const [name, fn] of Object.entries(tests)) {
	try {
		fn();
		console.log(`ok   ${name}`);
	} catch (e) {
		failed++;
		console.log(`FAIL ${name}\n     ${e.message}`);
	}
}
process.exit(failed ? 1 : 0);
