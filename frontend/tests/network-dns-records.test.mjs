// Who is offered Delete on a custom DNS record on the network page
// (src/routes/(app)/networks/[id]/+page.svelte, the DNS tab). The API answers
// 403 to a member who deletes a record, so the dashboard must not show the
// button to a member. Run: npm test (from frontend/).
//
// The project has no component runner and no DOM, so the page cannot be
// mounted here. Instead this takes the page's template from Svelte's parser,
// finds the {#if} around the Delete button, and evaluates the condition as it
// is written in the page, for a custom row and an auto row, for an admin and
// for a member.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { parse } from 'svelte/compiler';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const src = readFileSync(join(root, 'src/routes/(app)/networks/[id]/+page.svelte'), 'utf8');
const template = parse(src, { modern: true }).fragment;

// Every node of the template, with its ancestors (nearest first).
function* walk(node, ancestors = []) {
	if (!node || typeof node !== 'object') return;
	if (Array.isArray(node)) {
		for (const child of node) yield* walk(child, ancestors);
		return;
	}
	let inside = ancestors;
	if (typeof node.type === 'string') {
		yield { node, ancestors };
		inside = [node, ...ancestors];
	}
	for (const [key, value] of Object.entries(node)) {
		if (key !== 'metadata' && key !== 'parent' && value && typeof value === 'object') yield* walk(value, inside);
	}
}

const deleteButton = [...walk(template)].find(
	({ node }) => node.type === 'Attribute' && node.name === 'onclick' && src.slice(node.start, node.end).includes('deleteDNS(')
);
assert.ok(deleteButton, 'the DNS tab has a Delete button wired to deleteDNS');
const ifBlock = deleteButton.ancestors.find((a) => a.type === 'IfBlock');
const eachBlock = deleteButton.ancestors.find((a) => a.type === 'EachBlock');
assert.equal(eachBlock.expression.name, 'allRecords', 'the Delete button is on each row of the DNS table');
const row = eachBlock.context.name;
const condition = src.slice(ifBlock.test.start, ifBlock.test.end);

// Whether the page shows Delete on this row. The page sets isAdmin to
// network.role === 'admin', so a member is isAdmin === false.
const showsDelete = (record, isAdmin) => Boolean(new Function(row, 'isAdmin', `return (${condition});`)(record, isAdmin));

const custom = { source: 'custom', id: 'dns-1', name: 'nas', ip: '10.42.1.3' };
const auto = { source: 'auto', id: 'node-1', name: 'mini', ip: '10.42.1.2' };

const tests = {
	'a member is not offered Delete on a custom DNS record, the API answers 403 to it'() {
		assert.equal(
			showsDelete(custom, false),
			false,
			`a member is offered Delete on a custom DNS record. The page condition is "${condition}"; the API answers 403 to a member who deletes, so the button fails for every member. Add "&& isAdmin" back`
		);
	},
	'an admin is offered Delete on a custom DNS record'() {
		assert.equal(showsDelete(custom, true), true, `an admin is not offered Delete on a custom record. The page condition is "${condition}"`);
	},
	'a node hostname is never offered Delete, not even to an admin'() {
		assert.equal(showsDelete(auto, true), false, `Delete is offered on an auto record. The page condition is "${condition}"`);
		assert.equal(showsDelete(auto, false), false, `Delete is offered to a member on an auto record. The page condition is "${condition}"`);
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
