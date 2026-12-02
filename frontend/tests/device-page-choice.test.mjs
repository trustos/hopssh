// Tests of the device page's choice of network (src/routes/(app)/device/+page.svelte).
// Run: npm test (from frontend/).
//
// As tests/firewall-tab.test.mjs does, this compiles the page's <script> with
// Svelte's compiler, against a fake API, and runs the onMount it registers.
// The markup is not rendered: the submit on the fourth character of the code
// lives there, so it is not covered here.
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';
import { compileModule } from 'svelte/compiler';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const src = readFileSync(join(root, 'src/routes/(app)/device/+page.svelte'), 'utf8');
let script = src.match(/<script lang="ts">([\s\S]*?)<\/script>/)?.[1];
assert.ok(script, 'no <script lang="ts"> in the page');
script = script.replace(/^\s*import\s[\s\S]*?from\s+'[^']*';/gm, '');

// The names the page imports. open() sets them on globalThis.__device before
// each load, because the page reads its URL when its script runs.
const code = `
const onMount = (fn) => globalThis.__device.mounts.push(fn);
const page = globalThis.__device.page;
const networksApi = globalThis.__device.networksApi;
const deviceApi = globalThis.__device.deviceApi;
const ApiError = globalThis.__device.ApiError;
${script}
export const view = {
	get selectedNetwork() { return selectedNetwork; },
	get selectedName() { return selectedName; }
};`;
const js = ts.transpileModule(code, {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
// Inside node_modules, so that the compiled module finds svelte.
const out = join(root, 'node_modules/.cache/device-page-choice-test/page.mjs');
mkdirSync(dirname(out), { recursive: true });
writeFileSync(out, compileModule(js, { filename: 'device-page.svelte.js', generate: 'client' }).js.code);

const home = { id: 'net-home', name: 'home', role: 'admin' };
const work = { id: 'net-work', name: 'work', role: 'member' };

// Opens the page as a signed-in user who belongs to these networks, runs its
// onMount, and returns what the page shows and what it sent to the server.
let loads = 0;
async function open({ networks, search = '' }) {
	const sent = [];
	const g = (globalThis.__device = {
		mounts: [],
		page: { url: new URL(`https://mesh.example.org/device${search}`) },
		networksApi: { list: async () => structuredClone(networks) },
		deviceApi: {
			authorize: async (fullCode, network) => {
				sent.push({ code: fullCode, network });
			}
		},
		ApiError: class ApiError extends Error {}
	});
	// A new URL per load, so that the page's script runs again.
	const mod = await import(`${pathToFileURL(out).href}?load=${loads++}`);
	await g.mounts[0]();
	return { view: mod.view, sent };
}

const tests = {
	async 'with several networks the device page chooses none of them'() {
		const { view, sent } = await open({ networks: [home, work] });
		assert.equal(
			view.selectedNetwork,
			'',
			`the device page picked "${view.selectedName}" by itself: with several networks nothing may be preselected, because the code submits on its fourth character (commit f80300e)`
		);
		assert.deepEqual(sent, []);
	},

	async 'with one network the device page chooses it, as before'() {
		const { view } = await open({ networks: [home] });
		assert.equal(view.selectedNetwork, home.id);
		assert.equal(view.selectedName, home.name);
	},

	async 'a device that arrives with a code is sent nowhere while there are several networks'() {
		const { sent } = await open({ networks: [home, work], search: '?code=HKST' });
		assert.deepEqual(sent, []);
	}
};

let failed = 0;
for (const [name, test] of Object.entries(tests)) {
	try {
		await test();
		console.log(`ok    ${name}`);
	} catch (err) {
		failed++;
		console.log(`FAIL  ${name}\n      ${err.message.split('\n').join('\n      ')}`);
	}
}
console.log(failed ? `${failed} of ${Object.keys(tests).length} failed` : `all ${Object.keys(tests).length} passed`);
process.exit(failed ? 1 : 0);
