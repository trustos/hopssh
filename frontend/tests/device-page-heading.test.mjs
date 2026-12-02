// Tests of the heading of the device page (src/routes/(app)/device/+page.svelte):
// what it tells someone who arrives with ?code= from the desktop app.
// Run: npm test (from frontend/).
//
// The heading is markup, so this renders the page on the server: the page's
// <script> is compiled with Svelte's compiler, its imports are stand-ins, the
// link and the network list are given by the test, and the render is read as
// text. The components in the markup render their children and nothing else.
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';
import { compile } from 'svelte/compiler';
import { render } from 'svelte/server';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const src = readFileSync(join(root, 'src/routes/(app)/device/+page.svelte'), 'utf8');
const parts = src.match(/<script lang="ts">([\s\S]*?)<\/script>/);
assert.ok(parts, 'no <script lang="ts"> in the page');
let script = parts[1].replace(/^\s*import\s[\s\S]*?from\s+'[^']*';/gm, '');
const networkList = /let networkList = \$state<NetworkResponse\[\]>\(\[\]\);/;
assert.ok(networkList.test(script), 'the page no longer keeps its networks in networkList');
script = script.replace(networkList, 'let networkList = $state(globalThis.__t.networks);');

// The stand-ins: a container renders its children, anything else renders nothing.
const container = (payload, props) => props.children?.(payload, { cells: [] });
const leaf = () => {};
const ui = {
	Card: { Root: container, Content: container },
	Alert: { Root: container, Description: container },
	Dialog: { Root: container, Content: container, Header: container, Title: container, Description: container },
	Select: { Root: container, Trigger: container, Content: container, Item: container },
	InputOTP: { Root: container, Group: container, Slot: leaf },
	Button: container,
	Input: leaf,
	Label: container,
	Skeleton: leaf,
	CheckCircle: leaf,
	Minus: leaf
};
const prelude = `
const { Card, Alert, Dialog, Select, InputOTP, Button, Input, Label, Skeleton, CheckCircle, Minus } = globalThis.__t.ui;
const page = globalThis.__t.page;
const onMount = () => {};
const networksApi = { list: async () => globalThis.__t.networks };
const deviceApi = { authorize: async () => {} };
class ApiError extends Error {}
`;
const js = ts.transpileModule(prelude + script, {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
const component = src.slice(0, parts.index) + '<script>' + js + '</script>' + src.slice(parts.index + parts[0].length);
// Inside node_modules, so that the compiled module finds svelte.
const out = join(root, 'node_modules/.cache/device-page-heading-test/page.mjs');
mkdirSync(dirname(out), { recursive: true });
writeFileSync(out, compile(component, { generate: 'server', filename: 'device-page.svelte' }).js.code);
const { default: Page } = await import(pathToFileURL(out).href);

const CHOOSE = 'Choose the network for the device that asked to join.';
const APPROVE = 'Approve the device that asked to join.';
const PICK = 'Choose the network, then enter the code shown on the device';
const home = { id: 'n1', name: 'home', role: 'admin' };
const work = { id: 'n2', name: 'work', role: 'member' };

// The heading's line as the page shows it, with the render's comments and tags left out.
async function headingFor(url, networks) {
	globalThis.__t = { ui, page: { url: new URL(url) }, networks };
	const { body } = await render(Page, { props: {} });
	const line = body.match(/<h1[^>]*>\s*Authorize Device\s*<\/h1>\s*<p[^>]*>([\s\S]*?)<\/p>/);
	assert.ok(line, 'the page has no "Authorize Device" heading with its line');
	return line[1].replace(/<!--[\s\S]*?-->/g, '').replace(/<[^>]+>/g, '').replace(/\s+/g, ' ').trim();
}

const tests = {
	async 'with the code in the link and several networks, the heading says to choose the network'() {
		const heading = await headingFor('https://hopssh.test/device?code=HKST', [home, work]);
		assert.equal(
			heading,
			CHOOSE,
			'the device page does not tell the user to choose a network when the link has the code and there are several networks; ' +
				`its heading says "${heading}"`
		);
	},
	async 'with the code in the link and one network, the heading says to approve the device'() {
		assert.equal(await headingFor('https://hopssh.test/device?code=HKST', [home]), APPROVE);
	},
	async 'without the code, the heading says to choose the network and enter the code'() {
		assert.match(await headingFor('https://hopssh.test/device', [home, work]), new RegExp(`^${PICK}`));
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
