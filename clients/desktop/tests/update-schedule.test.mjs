// Tests of when the desktop app re-checks for a signed update, and whether its
// updater banner shows (src/lib/update-schedule.ts). The app has no test
// runner of its own: as frontend/tests does, the TypeScript is transpiled here,
// and the module (which has no imports) is loaded from a data: URL.
// Run with: npm test (from clients/desktop).
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import ts from 'typescript';

const src = join(dirname(fileURLToPath(import.meta.url)), '..', 'src', 'lib', 'update-schedule.ts');
const js = ts.transpileModule(readFileSync(src, 'utf8'), {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
const s = await import(`data:text/javascript;base64,${Buffer.from(js).toString('base64')}`);

const HOUR = 60 * 60 * 1000;
const at = 1_800_000_000_000; // an epoch-ms stamp, as Date.now() gives

const tests = {
	'the tick is fifteen minutes and the re-check is every six hours'() {
		assert.equal(s.UPDATE_CHECK_TICK_MS, 15 * 60 * 1000);
		assert.equal(s.UPDATE_CHECK_INTERVAL_MS, 6 * HOUR);
	},
	'no check has been made yet: one is due'() {
		assert.equal(s.checkDue(null, at), true);
	},
	'six hours of wall clock since the last check: due; less than six: not'() {
		assert.equal(s.checkDue(at, at + 6 * HOUR - 1), false);
		assert.equal(s.checkDue(at, at + 6 * HOUR), true);
	},
	'a Mac asleep for most of a night: due on the first look after the wake'() {
		assert.equal(s.checkDue(at, at + 9 * HOUR), true);
	},
	'a clock set back: due now, not after the difference'() {
		assert.equal(s.checkDue(at, at - 3 * 24 * HOUR), true);
	},
	'a check that failed is due again one tick on; one that answered, six hours on'() {
		assert.equal(s.checkDue(s.checkStamp(true, at), at + s.UPDATE_CHECK_TICK_MS), true);
		assert.equal(s.checkDue(s.checkStamp(true, at), at + s.UPDATE_CHECK_TICK_MS - 1), false);
		assert.equal(s.checkDue(s.checkStamp(false, at), at + 6 * HOUR - 1), false);
		assert.equal(s.checkDue(s.checkStamp(false, at), at + 6 * HOUR), true);
	},
	'the banner shows for an offer that was not dismissed'() {
		assert.equal(s.shouldShowUpdateBanner('0.11.40', null), true);
	},
	'no offer, no banner'() {
		assert.equal(s.shouldShowUpdateBanner(null, null), false);
		assert.equal(s.shouldShowUpdateBanner(null, '0.11.40'), false);
	},
	'the banner does not come back for the version the user dismissed'() {
		assert.equal(s.shouldShowUpdateBanner('0.11.40', '0.11.40'), false);
	},
	'an older offer than the dismissed one does not bring the banner back'() {
		assert.equal(s.shouldShowUpdateBanner('0.11.39', '0.11.40'), false);
	},
	'a newer offer shows the banner again'() {
		assert.equal(s.shouldShowUpdateBanner('0.11.41', '0.11.40'), true);
	},
	'versions compare as numbers, with or without a v'() {
		assert.equal(s.isNewer('0.11.9', '0.11.10'), true);
		assert.equal(s.isNewer('0.11.10', '0.11.9'), false);
		assert.equal(s.isNewer('v0.11.36', 'v0.11.36'), false);
		assert.equal(s.isNewer('0.11.36', 'v0.11.37'), true);
	},
	'a missing version is never newer'() {
		assert.equal(s.isNewer(null, '1.0.0'), false);
		assert.equal(s.isNewer('1.0.0', null), false);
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
console.log(failed ? `${failed} failed` : `all ${Object.keys(tests).length} passed`);
process.exit(failed ? 1 : 0);
