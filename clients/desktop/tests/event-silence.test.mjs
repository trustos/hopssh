// Tests of the silence bound on the agent's event stream (src/lib/event-silence.ts,
// used by subscribeEvents in src/lib/local-api.ts). A frozen agent accepts the
// connection and then says nothing: the app must give up on it, not wait forever.
// The TypeScript is transpiled here, as in update-schedule.test.mjs.
// Run with: npm test (from clients/desktop).
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { createServer } from 'node:http';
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

// Against a real HTTP server, as subscribeEvents reads it: a frozen agent that
// sends one frame and then nothing. The bounded read must end, not hang.
async function withServer(handler, fn) {
	const server = createServer(handler);
	await new Promise((r) => server.listen(0, '127.0.0.1', r));
	const { port } = server.address();
	try {
		await fn(`http://127.0.0.1:${port}/local/events`);
	} finally {
		server.closeAllConnections();
		server.close();
	}
}

// The read loop of subscribeEvents, with the same bound. Returns the frames it
// read and how it ended.
async function readBounded(url, limitMs) {
	const frames = [];
	const ac = new AbortController();
	const silence = silenceTimer(limitMs, () => ac.abort());
	const started = Date.now();
	try {
		const res = await fetch(url, { signal: ac.signal });
		const reader = res.body.getReader();
		const decoder = new TextDecoder();
		for (;;) {
			const { done, value } = await reader.read();
			if (done) break;
			silence.touch();
			frames.push(decoder.decode(value, { stream: true }));
		}
		return { frames, ended: 'closed', took: Date.now() - started };
	} catch (e) {
		return { frames, ended: e?.name ?? String(e), took: Date.now() - started };
	} finally {
		silence.stop();
	}
}

// The agent answers the headers and one frame, then goes silent.
await withServer(
	(req, res) => {
		res.writeHead(200, { 'Content-Type': 'text/event-stream' });
		res.write('data: {"type":"status"}\n\n');
	},
	async (url) => {
		const r = await readBounded(url, 100);
		assert.equal(r.frames.length, 1, 'the first frame was not read');
		assert.equal(r.ended, 'AbortError', `the stream was not aborted: ${r.ended}`);
		assert.ok(r.took < 2000, `the silent stream held the read for ${r.took} ms`);
	}
);

// The agent accepts the connection and never answers the headers.
await withServer(
	() => {},
	async (url) => {
		const r = await readBounded(url, 100);
		assert.equal(r.ended, 'AbortError', `the request was not aborted: ${r.ended}`);
		assert.ok(r.took < 2000, `the request without headers held for ${r.took} ms`);
	}
);

// A stream that keeps its frames is not cut.
await withServer(
	(req, res) => {
		res.writeHead(200, { 'Content-Type': 'text/event-stream' });
		let n = 0;
		const iv = setInterval(() => {
			res.write(`data: {"n":${n++}}\n\n`);
			if (n === 8) {
				clearInterval(iv);
				res.end();
			}
		}, 20);
		req.on('close', () => clearInterval(iv));
	},
	async (url) => {
		const r = await readBounded(url, 100);
		assert.equal(r.ended, 'closed', `a live stream was cut: ${r.ended}`);
		assert.equal(r.frames.length, 8);
	}
);

console.log('event-silence: ok');
