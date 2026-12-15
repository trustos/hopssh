// Tests of one connection to the agent's event stream (src/lib/event-stream.ts,
// readEventStream), which subscribeEvents in src/lib/local-api.ts calls. Run
// against a real HTTP server, so a frozen agent is a real socket that says
// nothing. The modules are transpiled here and written next to each other (the
// stream imports the silence timer); see event-silence.test.mjs for the timer.
// Run with: npm test (from clients/desktop).
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import { dirname, join } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import ts from 'typescript';

const root = join(dirname(fileURLToPath(import.meta.url)), '..');
const dir = join(root, 'node_modules', '.cache', 'event-stream-test');
mkdirSync(dir, { recursive: true });
for (const name of ['event-silence', 'event-stream']) {
	const js = ts.transpileModule(readFileSync(join(root, 'src', 'lib', `${name}.ts`), 'utf8'), {
		compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.ESNext }
	}).outputText.replace(/from (['"])\.\/event-silence\1/g, "from './event-silence.mjs'");
	writeFileSync(join(dir, `${name}.mjs`), js);
}
const { readEventStream } = await import(pathToFileURL(join(dir, 'event-stream.mjs')).href);

// The wait that a test must not reach: a read that hangs fails the test.
const within = (ms, p) =>
	Promise.race([p, new Promise((_, rej) => setTimeout(() => rej(new Error(`still waiting after ${ms} ms`)), ms))]);

// Runs the server handler, and fn with the stream's URL.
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

// One read as subscribeEvents makes it: the frames, how it ended, and how long.
async function read(url, silenceMs) {
	const frames = [];
	let opened = false;
	const ac = new AbortController();
	const started = Date.now();
	try {
		await within(5000, readEventStream(url, {}, { ac, silenceMs }, () => (opened = true), (d) => frames.push(d)));
		return { frames, opened, ended: 'closed', took: Date.now() - started, ac };
	} catch (e) {
		return { frames, opened, ended: e?.name ?? String(e), took: Date.now() - started, ac };
	}
}

// The first fetch of a process loads node's HTTP client. On a cold CI runner,
// right after the transpile above, that took more than the 100 ms a case gave
// its stream before the headers (main's run 49454307766: "the headers were not
// taken as open"). One fetch first, so the cases time the stream, not the load.
await withServer(
	(req, res) => res.end('ok'),
	async (url) => {
		await (await fetch(url)).text();
	}
);

// A case that needs an answer gives it this long; the bound is the stream's
// silence bound, which also covers the wait for the headers.
const ANSWER = 500;

// The agent answers the headers and one frame, then goes silent.
await withServer(
	(req, res) => {
		res.writeHead(200, { 'Content-Type': 'text/event-stream' });
		res.write('data: {"type":"status"}\n\n');
	},
	async (url) => {
		const r = await read(url, ANSWER);
		assert.equal(r.opened, true, 'the headers were not taken as open');
		assert.deepEqual(r.frames, ['{"type":"status"}'], 'the first frame was not read');
		assert.equal(r.ended, 'AbortError', `the stream was not aborted: ${r.ended}`);
		assert.ok(r.took < 2000, `the silent stream held the read for ${r.took} ms`);
	}
);

// The agent accepts the connection and never answers the headers.
await withServer(
	() => {},
	async (url) => {
		const r = await read(url, 100);
		assert.equal(r.opened, false);
		assert.equal(r.ended, 'AbortError', `the request was not aborted: ${r.ended}`);
		assert.ok(r.took < 2000, `the request without headers held for ${r.took} ms`);
	}
);

// A stream that keeps its frames is not cut, and ends when the server does.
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
		}, 100); // 800 ms in all, longer than the bound: each frame must reset it
		req.on('close', () => clearInterval(iv));
	},
	async (url) => {
		const r = await read(url, ANSWER);
		assert.equal(r.ended, 'closed', `a live stream was cut: ${r.ended}`);
		assert.equal(r.frames.length, 8);
	}
);

// A stream that ends normally stops its timer: the caller's controller is not
// aborted later by a silence that is over.
await withServer(
	(req, res) => {
		res.writeHead(200, { 'Content-Type': 'text/event-stream' });
		res.end('data: {"n":0}\n\n');
	},
	async (url) => {
		const r = await read(url, ANSWER);
		assert.equal(r.ended, 'closed');
		await new Promise((res) => setTimeout(res, ANSWER + 200));
		assert.equal(r.ac.signal.aborted, false, 'the silence timer fired after the stream had ended');
	}
);

// An answer that is not ok is an error, and no frame is read from it.
await withServer(
	(req, res) => {
		res.writeHead(503, { 'Content-Type': 'text/plain' });
		res.end('agent busy');
	},
	async (url) => {
		const r = await read(url, ANSWER);
		assert.equal(r.opened, false);
		assert.equal(r.ended, 'Error', `an answer of 503 was not an error: ${r.ended}`);
		assert.deepEqual(r.frames, []);
	}
);

console.log('event-stream: ok');
