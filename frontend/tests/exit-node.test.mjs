// Tests of the exit-node words and choices on the network page
// (src/lib/exit-node.ts): why an offered node does not forward, the state of a
// node's use of its exit, the Exit node select, and the badges in the list.
// Run: npm test (from frontend/).
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const cache = join(root, 'node_modules/.cache/exit-node-test');
mkdirSync(cache, { recursive: true });
for (const name of ['node-status', 'exit-node']) {
	const js = ts.transpileModule(readFileSync(join(root, 'src/lib', `${name}.ts`), 'utf8'), {
		compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
	}).outputText;
	writeFileSync(join(cache, `${name}.mjs`), js.replaceAll("from './node-status'", "from './node-status.mjs'"));
}
const { exitReasonText, exitOfferLine, exitUseLine, exitOptions, exitBadges, nodeLabel } = await import(
	pathToFileURL(join(cache, 'exit-node.mjs')).href
);

const now = 1_800_000_000;
// A node as the list carries it. status "online" with a fresh lastSeenAt is
// online; status "offline" is offline whatever the exit says.
const node = (id, more = {}) => ({
	id,
	networkId: 'net',
	hostname: `${id}-host`,
	nodeType: 'device',
	status: 'online',
	lastSeenAt: now,
	...more
});
const lighthouse = node('lh', { nodeType: 'lighthouse', exit: { offer: true, ready: true } });
const ready = node('ready', { dnsName: 'ready.home', exit: { offer: true, ready: true } });
// The server reports ready only for an online node, so an offline one is not ready.
const offlineExit = node('off', { status: 'offline', exit: { offer: true, ready: false } });
const notForwarding = node('nf', { exit: { offer: true, ready: false, reason: 'no-nat-tool' } });
const plain = node('plain');

