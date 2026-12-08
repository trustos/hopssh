// Tests of what the dashboard tells someone who adds a device
// (src/lib/add-device.ts). Run: npm test (from frontend/).
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const js = ts.transpileModule(readFileSync(join(root, 'src/lib/add-device.ts'), 'utf8'), {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
const out = join(root, 'node_modules/.cache/add-device-test/add-device.mjs');
mkdirSync(dirname(out), { recursive: true });
writeFileSync(out, js);
const d = await import(pathToFileURL(out).href);

const UA = {
	macSafari:
		'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15',
	winChrome:
		'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/130.0.0.0 Safari/537.36',
	linuxFirefox: 'Mozilla/5.0 (X11; Linux x86_64; rv:131.0) Gecko/20100101 Firefox/131.0',
	curlDarwin: 'something/1.0 (Darwin 27.2.0)'
};

const origin = 'https://mesh.example.org';
const base = { origin, networkName: 'home' };
const commands = (i) => d.steps({ ...base, ...i }).map((s) => s.command);
const text = (i) => JSON.stringify(d.steps({ ...base, ...i }));

const tests = {
	'the system is read from the browser'() {
		assert.equal(d.detectPlatform(UA.macSafari), 'macos');
		assert.equal(d.detectPlatform(UA.winChrome), 'windows');
		assert.equal(d.detectPlatform(UA.linuxFirefox), 'linux');
		assert.equal(d.detectPlatform(''), 'linux');
	},
	'a phone is not a Mac, though an iPhone says "like Mac OS X"'() {
		assert.equal(d.detectPlatform('Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 Mobile/15E148 Safari/604.1'), 'linux');
		assert.equal(d.detectPlatform('Mozilla/5.0 (Linux; Android 15; Pixel 9) AppleWebKit/537.36 Chrome/130.0.0.0 Mobile Safari/537.36'), 'linux');
	},
	'the install script is run by bash: it is a bash script, and sh is dash on Debian and Ubuntu'() {
		assert.match(d.cliInstall(origin), /\| bash$/);
		const go = readFileSync(join(root, '../internal/api/distribution.go'), 'utf8');
		assert.doesNotMatch(go, /install\.sh \| sh\b/);
	},
	'the desktop app is told which server, when it is not the hosted one'() {
		const own = d.steps({ ...base, platform: 'macos', kind: 'desktop' })[1].note;
		assert.match(own, /Self-hosted/);
		assert.ok(own.includes(origin));
		const hosted = d.steps({ ...base, origin: d.hostedOrigin, platform: 'macos', kind: 'desktop' })[1].note;
		assert.doesNotMatch(hosted, /Self-hosted/);
	},
	'"darwin" is a Mac, though the word contains "win"'() {
		assert.equal(d.detectPlatform(UA.curlDarwin), 'macos');
	},
	'the desktop app comes first on a Mac, the command line elsewhere'() {
		assert.equal(d.recommendedKind('macos'), 'desktop');
		assert.equal(d.recommendedKind('linux'), 'cli');
		assert.equal(d.recommendedKind('windows'), 'cli');
		assert.equal(d.desktopStatus('macos'), 'ready');
		assert.equal(d.desktopStatus('windows'), 'preview');
	},
	'both kinds are offered on every system'() {
		assert.deepEqual(d.kindsFor(false), ['desktop', 'cli']);
	},
	'a token is for the command line only'() {
		assert.deepEqual(d.kindsFor(true), ['cli']);
		assert.equal(d.recommendedKind('macos', true), 'cli');
	},
	'Mac desktop: the app installer of this server, then the app, then the background switch'() {
		const s = d.steps({ ...base, platform: 'macos', kind: 'desktop' });
		assert.equal(s[0].command, 'curl -fsSL https://mesh.example.org/install-mac.sh | bash');
		assert.equal(s[0].link.href, '/download');
		assert.equal(s[1].command, undefined);
		assert.match(s[1].note, /Add network/);
		assert.match(s[1].note, /choose home/);
		assert.match(s[0].note, /Intel Mac/);
	},
	'the background step names what the app shows: the question after joining, and the switch in Settings'() {
		const s = d.steps({ ...base, platform: 'macos', kind: 'desktop' })[2];
		const app = (f) => readFileSync(join(root, '../clients/desktop/src/lib', f), 'utf8');
		assert.ok(app('Onboarding.svelte').includes('Keep connected in the background?'));
		assert.ok(app('Settings.svelte').includes('>Keep connected in the background<'));
		assert.match(s.title + ' ' + s.note, /Keep connected in the background\?/);
		assert.match(s.note, /Turn on/);
		assert.match(s.note, /Settings.*Keep connected in the background/);
	},
	'Mac and Linux command line'() {
		for (const platform of ['macos', 'linux']) {
			assert.deepEqual(commands({ platform, kind: 'cli' }), [
				'curl -fsSL https://mesh.example.org/install.sh | bash',
				'sudo hop-agent enroll --endpoint https://mesh.example.org'
			]);
		}
	},
	'Windows command line: one line in PowerShell, no sh, no sudo, no choice of processor'() {
		const [get, enroll] = commands({ platform: 'windows', kind: 'cli' });
		// install.ps1 picks the build for the machine (the browser may run
		// emulated and say x64 on an ARM64 machine) and puts hop-agent on the PATH.
		assert.equal(get, 'irm https://mesh.example.org/install.ps1 | iex');
		assert.equal(enroll, 'hop-agent enroll --endpoint https://mesh.example.org');
		const all = text({ platform: 'windows', kind: 'cli' });
		assert.doesNotMatch(all, /sudo|\| (ba)?sh|curl -fsSL|Invoke-WebRequest/);
		assert.match(all, /Administrator/);
		const panel = readFileSync(join(root, 'src/lib/components/add-device.svelte'), 'utf8');
		assert.doesNotMatch(panel, /Processor|detectArch|\barch\b/);
	},
	'Windows and Linux desktop: a preview, from the download page'() {
		for (const platform of ['windows', 'linux']) {
			const s = d.steps({ ...base, platform, kind: 'desktop' });
			assert.match(s[0].title, /preview/);
			assert.equal(s[0].command, undefined);
			assert.equal(s[0].link.href, '/download');
			assert.equal(s.length, 2, 'no background switch outside macOS');
		}
	},
	'with a token: its own endpoint, and no browser'() {
		const t = { token: 'tok-123', tokenEndpoint: 'https://issued.example.org' };
		assert.equal(
			commands({ platform: 'linux', kind: 'cli', ...t })[1],
			"echo 'tok-123' | sudo hop-agent enroll --token-stdin --endpoint https://issued.example.org"
		);
		assert.equal(
			commands({ platform: 'windows', kind: 'cli', ...t })[1],
			"'tok-123' | hop-agent enroll --token-stdin --endpoint https://issued.example.org"
		);
		assert.match(text({ platform: 'linux', kind: 'cli', ...t }), /no browser/);
	},
	'no step names the hosted service when the server is another'() {
		for (const platform of ['macos', 'linux', 'windows']) {
			for (const kind of ['desktop', 'cli']) {
				assert.doesNotMatch(text({ platform, kind }), /hopssh\.com/, `${platform} ${kind}`);
			}
		}
	},
	'every step that has a command says where to type it'() {
		for (const platform of ['macos', 'linux', 'windows']) {
			for (const kind of ['desktop', 'cli']) {
				for (const s of d.steps({ ...base, platform, kind })) {
					if (s.command) assert.ok(s.shell, `${platform} ${kind}: ${s.title}`);
					assert.ok(s.command || s.note, `${platform} ${kind}: ${s.title} says nothing`);
				}
			}
		}
	},
	'a token expires after ten minutes, with a warning for the last two'() {
		assert.deepEqual(d.tokenExpiry(1000, 1000), { left: 600, state: 'ok' });
		assert.deepEqual(d.tokenExpiry(1000, 1479), { left: 121, state: 'ok' });
		assert.deepEqual(d.tokenExpiry(1000, 1480), { left: 120, state: 'soon' });
		assert.deepEqual(d.tokenExpiry(1000, 1600), { left: 0, state: 'expired' });
		assert.deepEqual(d.tokenExpiry(1000, 9999), { left: 0, state: 'expired' });
	}
};

// The pages must take their steps from the module and not spell a command
// out again: that is how the Join tab came to know nothing of the desktop app.
const pages = {
	'src/routes/(app)/networks/[id]/+page.svelte': [/install\.sh/, /hop-agent enroll/],
	'src/routes/download/+page.svelte': [/hopssh\.com\/install/],
	'src/routes/login/+page.svelte': [/hopssh\.com\/install/, /install-mac\.sh/]
};
for (const [file, banned] of Object.entries(pages)) {
	tests[`${file} spells out no install command of its own`] = () => {
		const src = readFileSync(join(root, file), 'utf8');
		for (const re of banned) assert.doesNotMatch(src, re);
	};
}
tests['the network page shows the shared panel in the Join tab and in the token dialog'] = () => {
	const src = readFileSync(join(root, 'src/routes/(app)/networks/[id]/+page.svelte'), 'utf8');
	assert.equal(src.match(/<AddDevice\b/g)?.length, 2);
};

let failed = 0;
for (const [name, fn] of Object.entries(tests)) {
	try {
		fn();
		console.log(`ok   ${name}`);
	} catch (e) {
		failed++;
		console.log(`FAIL ${name}\n     ${e.message.split("\n").slice(0, 4).join("\n     ")}`);
	}
}
if (failed) {
	console.log(`\n${failed} of ${Object.keys(tests).length} failed`);
	process.exit(1);
}
console.log(`\n${Object.keys(tests).length} passed`);
