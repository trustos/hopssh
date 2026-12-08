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
for (const name of ['device-status', 'device-order', 'notify']) {
	const js = ts.transpileModule(readFileSync(join(desktop, `${name}.ts`), 'utf8'), {
		compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
	}).outputText;
	writeFileSync(
		join(cache, `${name}.mjs`),
		js.replaceAll("from './device-order'", "from './device-order.mjs'").replaceAll("from './device-status'", "from './device-status.mjs'")
	);
}
const { networkLine, deviceView, devicesOf, sortedDevices, ago, isRunning, trayState, trayTooltip, trayMenuLines, trayView, AGENT_DOWN_MS, notificationsFor, newNotifyWatch, NOTIFY_DOWN_MS, NOTIFY_GAP_MS } = await import(pathToFileURL(join(cache, 'device-status.mjs')).href);
const { makeNotifier } = await import(pathToFileURL(join(cache, 'notify.mjs')).href);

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
	"a network that reaches the lighthouse while its connection is restored: reconnecting, never 'Click Connect'"() {
		const l = networkLine(net({ connected: false, lighthouse: { state: 'reached' } }), now);
		assert.equal(l.text, 'Reconnecting…');
		assert.equal(l.tone, 'wait');
		assert.match(l.title, /restored automatically/);
		assert.doesNotMatch(l.title, /Click Connect/);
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
	'the tray icon counts a network with an error as not connected: partly beside a connected one, disconnected when none runs'() {
		const st = (...enrollments) => ({ enrollments });
		const up = net({ connected: true, lighthouse: { state: 'reached' } });
		const broken = net({ name: 'work', lastError: 'certificate expired — renewing automatically' });
		const off = net({ name: 'lab' });
		assert.equal(trayState(st(up, broken)), 'relay', 'beside a connected network: partly connected');
		assert.equal(trayState(st(up, broken, off)), 'relay', 'the network switched off still does not count');
		assert.equal(trayState(st(broken)), 'disconnected', 'alone: none runs');
		assert.equal(trayState(st(broken, off)), 'disconnected', 'none runs');
	},
	'a network the user switched off says "Not connected", whatever old error it carries, and the tray leaves it out'() {
		// The agent reports an expired certificate for a network switched off
		// a day ago (nothing renews it while it is off): that is not a fault.
		const off = net({ name: 'work', switchedOff: true, lastError: 'certificate expired' });
		const l = networkLine(off, now);
		assert.equal(l.text, 'Not connected');
		assert.equal(l.tone, 'off');
		assert.match(l.title, /Click Connect/);
		const up = net({ connected: true, lighthouse: { state: 'reached' } });
		assert.equal(trayState({ enrollments: [up, off] }), 'connected', 'beside a connected network it does not count');
		assert.equal(trayState({ enrollments: [off] }), 'disconnected');
		assert.equal(trayTooltip({ enrollments: [up, off] }), 'hopssh\nhome: Connected\nwork: Not connected');
		const template = readFileSync(join(desktop, 'Connected.svelte'), 'utf8').split('</script>')[1];
		const box = template.indexOf('{#if e.lastError');
		assert.ok(box >= 0, 'the error box');
		assert.match(template.slice(box, box + 60), /\{#if e\.lastError && !e\.switchedOff\}/, 'no error box for a network the user switched off');
	},
	'the tray tooltip names a network with an error in the window\'s words'() {
		const st = { enrollments: [net({ connected: true, lighthouse: { state: 'reached' } }), net({ name: 'work', lastError: 'certificate expired — renewing automatically' })] };
		assert.equal(trayTooltip(st), 'hopssh\nhome: Connected\nwork: Certificate expired');
	},
	'the tray tooltip: each network in the window\'s words, no counts'() {
		assert.equal(trayTooltip(null), 'hopssh — connecting…');
		assert.equal(trayTooltip({ enrollments: [] }), 'hopssh — no networks');
		assert.equal(
			trayTooltip({ enrollments: [net({ connected: true, lighthouse: { state: 'reached' } }), net({ name: 'work', lighthouse: { state: 'unreachable' } })] }),
			"hopssh\nhome: Connected\nwork: Can't reach the lighthouse"
		);
	},
	'the tray menu\'s status lines: one per network in the window\'s words, or what the app knows'() {
		assert.deepEqual(trayMenuLines(null, now), ['Connecting…']);
		assert.deepEqual(trayMenuLines({ enrollments: [] }, now), ['No networks']);
		assert.deepEqual(
			trayMenuLines({ enrollments: [net({ connected: true, lighthouse: { state: 'reached' } }), net({ name: 'work', lighthouse: { state: 'unreachable', since: now - 60 } }), net({ name: 'lab' })] }, now),
			['home: Connected', "work: Can't reach the lighthouse", 'lab: Not connected']
		);
	},
	'a notification when a network that should run has been down for a minute, once, with what the window says'() {
		const t0 = 1_000_000;
		const lost = (more) => ({ enrollments: [net({ lighthouse: { state: 'unreachable', since: Math.floor(t0 / 1000) }, ...more })] });
		let r = notificationsFor(newNotifyWatch(), { enrollments: [net({ connected: true, lighthouse: { state: 'reached' } })] }, t0);
		assert.deepEqual(r.notes, []);
		r = notificationsFor(r.watch, lost(), t0 + 5_000);
		assert.deepEqual(r.notes, [], 'just lost: nothing yet');
		for (let t = t0 + 10_000; t < t0 + 5_000 + NOTIFY_DOWN_MS; t += 5_000) {
			r = notificationsFor(r.watch, lost(), t);
			assert.deepEqual(r.notes, [], `down for ${(t - t0 - 5_000) / 1000} s: nothing yet`);
		}
		r = notificationsFor(r.watch, lost(), t0 + 5_000 + NOTIFY_DOWN_MS);
		assert.equal(r.notes.length, 1, 'a minute down: one note');
		assert.equal(r.notes[0].title, 'home is not connected');
		assert.match(r.notes[0].body, /can't reach the lighthouse/);
		r = notificationsFor(r.watch, lost(), t0 + 10_000 + NOTIFY_DOWN_MS);
		assert.deepEqual(r.notes, [], 'only once per drop');
	},
	'a notification when it comes back, only after one said it was down'() {
		const up = { enrollments: [net({ connected: true, lighthouse: { state: 'reached' } })] };
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const t0 = 1_000_000;
		let r = notificationsFor(newNotifyWatch(), lost, t0);
		for (let t = t0 + 5_000; t <= t0 + NOTIFY_DOWN_MS; t += 5_000) r = notificationsFor(r.watch, lost, t);
		r = notificationsFor(r.watch, up, t0 + NOTIFY_DOWN_MS + 5_000);
		assert.deepEqual(r.notes.map((n) => n.title), ['home is connected again']);
		r = notificationsFor(r.watch, up, t0 + NOTIFY_DOWN_MS + 10_000);
		assert.deepEqual(r.notes, [], 'once');
		// A short drop, under a minute: no note either way.
		r = notificationsFor(r.watch, lost, t0 + NOTIFY_DOWN_MS + 15_000);
		r = notificationsFor(r.watch, lost, t0 + NOTIFY_DOWN_MS + 20_000);
		r = notificationsFor(r.watch, up, t0 + NOTIFY_DOWN_MS + 25_000);
		assert.deepEqual(r.notes, [], 'a short drop is not news');
	},
	'no notification for a network the user switched off, nor after a drop it was switched off from'() {
		const off = { enrollments: [net({})] };
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const up = { enrollments: [net({ connected: true, lighthouse: { state: 'reached' } })] };
		const t0 = 1_000_000;
		let r = notificationsFor(newNotifyWatch(), off, t0);
		for (let t = t0 + 5_000; t <= t0 + 3 * NOTIFY_DOWN_MS; t += 5_000) {
			r = notificationsFor(r.watch, off, t);
			assert.deepEqual(r.notes, [], 'switched off is not down');
		}
		r = notificationsFor(newNotifyWatch(), lost, t0);
		for (let t = t0 + 5_000; t <= t0 + NOTIFY_DOWN_MS; t += 5_000) r = notificationsFor(r.watch, lost, t);
		r = notificationsFor(r.watch, off, t0 + NOTIFY_DOWN_MS + 5_000);
		r = notificationsFor(r.watch, up, t0 + NOTIFY_DOWN_MS + 10_000);
		assert.deepEqual(r.notes, [], 'connected by the user: no "again"');
	},
	'a network with an error counts as down even when it does not run, and the note says the error'() {
		const broken = { enrollments: [net({ lastError: 'certificate expired — renewing automatically' })] };
		const t0 = 1_000_000;
		let r = notificationsFor(newNotifyWatch(), broken, t0);
		for (let t = t0 + 5_000; t <= t0 + NOTIFY_DOWN_MS; t += 5_000) r = notificationsFor(r.watch, broken, t);
		assert.equal(r.notes.length, 1);
		assert.equal(r.notes[0].title, 'home is not connected');
		assert.match(r.notes[0].body, /certificate expired/i);
	},
	'time asleep is not time down: a gap between reports starts the minute again'() {
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const t0 = 1_000_000;
		let r = notificationsFor(newNotifyWatch(), lost, t0);
		r = notificationsFor(r.watch, lost, t0 + 5_000);
		// Eight hours without a report (the laptop slept), then down again.
		const woke = t0 + 8 * 3600 * 1000;
		r = notificationsFor(r.watch, lost, woke);
		assert.deepEqual(r.notes, [], 'woke and still down: the minute starts now');
		assert.ok(NOTIFY_GAP_MS < NOTIFY_DOWN_MS);
		for (let t = woke + 5_000; t < woke + NOTIFY_DOWN_MS; t += 5_000) {
			r = notificationsFor(r.watch, lost, t);
			assert.deepEqual(r.notes, []);
		}
		r = notificationsFor(r.watch, lost, woke + NOTIFY_DOWN_MS);
		assert.equal(r.notes.length, 1, 'a minute down after waking: one note');
	},
	'no notification while the window says Connecting… or Reconnecting…: those are not down, and not up'() {
		const t0 = 1_000_000;
		for (const lighthouse of [{ state: 'connecting' }, { state: 'reached' }]) {
			const waiting = { enrollments: [net({ lighthouse })] };
			let r = notificationsFor(newNotifyWatch(), waiting, t0);
			for (let t = t0 + 5_000; t <= t0 + 5 * NOTIFY_DOWN_MS; t += 5_000) {
				r = notificationsFor(r.watch, waiting, t);
				assert.deepEqual(r.notes, [], `${lighthouse.state} for ${(t - t0) / 1000} s`);
			}
		}
		// Down 40 s, Reconnecting… 10 s, down again: the minute runs on.
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const back = { enrollments: [net({ lighthouse: { state: 'reached' } })] };
		let r = notificationsFor(newNotifyWatch(), lost, t0);
		for (let t = t0 + 5_000; t <= t0 + 40_000; t += 5_000) r = notificationsFor(r.watch, lost, t);
		r = notificationsFor(r.watch, back, t0 + 45_000);
		r = notificationsFor(r.watch, back, t0 + 50_000);
		r = notificationsFor(r.watch, lost, t0 + 55_000);
		assert.deepEqual(r.notes, []);
		r = notificationsFor(r.watch, lost, t0 + NOTIFY_DOWN_MS);
		assert.equal(r.notes.length, 1, 'a minute since it went down');
	},
	'no notification for a network switched off with an old error (its certificate ran out while off)'() {
		const off = { enrollments: [net({ switchedOff: true, lastError: 'certificate expired' })] };
		const t0 = 1_000_000;
		let r = notificationsFor(newNotifyWatch(), off, t0);
		for (let t = t0 + 5_000; t <= t0 + 3 * NOTIFY_DOWN_MS; t += 5_000) {
			r = notificationsFor(r.watch, off, t);
			assert.deepEqual(r.notes, [], `switched off, ${(t - t0) / 1000} s`);
		}
	},
	'the tray: the last report while the agent answers; Connecting… for 10 s without it, then "hopssh isn\'t running"'() {
		const st = { enrollments: [net({ connected: true, lighthouse: { state: 'reached' } })] };
		const t0 = 1_000_000;
		assert.deepEqual(trayView(st, null, t0), { state: 'connected', tooltip: 'hopssh\nhome: Connected', lines: ['home: Connected'] });
		assert.deepEqual(trayView(null, null, t0), { state: 'disconnected', tooltip: 'hopssh — connecting…', lines: ['Connecting…'] });
		assert.deepEqual(trayView(st, t0, t0 + AGENT_DOWN_MS - 1), { state: 'disconnected', tooltip: 'hopssh — connecting…', lines: ['Connecting…'] }, 'a blip: the window says Connecting…');
		assert.deepEqual(trayView(st, t0, t0 + AGENT_DOWN_MS), { state: 'disconnected', tooltip: "hopssh isn't running", lines: ["hopssh isn't running"] }, 'the window\'s hard error');
		assert.equal(AGENT_DOWN_MS, 10_000, 'the window\'s CONNECTING_TIMEOUT_MS (Disconnected.svelte)');
		const disconnected = readFileSync(join(desktop, 'Disconnected.svelte'), 'utf8');
		assert.match(disconnected, /const CONNECTING_TIMEOUT_MS = 10_000;/);
		assert.match(disconnected, />hopssh isn't running</);
	},
	async 'the notifier: asks once, at the first note; posts when allowed; holds a refusal; survives a failing OS'() {
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const lost2 = { enrollments: [net({ lighthouse: { state: 'unreachable' } }), net({ name: 'work', lighthouse: { state: 'unreachable' } })] };
		const run = async (sink, reports) => {
			let t = 1_000_000;
			const notify = makeNotifier(sink, () => t);
			for (const [s, n] of reports) for (let i = 0; i < n; i++) { await notify(s); t += 5_000; }
		};
		const calls = (granted, request, sendThrows = false) => {
			const c = { granted: 0, request: 0, sent: [] };
			c.sink = {
				granted: async () => { c.granted++; if (granted === 'throw') throw new Error('no'); return granted; },
				request: async () => { c.request++; return request; },
				send: (n) => { if (sendThrows) throw new Error('refused'); c.sent.push(n.title); },
			};
			return c;
		};
		let c = calls(true, 'granted');
		await run(c.sink, [[lost, 5]]);
		assert.equal(c.granted, 0, 'nothing to say: nothing asked');
		await run(c.sink, [[lost, 14]]);
		assert.deepEqual(c.sent, ['home is not connected']);
		c = calls(false, 'denied');
		await run(c.sink, [[lost, 6], [lost2, 14]]);
		assert.deepEqual(c.sent, [], 'refused: nothing posted');
		assert.equal(c.request, 1, 'asked once, not again for the second network');
		c = calls(false, 'granted');
		await run(c.sink, [[lost, 14]]);
		assert.deepEqual(c.sent, ['home is not connected'], 'allowed when asked: posted');
		c = calls('throw', 'granted');
		await run(c.sink, [[lost, 14]]);
		assert.deepEqual(c.sent, [], 'the OS failed: nothing posted, nothing thrown');
		c = calls(true, 'granted', true);
		await run(c.sink, [[lost, 14]]);
	},
	'no word from the agent changes nothing; a network that is gone is forgotten'() {
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const t0 = 1_000_000;
		let r = notificationsFor(newNotifyWatch(), lost, t0);
		const before = r.watch;
		r = notificationsFor(r.watch, null, t0 + 5_000);
		assert.deepEqual(r.notes, []);
		assert.deepEqual(r.watch, before, 'null status: the watch is kept as it was');
		r = notificationsFor(r.watch, { enrollments: [] }, t0 + 10_000);
		r = notificationsFor(r.watch, lost, t0 + 15_000);
		for (let t = t0 + 20_000; t < t0 + 15_000 + NOTIFY_DOWN_MS; t += 5_000) {
			r = notificationsFor(r.watch, lost, t);
			assert.deepEqual(r.notes, [], 'left and joined again: its minute starts again');
		}
		r = notificationsFor(r.watch, lost, t0 + 15_000 + NOTIFY_DOWN_MS);
		assert.equal(r.notes.length, 1, 'and ends with one note');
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
	},
	'the list by physical IP: the address a device last checked in from; a device without one comes last in either direction'() {
		const list = [
			{ vpnAddr: '10.42.1.3', name: 'nas', state: 'connected', path: 'direct', physicalIp: '192.168.23.9' },
			{ vpnAddr: '10.42.1.4', name: 'pc', state: 'connected', path: 'direct' },
			{ vpnAddr: '10.42.1.5', name: 'tv', state: 'connected', path: 'direct', physicalIp: '46.10.240.91' }
		];
		assert.deepEqual(sortedDevices(list, 'physicalIp', 'asc').map((d) => d.name), ['tv', 'nas', 'pc']);
		assert.deepEqual(sortedDevices(list, 'physicalIp', 'desc').map((d) => d.name), ['nas', 'tv', 'pc']);
	},
	'the device list: sortable by physical IP after IP address, as on the dashboard; a saved sort keeps only a key still offered'() {
		const svelte = readFileSync(join(desktop, 'Connected.svelte'), 'utf8');
		const phys = svelte.indexOf("{ key: 'physicalIp', label: 'Physical IP' }");
		assert.notEqual(phys, -1, "Connected.svelte's SORT_KEYS must offer { key: 'physicalIp', label: 'Physical IP' }");
		assert.ok(svelte.indexOf("{ key: 'ip', label: 'IP address' }") < phys, 'Physical IP comes after IP address');
		assert.ok(phys < svelte.indexOf("{ key: 'os', label: 'OS' }"), 'Physical IP comes before OS');
		assert.match(svelte, /SORT_KEYS\.some\(\(k\) => k\.key === saved\?\.key\)/, 'a saved sort is kept only when its key is still offered');
	},
	'the device list: a network that is not running says so before the error of the list'() {
		const template = readFileSync(join(desktop, 'Connected.svelte'), 'utf8').split('</script>')[1];
		const guard = template.search(/\{[#:]\w*\s*if\s+!isRunning\(e\)\}/);
		const error = template.search(/\{[#:]\w*\s*if\s+peersError\}/);
		assert.notEqual(guard, -1, 'Connected.svelte must test !isRunning(e) in the device list');
		assert.notEqual(error, -1, 'Connected.svelte must show peersError in the device list');
		assert.ok(guard < error, 'the not-running test must come before the peers error, or a stopped network shows the API error');
		assert.match(template.slice(guard, error), /Not connected\. Click Connect to connect this device\./);
	}
};

let failed = 0;
for (const [name, fn] of Object.entries(tests)) {
	try {
		await fn();
		console.log(`ok   ${name}`);
	} catch (e) {
		failed++;
		console.log(`FAIL ${name}\n     ${e.message.split('\n').join('\n     ')}`);
	}
}
process.exit(failed ? 1 : 0);
