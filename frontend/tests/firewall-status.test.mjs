// Tests of what each device of a network runs, as the Firewall tab shows it
// (src/lib/firewall-status.ts). Run: npm test (from frontend/).
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const js = ts.transpileModule(readFileSync(join(root, 'src/lib/firewall-status.ts'), 'utf8'), {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
const out = join(root, 'node_modules/.cache/firewall-status-test/status.mjs');
mkdirSync(dirname(out), { recursive: true });
writeFileSync(out, js);
const { deviceStatus } = await import(pathToFileURL(out).href);

const at = 1764280000;
const cases = [
	[{ nodeId: 'a', expected: 'f2' }, 'No report', /v0\.11\.31 or older/],
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f2', reportedAt: at }, 'Applied', /^$/],
	// It runs what it should, whatever it refused before.
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f2', error: 'old', reportedAt: at }, 'Applied', /^$/],
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f1', reportedAt: at }, 'Pending', /earlier version.*next heartbeat/],
	[{ nodeId: 'a', expected: 'f2', reportedAt: at }, 'Pending', /got when it joined.*next heartbeat/],
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f1', error: 'Nebula refuses it: bad', reportedAt: at }, 'Refused', /^Nebula refuses it: bad\. It runs an earlier version/],
	[{ nodeId: 'a', expected: 'f2', error: 'preset', reportedAt: at }, 'Refused', /got when it joined/],
	// Its own switch: only what hopssh needs gets in, whatever the rules.
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f2', blocked: true, reportedAt: at }, 'Blocks incoming', /only what hopssh needs.*has these rules.*switched off/],
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f1', blocked: true, reportedAt: at }, 'Blocks incoming', /only what hopssh needs.*next heartbeat.*switched off/],
	[{ nodeId: 'a', expected: 'f2', blocked: true, reportedAt: at }, 'Blocks incoming', /next heartbeat/],
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f1', error: 'bad', blocked: true, reportedAt: at }, 'Refused', /^bad\. It runs an earlier version.*It also blocks incoming/],
	// A failed reload of the config (a firewall or blocklist change, or Block
	// incoming) is shown, though the fingerprint is the one expected: the
	// device runs the config it had before the reload.
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f2', reloadError: 'the reload of the config did not finish within 5s', reportedAt: at }, 'Reload failed', /^the reload of the config did not finish within 5s\. It keeps running the config it had before that reload\.$/],
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f2', blocked: true, reloadError: 'the reload of the config failed: bad yaml', reportedAt: at }, 'Reload failed', /^the reload of the config failed: bad yaml\. It keeps running the config it had before that reload\. It also blocks incoming\.$/],
	// A device whose switch was turned on and whose reload failed: the fault is shown, not "Blocks incoming".
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f1', blocked: true, reloadError: 'the reload of the config failed', reportedAt: at }, 'Reload failed', /It also blocks incoming/],
	// A pending policy with a failed reload: the fault, since the device runs the config it had.
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f1', reloadError: 'the reload of the config failed', reportedAt: at }, 'Reload failed', /^the reload of the config failed\. It keeps/],
	// A refusal of the policy keeps its label; a failed reload is said after it.
	[{ nodeId: 'a', expected: 'f2', fingerprint: 'f1', error: 'Nebula refuses it: bad', reloadError: 'the reload of the config failed', reportedAt: at }, 'Refused', /^Nebula refuses it: bad\. It runs an earlier version.*Its last reload failed too: the reload of the config failed\.$/]
];

for (const [d, label, detail] of cases) {
	const s = deviceStatus(d);
	assert.equal(s.label, label, JSON.stringify(d));
	assert.match(s.detail, detail, JSON.stringify(d));
}

// The tone is what the badge shows: a fault is bad, an applied device is ok.
assert.equal(deviceStatus({ nodeId: 'a', expected: 'f2', fingerprint: 'f2', reloadError: 'x', reportedAt: at }).tone, 'bad');
assert.equal(deviceStatus({ nodeId: 'a', expected: 'f2', fingerprint: 'f2', reportedAt: at }).tone, 'ok');

console.log(`firewall-status: ${cases.length + 2} checks ok`);
