// Tests of the copy buttons on /download (src/routes/download/+page.svelte).
// Run: npm test (from frontend/).
//
// As tests/firewall-tab.test.mjs does, this compiles the page's <script> with
// Svelte's compiler and calls its copy() against a fake clipboard. The markup
// is not rendered. A plain-http origin has no navigator.clipboard at all, so a
// failed copy must tell the user, the way the add-device panel does.
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';
import { compileModule } from 'svelte/compiler';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const src = readFileSync(join(root, 'src/routes/download/+page.svelte'), 'utf8');
let script = src.match(/<script lang="ts">([\s\S]*?)<\/script>/)?.[1];
assert.ok(script, 'no <script lang="ts"> in the page');
script = script.replace(/^\s*import\s[\s\S]*?from\s+'[^']*';/gm, '');

// Every rejection nobody catches is recorded here: a dropped promise is a bug.
const unhandled = [];
process.on('unhandledRejection', (e) => unhandled.push(e));

const calls = { error: [], success: [] };
globalThis.__t = { calls };
globalThis.window = { location: { origin: 'https://mesh.example.org' } };
function setNavigator(clipboard) {
	Object.defineProperty(globalThis, 'navigator', {
		value: { userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)', clipboard },
		configurable: true,
		writable: true
	});
}
setNavigator(undefined);

const code = `
const toast = {
	error: (m) => globalThis.__t.calls.error.push(m),
	success: (m) => globalThis.__t.calls.success.push(m)
};
const detectPlatform = () => 'macos';
const macDesktopInstall = (origin) => 'curl -fsSL ' + origin + '/install-mac.sh | bash';
const cliInstall = (origin) => 'curl -fsSL ' + origin + '/install.sh | bash';
${script}
export const page = {
	copy,
	get copied() { return copied; }
};`;
const js = ts.transpileModule(code, {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
// Inside node_modules, so that the compiled module finds svelte.
const out = join(root, 'node_modules/.cache/download-page-test/page.mjs');
mkdirSync(dirname(out), { recursive: true });
writeFileSync(out, compileModule(js, { filename: 'download-page.svelte.js', generate: 'client' }).js.code);
const { page } = await import(pathToFileURL(out).href);

const CMD = 'curl -fsSL https://mesh.example.org/install-mac.sh | bash';
const MSG = 'Copy failed — please select and copy manually';

const tests = {
	'on a plain-http origin (no clipboard) the copy says so and does not throw': async () => {
		setNavigator(undefined);
		await page.copy(CMD, 'mac-install');
		assert.deepEqual(calls.error, [MSG]);
		assert.equal(page.copied, null, 'the button must not say Copied! when nothing was copied');
	},
	'a refused clipboard is reported the same way': async () => {
		setNavigator({ writeText: () => Promise.reject(new Error('NotAllowedError')) });
		await page.copy(CMD, 'mac-install');
		assert.deepEqual(calls.error, [MSG]);
		assert.equal(page.copied, null, 'the button must not say Copied! when nothing was copied');
	},
	'a copy that works says Copied! and shows no error': async () => {
		const written = [];
		setNavigator({ writeText: async (t) => void written.push(t) });
		await page.copy(CMD, 'mac-install');
		assert.deepEqual(written, [CMD]);
		assert.equal(page.copied, 'mac-install');
		assert.deepEqual(calls.error, []);
	}
};

let failed = 0;
for (const [name, fn] of Object.entries(tests)) {
	calls.error.length = 0;
	calls.success.length = 0;
	let error;
	try {
		await fn();
	} catch (e) {
		error = e;
	}
	// A rejection that nobody handled is reported after the current work ends.
	await new Promise((r) => setTimeout(r, 0));
	if (!error && unhandled.length) error = new Error(`a rejected promise was dropped: ${unhandled[0]?.message}`);
	unhandled.length = 0;
	if (error) {
		failed++;
		console.log(`FAIL ${name}\n     ${error.message.split('\n').slice(0, 4).join('\n     ')}`);
	} else {
		console.log(`ok   ${name}`);
	}
}
if (failed) {
	console.log(`\n${failed} of ${Object.keys(tests).length} failed`);
	process.exit(1);
}
console.log(`\n${Object.keys(tests).length} passed`);
