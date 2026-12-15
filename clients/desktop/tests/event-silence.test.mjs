// Tests of the silence timer on the agent's event stream (src/lib/event-silence.ts).
// The read of the stream that uses it is tested against a real server in
// event-stream.test.mjs. The TypeScript is transpiled here, as in
// update-schedule.test.mjs. Run with: npm test (from clients/desktop).
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import ts from 'typescript';

const src = join(dirname(fileURLToPath(import.meta.url)), '..', 'src', 'lib', 'event-silence.ts');
const js = ts.transpileModule(readFileSync(src, 'utf8'), {
	compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
}).outputText;
const { silenceTimer, EVENT_SILENCE_MS } = await import(
	`data:text/javascript;base64,${Buffer.from(js).toString('base64')}`
);

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// The bound is the agent's publishing period (5 s) times three.
assert.equal(EVENT_SILENCE_MS, 15_000);

// It fires once, after the silence.
{
	let fired = 0;
	silenceTimer(30, () => fired++);
	await sleep(10);
	assert.equal(fired, 0, 'fired before the silence was long enough');
	await sleep(60);
	assert.equal(fired, 1, 'did not fire after the silence');
}

// A touch within the window keeps it from firing.
{
	let fired = 0;
	const t = silenceTimer(50, () => fired++);
	for (let i = 0; i < 6; i++) {
		await sleep(20);
		t.touch();
	}
	assert.equal(fired, 0, 'fired although frames kept coming');
	await sleep(90);
	assert.equal(fired, 1, 'did not fire once the frames stopped');
	t.stop();
}

// stop() cancels it, and a touch after stop() does not arm it again.
{
	let fired = 0;
	const t = silenceTimer(30, () => fired++);
	t.stop();
	await sleep(50);
	t.touch();
	await sleep(50);
	assert.equal(fired, 0, 'a stopped timer fired');
}

console.log('event-silence: ok');
