// Tests of what the desktop app's window says about a network and its
// devices (clients/desktop/src/lib/device-status.ts): the one line under a
// network's name, each device's dot, its words and the text on hover, and the
// order of the list. The desktop app has no test runner of its own; this file
// is run by npm test here (from frontend/), as device-order.test.mjs is.
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const desktop = join(root, '../clients/desktop/src/lib');
const cache = join(root, 'node_modules/.cache/desktop-status-test');
mkdirSync(cache, { recursive: true });
for (const name of ['device-status', 'device-order']) {
	const js = ts.transpileModule(readFileSync(join(desktop, `${name}.ts`), 'utf8'), {
		compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
	}).outputText;
	writeFileSync(join(cache, `${name}.mjs`), js.replaceAll("from './device-order'", "from './device-order.mjs'"));
}
const { networkLine, deviceView, devicesOf, sortedDevices, ago, isRunning, trayState, trayTooltip } = await import(pathToFileURL(join(cache, 'device-status.mjs')).href);

const now = 1_800_000_000;
const net = (more) => ({ name: 'home', endpoint: 'https://hopssh.com', nodeId: 'n1', connected: false, peersDirect: 0, peersRelayed: 0, ...more });

const tests = {
	'a network: connected when it reaches the lighthouse'() {
		const l = networkLine(net({ connected: true, lighthouse: { state: 'reached' } }), now);
		assert.equal(l.text, 'Connected');
		assert.equal(l.tone, 'good');
	},
	"a network that can't reach the lighthouse: since when, and what still works"() {
		const l = networkLine(net({ lighthouse: { state: 'unreachable', since: now - 4 * 60 } }), now);
		assert.equal(l.text, "Can't reach the lighthouse");
		assert.equal(l.tone, 'warn');
		assert.match(l.title, /\(4 min ago\)/);
		assert.match(l.title, /already up keep working/);
	},
	'a network that is starting'() {
		const l = networkLine(net({ lighthouse: { state: 'connecting' } }), now);
		assert.equal(l.text, 'Connecting…');
		assert.equal(l.tone, 'wait');
	},
	'a network that is not running'() {
		const l = networkLine(net({}), now);
		assert.equal(l.text, 'Not connected');
		assert.equal(l.tone, 'off');
	},
	'an expired certificate beats everything else, with what the agent does about it on hover'() {
		const l = networkLine(net({ lastError: 'certificate expired — renewing automatically', lighthouse: { state: 'reached' } }), now);
		assert.equal(l.text, 'Certificate expired');
		assert.equal(l.tone, 'warn');
		assert.match(l.title, /renewing automatically/);
	},
	'another error: not connected, the error on hover'() {
		const l = networkLine(net({ lastError: 'not connected — retrying automatically' }), now);
		assert.equal(l.text, 'Not connected');
		assert.equal(l.tone, 'warn');
		assert.match(l.title, /retrying automatically/);
	},
	'an older agent that does not report the lighthouse: its own word counts'() {
		assert.equal(networkLine(net({ connected: true }), now).text, 'Connected');
	},
	"running, for the Connect/Disconnect button: a network that can't reach the lighthouse still runs"() {
		assert.equal(isRunning(net({ connected: true, lighthouse: { state: 'reached' } })), true);
		assert.equal(isRunning(net({ lighthouse: { state: 'unreachable' } })), true);
		assert.equal(isRunning(net({ lighthouse: { state: 'connecting' } })), true);
		assert.equal(isRunning(net({})), false);
		assert.equal(isRunning(net({ connected: true })), true, 'an older agent: its connected');
	},
	'the tray icon: connected when every running network is, partly when one is not, disconnected when none runs'() {
		const st = (...enrollments) => ({ enrollments });
		const up = net({ connected: true, lighthouse: { state: 'reached' } });
		const lost = net({ name: 'work', lighthouse: { state: 'unreachable' } });
		const off = net({ name: 'lab' });
		assert.equal(trayState(null), 'disconnected');
		assert.equal(trayState(st()), 'disconnected');
		assert.equal(trayState(st(off)), 'disconnected');
		assert.equal(trayState(st(up)), 'connected', 'a network alone in it (no other device) is connected');
		assert.equal(trayState(st(up, off)), 'connected', 'a network switched off does not count');
		assert.equal(trayState(st(up, lost)), 'relay');
		assert.equal(trayState(st(lost)), 'relay');
	},
	'the tray tooltip: each network in the window\'s words, no counts'() {
		assert.equal(trayTooltip(null), 'hopssh — connecting…');
		assert.equal(trayTooltip({ enrollments: [] }), 'hopssh — no networks');
		assert.equal(
			trayTooltip({ enrollments: [net({ connected: true, lighthouse: { state: 'reached' } }), net({ name: 'work', lighthouse: { state: 'unreachable' } })] }),
			"hopssh\nhome: Connected\nwork: Can't reach the lighthouse"
		);
	},
	'a connected device: direct or through the relay, on the row'() {
		const d = deviceView({ vpnAddr: '10.42.1.3', state: 'connected', path: 'direct', rttMs: 12 }, now);
		assert.equal(d.tone, 'good');
		assert.equal(d.note, 'direct');
		assert.equal(d.title, 'Connected, direct, 12 ms');
		assert.equal(deviceView({ vpnAddr: '10.42.1.3', state: 'connected', path: 'relayed' }, now).note, 'via relay');
	},
	'a device online but not reachable: the reason on hover, nothing more on the row'() {
		const lost = deviceView({ vpnAddr: '10.42.1.3', state: 'unreachable', path: 'none', reason: 'lost', tries: 3, lastConnectedAt: now - 4 * 60 }, now);
		assert.equal(lost.tone, 'warn');
		assert.equal(lost.note, '');
		assert.equal(lost.title, 'Online, but not reachable. Last connected 4 min ago.');
		const never = deviceView({ vpnAddr: '10.42.1.3', state: 'unreachable', path: 'none', reason: 'never', tries: 1 }, now);
		assert.equal(never.title, 'Online, but not connected yet. Tried once.');
		assert.equal(deviceView({ vpnAddr: '10.42.1.3', state: 'unreachable', path: 'none', reason: 'never', tries: 4 }, now).title, 'Online, but not connected yet. Tried 4 times.');
	},
	'a device being connected'() {
		const d = deviceView({ vpnAddr: '10.42.1.3', state: 'connecting', path: 'none' }, now);
		assert.equal(d.tone, 'wait');
		assert.equal(d.title, 'Online, connecting…');
	},
	'an offline device: when it was last seen, on the row'() {
		const d = deviceView({ vpnAddr: '10.42.1.3', state: 'offline', path: 'none', lastSeenAt: now - 3 * 3600 }, now);
		assert.equal(d.tone, 'off');
		assert.equal(d.note, 'last seen 3 h ago');
		assert.equal(d.title, 'Offline, last seen 3 h ago');
		assert.equal(deviceView({ vpnAddr: '10.42.1.3', state: 'offline', path: 'none' }, now).title, 'Offline');
	},
	'time ago'() {
		assert.equal(ago(now - 20, now), 'just now');
		assert.equal(ago(now - 59 * 60, now), '59 min ago');
		assert.equal(ago(now - 2 * 86400, now), '2 d ago');
	},
	'the list: from devices, or from the tunnels of an older agent, never the lighthouse'() {
		const fromDevices = devicesOf({ peers: [], devices: [{ vpnAddr: '10.42.1.3', name: 'nas', state: 'offline', path: 'none' }] });
		assert.deepEqual(fromDevices.map((d) => d.name), ['nas']);
		const old = devicesOf({
			peers: [
				{ vpnAddr: '10.42.1.1', direct: true, isLighthouse: true },
				{ vpnAddr: '10.42.1.3', direct: false, name: 'nas', os: 'linux' }
			]
		});
		assert.deepEqual(old, [{ vpnAddr: '10.42.1.3', direct: false, name: 'nas', os: 'linux', state: 'connected', path: 'relayed' }]);
	},
	'the order: online first, then name; a device that loses its tunnel keeps its place'() {
		const list = [
			{ vpnAddr: '10.42.1.5', name: 'tv', state: 'offline', path: 'none' },
			{ vpnAddr: '10.42.1.4', name: 'pc', state: 'unreachable', path: 'none' },
			{ vpnAddr: '10.42.1.3', name: 'nas', state: 'connected', path: 'direct' },
			{ vpnAddr: '10.42.1.6', name: 'attic', state: 'connecting', path: 'none' }
		];
		assert.deepEqual(sortedDevices(list, 'status', 'asc').map((d) => d.name), ['attic', 'nas', 'pc', 'tv']);
		list[2] = { ...list[2], state: 'unreachable', path: 'none' };
		assert.deepEqual(sortedDevices(list, 'status', 'asc').map((d) => d.name), ['attic', 'nas', 'pc', 'tv']);
		assert.deepEqual(sortedDevices(list, 'ip', 'asc').map((d) => d.name), ['nas', 'pc', 'tv', 'attic']);
	},
	'a tunnel to an address the server has not named yet is listed by its address'() {
		assert.deepEqual(sortedDevices([{ vpnAddr: '10.42.1.9', state: 'connected', path: 'direct' }, { vpnAddr: '10.42.1.3', name: 'nas', state: 'connected', path: 'direct' }], 'name', 'asc').map((d) => d.vpnAddr), ['10.42.1.9', '10.42.1.3']);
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
