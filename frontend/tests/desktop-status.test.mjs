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
for (const name of ['device-status', 'device-order', 'notify', 'tray']) {
	const js = ts.transpileModule(readFileSync(join(desktop, `${name}.ts`), 'utf8'), {
		compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
	}).outputText;
	writeFileSync(
		join(cache, `${name}.mjs`),
		js.replaceAll("from './device-order'", "from './device-order.mjs'").replaceAll("from './device-status'", "from './device-status.mjs'")
	);
}
const { networkLine, deviceView, devicesOf, sortedDevices, ago, isRunning, trayState, trayTooltip, trayMenuLines, trayView, AGENT_DOWN_MS, notificationsFor, newNotifyWatch, NOTIFY_DOWN_MS, NOTIFY_GAP_MS, internetBlocked, exitStateLine, exitReasonText, exitOptions } = await import(pathToFileURL(join(cache, 'device-status.mjs')).href);
const { makeNotifier } = await import(pathToFileURL(join(cache, 'notify.mjs')).href);
const { makeTraySync } = await import(pathToFileURL(join(cache, 'tray.mjs')).href);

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
		const off = { enrollments: [net({ switchedOff: true })] };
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
	'a network the agent is restarting (not running, no error, not switched off) holds the count: one outage, one note, and "again" when it is back'() {
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const restarting = { enrollments: [net({})] };
		const up = { enrollments: [net({ connected: true, lighthouse: { state: 'reached' } })] };
		const t0 = 1_000_000;
		let r = notificationsFor(newNotifyWatch(), lost, t0);
		for (let t = t0 + 5_000; t <= t0 + NOTIFY_DOWN_MS; t += 5_000) r = notificationsFor(r.watch, lost, t);
		assert.deepEqual(r.notes.map((n) => n.title), ['home is not connected']);
		r = notificationsFor(r.watch, restarting, t0 + NOTIFY_DOWN_MS + 5_000);
		assert.deepEqual(r.notes, [], 'a watchdog restart: nothing');
		r = notificationsFor(r.watch, up, t0 + NOTIFY_DOWN_MS + 10_000);
		assert.deepEqual(r.notes.map((n) => n.title), ['home is connected again'], 'back after the restart: said, as it was told down');
		// The restart fails: down again for minutes, still the same outage.
		r = notificationsFor(newNotifyWatch(), lost, t0);
		for (let t = t0 + 5_000; t <= t0 + NOTIFY_DOWN_MS; t += 5_000) r = notificationsFor(r.watch, lost, t);
		r = notificationsFor(r.watch, restarting, t0 + NOTIFY_DOWN_MS + 5_000);
		for (let t = t0 + NOTIFY_DOWN_MS + 10_000; t <= t0 + 4 * NOTIFY_DOWN_MS; t += 5_000) {
			r = notificationsFor(r.watch, lost, t);
			assert.deepEqual(r.notes, [], 'one outage: one note');
		}
		// An agent before v0.11.36 does not say switchedOff: a network the
		// user disconnected looks the same. It is never news on its own.
		r = notificationsFor(newNotifyWatch(), restarting, t0);
		for (let t = t0 + 5_000; t <= t0 + 3 * NOTIFY_DOWN_MS; t += 5_000) {
			r = notificationsFor(r.watch, restarting, t);
			assert.deepEqual(r.notes, [], `not running for ${(t - t0) / 1000} s`);
		}
	},
	'an agent before v0.11.36 does not say switchedOff: a network not running for a minute is off, and its old outage is forgotten'() {
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const off = { enrollments: [net({})] };
		const up = { enrollments: [net({ connected: true, lighthouse: { state: 'reached' } })] };
		const t0 = 1_000_000;
		const reports = (r, s, from, to) => { for (let t = from; t <= to; t += 5_000) r = notificationsFor(r.watch, s, t); return r; };
		// Told down, then disconnected for an hour, then connected and up: no "again".
		let r = notificationsFor(newNotifyWatch(), lost, t0);
		r = reports(r, lost, t0 + 5_000, t0 + NOTIFY_DOWN_MS);
		assert.deepEqual(r.notes.map((n) => n.title), ['home is not connected']);
		r = reports(r, off, t0 + 70_000, t0 + 3_600_000);
		r = notificationsFor(r.watch, up, t0 + 3_605_000);
		assert.deepEqual(r.notes, [], 'turned on by the user: not news');
		// Down 40 s (not told), off an hour, then down again: a minute from now.
		r = notificationsFor(newNotifyWatch(), lost, t0);
		r = reports(r, lost, t0 + 5_000, t0 + 40_000);
		r = reports(r, off, t0 + 45_000, t0 + 3_600_000);
		for (let t = t0 + 3_605_000; t < t0 + 3_605_000 + NOTIFY_DOWN_MS; t += 5_000) {
			r = notificationsFor(r.watch, lost, t);
			assert.deepEqual(r.notes, [], `down again ${(t - t0 - 3_605_000) / 1000} s after the reconnect`);
		}
		r = notificationsFor(r.watch, lost, t0 + 3_605_000 + NOTIFY_DOWN_MS);
		assert.deepEqual(r.notes.map((n) => n.title), ['home is not connected'], 'a minute after the reconnect');
		// Told down, off an hour while down, up, then a new outage: told again.
		r = notificationsFor(newNotifyWatch(), lost, t0);
		r = reports(r, lost, t0 + 5_000, t0 + 200_000);
		r = reports(r, off, t0 + 205_000, t0 + 3_600_000);
		r = reports(r, up, t0 + 3_605_000, t0 + 3_655_000);
		r = reports(r, lost, t0 + 3_660_000, t0 + 3_660_000 + NOTIFY_DOWN_MS);
		assert.deepEqual(r.notes.map((n) => n.title), ['home is not connected'], 'a new outage is news');
		// A restart that takes 50 s is still a restart.
		r = notificationsFor(newNotifyWatch(), lost, t0);
		r = reports(r, lost, t0 + 5_000, t0 + NOTIFY_DOWN_MS);
		r = reports(r, off, t0 + 65_000, t0 + 115_000);
		r = notificationsFor(r.watch, up, t0 + 120_000);
		assert.deepEqual(r.notes.map((n) => n.title), ['home is connected again']);
	},
	'a network may have any name the agent allows: "constructor" is a name like another'() {
		for (const name of ['constructor', 'home']) {
			const lost = { enrollments: [net({ name, lighthouse: { state: 'unreachable' } })] };
			const up = { enrollments: [net({ name, connected: true, lighthouse: { state: 'reached' } })] };
			const t0 = 1_000_000;
			let r = notificationsFor(newNotifyWatch(), lost, t0);
			for (let t = t0 + 5_000; t <= t0 + NOTIFY_DOWN_MS; t += 5_000) r = notificationsFor(r.watch, lost, t);
			assert.deepEqual(r.notes.map((n) => n.title), [`${name} is not connected`], name);
			r = notificationsFor(r.watch, up, t0 + NOTIFY_DOWN_MS + 5_000);
			assert.deepEqual(r.notes.map((n) => n.title), [`${name} is connected again`], name);
		}
	},
	'a silence of more than 30 s starts the minute again; 30 s or less does not'() {
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const t0 = 1_000_000;
		// Times as numbers, not from NOTIFY_GAP_MS: a changed constant must fail here.
		// 31 s without a report: the minute starts at the report after it.
		let r = notificationsFor(newNotifyWatch(), lost, t0);
		r = notificationsFor(r.watch, lost, t0 + 31_000);
		r = notificationsFor(r.watch, lost, t0 + 61_000);
		assert.deepEqual(r.notes, [], 'down 61 s, but seen down only 30 s of it');
		// 30 s without a report is not a gap: the minute runs on.
		r = notificationsFor(newNotifyWatch(), lost, t0);
		r = notificationsFor(r.watch, lost, t0 + 30_000);
		r = notificationsFor(r.watch, lost, t0 + 60_000);
		assert.equal(r.notes.length, 1, 'down a minute, reports at most 30 s apart: one note');
		assert.equal(NOTIFY_GAP_MS, 30_000);
	},
	'a silence also restarts the minute when the first report after it says Connecting… or Reconnecting…'() {
		const lost = { enrollments: [net({ lighthouse: { state: 'unreachable' } })] };
		const t0 = 1_000_000;
		for (const lighthouse of [{ state: 'connecting' }, { state: 'reached' }]) {
			let r = notificationsFor(newNotifyWatch(), lost, t0);
			r = notificationsFor(r.watch, lost, t0 + 5_000);
			const woke = t0 + 8 * 3600 * 1000;
			r = notificationsFor(r.watch, { enrollments: [net({ lighthouse })] }, woke);
			for (let t = woke + 5_000; t < woke + NOTIFY_DOWN_MS; t += 5_000) {
				r = notificationsFor(r.watch, lost, t);
				assert.deepEqual(r.notes, [], `${lighthouse.state} after the night, then down ${(t - woke) / 1000} s`);
			}
		}
	},
	'the tray turns to "hopssh isn\'t running" when the window does, 10 s after the agent stopped answering, not at the next try'() {
		let t = 1_000_000;
		const shown = [];
		const timers = new Map();
		let nextId = 1;
		const fake = {
			set: (fn, ms) => { const id = nextId++; timers.set(id, { at: t + ms, fn }); return id; },
			clear: (id) => { timers.delete(id); },
		};
		const advance = (ms) => {
			const end = t + ms;
			for (;;) {
				const due = [...timers.entries()].filter(([, v]) => v.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
				if (!due) break;
				timers.delete(due[0]);
				t = due[1].at;
				due[1].fn();
			}
			t = end;
		};
		const sync = makeTraySync({ show: (v) => { shown.push({ at: t, line: v.lines[0], state: v.state }); } }, () => t, fake);
		const st = { enrollments: [net({ connected: true, lighthouse: { state: 'reached' } })] };
		sync(st, null);
		assert.equal(shown.at(-1).line, 'home: Connected');
		assert.equal(timers.size, 0, 'the agent answers: nothing to look at again');
		// The agent stops. The tries fail at 0, 0.5, 1.5, 3.5 and 7.5 s; the next is at 15.5 s.
		const down = t;
		for (const at of [0, 500, 1_500, 3_500, 7_500]) {
			advance(down + at - t);
			sync(st, down);
			assert.equal(shown.at(-1).line, 'Connecting…', `a try at ${at / 1000} s`);
		}
		advance(down + AGENT_DOWN_MS - t);
		assert.equal(shown.at(-1).at, down + AGENT_DOWN_MS, 'the tray looks again at 10 s, on its own');
		assert.equal(shown.at(-1).line, "hopssh isn't running");
		assert.equal(timers.size, 0);
		// Back: a report clears any look still due.
		const down2 = t;
		sync(st, down2);
		assert.equal(timers.size, 1);
		advance(2_000);
		sync(st, null);
		assert.equal(timers.size, 0, 'the agent answers again: the look is cancelled');
		advance(20_000);
		assert.equal(shown.at(-1).line, 'home: Connected', 'and the tray does not turn later');
		// The clock set back a month after a failed try: the look is at most 10 s away.
		const delays = [];
		const sync2 = makeTraySync({ show: () => {} }, () => t, { set: (fn, ms) => { delays.push(ms); return 1; }, clear: () => {} });
		sync2(st, t + 30 * 24 * 3600 * 1000);
		assert.equal(delays.length, 1);
		assert.ok(delays[0] > 0 && delays[0] <= AGENT_DOWN_MS, `a look ${delays[0]} ms away`);
		// Past 10 s already: no timer, the view is shown at once.
		sync(st, t - AGENT_DOWN_MS - 1);
		assert.equal(shown.at(-1).line, "hopssh isn't running");
		assert.equal(timers.size, 0);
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
	},
	'the exit node: internet blocked only while its exit is offline or gone'() {
		const blocked = (x) => internetBlocked({ exitNode: x });
		assert.equal(blocked({ via: 'a', state: 'offline' }), true);
		assert.equal(blocked({ via: 'a', state: 'gone' }), true);
		assert.equal(blocked({ via: 'a', state: 'ready' }), false);
		assert.equal(blocked({ via: 'a', state: 'failed' }), false);
		assert.equal(blocked({ via: '', state: 'offline' }), false);
		assert.equal(blocked(undefined), false);
	},
	'the exit node: its state in plain words, with the name of the exit'() {
		assert.deepEqual(exitStateLine({ via: 'a', viaName: 'nas', state: 'ready' }), { text: 'Your internet traffic goes through nas', tone: 'good' });
		assert.deepEqual(exitStateLine({ via: 'a', viaName: 'nas', state: 'offline' }), { text: "nas is offline — internet is blocked until it's back or you turn this off", tone: 'warn' });
		assert.deepEqual(exitStateLine({ via: 'a', viaName: 'nas', state: 'gone' }), { text: 'nas is no longer an exit node — internet is blocked until you turn this off or pick another', tone: 'warn' });
		assert.equal(exitStateLine({ via: 'a', viaName: '', state: 'offline' }).text, "the exit node is offline — internet is blocked until it's back or you turn this off");
		assert.equal(exitStateLine({ via: 'a', viaName: 'nas', state: 'failed', error: 'no tun device' }).text, 'Could not use nas as the exit node — no tun device');
		assert.equal(exitStateLine({ via: 'a', viaName: 'nas', state: 'failed' }).text, 'Could not use nas as the exit node');
		assert.equal(exitStateLine({ via: '', state: '' }), null);
		assert.deepEqual(exitStateLine({ via: '', state: '', error: 'the exit node was not turned on: x' }), { text: 'The exit node was not turned on: x', tone: 'warn' });
		assert.equal(exitStateLine(undefined), null);
	},
	'the exit node: each reason a device does not forward, in plain words'() {
		assert.equal(exitReasonText('userspace'), 'needs the system network interface (it runs in app mode)');
		assert.equal(exitReasonText('windows'), 'not supported on Windows yet');
		assert.equal(exitReasonText('no-nat-tool'), 'needs iptables');
		assert.equal(exitReasonText('incoming-blocked'), 'the device blocks incoming connections');
		assert.equal(exitReasonText('failed'), 'could not start forwarding');
	},
	'the exit node picker: offline exits disabled and marked, the exit in use kept'() {
		const x = {
			via: 'b',
			viaName: 'nas',
			state: 'offline',
			choices: [
				{ nodeId: 'a', name: 'pi', state: 'ready' },
				{ nodeId: 'b', name: 'nas', state: 'offline' },
				{ nodeId: 'c', name: 'tv', state: 'ready' }
			]
		};
		assert.deepEqual(exitOptions(x), [
			{ value: 'a', label: 'pi', disabled: false },
			{ value: 'b', label: 'nas (offline)', disabled: true },
			{ value: 'c', label: 'tv', disabled: false }
		]);
		assert.deepEqual(exitOptions({ via: 'd', viaName: 'old', state: 'gone', choices: [{ nodeId: 'a', name: 'pi', state: 'ready' }] }).at(-1), {
			value: 'd',
			label: 'old (no longer an exit node)',
			disabled: true
		});
		assert.deepEqual(exitOptions({ via: 'd', viaName: '', state: 'gone', choices: [] }), [
			{ value: 'd', label: 'Unknown device (no longer an exit node)', disabled: true }
		]);
		assert.deepEqual(exitOptions({ via: '', choices: undefined }), []);
	},
	'the exit node picker: an exit node cannot choose one, and no reason is not named'() {
		const template = readFileSync(join(desktop, 'Connected.svelte'), 'utf8').split('</script>')[1];
		assert.match(template, /disabled=\{!exitAllowed \|\| exit\.offered \|\| exitBusy === e\.name\}/, 'an offered device cannot choose an exit node: the server refuses it');
		assert.match(template, /exit\.reason \? `Not forwarding: \$\{exitReasonText\(exit\.reason\)\}` : 'Not forwarding yet'/, 'with no reason reported, do not name one');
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
