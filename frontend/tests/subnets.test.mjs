// Tests of the subnet-route words on the network page (src/lib/subnets.ts):
// what a gateway says about forwarding, the routes box, and the badge.
// Run: npm test (from frontend/).
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const cache = join(root, 'node_modules/.cache/subnets-test');
mkdirSync(cache, { recursive: true });
for (const name of ['node-status', 'exit-node', 'subnets']) {
	const js = ts.transpileModule(readFileSync(join(root, 'src/lib', `${name}.ts`), 'utf8'), {
		compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
	}).outputText;
	writeFileSync(
		join(cache, `${name}.mjs`),
		js.replaceAll("from './node-status'", "from './node-status.mjs'").replaceAll("from './exit-node'", "from './exit-node.mjs'")
	);
}
const { subnetsLine, parseRoutes, subnetBadges } = await import(pathToFileURL(join(cache, 'subnets.mjs')).href);

const now = 1_800_000_000;
const node = (id, more = {}) => ({
	id,
	networkId: 'net',
	hostname: `${id}-host`,
	nodeType: 'device',
	status: 'online',
	lastSeenAt: now,
	...more
});
const lan = ['192.168.77.0/24'];

const tests = {
	'a node with no routes has no line and no badge'() {
		assert.equal(subnetsLine(node('plain'), now), null);
		assert.equal(subnetsLine(node('empty', { subnets: { routes: [] } }), now), null);
		assert.deepEqual(subnetBadges(node('plain'), now), []);
	},
	'a gateway that forwards says so'() {
		const n = node('gw', { subnets: { routes: lan, serving: true } });
		assert.deepEqual(subnetsLine(n, now), { text: 'Forwarding now', tone: 'good' });
		assert.deepEqual(subnetBadges(n, now), [
			{ text: 'Routes', title: 'The other devices reach 192.168.77.0/24 through it. Forwarding now', blocked: false }
		]);
	},
	'routes its cert does not carry yet are named'() {
		const n = node('gw', { subnets: { routes: ['10.20.0.0/16', ...lan], pending: lan } });
		assert.deepEqual(subnetsLine(n, now), { text: 'Waiting for the device to take 192.168.77.0/24', tone: 'warn' });
	},
	'a gateway that does not forward gives the reason in the exit words'() {
		const n = node('gw', { subnets: { routes: lan, reason: 'userspace' } });
		assert.deepEqual(subnetsLine(n, now), {
			text: 'Not forwarding: needs the system network interface (it runs in app mode)',
			tone: 'warn'
		});
		assert.equal(subnetBadges(n, now)[0].blocked, true);
	},
	'an offline gateway says offline before a stale report'() {
		const n = node('gw', { status: 'offline', subnets: { routes: lan, serving: true } });
		assert.equal(subnetsLine(n, now).text, 'Offline: the other devices reach these networks again once it is back online');
	},
	'a gateway with no report yet is not forwarding yet'() {
		assert.deepEqual(subnetsLine(node('gw', { subnets: { routes: lan } }), now), {
			text: 'Not forwarding yet',
			tone: 'warn'
		});
	},
	'the box splits at commas, spaces and new lines, without repeats'() {
		assert.deepEqual(parseRoutes(' 192.168.1.0/24,10.0.0.0/8\n 192.168.1.0/24  172.16.0.0/12 ,'), [
			'192.168.1.0/24',
			'10.0.0.0/8',
			'172.16.0.0/12'
		]);
		assert.deepEqual(parseRoutes('  '), []);
	}
};

let failed = 0;
for (const [name, run] of Object.entries(tests)) {
	try {
		run();
		console.log(`ok   ${name}`);
	} catch (err) {
		failed++;
		console.log(`FAIL ${name}\n     ${err.message.split('\n').join('\n     ')}`);
	}
}
console.log(failed ? `\n${failed} failed` : `\n${Object.keys(tests).length} subnet tests passed`);
process.exit(failed ? 1 : 0);