const tests = {
	'every reason of an offered node that does not forward has plain words'() {
		assert.equal(exitReasonText('userspace'), 'needs the system network interface (it runs in app mode)');
		assert.equal(exitReasonText('windows'), 'not supported on Windows yet');
		assert.equal(exitReasonText('no-nat-tool'), 'needs iptables');
		assert.equal(exitReasonText('incoming-blocked'), 'the device blocks incoming connections');
		assert.equal(exitReasonText('failed'), 'could not start forwarding');
		assert.equal(exitReasonText('other'), 'could not start forwarding');
		assert.equal(exitReasonText(''), 'could not start forwarding');
	},
	'a node that is not offered has no offer line'() {
		assert.equal(exitOfferLine(plain, now), null);
	},
	'an offered node that forwards says so'() {
		assert.deepEqual(exitOfferLine(ready, now), { text: 'Forwarding now', tone: 'good' });
	},
	'an offered node that does not forward gives the reason'() {
		assert.deepEqual(exitOfferLine(notForwarding, now), {
			text: 'Not forwarding: needs iptables',
			tone: 'warn'
		});
	},
	'an offline node says offline before any stale reason'() {
		const n = node('stale', { status: 'offline', exit: { offer: true, ready: false, reason: 'windows' } });
		assert.deepEqual(exitOfferLine(n, now), {
			text: 'Offline: it forwards again once it is back online',
			tone: 'warn'
		});
	},
	'an offered node with no reason yet says it is not forwarding yet'() {
		const n = node('new', { exit: { offer: true } });
		assert.deepEqual(exitOfferLine(n, now), { text: 'Not forwarding yet', tone: 'warn' });
	},
	'a node that uses no exit has no use line'() {
		assert.equal(exitUseLine(plain, [plain, ready]), null);
	},
	'a use of a ready exit names it'() {
		const user = node('user', { exit: { via: 'ready', state: 'ready' } });
		assert.deepEqual(exitUseLine(user, [user, ready]), {
			text: 'Internet traffic goes through ready.home',
			tone: 'good'
		});
	},
	'a use of an offline exit blocks the internet until it is back'() {
		const user = node('user', { exit: { via: 'off', state: 'offline' } });
		assert.deepEqual(exitUseLine(user, [user, offlineExit]), {
			text: 'off-host is offline: internet is blocked until it is back',
			tone: 'warn'
		});
	},
	'a use of an exit that is no longer offered blocks the internet until None or another'() {
		const user = node('user', { exit: { via: 'nf', state: 'gone' } });
		assert.deepEqual(exitUseLine(user, [user, notForwarding]), {
			text: 'nf-host is no longer an exit node: internet is blocked until you choose None or another exit node',
			tone: 'warn'
		});
	},
	'a removed exit still gets a line'() {
		const user = node('user', { exit: { via: 'gone-id', state: 'gone' } });
		assert.match(exitUseLine(user, [user]).text, /^The exit node was removed: internet is blocked/);
	},
	'the choices are the offered nodes, not itself and not the lighthouse'() {
		const user = node('user', { exit: { offer: false } });
		const nodes = [user, lighthouse, ready, notForwarding, plain];
		assert.deepEqual(exitOptions(user, nodes, now), [
			{ value: 'ready', label: 'ready.home', disabled: false },
			{ value: 'nf', label: 'nf-host (not forwarding)', disabled: true }
		]);
	},
	'an exit that is offline is listed, disabled and marked'() {
		const user = node('user');
		assert.deepEqual(exitOptions(user, [user, offlineExit], now), [
			{ value: 'off', label: 'off-host (offline)', disabled: true }
		]);
	},
	'the exit in use stays in the list when it is no longer offered'() {
		const user = node('user', { exit: { via: 'old', state: 'gone' } });
		const old = node('old');
		assert.deepEqual(exitOptions(user, [user, old, ready], now).at(-1), {
			value: 'old',
			label: 'old-host (no longer an exit node)',
			disabled: true
		});
	},
	'a device that offers itself is not a choice for itself'() {
		const both = node('both', { exit: { offer: true, ready: true } });
		assert.deepEqual(exitOptions(both, [both], now), []);
	},
	'a name is the DNS name, then the hostname, then the start of the ID'() {
		assert.equal(nodeLabel({ id: 'abcdef123456', dnsName: 'nas.home', hostname: 'nas' }), 'nas.home');
		assert.equal(nodeLabel({ id: 'abcdef123456', dnsName: '', hostname: 'nas' }), 'nas');
		assert.equal(nodeLabel({ id: 'abcdef123456', dnsName: '', hostname: '' }), 'abcdef12');
	},
	'badges: an offered exit gets Exit, a user gets via, and a blocked one is flagged'() {
		assert.deepEqual(exitBadges(plain, [plain]), []);
		assert.deepEqual(
			exitBadges(ready, [ready]).map((b) => [b.text, b.blocked]),
			[['Exit', false]]
		);
		const user = node('user', { exit: { via: 'ready', state: 'ready' } });
		assert.deepEqual(
			exitBadges(user, [user, ready]).map((b) => [b.text, b.blocked]),
			[['via ready.home', false]]
		);
		const stuck = node('stuck', { exit: { via: 'off', state: 'offline' } });
		const badges = exitBadges(stuck, [stuck, offlineExit]);
		assert.deepEqual(badges.map((b) => [b.text, b.blocked]), [['via off-host', true]]);
		assert.equal(badges[0].title, 'off-host is offline: internet is blocked until it is back');
	},
	'a node that offers and uses an exit gets both badges'() {
		const both = node('both', { exit: { offer: true, ready: true, via: 'ready', state: 'ready' } });
		assert.deepEqual(
			exitBadges(both, [both, ready]).map((b) => b.text),
			['Exit', 'via ready.home']
		);
	}
};

let failed = 0;
for (const [name, run] of Object.entries(tests)) {
	try {
		run();
		console.log(`ok   ${name}`);
	} catch (err) {
		failed++;
		console.log(`FAIL ${name}\n     ${err.message.split('\n').join('\n     ')}`);
	}
}
console.log(failed ? `\n${failed} failed` : `\n${Object.keys(tests).length} exit-node tests passed`);
process.exit(failed ? 1 : 0);
