// Tests of what the dashboard says about a device and the lighthouse
// (src/lib/node-status.ts): the word next to a device's dot, the text on
// hover, its place when sorting by status, and the lighthouse line in the
// network's header. Run: npm test (from frontend/).
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const js = ts.transpileModule(readFileSync(join(root, 'src/lib/node-status.ts'), 'utf8'), {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
const out = join(root, 'node_modules/.cache/node-status-test/node-status.mjs');
mkdirSync(dirname(out), { recursive: true });
writeFileSync(out, js);
const { displayStatus, statusLabel, statusHint, statusRank, lighthouseLine, timeAgo } = await import(pathToFileURL(out).href);

const now = 1_800_000_000;

const tests = {
	'the word next to the dot'() {
		assert.equal(statusLabel('online'), 'Online');
		assert.equal(statusLabel('degraded'), "Can't reach lighthouse");
		assert.equal(statusLabel('offline'), 'Offline');
		assert.equal(statusLabel('enrolled'), 'Enrolled');
	},
	"a device that can't reach the lighthouse: since when, and what it means"() {
		const node = { status: 'degraded', lastSeenAt: now - 20, lighthouseSince: now - 4 * 60 };
		assert.equal(displayStatus(node, now), 'degraded');
		const hint = statusHint(node, now);
		assert.match(hint, /^Online, but it can't reach the lighthouse since .+ \(4m ago\)\./);
		assert.match(hint, /can't make new connections to other devices/);
	},
	"can't reach it, and no time given (the device's clock said nothing)"() {
		const hint = statusHint({ status: 'degraded', lastSeenAt: now - 20 }, now);
		assert.match(hint, /^Online, but it can't reach the lighthouse\./);
		assert.doesNotMatch(hint, /since/);
	},
	'online and offline say when the device was last heard from'() {
		assert.equal(statusHint({ status: 'online', lastSeenAt: now - 30 }, now), 'Online, last checked in just now');
		assert.equal(statusHint({ status: 'online', lastSeenAt: now - 120 }, now), 'Online, last checked in 2m ago');
		assert.equal(statusHint({ status: 'offline', lastSeenAt: now - 7200 }, now), 'Offline, last seen 2h ago');
		assert.equal(statusHint({ status: 'offline', lastSeenAt: null }, now), 'Offline, never seen');
	},
	'a report that went stale is offline, whatever it said'() {
		const node = { status: 'degraded', lastSeenAt: now - 600, lighthouseSince: now - 900 };
		assert.equal(displayStatus(node, now), 'offline');
		assert.equal(statusHint(node, now), 'Offline, last seen 10m ago');
	},
	"can't reach the lighthouse only while the report saying so is under two minutes old"() {
		// The server (internal/api/types.go nodeStatus) answers "degraded" only
		// on a report of at most 120 s; a fresh heartbeat does not renew it.
		const old = { status: 'degraded', lastSeenAt: now - 20, peersReportedAt: now - 121, lighthouseSince: now - 300 };
		assert.equal(displayStatus(old, now), 'online');
		assert.equal(statusLabel(displayStatus(old, now)), 'Online');
		assert.equal(statusHint(old, now), 'Online, last checked in just now');

		const fresh = { ...old, peersReportedAt: now - 119 };
		assert.equal(displayStatus(fresh, now), 'degraded');
		assert.match(statusHint(fresh, now), /^Online, but it can't reach the lighthouse since /);

		const edge = { ...old, peersReportedAt: now - 120 };
		assert.equal(displayStatus(edge, now), 'degraded');
	},
	"sorting by status: a device that loses the lighthouse keeps its place among the online ones"() {
		assert.equal(statusRank('degraded'), statusRank('online'));
		assert.ok(statusRank('online') < statusRank('enrolled'));
		assert.ok(statusRank('enrolled') < statusRank('offline'));
		assert.ok(statusRank('something new') < statusRank('offline'));
	},
	'time ago'() {
		assert.equal(timeAgo(null, now), 'Never');
		assert.equal(timeAgo(now - 59, now), 'Just now');
		assert.equal(timeAgo(now - 3 * 86400, now), '3d ago');
	},
	'the lighthouse line: running'() {
		const l = lighthouseLine({ state: 'running' }, 42001);
		assert.equal(l.text, 'Lighthouse running');
		assert.equal(l.tone, 'good');
		assert.match(l.title, /UDP port 42001/);
	},
	'the lighthouse line: running, nobody online'() {
		const l = lighthouseLine({ state: 'no-devices' }, 42001);
		assert.equal(l.text, 'Lighthouse running');
		assert.equal(l.tone, 'good');
		assert.match(l.title, /No device is online/);
	},
	'the lighthouse line: no online device reaches it, and what to check'() {
		const l = lighthouseLine({ state: 'no-link' }, 42001);
		assert.equal(l.text, "Devices can't reach the lighthouse");
		assert.equal(l.tone, 'warn');
		assert.match(l.title, /UDP port 42001 is open/);
		assert.doesNotMatch(lighthouseLine({ state: 'no-link' }, null).title, /port null/);
	},
	'the lighthouse line: failed to start, with the reason on hover'() {
		const l = lighthouseLine({ state: 'failed', error: 'no lighthouse port' }, null);
		assert.equal(l.text, 'Lighthouse failed to start');
		assert.equal(l.tone, 'bad');
		assert.match(l.title, /no lighthouse port/);
	},
	'the lighthouse line: starting and idle'() {
		assert.equal(lighthouseLine({ state: 'starting' }, 42001).text, 'Lighthouse starting');
		const idle = lighthouseLine({ state: 'idle' }, 42001);
		assert.equal(idle.text, 'Lighthouse idle');
		assert.equal(idle.tone, 'idle');
		assert.match(idle.title, /starts when a device/);
	},
	'no line from a server that does not say, or says something new'() {
		assert.equal(lighthouseLine(undefined, 42001), null);
		assert.equal(lighthouseLine({ state: 'something new' }, 42001), null);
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
