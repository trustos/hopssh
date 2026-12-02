// Tests of what the dashboard shows about unused enrollment tokens and nodes
// that have not connected yet (src/lib/enrollment.ts). Run: npm test (from
// frontend/).
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const js = ts.transpileModule(readFileSync(join(root, 'src/lib/enrollment.ts'), 'utf8'), {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
const out = join(root, 'node_modules/.cache/enrollment-test/enrollment.mjs');
mkdirSync(dirname(out), { recursive: true });
writeFileSync(out, js);
const d = await import(pathToFileURL(out).href);

const members = [
	{ id: 'm1', userId: 'u-ann', email: 'ann@example.org', name: 'Ann', role: 'admin', createdAt: 1 },
	{ id: 'm2', userId: 'u-bo', email: 'bo@example.org', name: '', role: 'member', createdAt: 1 }
];

const tests = {
	'a node with a certificate that never reported has not connected yet'() {
		assert.equal(d.notConnectedYet({ status: 'enrolled', lastSeenAt: null }), true);
		assert.equal(d.notConnectedYet({ status: 'enrolled', lastSeenAt: 0 }), true);
	},
	'a node that reported once has connected, whatever its state now'() {
		assert.equal(d.notConnectedYet({ status: 'enrolled', lastSeenAt: 1700000000 }), false);
		assert.equal(d.notConnectedYet({ status: 'online', lastSeenAt: 1700000000 }), false);
		assert.equal(d.notConnectedYet({ status: 'offline', lastSeenAt: 1700000000 }), false);
	},
	'time left is minutes and seconds, then expired'() {
		assert.equal(d.timeLeft(1000 + 600, 1000), '10m 0s');
		assert.equal(d.timeLeft(1000 + 61, 1000), '1m 1s');
		assert.equal(d.timeLeft(1000 + 59, 1000), '59s');
		assert.equal(d.timeLeft(1000, 1000), 'expired');
		assert.equal(d.timeLeft(999, 1000), 'expired');
	},
	'a token leaves the list the second it expires, as on the server'() {
		const toks = [{ id: 'a', expiresAt: 1001 }, { id: 'b', expiresAt: 1000 }, { id: 'c', expiresAt: 999 }];
		assert.deepEqual(d.liveTokens(toks, 1000).map((t) => t.id), ['a']);
		assert.deepEqual(d.liveTokens([], 1000), []);
	},
	'the kind of token is named for what the user made'() {
		assert.equal(d.tokenKindLabel('token'), 'Token');
		assert.equal(d.tokenKindLabel('bundle'), 'Bundle link');
	},
	'who made a token: you, a member by name or email, else the owner or a former member'() {
		assert.equal(d.tokenMaker({ createdBy: 'u-me', mine: true }, members), 'you');
		assert.equal(d.tokenMaker({ createdBy: 'u-ann', mine: false }, members), 'Ann');
		assert.equal(d.tokenMaker({ createdBy: 'u-bo', mine: false }, members), 'bo@example.org');
		assert.equal(d.tokenMaker({ createdBy: 'u-gone', mine: false }, members), 'the owner or a former member');
	},
	'the network page lists unused tokens with Revoke and shows no address before a device joins'() {
		const src = readFileSync(join(root, 'src/routes/(app)/networks/[id]/+page.svelte'), 'utf8');
		assert.ok(!src.includes('nodeResult.nebulaIP'), 'the Add Node dialog shows an address');
		assert.ok(!src.includes("'pending'"), 'the page still handles pending nodes, which no longer exist');
		assert.ok(src.includes('tokensApi.list(networkId)'), 'the page does not load the unused tokens');
		assert.ok(/onclick=\{\(\) => revokeToken\(tok\.id\)\}/.test(src), 'no Revoke button per token');
		assert.ok(src.includes('notConnectedYet(node)'), 'nodes that never connected are not labelled');
	},
	'the network page drops expired tokens, stops waiting when Add Node closes, and keeps the list when a refresh fails'() {
		const src = readFileSync(join(root, 'src/routes/(app)/networks/[id]/+page.svelte'), 'utf8');
		// Nothing reloads the list when a token expires: the 1 s clock must drop it.
		assert.ok(src.includes('liveTokens(unusedTokens, now)'), 'the listed tokens are not filtered by expiry');
		assert.ok(!/\{#each unusedTokens /.test(src), 'the page lists unusedTokens as fetched, expired ones too');
		// The 10 s poll runs only while the dialog shows a token.
		assert.ok(src.includes('const waitingForDevice = $derived(showAddNode && !!nodeResult);'), 'the poll outlives the Add Node dialog');
		// A token made after Cancel was clicked is not shown in a closed dialog.
		const addNode = src.slice(src.indexOf('async function addNode()'), src.indexOf('async function revokeToken('));
		assert.ok(/await nodesApi\.create\(networkId\);[\s\S]*if \(!showAddNode\)/.test(addNode), 'addNode keeps a result for a dialog that was closed meanwhile');
		// A failed refresh is not "no unused tokens".
		assert.ok(!src.includes('tokensApi.list(networkId).catch(() => [])'), 'a failed refresh empties the list');
		assert.ok(src.includes('tokensError'), 'a failed refresh is not shown');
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
if (failed) {
	console.log(`${failed} of ${Object.keys(tests).length} failed`);
	process.exit(1);
}
