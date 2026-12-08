// Tests of the network page (src/routes/(app)/networks/[id]/+page.svelte).
// Run: npm test (from frontend/).
//
// The markup is not rendered. The page is parsed with Svelte's parser, the
// title of the version-drift marker is found in the parse tree, and each of its
// {expressions} is evaluated with the values a node that runs an older agent
// than the server has. The result is the text the browser shows on hover.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parse } from 'svelte/compiler';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const src = readFileSync(join(root, 'src/routes/(app)/networks/[id]/+page.svelte'), 'utf8');
const markup = parse(src, { modern: true });

// The title attribute whose static text says the device runs another version.
function findDriftTitle(n, seen = new Set()) {
	if (!n || typeof n !== 'object' || seen.has(n)) return undefined;
	seen.add(n);
	if (
		n.type === 'Attribute' &&
		n.name === 'title' &&
		Array.isArray(n.value) &&
		n.value.some((p) => p.type === 'Text' && p.data.includes('runs another version than the server'))
	) {
		return n;
	}
	for (const [key, child] of Object.entries(n)) {
		if (key === 'metadata') continue;
		const found = findDriftTitle(child, seen);
		if (found) return found;
	}
	return undefined;
}

// The text the browser shows for this node and server: static text as it is,
// each {expression} evaluated against the page's own variables.
function hintFor(node, serverInfo) {
	const attr = findDriftTitle(markup);
	assert.ok(attr, 'the network page has no version-drift hint: the marker or its text is gone');
	return attr.value
		.map((p) =>
			p.type === 'Text'
				? p.data
				: new Function('node', 'serverInfo', `return (${src.slice(p.expression.start, p.expression.end)});`)(node, serverInfo)
		)
		.join('');
}

const tests = {
	// The word, the hover text and the sort place come from src/lib/node-status.ts
	// (tests/node-status.test.mjs); the page must use them, not its own.
	'a device\'s status: the shared word next to its dot, the reason on hover'() {
		assert.ok(src.includes('{statusLabel(stateOf(node))}'), 'the status cell does not show statusLabel(stateOf(node))');
		assert.ok(src.includes('statusHint(node, now)'), 'the status cell has no statusHint(node, now) on hover');
		assert.ok(src.includes('statusRank: statusRank(stateOf(n))'), 'sorting by status does not use statusRank');
	},
	'no peer-count badge (P2P, Mixed, Relayed): the device list says who is connected'() {
		assert.doesNotMatch(src, /connectivity(Label|Class|Tooltip)|node\.connectivity/, 'the devices table shows the connectivity badge again');
	},
	'the header has the lighthouse line'() {
		assert.ok(src.includes('lighthouseLine(network?.lighthouse'), 'the header does not use lighthouseLine');
		assert.ok(src.includes('{lighthouse.text}'), 'the header does not show the lighthouse line');
	},
	'a command-line device on an older agent is told to update it in an Administrator PowerShell on Windows'() {
		const text = hintFor({ clientType: 'cli', agentVersion: '0.11.29' }, { current: '0.11.30' });
		assert.match(
			text,
			/hop-agent update[^)]*in an Administrator PowerShell on Windows/,
			`a Windows user must be told to open an Administrator PowerShell to run hop-agent update; the hint says: ${text}`
		);
	}
};

let failed = 0;
for (const [name, fn] of Object.entries(tests)) {
	try {
		fn();
		console.log(`ok   ${name}`);
	} catch (e) {
		failed++;
		console.log(`FAIL ${name}\n     ${e.message.split('\n').slice(0, 4).join('\n     ')}`);
	}
}
if (failed) {
	console.log(`\n${failed} of ${Object.keys(tests).length} failed`);
	process.exit(1);
}
console.log(`\n${Object.keys(tests).length} passed`);
